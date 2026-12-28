package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const podReleaseIssue = "LEGION-208"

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

func declineUnreadablePod(t *testing.T, st *store.Store, pod string, at time.Time) {
	t.Helper()
	words := "The daemon keeps the pod " + pod + " of " + podReleaseIssue + ". No path of the pod can read its workspace."
	architect, err := record.NewOutboxRow(podReleaseIssue, record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: legionclaim.RoleArchitect, Reason: words}, at)
	if err != nil {
		t.Fatalf("encode the architect's notice: %v", err)
	}
	if _, err := st.DeclineLeftPodClose(context.Background(), "legion", podReleaseIssue, store.IdleReleaseDecline{
		At: at, Role: legionclaim.RoleArchitect, Reason: pods.DeclineWorkspaceNoReader, PodUID: pod,
		NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:  []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"},
			Architect: store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload}},
	}); err != nil {
		t.Fatalf("decline the close of %s's pod %s: %v", podReleaseIssue, pod, err)
	}
}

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
	if err := store.TransactScoped(ctx, d.store.Pool(), "end the architect's notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderArchitect, observation.Architect.OutboxID, store.NoReaderDelivered, delivered)
		return err
	}); err != nil {
		t.Fatalf("record how the architect's notice ended: %v", err)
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
		"  architect's notice (row " + strconv.FormatInt(observation.Architect.OutboxID, 10) + "): delivered at 2026-12-07T04:01:00Z\n"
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

	declineUnreadablePod(t, d.store, "pod-a", observed.Add(2*time.Hour))
	again := podReleaseIssue + ": pods that no path could read: 1; confirmations: 1\n" +
		strings.Replace(observationLines, "  architect's notice", "  read again at 2026-12-07T06:00:00Z, and no path could read it\n"+
			"  evidence of that read: architect: the shim refused workspace-work in a response frame\n"+
			"  evidence of that read: launcher: it states no readsWorkspace\n  architect's notice", 1) + confirmation
	if out := d.succeed(append([]string{"issue", "pod-release-records", podReleaseIssue}, reach...)...); out != again {
		t.Fatalf("pod-release-records after a later read printed\n%s\nwant\n%s", out, again)
	}
}

func TestPodReleaseRecordsPrintAControllerNoticeOnlyWhereAnEarlierReleaseQueuedOne(t *testing.T) {
	t.Parallel()
	const answer = `{"observations":[` +
		`{"podUid":"pod-a","operation":"idle_release","evidence":[],"observedAt":"2026-12-07T04:00:00Z",` +
		`"architectNotice":{"outboxId":41,"queued":false,"attempts":1,"outcome":"delivered","deliveredAt":"2026-12-07T04:01:00Z"}},` +
		`{"podUid":"pod-0","operation":"update_round","evidence":[],"observedAt":"2026-12-07T03:00:00Z",` +
		`"architectNotice":{"outboxId":7,"queued":false,"attempts":1,"outcome":"delivered","deliveredAt":"2026-12-07T03:01:00Z"},` +
		`"controllerNotice":{"outboxId":8,"queued":false,"attempts":2,"outcome":"not delivered: no controller holds the role"}}` +
		`],"confirmations":[]}`
	const want = podReleaseIssue + ": pods that no path could read: 2; confirmations: 0\n" +
		"pod pod-a: no path could read its workspace at 2026-12-07T04:00:00Z (idle_release)\n" +
		"  architect's notice (row 41): delivered at 2026-12-07T04:01:00Z\n" +
		"pod pod-0: no path could read its workspace at 2026-12-07T03:00:00Z (update_round)\n" +
		"  architect's notice (row 7): delivered at 2026-12-07T03:01:00Z\n" +
		"  controller's notice (row 8): ended undelivered: not delivered: no controller holds the role\n"
	var printed strings.Builder
	if err := podReleaseRecordsPrinter(podReleaseIssue)(&printed, []byte(answer)); err != nil {
		t.Fatalf("print the records: %v", err)
	}
	if printed.String() != want {
		t.Fatalf("the records printed\n%s\nwant\n%s", printed.String(), want)
	}
}

func TestPodReleaseRecordsPrintAControllerNoticeOnlyWhereOneExists(t *testing.T) {
	t.Parallel()
	const answer = `{"observations":[` +
		`{"podUid":"pod-newer","operation":"idle_release","architectNotice":{"outboxId":41,"queued":true}},` +
		`{"podUid":"pod-older","operation":"update_round","architectNotice":{"outboxId":7,"queued":true},` +
		`"controllerNotice":{"outboxId":8,"queued":true}}],"confirmations":[]}`
	var output strings.Builder
	if err := podReleaseRecordsPrinter(podReleaseIssue)(&output, []byte(answer)); err != nil {
		t.Fatalf("print workspace history: %v", err)
	}
	got := output.String()
	if strings.Count(got, "controller's notice") != 1 || !strings.Contains(got, "controller's notice (row 8): queued") ||
		!strings.Contains(got, "architect's notice (row 41): queued") {
		t.Fatalf("workspace history printed:\n%s\nwant a controller notice for row 8 only, and the newer architect's row 41", got)
	}
}
