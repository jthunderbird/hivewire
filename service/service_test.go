package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An embedded service serves the UI and API under any prefix, and the UI only uses relative API paths.
func TestEmbeddedUnderPrefix(t *testing.T) {
	dir := t.TempDir()
	svc, err := Start(context.Background(), []string{
		"--config", dir + "/none.toml", "--state-dir", dir,
		"--claude-root", dir + "/claude", "--codex-root", dir + "/codex",
		"--opencode-db", dir + "/oc.db", "--omp-root", dir + "/omp", "--omp-daemon-root", dir + "/ompd",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	mux := http.NewServeMux()
	mux.Handle("/hivewire/", http.StripPrefix("/hivewire", svc.Handler()))
	ts := httptest.NewServer(mux)
	defer ts.Close()
	for _, p := range []string{"/hivewire/", "/hivewire/api/agents", "/hivewire/app.js"} {
		r, err := http.Get(ts.URL + p)
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("%s: %v %v", p, err, r.Status)
		}
		if p == "/hivewire/app.js" {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "'/api/") || strings.Contains(string(b), "`/api/") {
				t.Fatal("app.js still uses absolute /api/ paths")
			}
		}
		r.Body.Close()
	}
}
