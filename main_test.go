package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// site is a small fake website with every kind of redirect the tracer must handle.
func site(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	redirect := func(path, to string, status int) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, status) })
	}
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hello")) })
	mux.HandleFunc("/gone", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "gone", http.StatusGone) })
	redirect("/moved", "/ok", http.StatusMovedPermanently)
	redirect("/temp", "/ok", http.StatusFound)
	redirect("/a", "/b", http.StatusMovedPermanently)
	redirect("/b", "/c", http.StatusPermanentRedirect)
	redirect("/c", "/ok", http.StatusMovedPermanently)
	redirect("/loop1", "/loop2", http.StatusMovedPermanently)
	redirect("/loop2", "/loop1", http.StatusMovedPermanently)
	redirect("/dead", "/gone", http.StatusMovedPermanently)
	redirect("/spin", "/spin?again", http.StatusMovedPermanently)
	mux.HandleFunc("/nowhere", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusMovedPermanently) })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func has(problems []string, part string) bool {
	for _, problem := range problems {
		if strings.Contains(problem, part) {
			return true
		}
	}
	return false
}

func TestTrace(t *testing.T) {
	server := site(t)
	tracer := NewTracer(5*time.Second, 5)
	cases := []struct {
		path    string
		hops    int
		final   string
		problem string // "" means the chain must be clean
	}{
		{"/ok", 1, "/ok", ""},
		{"/moved", 2, "/ok", ""},
		{"/temp", 2, "/ok", "temporary redirect (302)"},
		{"/a", 4, "/ok", "3 redirects in a row; link straight to"},
		{"/loop1", 2, "/loop2", "redirect loop back to"},
		{"/dead", 2, "/gone", "ends in HTTP 410"},
		{"/nowhere", 1, "/nowhere", "no Location header"},
	}
	for _, c := range cases {
		trace := tracer.Trace(server.URL + c.path)
		if len(trace.Hops) != c.hops || trace.Final != server.URL+c.final {
			t.Errorf("%s: got %d hops ending at %s", c.path, len(trace.Hops), trace.Final)
		}
		if c.problem == "" && !trace.OK() {
			t.Errorf("%s: expected a clean chain, got %v %s", c.path, trace.Problems, trace.Error)
		}
		if c.problem != "" && !has(trace.Problems, c.problem) {
			t.Errorf("%s: expected a problem containing %q, got %v", c.path, c.problem, trace.Problems)
		}
	}
}

func TestTraceGivesUpAtTheLimit(t *testing.T) {
	server := site(t)
	trace := NewTracer(5*time.Second, 2).Trace(server.URL + "/a")
	if len(trace.Hops) != 2 || !has(trace.Problems, "gave up after 2 redirects") {
		t.Errorf("got %d hops and %v", len(trace.Hops), trace.Problems)
	}
}

func TestTraceReportsAnUnreachableHost(t *testing.T) {
	server := site(t)
	address := server.URL
	server.Close()
	trace := NewTracer(2*time.Second, 5).Trace(address + "/ok")
	if trace.Error == "" || trace.OK() || len(trace.Hops) != 0 {
		t.Errorf("expected an error and no hops, got %+v", trace)
	}
}

func TestTraceAllKeepsInputOrder(t *testing.T) {
	server := site(t)
	paths := []string{"/a", "/ok", "/temp", "/moved", "/dead", "/ok", "/loop1"}
	urls := make([]string, len(paths))
	for i, path := range paths {
		urls[i] = server.URL + path
	}
	for i, trace := range NewTracer(5*time.Second, 5).TraceAll(urls, 4) {
		if trace.Start != urls[i] {
			t.Fatalf("result %d is for %s, want %s", i, trace.Start, urls[i])
		}
	}
}

func TestReadURLsSkipsBlanksAndComments(t *testing.T) {
	got := ReadURLs(strings.NewReader("https://a.test\n\n  # old links\n https://b.test  \n"))
	if len(got) != 2 || got[0] != "https://a.test" || got[1] != "https://b.test" {
		t.Errorf("got %q", got)
	}
}

func TestRunTextJSONAndExitCodes(t *testing.T) {
	server := site(t)
	var out, errOut bytes.Buffer

	if code := run([]string{server.URL + "/moved"}, nil, &out, &errOut); code != 0 {
		t.Errorf("clean chain: exit %d", code)
	}
	if !strings.Contains(out.String(), "ok  "+server.URL+"/moved") || !strings.Contains(out.String(), "-> 200 "+server.URL+"/ok") {
		t.Errorf("unexpected report:\n%s", out.String())
	}

	list := filepath.Join(t.TempDir(), "urls.txt")
	os.WriteFile(list, []byte(server.URL+"/ok\n"+server.URL+"/temp\n"), 0o644)
	out.Reset()
	errOut.Reset()
	if code := run([]string{"-json", "-f", list}, nil, &out, &errOut); code != 1 {
		t.Errorf("a chain to fix: exit %d", code)
	}
	var traces []Trace
	if err := json.Unmarshal(out.Bytes(), &traces); err != nil || len(traces) != 2 || traces[0].OK() == traces[1].OK() {
		t.Errorf("bad JSON report: %v\n%s", err, out.String())
	}
	if !strings.Contains(errOut.String(), "2 checked, 1 to fix") {
		t.Errorf("summary: %q", errOut.String())
	}

	out.Reset()
	if code := run([]string{"-f", "-"}, strings.NewReader(server.URL+"/dead\n"), &out, &errOut); code != 1 || !strings.Contains(out.String(), "FIX ") {
		t.Errorf("stdin: exit %d\n%s", code, out.String())
	}
	if code := run(nil, nil, &out, &errOut); code != 2 {
		t.Errorf("no URLs: exit %d", code)
	}
	if code := run([]string{"-f", filepath.Join(t.TempDir(), "missing.txt")}, nil, &out, &errOut); code != 2 {
		t.Errorf("missing file: exit %d", code)
	}
}
