//go:build e2e

// The live proof's driver for the rating of each plan: each retro of the whole daemon rates the
// plan its issue ran, the daemon writes the plan and the rating onto the issue in Dispatch, and a
// person lists the finished issues of the project with the real `dispatch plans` command.
// scripts/e2e/plan-ratings.sh builds this driver with `-tags e2e` and owns the nats-server it runs
// against; it starts no database, and the PostgreSQL is the server LEGION_TEST_PG_DSN names.
//
// Nothing of the record path is stood in for. Dispatch is the real server this checkout builds
// (startHandoffDispatch), on a database of its own on LEGION_TEST_PG_DSN's server, with NATS off.
// The daemon is the whole daemon (run, through startDaemonLogging) with dispatch_url at that
// server, so each plan and each rating it writes goes through its outbox and its Dispatch client to
// the real routes. The issues walk as the package's whole-daemon tests walk them (stepRecordsRig,
// step_records_test.go, and walkThreeRated, plan_ratings_test.go). The reader is the real
// `dispatch` CLI under bun, run as a person of the project with the personal token Dispatch
// minted for that person (stepRecordsLive.cli, step_records_live_test.go).
//
// What is stood in for lies outside the records, as for the step records' driver: GitHub's REST
// API, the Apps' tokens, Envoy's listener, and the panes, which the package's fake runtime
// launches and the driver plays.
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

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

// TestPlanRatingsLive drives the proof's steps against one booted daemon and one Dispatch, over
// four issues of one project: three walk to done and rate their plans, and the fourth walks to
// its retro, whose completion with no rating is taken, and then to done with no rating. The read
// by project of the first step lists the three alone: the fourth walks only in the second step.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newStepRecordsLive).
func TestPlanRatingsLive(t *testing.T) {
	l := &planRatingsLive{newStepRecordsLive(t, "scripts/e2e/plan-ratings.sh", 4, "plans-reader")}
	keys := make([]string, 0, len(l.issues))
	for _, issue := range l.issues {
		keys = append(keys, issue.key)
	}
	l.note("Dispatch %s (database of its own, NATS off), project %s with default repository %s, issues %s; daemon at dispatch_url %s; the reader is the person's personal token",
		l.dispatch.base, l.cfg.Project, liveRepo, strings.Join(keys, ", "), l.cfg.DispatchURL)
	l.step("three-finished-issues-each-rated", l.readByProject)
	l.step("a-retro-with-no-rating-is-taken", l.ratingTaken)
}

func (l *planRatingsLive) readByProject() {
	t := l.t
	want := l.walkThreeRated()
	l.note("%s, %s and %s walked to done, the first with one failed review; their retros rated the plan %d, %d and %d",
		want[0].key, want[1].key, want[2].key, want[0].rating.Rating, want[1].rating.Rating, want[2].rating.Rating)
	l.waitPlans("the three finished issues, each rated", want)

	keep := os.Getenv(plansAnswerEnv)
	var answer []byte
	var out string
	var code int
	if keep == "" {
		out, code = l.plans()
	} else {
		out, code, answer = l.plansKept()
	}
	if code != 0 {
		t.Fatalf("`dispatch plans --project %s` exited %d: %s", l.cfg.Project, code, out)
	}
	lines, err := plansPrintedHold(l.cfg.Project, out, want)
	if err != nil {
		t.Fatalf("`dispatch plans --project %s` printed\n%s\nand the read does not hold the three: %v", l.cfg.Project, out, err)
	}
	l.note("`dispatch plans --project %s` as the person, exit 0:", l.cfg.Project)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}

	out, code = l.readScript(want[0].key)
	if code != 0 || !readScriptPassed(out, lines[0]) {
		t.Fatalf("scripts/e2e/plan-ratings-read.sh %s %s exited %d:\n%s\nwant exit 0 and a PASS line naming the plan and the ratings of %q", l.cfg.Project, want[0].key, code, out, lines[0].text)
	}
	l.note("scripts/e2e/plan-ratings-read.sh %s %s, exit 0: %s", l.cfg.Project, want[0].key, lastLine(out))
	unfinished := l.issues[3].key
	out, code = l.readScript(unfinished)
	if failed := fmt.Sprintf("FAIL: the read lists 3 finished issues of %s and no line of %s", l.cfg.Project, unfinished); code != 1 || !strings.Contains(out, failed) {
		t.Fatalf("control: scripts/e2e/plan-ratings-read.sh %s %s exited %d:\n%s\nwant exit 1 and %q", l.cfg.Project, unfinished, code, out, failed)
	}
	l.note("control: scripts/e2e/plan-ratings-read.sh %s %s, which is not finished, exit 1: %s", l.cfg.Project, unfinished, lastLine(out))

	deleted := want[0].steps.find("step", 4, 1).ID
	l.deleteNode(deleted)
	l.note("control: deleted %s's failed review's record %s from Dispatch's database (its workflow_nodes row and its workflow_tuples rows)", want[0].key, deleted)
	out, code = l.plans()
	if code != 0 {
		t.Fatalf("control: `dispatch plans --project %s` after the delete exited %d: %s", l.cfg.Project, code, out)
	}
	_, err = plansPrintedHold(l.cfg.Project, out, want)
	if err == nil {
		t.Fatalf("control: the parse of `dispatch plans --project %s` passed with the failed review's record deleted:\n%s", l.cfg.Project, out)
	}
	if wanted := failedStepsPrinted(want[0].key, 0, 1); !strings.Contains(err.Error(), wanted) {
		t.Fatalf("control: the parse with the failed review's record deleted reports %q, want it to say %q", err, wanted)
	}
	l.note("control: the same parse now fails: %v", err)
	if keep != "" {
		l.keepPlansAnswer(keep, answer)
	}
}

func (l *planRatingsLive) ratingTaken() {
	l.on(l.issues[3].key)
	l.walkTodaysLine()
	l.walkToRetro()
	l.note("planning, implementing, testing, an approving review and the architect's sign-off walked %s to its retro", l.key)

	c := l.worker(claim.RoleImplementer)
	c.take()
	l.finish(c, "", l.retroCompletion(nil), phase.Merging)
	l.note("the retro's completion with no rating, from the implementer at plugin contract %d: 200; %s in merging",
		l.d.claim(c.token).PluginContract, l.key)
	l.merge()
	l.waitPlansRead("the close of "+l.key+" with no rating", func(read projectPlansRead) error {
		for _, listed := range read.Issues {
			if listed.Issue != l.key {
				continue
			}
			if listed.ClosedAt.IsZero() || len(listed.Ratings) != 0 {
				return fmt.Errorf("the read lists %s closed at %s with the ratings %+v, want it closed with none", l.key, listed.ClosedAt, listed.Ratings)
			}
			return nil
		}
		return fmt.Errorf("the read lists %d finished issues and not %s", len(read.Issues), l.key)
	})
	l.note("the read by project lists %s closed with no rating", l.key)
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
	route := "/api/v1/projects/" + l.cfg.Project + "/plans"
	var mu sync.Mutex
	var reads []keptPlansRead
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			if r.In.Method == http.MethodGet && r.In.URL.Path == route {
				r.Out.Header.Set("Accept-Encoding", "identity")
			}
		},
		ModifyResponse: func(response *http.Response) error {
			if response.Request.Method != http.MethodGet || response.Request.URL.Path != route {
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
