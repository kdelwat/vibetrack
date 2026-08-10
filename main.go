// Command tracker is a single-user, infinite-tree task tracker with a
// derived do-next queue. It serves an embedded SPA on 127.0.0.1 and stores
// state in a single SQLite file.
package main

import (
	"database/sql"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed web
var webFS embed.FS

// version is stamped at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	addr := flag.String("addr", "127.0.0.1:8765", "listen address")
	dbPath := flag.String("db", defaultDBPath(), "SQLite database path")
	noBrowser := flag.Bool("no-browser", false, "do not open the system browser on start")
	flag.Parse()

	db, err := openDB(*dbPath)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer db.Close()

	mux := http.NewServeMux()
	registerAPI(mux, db)

	webSub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("embed web: %v", err)
	}
	mux.Handle("/", http.FileServer(http.FS(webSub)))

	url := fmt.Sprintf("http://%s/", *addr)
	if !*noBrowser {
		go openBrowser(url)
	}

	log.Printf("tracker %s listening on %s (db: %s)", version, url, *dbPath)
	if err := http.ListenAndServe(*addr, mux); err != nil {
		log.Fatal(err)
	}
}

// openDB opens (creating if needed) the SQLite database and applies the schema.
func openDB(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // single writer; avoids SQLITE_BUSY between readers
	// foreign_keys is per-connection and defaults OFF; it drives the delete
	// cascade. With MaxOpenConns(1) the pragma set here sticks for the pool's
	// lifetime (withTx re-asserts it defensively).
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(`PRAGMA busy_timeout = 3000`); err != nil {
		db.Close()
		return nil, err
	}

	schema := `
CREATE TABLE IF NOT EXISTS nodes (
  id TEXT PRIMARY KEY,
  parent_id TEXT REFERENCES nodes(id) ON DELETE CASCADE,
  title TEXT NOT NULL DEFAULT '',
  ord INTEGER NOT NULL,
  closed INTEGER NOT NULL DEFAULT 0,
  closed_at TEXT,
  manually_blocked INTEGER NOT NULL DEFAULT 0,
  priority TEXT,
  deadline TEXT
);
CREATE INDEX IF NOT EXISTS idx_nodes_parent ON nodes(parent_id, ord);
CREATE TABLE IF NOT EXISTS undo (seq INTEGER PRIMARY KEY AUTOINCREMENT, state TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS redo (seq INTEGER PRIMARY KEY AUTOINCREMENT, state TEXT NOT NULL);
`
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func defaultDBPath() string {
	switch runtime.GOOS {
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "tracker.db"
		}
		return filepath.Join(home, "Library", "Application Support", "tracker", "tracker.db")
	default:
		if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
			return filepath.Join(xdg, "tracker", "tracker.db")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "tracker.db"
		}
		return filepath.Join(home, ".local", "share", "tracker", "tracker.db")
	}
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	// Best-effort; a missing browser must not take the app down.
	cmd.Start()
	// Give the browser a moment before reaping, ignore failures.
	go func() {
		time.Sleep(2 * time.Second)
		cmd.Wait()
	}()
}
