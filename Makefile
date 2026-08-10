# Task tracker build — native + cross-compiled binaries.
# The sqlite driver is pure Go (modernc), so CGO_ENABLED=0 cross-compiles
# to darwin/linux with no extra tooling.

BINARY := tracker
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

GO ?= go
CGO_ENABLED ?= 0

# Native build (host OS/arch), output ./tracker.
.PHONY: build
build:
	CGO_ENABLED=$(CGO_ENABLED) $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) .

# All release platforms -> dist/.
.PHONY: dist
dist: dist/linux-amd64 dist/linux-arm64 dist/darwin-amd64 dist/darwin-arm64

dist/linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $@ .

dist/linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $@ .

dist/darwin-amd64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $@ .

dist/darwin-arm64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $@ .

.PHONY: test
test:
	$(GO) vet ./...
	$(GO) test ./...

.PHONY: clean
clean:
	rm -f $(BINARY)
	rm -rf dist
