package installer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWebReachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	if err := webReachable(srv.URL); err != nil {
		t.Errorf("a server that answers 404 should count as reachable: %v", err)
	}
	srv.Close()
	if err := webReachable(srv.URL); err == nil {
		t.Error("a closed server should not count as reachable")
	}
}
