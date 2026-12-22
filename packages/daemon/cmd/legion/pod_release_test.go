package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim" // main_test.go's `claim` helper holds the bare name
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// podReleaseIssue is the issue whose pod the pod release commands' test daemon keeps.
const podReleaseIssue = "LEGION-208"

// newPodReleaseCommandDaemon is a daemon of project LEGION as `legion issue confirm-pod-release`
// and `legion issue pod-release-records` reach it: the real api.NewServer over a database of the
// test's own (Options.PodReleases), on a loopback port, with the operator token pauseOperatorToken,
// and a runtime that names pod-a as podReleaseIssue's pod (Options.IssuePods).
func newPodReleaseCommandDaemon(t *testing.T) *pauseCommandDaemon {
	t.Helper()
	st := testpg.CloneStore(t, "legion_cmd_pod_release")
	rt := fake.NewRuntime()
	rt.ScriptIssuePod(podReleaseIssue, "pod-a")
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
		Pool: st.Pool(), Record: record.NewStore(), PodReleases: st, IssuePods: rt,
		Project: "legion", DispatchProject: "LEGION", OperatorToken: pauseOperatorToken,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler)
	t.Cleanup(server.Close)
	return &pauseCommandDaemon{t: t, store: st, port: server.Listener.Addr().(*net.TCPAddr).Port,
		tokenFile: writeFile(t, "operator-token", pauseOperatorToken+"\n")}
}

// declineUnreadablePod records, as the daemon's close of a left pod records it, that no path of
// podReleaseIssue's pod pod could read its workspace at at: the decline, its observation and the two
// notices of kind workspace-no-reader.
func declineUnreadablePod(t *testing.T, st *store.Store, pod string, at time.Time) {
	t.Helper()
	words := "The daemon keeps the pod " + pod + " of " + podReleaseIssue + ". No path of the pod can read its workspace."
	architect, err := record.NewOutboxRow(podReleaseIssue, record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: legionclaim.RoleArchitect, Reason: words}, at)
	if err != nil {
		t.Fatalf("encode the architect's notice: %v", err)
	}
	controller, err := record.NewOutboxRow(podReleaseIssue, record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: words}, at)
	if err != nil {
		t.Fatalf("encode the controller's notice: %v", err)
	}
	if _, err := st.DeclineLeftPodClose(context.Background(), "legion", podReleaseIssue, store.IdleReleaseDecline{
		At: at, Role: legionclaim.RoleArchitect, Reason: pods.DeclineWorkspaceNoReader, PodUID: pod,
		NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:   []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"},
			Architect:  store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload},
			Controller: store.IdleReleaseRow{Kind: string(controller.Kind), Payload: controller.Payload}},
	}); err != nil {
		t.Fatalf("decline the close of %s's pod %s: %v", podReleaseIssue, pod, err)
	}
}

// The operator's half: `legion issue confirm-pod-release` drives the daemon's confirmation of an
// issue pod that no path can read, and `legion issue pod-release-records` reads what the daemon
// holds of it. Before any read of the pod found it unreadable, the confirmation is refused
// POD_NOT_NO_READER; once one did, a confirmation of another pod than the issue's pod now is
// refused POD_UID_MISMATCH. Neither records anything. The confirmation of the exact uid is recorded
// as the operator's, with the person, the reference and the reason, and printed; the same request
// again prints the first record unchanged. The records print the observation, its evidence, the
// delivery record of the architect's notice and of the controller's, and the confirmation with who
// recorded it and when, and, once a later read of the same pod finds no reader again, that newest
// read with its evidence. A call with no --pod-uid is a usage error that reaches nothing.
func TestConfirmPodReleaseCommandDrivesTheDaemonOperation(t *testing.T) {
	t.Parallel()
	d := newPodReleaseCommandDaemon(t)
	ctx := context.Background()
	reach := []string{"--operator-token-file", d.tokenFile}
	const reason = "The person read the evidence and lets the workspace go."
	confirm := func(pod string) []string {
		return append([]string{"issue", "confirm-pod-release", podReleaseIssue, "--pod-uid", pod, "--reason", reason,
			"--confirmed-by", "a person", "--source", "dispatch://ACME-1115/ask/7"}, reach...)
	}
	records := func() store.WorkspaceReleaseRecords {
		t.Helper()
		read, err := d.store.WorkspaceReleaseRecords(ctx, "legion", podReleaseIssue)
		if err != nil {
			t.Fatalf("read the records of %s: %v", podReleaseIssue, err)
		}
		return read
	}

	if code, _, errb := d.legion(append([]string{"issue", "confirm-pod-release", podReleaseIssue, "--reason", reason}, reach...)...); code != 2 ||
		!strings.Contains(errb, "--pod-uid is required") {
		t.Fatalf("confirm-pod-release with no --pod-uid = %d, stderr %q; want 2 naming --pod-uid", code, errb)
	}
	if code, _, errb := d.legion(confirm("pod-a")...); code != 1 || !strings.Contains(errb, "409") || !strings.Contains(errb, "POD_NOT_NO_READER") {
		t.Fatalf("confirm-pod-release before any read found the pod unreadable = %d, stderr %q; want 1 and the daemon's 409 POD_NOT_NO_READER", code, errb)
	}

	observed := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	declineUnreadablePod(t, d.store, "pod-a", observed)
	observation := records().Observations[0]
	delivered := observed.Add(time.Minute)
	if err := store.TransactScoped(ctx, d.store.Pool(), "end the two notices", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderArchitect, observation.Architect.OutboxID, store.NoReaderDelivered, delivered); err != nil {
			return err
		}
		_, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderController, observation.Controller.OutboxID, "no controller holds the role", time.Time{})
		return err
	}); err != nil {
		t.Fatalf("record how the two notices ended: %v", err)
	}

	if code, _, errb := d.legion(confirm("pod-b")...); code != 1 || !strings.Contains(errb, "409") || !strings.Contains(errb, "POD_UID_MISMATCH") ||
		!strings.Contains(errb, "pod-a") {
		t.Fatalf("confirm-pod-release of pod-b = %d, stderr %q; want 1 and the daemon's 409 POD_UID_MISMATCH naming pod-a", code, errb)
	}
	if got := records().Confirmations; len(got) != 0 {
		t.Fatalf("the confirmations after the refusals = %+v, want none", got)
	}

	first := d.succeed(confirm("pod-a")...)
	held := records().Confirmations
	if len(held) != 1 || held[0].By.Kind != store.PauseByOperator || held[0].ConfirmedBy != "a person" ||
		held[0].Source != "dispatch://ACME-1115/ask/7" || held[0].Reason != reason {
		t.Fatalf("the confirmations after the command = %+v, want the one of the operator, with the person, the reference and the reason", held)
	}
	confirmation := "confirmation " + strconv.FormatInt(held[0].ID, 10) + " of pod pod-a: a person confirmed at " + held[0].ConfirmedAt.UTC().Format(time.RFC3339) +
		", recorded by the operator, source dispatch://ACME-1115/ask/7: " + reason + "\n"
	observationLines := "pod pod-a: no path could read its workspace at 2026-12-07T04:00:00Z (left_pod_close)\n" +
		"  evidence: architect: the shim refused workspace-work in a response frame\n" +
		"  evidence: launcher: it states no readsWorkspace\n" +
		"  architect's notice (row " + strconv.FormatInt(observation.Architect.OutboxID, 10) + "): delivered at 2026-12-07T04:01:00Z\n" +
		"  controller's notice (row " + strconv.FormatInt(observation.Controller.OutboxID, 10) + "): ended undelivered: no controller holds the role\n"
	want := podReleaseIssue + ": pods that no path could read: 1; confirmations: 1\n" + observationLines + confirmation
	if first != want {
		t.Fatalf("confirm-pod-release printed\n%s\nwant\n%s", first, want)
	}
	if again := d.succeed(confirm("pod-a")...); again != first {
		t.Fatalf("the same confirmation again printed\n%s\nwant the first record unchanged:\n%s", again, first)
	}
	if got := records().Confirmations; len(got) != 1 || got[0].ID != held[0].ID || !got[0].ConfirmedAt.Equal(held[0].ConfirmedAt) {
		t.Fatalf("the confirmations after the same request again = %+v, want the first alone, unchanged", got)
	}

	if out := d.succeed(append([]string{"issue", "pod-release-records", podReleaseIssue}, reach...)...); out != want {
		t.Fatalf("pod-release-records printed\n%s\nwant\n%s", out, want)
	}

	// A later read of the same pod that finds no reader again is the observation's newest read:
	// the records print it with its evidence, and the observation keeps its first moment.
	declineUnreadablePod(t, d.store, "pod-a", observed.Add(2*time.Hour))
	again := podReleaseIssue + ": pods that no path could read: 1; confirmations: 1\n" +
		strings.Replace(observationLines, "  architect's notice", "  read again at 2026-12-07T06:00:00Z, and no path could read it\n"+
			"  evidence of that read: architect: the shim refused workspace-work in a response frame\n"+
			"  evidence of that read: launcher: it states no readsWorkspace\n  architect's notice", 1) + confirmation
	if out := d.succeed(append([]string{"issue", "pod-release-records", podReleaseIssue}, reach...)...); out != again {
		t.Fatalf("pod-release-records after a later read printed\n%s\nwant\n%s", out, again)
	}
}

// The normal output still uses podReleaseRecordsPrinter and decodeAnswer, the strict success
// reader used before warnings existed. A warning travels only in the header: the same records
// must parse without relaxing that reader, and --json must print the body byte for byte.
func TestConfirmPodReleaseCommandShowsHeaderWarningWithoutChangingSuccess(t *testing.T) {
	t.Parallel()
	const warning = "A project pause stopped a role in the pod pod-a of LEGION-208, or its stop of a role there is still open: that recorded pause stop covers the pod until the pod goes. " +
		"Idle release, an update round and a launch cannot use this confirmation. " +
		"Only a later left-pod close may use it once LEGION-208 has left the workflow and no retro holds the pod. " +
		"To preserve work on the disk, follow docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md, \"Carrying unpushed work out of an issue's pod\"."
	const records = `{"observations":[],"confirmations":[{"id":3,"podUid":"pod-a","caller":{"kind":"operator"},` +
		`"confirmedBy":"a person","source":"dispatch://ACME-1115/ask/7","reason":"The person lets the workspace go.",` +
		`"confirmedAt":"2026-12-07T05:00:00Z","startedRow":0}]}` + "\n"
	const normal = "LEGION-208: pods that no path could read: 0; confirmations: 1\n" +
		"confirmation 3 of pod pod-a: a person confirmed at 2026-12-07T05:00:00Z, recorded by the operator, " +
		"source dispatch://ACME-1115/ask/7: The person lets the workspace go.\n"
	const warned = "legion issue confirm-pod-release: warning: " + warning + "\n"
	confirm := []string{"confirm-pod-release", podReleaseIssue, "--pod-uid", "pod-a", "--reason", "The person lets the workspace go."}
	confirmJSON := append(append([]string{}, confirm...), "--json")
	for _, tc := range []struct {
		name       string
		args       []string
		route      string
		status     int
		header     string
		body       string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "warning with normal output", args: confirm, route: podReleaseConfirmationRoute,
			status: http.StatusOK, header: warning, body: records, wantStdout: normal, wantStderr: warned},
		{name: "warning with json output", args: confirmJSON, route: podReleaseConfirmationRoute,
			status: http.StatusOK, header: warning, body: records, wantStdout: records, wantStderr: warned},
		{name: "ordinary confirmation", args: confirm, route: podReleaseConfirmationRoute,
			status: http.StatusOK, body: records, wantStdout: normal},
		{name: "ordinary json confirmation", args: confirmJSON, route: podReleaseConfirmationRoute,
			status: http.StatusOK, body: records, wantStdout: records},
		{name: "records output ignores confirmation header", args: []string{"pod-release-records", podReleaseIssue}, route: podReleaseRecordsRoute,
			status: http.StatusOK, header: warning, body: records, wantStdout: normal},
		{name: "true refusal remains an error", args: confirm, route: podReleaseConfirmationRoute,
			status: http.StatusConflict, header: warning,
			body:       `{"code":"POD_IN_TURN","error":"A role of LEGION-208 is in a turn. Nothing is recorded."}`,
			wantCode:   1,
			wantStderr: "legion issue confirm-pod-release: the daemon answered 409 Conflict (POD_IN_TURN): A role of LEGION-208 is in a turn. Nothing is recorded.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.route || r.Header.Get("Authorization") != "Bearer "+pauseOperatorToken {
					t.Errorf("request = %s %s, want the operator's request of %s", r.Method, r.URL.Path, tc.route)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.header != "" {
					w.Header().Set(api.PodReleaseWarningHeader, tc.header)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			d := &pauseCommandDaemon{t: t, port: server.Listener.Addr().(*net.TCPAddr).Port,
				tokenFile: writeFile(t, "operator-token", pauseOperatorToken+"\n")}
			args := append([]string{"issue"}, tc.args...)
			args = append(args, "--operator-token-file", d.tokenFile)
			for attempt := range 2 {
				code, stdout, stderr := d.legion(args...)
				if code != tc.wantCode || stdout != tc.wantStdout || stderr != tc.wantStderr {
					t.Fatalf("attempt %d = %d, stdout %q, stderr %q; want %d, stdout %q, stderr %q",
						attempt+1, code, stdout, stderr, tc.wantCode, tc.wantStdout, tc.wantStderr)
				}
			}
		})
	}
}
