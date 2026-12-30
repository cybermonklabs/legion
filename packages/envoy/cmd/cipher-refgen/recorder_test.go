package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var refusalBase = map[string]string{
	apiDir + "/server.go": `package api

import "net/http"

func writeError(w http.ResponseWriter, status int, code, msg string) { w.WriteHeader(status) }

func writePageRefusal(w http.ResponseWriter, status int, code, msg, approveURL string) {
	writeError(w, status, code, msg)
}

func writeHoldRefusal(w http.ResponseWriter, status int, code, msg string) { writeJSON(w, status) }

func writePathRefusal(w http.ResponseWriter, status int, code, msg string, state any) { writeJSON(w, status) }

func writeHoldNoRow(w http.ResponseWriter, status int, code, msg string, holdRead bool) { writeJSON(w, status) }

func writeLifetimeRefusal(w http.ResponseWriter, status int, code, msg string, maxSeconds int) { writeJSON(w, status) }

func writeSuccessorRefusal(w http.ResponseWriter, status int, code, msg string, end any) { writeJSON(w, status) }

func writeSessionRefusal(w http.ResponseWriter, status int, code, msg string, refusal any) { writeJSON(w, status) }

func writeJSON(w http.ResponseWriter, status int) { w.WriteHeader(status) }

func writeCarried(w http.ResponseWriter, status int) { w.WriteHeader(status) }

func carried(w http.ResponseWriter, r *http.Request) { writeCarried(w, len(r.URL.Path)) }

func served(w http.ResponseWriter) {
	status := http.StatusCreated
	writeJSON(w, status)
}

func Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /served", func(w http.ResponseWriter, _ *http.Request) { served(w) })
}
`,
	approvalDir + "/approval.go": `package approval

import "net/http"

func writeMessage(w http.ResponseWriter, status int, code, text string) { w.WriteHeader(status) }

func statusOf(r *http.Request) int { return len(r.URL.Path) }
`,
	airlockDir + "/proxy.go": `package proxy

import "net/http"

type Server struct{}

type statusWriter struct{ http.ResponseWriter }

type plainWriter struct{ http.ResponseWriter }

type answerWriter struct{ http.ResponseWriter }

func (s *Server) refuse(w http.ResponseWriter, status int) { http.Error(w, "refused", status) }

func (w *statusWriter) WriteHeader(status int) { w.ResponseWriter.WriteHeader(status) }

func (w plainWriter) WriteHeader(status int) { w.ResponseWriter.WriteHeader(status) }

func (w *answerWriter) WriteHeader(status int) { w.ResponseWriter.WriteHeader(status) }

func fail(w http.ResponseWriter, status int) { http.Error(w, "failed", status) }

func unreachable(w http.ResponseWriter) { fail(w, http.StatusBadGateway) }
`,
}

type refusedForm struct {
	form     string
	files    map[string]string
	problems []problemAt
}

type problemAt struct{ file, line, says, write string }

var refusedForms = []refusedForm{
	{"WriteHeader", map[string]string{
		apiDir + "/conflict.go": `package api

import "net/http"

func writeStatus(w http.ResponseWriter, status int) { w.WriteHeader(status) }

func conflict(w http.ResponseWriter) { writeStatus(w, http.StatusConflict) }
`,
		approvalDir + "/answer.go": `package approval

import "net/http"

func answer(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(statusOf(r))
}

func later(w http.ResponseWriter) func(int) { return w.WriteHeader }
`,
		apiDir + "/method.go": `package api

import "net/http"

type held struct{ http.ResponseWriter }

func missingByMethod(w http.ResponseWriter) { http.ResponseWriter.WriteHeader(w, http.StatusNotFound) }

func goneByMethod(h *held) { (*held).WriteHeader(h, 410) }
`,
	}, []problemAt{
		{apiDir + "/conflict.go", "http.StatusConflict", "http.StatusConflict is 409, which w.WriteHeader at %s writes outside a registered writer", "func writeStatus"},
		{approvalDir + "/answer.go", "w.WriteHeader(statusOf(r))", "w.WriteHeader writes statusOf(r), a status refgen cannot read as a constant", ""},
		{approvalDir + "/answer.go", "return w.WriteHeader", "w.WriteHeader, outside a registered writer, is taken as a value, a write whose status refgen cannot read", ""},
		{apiDir + "/method.go", "http.ResponseWriter.WriteHeader(w", "http.ResponseWriter.WriteHeader writes 404 outside a registered writer", ""},
		{apiDir + "/method.go", "(*held).WriteHeader(h", "(*held).WriteHeader writes 410 outside a registered writer", ""},
	}},
	{"http.Error", map[string]string{
		apiDir + "/forbid.go": `package api

import "net/http"

func forbid(w http.ResponseWriter) {
	http.Error(w, "forbidden", http.StatusForbidden)
}

var refuseAll = http.Error
`,
		apiDir + "/alias.go": `package api

import nethttp "net/http"

func unauthorized(w nethttp.ResponseWriter) {
	nethttp.Error(w, "unauthorized", nethttp.StatusUnauthorized)
}
`,
		approvalDir + "/dot.go": `package approval

import . "net/http"

func refuseDot(w ResponseWriter) { Error(w, "refused", StatusForbidden) }
`,
		airlockDir + "/blank.go": `package proxy

import _ "net/http"
`,
	}, []problemAt{
		{apiDir + "/forbid.go", "http.StatusForbidden", "http.Error writes 403 outside a registered writer", ""},
		{apiDir + "/forbid.go", "var refuseAll", "http.Error, outside a registered writer, is taken as a value, a write whose status refgen cannot read", ""},
		{apiDir + "/alias.go", "nethttp.StatusUnauthorized", "nethttp.Error writes 401 outside a registered writer", ""},
		{approvalDir + "/dot.go", `import . "net/http"`, "net/http is imported as ., a write refgen cannot read", ""},
		{airlockDir + "/blank.go", `import _ "net/http"`, "net/http is imported as _, a write refgen cannot read", ""},
	}},
	{"http.Redirect", map[string]string{
		airlockDir + "/redirect.go": `package proxy

import "net/http"

func gone(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/elsewhere", http.StatusGone)
}

var moved = http.RedirectHandler("/elsewhere", http.StatusNotFound)
`,
	}, []problemAt{
		{airlockDir + "/redirect.go", "http.StatusGone", "http.Redirect writes 410 outside a registered writer", ""},
		{airlockDir + "/redirect.go", "http.StatusNotFound", "http.RedirectHandler writes 404 outside a registered writer", ""},
	}},
	{"http.NotFound", map[string]string{
		apiDir + "/missing.go": `package api

import "net/http"

func missing(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

var missingHandler = http.HandlerFunc(http.NotFound)

var nothing = http.NotFoundHandler()
`,
	}, []problemAt{
		{apiDir + "/missing.go", "http.NotFound(w, r)", "http.NotFound, outside a registered writer, writes a fixed 404", ""},
		{apiDir + "/missing.go", "http.HandlerFunc(http.NotFound)", "http.NotFound, outside a registered writer, writes a fixed 404", ""},
		{apiDir + "/missing.go", "http.NotFoundHandler()", "http.NotFoundHandler, outside a registered writer, is a handler that writes a fixed 404", ""},
	}},
	{"http.ServeContent", map[string]string{
		approvalDir + "/content.go": `package approval

import (
	"net/http"
	"strings"
	"time"
)

func content(w http.ResponseWriter, r *http.Request) {
	http.ServeContent(w, r, "page.html", time.Time{}, strings.NewReader("page"))
}
`,
	}, []problemAt{
		{approvalDir + "/content.go", "http.ServeContent(", "http.ServeContent, outside a registered writer, writes a status net/http chooses as it serves a range (412 or 416), a write refgen cannot read", ""},
	}},
	{"http.ServeFile", map[string]string{
		airlockDir + "/file.go": `package proxy

import (
	"io/fs"
	"net/http"
)

func file(w http.ResponseWriter, r *http.Request, fsys fs.FS) {
	http.ServeFile(w, r, "index.html")
	http.ServeFileFS(w, r, fsys, "index.html")
}
`,
	}, []problemAt{
		{airlockDir + "/file.go", "http.ServeFile(", "http.ServeFile, outside a registered writer, writes a status net/http chooses as it serves a file (400, 403, 404, 412 or 416), a write refgen cannot read", ""},
		{airlockDir + "/file.go", "http.ServeFileFS(", "http.ServeFileFS, outside a registered writer, writes a status net/http chooses as it serves a file (400, 403, 404, 412 or 416), a write refgen cannot read", ""},
	}},
	{"http.FileServer", map[string]string{
		apiDir + "/files.go": `package api

import (
	"io/fs"
	"net/http"
)

var files = http.FileServer(http.Dir("static"))

func filesOf(fsys fs.FS) http.Handler { return http.FileServerFS(fsys) }
`,
	}, []problemAt{
		{apiDir + "/files.go", "http.FileServer(", "http.FileServer, outside a registered writer, is a handler that writes a status net/http chooses as it serves a file (403, 404, 412 or 416), a write refgen cannot read", ""},
		{apiDir + "/files.go", "http.FileServerFS(", "http.FileServerFS, outside a registered writer, is a handler that writes a status net/http chooses as it serves a file (403, 404, 412 or 416), a write refgen cannot read", ""},
	}},
	{"http.StripPrefix", map[string]string{
		approvalDir + "/prefix.go": `package approval

import "net/http"

func under(h http.Handler) http.Handler { return http.StripPrefix("/approval", h) }
`,
	}, []problemAt{
		{approvalDir + "/prefix.go", "http.StripPrefix(", "http.StripPrefix, outside a registered writer, is a handler that writes a fixed 404 to a path without its prefix", ""},
	}},
	{"http.ServeMux", map[string]string{
		airlockDir + "/mux.go": `package proxy

import "net/http"

func routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things", func(http.ResponseWriter, *http.Request) {})
	return mux
}

var spare = new(http.ServeMux)

func onDefault() {
	http.Handle("/things", routes())
	http.HandleFunc("/other", func(http.ResponseWriter, *http.Request) {})
}

func serveDefault(w http.ResponseWriter, r *http.Request) { http.DefaultServeMux.ServeHTTP(w, r) }
`,
		airlockDir + "/mount.go": `package proxy

import "net/http"

func mount(mux *http.ServeMux) http.Handler { return mux }
`,
	}, []problemAt{
		{airlockDir + "/mux.go", "http.NewServeMux()", "http.NewServeMux, outside a registered writer, builds a ServeMux, which writes a fixed 400, 404 or 405 of its own", ""},
		{airlockDir + "/mux.go", "new(http.ServeMux)", "http.ServeMux, outside a registered writer, builds a ServeMux, which writes a fixed 400, 404 or 405 of its own", ""},
		{airlockDir + "/mux.go", "http.Handle(", "http.Handle, outside a registered writer, registers on http.DefaultServeMux, a ServeMux, which writes a fixed 400, 404 or 405 of its own", ""},
		{airlockDir + "/mux.go", "http.HandleFunc(", "http.HandleFunc, outside a registered writer, registers on http.DefaultServeMux, a ServeMux, which writes a fixed 400, 404 or 405 of its own", ""},
		{airlockDir + "/mux.go", "http.DefaultServeMux", "http.DefaultServeMux, outside a registered writer, is a ServeMux, which writes a fixed 400, 404 or 405 of its own", ""},
		{airlockDir + "/mount.go", "func mount", "*http.ServeMux, outside a registered writer, is a ServeMux the package is handed, which writes a fixed 400, 404 or 405 of its own that this port's recorder does not record", ""},
	}},
	{"http.CrossOriginProtection", map[string]string{
		apiDir + "/origin.go": `package api

import "net/http"

func guarded(h http.Handler) http.Handler { return http.NewCrossOriginProtection().Handler(h) }

var origins http.CrossOriginProtection

func handedGuard(c *http.CrossOriginProtection, h http.Handler) http.Handler { return c.Handler(h) }
`,
	}, []problemAt{
		{apiDir + "/origin.go", "http.NewCrossOriginProtection()", "http.NewCrossOriginProtection, outside a registered writer, builds a CrossOriginProtection, whose Handler writes a fixed 403 of its own", ""},
		{apiDir + "/origin.go", "var origins", "http.CrossOriginProtection, outside a registered writer, is a CrossOriginProtection, whose Handler writes a fixed 403 of its own", ""},
		{apiDir + "/origin.go", "func handedGuard", "http.CrossOriginProtection, outside a registered writer, is a CrossOriginProtection, whose Handler writes a fixed 403 of its own", ""},
	}},
}

func TestARefusalIsWrittenOnlyThroughARegisteredWriter(t *testing.T) {
	t.Run("the fixture's writers alone", func(t *testing.T) {
		if err := checkRefusalWrites(writeTree(t, refusalBase)); err != nil {
			t.Fatalf("the tree is refused:\n%v", err)
		}
	})
	for _, row := range refusedForms {
		t.Run(row.form, func(t *testing.T) {
			tree := maps.Clone(refusalBase)
			maps.Copy(tree, row.files)
			err := checkRefusalWrites(writeTree(t, tree))
			want := make([]string, len(row.problems))
			for i, p := range row.problems {
				says := p.says
				if p.write != "" {
					says = fmt.Sprintf(says, strings.TrimSuffix(lineOf(t, tree, p.file, p.write), ": "))
				}
				want[i] = lineOf(t, tree, p.file, p.line) + says
			}
			if err == nil {
				t.Fatalf("the tree is accepted, want %d problems:\n%s", len(want), strings.Join(want, "\n"))
			}
			got := strings.Split(err.Error(), "\n")
			if len(got) != len(want) {
				t.Fatalf("got %d problems, want %d:\n%v", len(got), len(want), err)
			}
			for _, w := range want {
				i := slices.IndexFunc(got, func(g string) bool { return strings.HasPrefix(g, w) })
				if i < 0 {
					t.Errorf("no problem starts %q; got:\n%v", w, err)
					continue
				}
				got = slices.Delete(got, i, i+1)
			}
		})
	}
}

func TestOrdinaryGitHubForwardingKeepsBrokerRefusals(t *testing.T) {
	const file = apiDir + "/ordinary.go"
	const handler = `package api

import "net/http"

type server struct{ reader ordinaryGradeReads }

func (s *server) ordinaryGradeGitHub(w http.ResponseWriter, r *http.Request) {
	reader := s.reader
	answer, err := reader.Forward(r.Context(), "admission", "observation", r.URL.Path)
	if err != nil {
		writeError(w, http.StatusForbidden, "install_unverified", "ordinary grade scope is unverified")
		return
	}
	w.WriteHeader(answer.Status)
	_, _ = w.Write(answer.Body)
}
`
	tree := maps.Clone(refusalBase)
	tree[file] = handler
	root := writeTree(t, tree)
	g, err := newGraph(root)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/v1/linux/ordinary/installs/{admission}/observations/{observation}/github/{path...}"
	got, err := g.handlerOutcomes(route{Method: "GET", Pattern: path, Handler: "ordinaryGradeGitHub", Dir: apiDir})
	if err != nil {
		t.Fatal(err)
	}
	want := []answer{{Status: 403, Code: "install_unverified", Messages: []string{"ordinary grade scope is unverified"}}}
	if !slices.EqualFunc(answers(got), want, answerEqual) {
		t.Errorf("forwarded route's broker outcomes = %+v, want %+v", got, want)
	}
	if err := checkRefusalWrites(root); err != nil {
		t.Errorf("the checked GitHub forward is refused: %v", err)
	}
	tree[file] = strings.Replace(handler, "w.WriteHeader(answer.Status)", "w.WriteHeader(http.StatusNotFound)\n\tw.WriteHeader(answer.Status)", 1)
	err = checkRefusalWrites(writeTree(t, tree))
	wantProblem := lineOf(t, tree, file, "w.WriteHeader(http.StatusNotFound)") + "w.WriteHeader writes 404 outside a registered writer"
	if err == nil || !strings.HasPrefix(err.Error(), wantProblem) || strings.Contains(err.Error(), "\n") {
		t.Errorf("a local raw refusal beside the GitHub forward = %v, want %q", err, wantProblem)
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func lineOf(t *testing.T, tree map[string]string, name, text string) string {
	t.Helper()
	for i, line := range strings.Split(tree[name], "\n") {
		if strings.Contains(line, text) {
			return fmt.Sprintf("%s:%d: ", name, i+1)
		}
	}
	t.Fatalf("%s holds no line with %q", name, text)
	return ""
}
