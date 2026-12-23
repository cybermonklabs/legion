package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func TestStatusIssueRequiresTheOperatorTokenFile(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	d := newControllerDaemon(t)
	t.Setenv("LEGION_DAEMON_URL", d.url)
	code, out, errb := issueStatus(t, "LEGION-208", "todo")
	if want := "legion issue status: --operator-token-file is required"; code != 2 || out != "" || !strings.Contains(errb, want) {
		t.Fatalf("legion issue status = %d, stdout %q, stderr %q; want a usage error saying %q", code, out, errb, want)
	}
	if n := len(d.requests()); n != 0 {
		t.Fatalf("%d requests reached the daemon, want none", n)
	}
}

func issueStatus(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"legion", "issue", "status"}, args...), &out, &errb)
	for name, stream := range map[string]string{"stdout": out.String(), "stderr": errb.String()} {
		if strings.Contains(stream, controllerOperatorToken) {
			t.Fatalf("legion issue status %v printed the operator token on %s: %q", args, name, stream)
		}
	}
	return code, out.String(), errb.String()
}

func TestStatusWithTheOperatorTokenFileMintsAGrantAndSetsTheStatus(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	d := newControllerDaemon(t)
	tokenFile := writeFile(t, "operator-token", controllerOperatorToken+"\n")
	t.Setenv("LEGION_DAEMON_URL", "http://127.0.0.1:1")

	code, out, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.port), "--sequence", "5")
	if code != 0 || errb != "" {
		t.Fatalf("legion issue status = %d, stderr %q; want 0", code, errb)
	}
	if out != "{}\n" {
		t.Errorf("stdout = %q, want the daemon's answer", out)
	}
	requests := d.requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests reached the daemon, want the grant and the status", len(requests))
	}
	grant, status := requests[0], requests[1]
	if grant.method != http.MethodPost || grant.path != "/legion/v1/grants" || grant.authorization != "Bearer "+controllerOperatorToken ||
		string(grant.body) != "{}" || grant.status != http.StatusOK {
		t.Fatalf("grant request = %s %s auth %q body %q → %d", grant.method, grant.path, grant.authorization, grant.body, grant.status)
	}
	var minted api.GrantResponse
	if err := json.Unmarshal(grant.answer, &minted); err != nil || minted.GrantID == "" {
		t.Fatalf("grant answer %s: %v", grant.answer, err)
	}
	var sent api.IssueStatusRequest
	decodeStrict(t, status.body, &sent)
	if status.path != "/legion/v1/issues/status" || status.authorization != "" ||
		sent != (api.IssueStatusRequest{GrantID: minted.GrantID, Issue: "LEGSMOKE-3", Status: "backlog", ExpectedSequence: 5}) {
		t.Fatalf("status request = %s auth %q body %+v; want the minted grant, no bearer", status.path, status.authorization, sent)
	}
	if got := d.dispatch.writes; !slices.Equal(got, []string{"LEGSMOKE-3=backlog"}) {
		t.Fatalf("Dispatch was asked for %v, want LEGSMOKE-3=backlog", got)
	}
	if got := d.dispatch.sequences; !slices.Equal(got, []int64{5}) {
		t.Fatalf("Dispatch was asked to write at the sequences %v, want 5", got)
	}
}

func TestStatusWithTheOperatorTokenFileFindsTheDaemonFromTheConfiguration(t *testing.T) {
	t.Parallel()
	d := newControllerDaemon(t)
	tokenFile := writeFile(t, "operator-token", controllerOperatorToken+"\n")
	code, _, errb := issueStatus(t, "LEGSMOKE-3", "icebox", "--operator-token-file", tokenFile, "--config", legionConfig(t, "DEMO", d.port), "--sequence", "5")
	if code != 0 {
		t.Fatalf("legion issue status = %d, stderr %q", code, errb)
	}
	if got := d.dispatch.writes; !slices.Equal(got, []string{"LEGSMOKE-3=icebox"}) {
		t.Fatalf("Dispatch was asked for %v, want LEGSMOKE-3=icebox", got)
	}
}

func TestStatusWithAWrongOperatorTokenIsRefusedAndSetsNothing(t *testing.T) {
	t.Parallel()
	d := newControllerDaemon(t)
	tokenFile := writeFile(t, "operator-token", "not-the-operator-token\n")
	code, _, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.port), "--sequence", "5")
	if code != 1 || errb != "legion issue status: the daemon answered 403 Forbidden (INVALID_OPERATOR_TOKEN): Invalid operator token\n" {
		t.Fatalf("legion issue status = %d, stderr %q; want the 403 refusal", code, errb)
	}
	if requests := d.requests(); len(requests) != 1 || requests[0].path != "/legion/v1/grants" {
		t.Fatalf("requests = %d, want only the refused grant request", len(requests))
	}
	if len(d.dispatch.writes) != 0 {
		t.Fatalf("Dispatch was asked for %v", d.dispatch.writes)
	}
}

func TestIssueStatusAtAnOvertakenSequencePrintsTheRefusalsCode(t *testing.T) {
	t.Parallel()
	d := newControllerDaemon(t)
	d.dispatch.standsAt("LEGSMOKE-3", 8)
	tokenFile := writeFile(t, "operator-token", controllerOperatorToken+"\n")
	code, out, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.port), "--sequence", "7")
	want := "legion issue status: the daemon answered 409 Conflict (ISSUE_CHANGED): The status write of LEGSMOKE-3 at sequence 7 did not land: "
	if code != 1 || out != "" || !strings.HasPrefix(errb, want) || strings.Count(errb, "\n") != 1 || !strings.HasSuffix(errb, "\n") {
		t.Fatalf("legion issue status --sequence 7 = %d, stdout %q, stderr %q; want 1 and one line starting %q", code, out, errb, want)
	}
	if requests := d.requests(); len(requests) != 2 || requests[1].path != "/legion/v1/issues/status" || requests[1].status != http.StatusConflict {
		t.Fatalf("requests = %+v, want the grant and the refused status request", requests)
	}
	if len(d.dispatch.writes) != 0 {
		t.Fatalf("Dispatch took the writes %v, want none", d.dispatch.writes)
	}
}

func TestRefusalNamesTheCodeOfACodedBodyAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body string
		want string
	}{
		{"coded", `{"code":"ISSUE_CHANGED","error":"Dispatch refused the status write"}`, "the daemon answered 409 Conflict (ISSUE_CHANGED): Dispatch refused the status write"},
		{"sentence only", `{"error":"resume refused: the claim is launching"}`, "the daemon answered 409 Conflict: resume refused: the claim is launching"},
		{"not JSON", "upstream connect error\n", "the daemon answered 409 Conflict: upstream connect error"},
		{"not the coded shape", `{"code":"ISSUE_CHANGED","error":7}`, `the daemon answered 409 Conflict: {"code":"ISSUE_CHANGED","error":7}`},
		{"empty", "", "the daemon answered 409 Conflict"},
	} {
		if got := refusal(http.StatusConflict, []byte(row.body)); got != row.want {
			t.Errorf("%s: refusal(409, %q) = %q, want %q", row.name, row.body, got, row.want)
		}
	}
}

func TestStatusIssueUsage(t *testing.T) {
	t.Parallel()
	tokenFile := writeFile(t, "operator-token", controllerOperatorToken+"\n")
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"LEGSMOKE-3", "done", "--operator-token-file", tokenFile}, `the status is todo, backlog or icebox, not "done"`},
		{[]string{"LEGSMOKE-3", "backlog", "extra", "--operator-token-file", tokenFile}, "name the issue and its status"},
		{[]string{"LEGSMOKE-3", "backlog", "--operator-token-file"}, "flag needs an argument: --operator-token-file"},
	} {
		code, _, errb := issueStatus(t, tc.args...)
		if code != 2 || !strings.Contains(errb, "legion issue status: "+tc.says) {
			t.Errorf("legion issue status %v = %d, stderr %q; want a usage error saying %q", tc.args, code, errb, tc.says)
		}
	}
}

func TestIssueStatusSendsTheSequenceItIsGiven(t *testing.T) {
	t.Parallel()
	tokenFile := writeFile(t, "operator-token", controllerOperatorToken+"\n")
	t.Run("--sequence 7", func(t *testing.T) {
		d := newControllerDaemon(t)
		d.dispatch.standsAt("LEGSMOKE-3", 7)
		code, _, errb := issueStatus(t, "LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.port), "--sequence", "7")
		if code != 0 || errb != "" {
			t.Fatalf("legion issue status --sequence 7 = %d, stderr %q; want 0", code, errb)
		}
		requests := d.requests()
		if len(requests) != 2 || requests[1].path != "/legion/v1/issues/status" {
			t.Fatalf("%d requests reached the daemon, want the grant and the status", len(requests))
		}
		var sent map[string]any
		decoder := json.NewDecoder(bytes.NewReader(requests[1].body))
		decoder.UseNumber()
		if err := decoder.Decode(&sent); err != nil {
			t.Fatalf("the status request's body %s: %v", requests[1].body, err)
		}
		if sent["expectedSequence"] != json.Number("7") || sent["issue"] != "LEGSMOKE-3" || sent["status"] != "backlog" {
			t.Fatalf("the status request's body = %s, want expectedSequence 7 for LEGSMOKE-3 backlog", requests[1].body)
		}
	})
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no --sequence", nil},
		{"--sequence 0", []string{"--sequence", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newControllerDaemon(t)
			args := append([]string{"LEGSMOKE-3", "backlog", "--operator-token-file", tokenFile, "--port", strconv.Itoa(d.port)}, tc.args...)
			code, out, errb := issueStatus(t, args...)
			if code != 2 || out != "" || !strings.HasPrefix(errb, "legion issue status: ") || !strings.Contains(errb, "--sequence") ||
				strings.Contains(errb, "unknown flag") {
				t.Fatalf("legion issue status %v = %d, stdout %q, stderr %q; want a usage error of the command's own that names --sequence", args, code, out, errb)
			}
			if n := len(d.requests()); n != 0 {
				t.Fatalf("%d requests reached the daemon, want none", n)
			}
		})
	}
}
