package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// registerAPI wires the JSON API routes onto mux (Go 1.22 method+pattern
// routing). Every mutation is served from the Store, which records undo
// snapshots; the client refetches /api/state after each mutation.
func registerAPI(mux *http.ServeMux, db *sql.DB) {
	s := NewStore(db)
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("POST /api/nodes", s.handleCreate)
	mux.HandleFunc("PATCH /api/nodes/{id}", s.handlePatch)
	mux.HandleFunc("POST /api/nodes/{id}/close", s.handleClose)
	mux.HandleFunc("DELETE /api/nodes/{id}", s.handleDelete)
	mux.HandleFunc("POST /api/nodes/{id}/move", s.handleMove)
	mux.HandleFunc("POST /api/undo", s.handleUndo)
	mux.HandleFunc("POST /api/redo", s.handleRedo)
}

func (s *Store) handleState(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.LoadAll()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "load state: "+err.Error())
		return
	}
	view, queue := derive(nodes, time.Now())
	writeJSON(w, http.StatusOK, map[string]any{"nodes": view, "queue": queue})
}

type createReq struct {
	ParentID *string `json:"parentId"`
	Index    *int    `json:"index"`
	Title    string  `json:"title"`
}

func (s *Store) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req createReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	id, err := s.CreateNode(req.ParentID, req.Index, req.Title)
	if err != nil {
		if errors.Is(err, ErrBadParent) {
			writeErr(w, http.StatusBadRequest, "parent does not exist")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *Store) handlePatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var raw struct {
		Title           json.RawMessage `json:"title"`
		Priority        json.RawMessage `json:"priority"`
		Deadline        json.RawMessage `json:"deadline"`
		ManuallyBlocked json.RawMessage `json:"manuallyBlocked"`
	}
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	var patch NodePatch
	if raw.Title != nil {
		var v string
		if err := json.Unmarshal(raw.Title, &v); err != nil {
			writeErr(w, http.StatusBadRequest, "title must be a string")
			return
		}
		patch.Title, patch.SetTitle = &v, true
	}
	if raw.Priority != nil {
		patch.SetPriority = true
		if string(raw.Priority) != "null" {
			var v string
			if err := json.Unmarshal(raw.Priority, &v); err != nil {
				writeErr(w, http.StatusBadRequest, "priority must be \"high\", \"low\", or null")
				return
			}
			if v != "high" && v != "low" {
				writeErr(w, http.StatusBadRequest, "priority must be \"high\", \"low\", or null")
				return
			}
			patch.Priority = &v
		}
	}
	if raw.Deadline != nil {
		patch.SetDeadline = true
		if string(raw.Deadline) != "null" {
			var v string
			if err := json.Unmarshal(raw.Deadline, &v); err != nil {
				writeErr(w, http.StatusBadRequest, "deadline must be YYYY-MM-DD or null")
				return
			}
			if !validDate(v) {
				writeErr(w, http.StatusBadRequest, "deadline must be YYYY-MM-DD or null")
				return
			}
			patch.Deadline = &v
		}
	}
	if raw.ManuallyBlocked != nil {
		var v bool
		if err := json.Unmarshal(raw.ManuallyBlocked, &v); err != nil {
			writeErr(w, http.StatusBadRequest, "manuallyBlocked must be a boolean")
			return
		}
		patch.ManuallyBlocked, patch.SetBlocked = &v, true
	}
	if err := s.UpdateNode(id, patch); err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			writeErr(w, http.StatusNotFound, "node not found")
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Store) handleClose(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	err := s.CloseNode(id, req.Confirm)
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "node not found")
	case errors.Is(err, ErrNeedsConfirm):
		writeJSON(w, http.StatusConflict, map[string]bool{"needsConfirm": true})
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
	}
}

func (s *Store) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	confirm := r.URL.Query().Get("confirm") == "true"
	err := s.DeleteNode(id, confirm)
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "node not found")
	case errors.Is(err, ErrNeedsConfirm):
		writeJSON(w, http.StatusConflict, map[string]bool{"needsConfirm": true})
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

type moveReq struct {
	ParentID *string `json:"parentId"`
	Index    int     `json:"index"`
}

func (s *Store) handleMove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req moveReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	err := s.MoveNode(id, req.ParentID, req.Index)
	switch {
	case errors.Is(err, ErrCycle):
		writeErr(w, http.StatusBadRequest, "cycle")
	case errors.Is(err, ErrBadParent):
		writeErr(w, http.StatusBadRequest, "target parent does not exist")
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "node not found")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Store) handleUndo(w http.ResponseWriter, r *http.Request) {
	changed, err := s.Undo()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"changed": changed})
}

func (s *Store) handleRedo(w http.ResponseWriter, r *http.Request) {
	changed, err := s.Redo()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"changed": changed})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func validDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}
