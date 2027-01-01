//go:build e2e

package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/hosttool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
)

const plansAnswerEnv = "PLAN_RATINGS_PLANS_ANSWER"

const (
	plansAnswerBegin = "plans answer begin"
	plansAnswerEnd   = "plans answer end"
	plansAnswerSum   = "plans answer sha256 "
	plansAnswerWidth = 76
)

type planRatingsLive struct {
	*stepRecordsLive
}

func (l *planRatingsLive) plans() (string, int) {
	l.t.Helper()
	return l.cli("plans", "--project", l.cfg.Project)
}

func (l *planRatingsLive) plansKept() (string, int, []byte) {
	t := l.t
	t.Helper()
	target, err := url.Parse(l.dispatch.base)
	if err != nil {
		t.Fatalf("parse Dispatch's address %s: %v", l.dispatch.base, err)
	}
	path := "/api/v2/projects/" + l.cfg.Project + "/plans"
	route := path + "?planned_or_rated=true"
	keeps := func(method string, asked *url.URL) bool {
		return method == http.MethodGet && asked.Path == path && asked.Query().Get("planned_or_rated") == "true"
	}
	var mu sync.Mutex
	var reads []keptPlansRead
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			if keeps(r.In.Method, r.In.URL) {
				r.Out.Header.Set("Accept-Encoding", "identity")
			}
		},
		ModifyResponse: func(response *http.Response) error {
			if !keeps(response.Request.Method, response.Request.URL) {
				return nil
			}
			body, err := io.ReadAll(response.Body)
			if closed := response.Body.Close(); err == nil {
				err = closed
			}
			read := keptPlansRead{status: response.StatusCode, body: body, err: plainCoding(response.Header)}
			if err != nil {
				read.err = fmt.Errorf("read the answer: %w", err)
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			mu.Lock()
			defer mu.Unlock()
			reads = append(reads, read)
			return err
		},
	}
	server := httptest.NewServer(proxy)
	shell := l.personsShell()
	shell.base = server.URL
	output, code := shell.bun(nil, dispatchCLI(l.root), "plans", "--project", l.cfg.Project)
	server.Close()
	out := string(output.stdout) + string(output.stderr)
	mu.Lock()
	defer mu.Unlock()
	if len(reads) != 1 {
		t.Fatalf("`dispatch plans --project %s` made %d reads of GET %s, want 1 (exit %d): %s", l.cfg.Project, len(reads), route, code, out)
	}
	read := reads[0]
	switch {
	case read.err != nil:
		t.Fatalf("the answer of GET %s to `dispatch plans --project %s`: %v", route, l.cfg.Project, read.err)
	case read.status != http.StatusOK:
		t.Fatalf("GET %s answered `dispatch plans --project %s` %d, want 200: %s", route, l.cfg.Project, read.status, read.body)
	case len(read.body) == 0:
		t.Fatalf("GET %s answered `dispatch plans --project %s` 200 with no body", route, l.cfg.Project)
	}
	return out, code, read.body
}

type keptPlansRead struct {
	status int
	body   []byte
	err    error
}

func plainCoding(header http.Header) error {
	codings := header.Values("Content-Encoding")
	for _, coding := range codings {
		if !strings.EqualFold(strings.TrimSpace(coding), "identity") {
			return fmt.Errorf("the answer carries Content-Encoding %q to a request that sent Accept-Encoding identity", strings.Join(codings, ", "))
		}
	}
	return nil
}

func (l *planRatingsLive) keepPlansAnswer(file string, answer []byte) {
	t := l.t
	t.Helper()
	if err := os.WriteFile(file, answer, 0o644); err != nil {
		t.Fatalf("write the answer of the person's plans read to %s, which %s names: %v", file, plansAnswerEnv, err)
	}
	fmt.Print(plansAnswerBlock(answer))
	l.note("kept the answer of the person's plans read, %d bytes, in %s, which %s names, and printed it above", len(answer), file, plansAnswerEnv)
}

func plansAnswerBlock(answer []byte) string {
	encoded := base64.StdEncoding.EncodeToString(answer)
	sum := sha256.Sum256(answer)
	var block strings.Builder
	block.WriteString(plansAnswerBegin + "\n")
	for len(encoded) > 0 {
		n := min(len(encoded), plansAnswerWidth)
		block.WriteString(encoded[:n] + "\n")
		encoded = encoded[n:]
	}
	block.WriteString(plansAnswerEnd + "\n")
	block.WriteString(plansAnswerSum + hex.EncodeToString(sum[:]) + "\n")
	return block.String()
}

func (l *planRatingsLive) readScript(issue string) (string, int) {
	t := l.t
	t.Helper()
	out, code := l.personsShell().run([]string{personsDispatchPATH(t, l.root, l.cliHome)},
		"bash", filepath.Join(l.root, "scripts", "e2e", "plan-ratings-read.sh"), l.cfg.Project, issue)
	return string(out.stdout) + string(out.stderr), code
}

func personsDispatchPATH(t *testing.T, root, cliHome string) string {
	t.Helper()
	cli := dispatchCLI(root)
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the dispatch command of the person's shell runs under bun: %v", err)
	}
	bin := filepath.Join(cliHome, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(bin, "dispatch"), []byte("#!/bin/sh\nexec "+shellQuote(bun)+" "+shellQuote(cli)+" \"$@\"\n"), 0o700); err != nil {
		t.Fatalf("write the dispatch command of the person's shell: %v", err)
	}
	return "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}
