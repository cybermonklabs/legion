package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// killBeforeDeliveryCommitEnv marks the copy of this test binary that
// TestAKillBetweenTheIntentAndTheCommitDeliversNothing starts, and carries what the copy writes on
// (killCopyMarker, as JSON). Only that test reads it, in the copy that -test.run names it alone.
const killBeforeDeliveryCommitEnv = "DISPATCH_TEST_KILL_BEFORE_DELIVERY_COMMIT"

// killCopyMarker is what the copy writes on: the parent's database and the front of its listener
// stand-in, and the issue and the body of the comment it writes.
type killCopyMarker struct {
	Database string `json:"database"`
	Listener string `json:"listener"`
	Issue    string `json:"issue"`
	Body     string `json:"body"`
}

// The lines the copy writes on its standard output, the one channel a process killed at once
// leaves its parent: the intents its write's transaction held, written just before the copy
// sends itself SIGKILL, and what it held instead when it held none.
const (
	killCopyHeld    = "kill copy: the write's transaction held its delivery intents before its commit: "
	killCopyRefused = "kill copy: the write's transaction held no delivery intent before its commit: "
)

// killCopyGuard is the copy's -test.timeout, a hang guard only: the copy builds one server and
// writes one comment, which takes seconds, and ends in its own SIGKILL before any bound of its own.
const killCopyGuard = 3 * time.Minute

// TestAKillBetweenTheIntentAndTheCommitDeliversNothing: a process killed after its write's
// delivery intent is inserted and before the write commits leaves no intent and no attempt, and
// a relay run afterwards sends nothing (dispatch://INFRA-7343, R1, "a kill of the process before
// the commit leaves no intent"; plan v9, W1). The test starts a copy of its own binary
// (docs/testing.md, "A Go test that starts a copy of its own test binary": -test.run names this
// test alone, which reads its marker), which writes a comment mentioning a session on this test's
// database, through this test's listener stand-in. The copy's beforeDeliveryCommit reads the
// write's intents through the write's own transaction, writes their ids on its standard output and
// sends the copy SIGKILL. The parent then finds no comment, no attempt and no intent, runs the
// outbox's relay over the same database (its Deps.Intents this server's Background.RelayIntent),
// and the stand-in takes no send.
func TestAKillBetweenTheIntentAndTheCommitDeliversNothing(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(killBeforeDeliveryCommitEnv); encoded != "" {
		killBeforeDeliveryCommit(t, encoded)
		return
	}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-kill": {title: "kill", capabilities: []string{"steer"}},
	}, nil)
	// No relay beside the server: the test runs the one outbox itself, once the killed write has
	// been read, so what that outbox goes over is what the kill left.
	rig := newIntentRig(t, "KIL", listener, nil, testServerOptions{})
	marker := killCopyMarker{
		Database: rig.database.Pool.Config().ConnString(), Listener: rig.listened.url, Issue: rig.issue,
		Body: "A comment whose write is killed between its intent and its commit (" + uuid.NewString() + ")",
	}
	encoded, err := json.Marshal(marker)
	if err != nil {
		t.Fatalf("encode the copy's marker: %v", err)
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], killCopyGuard,
		"^TestAKillBetweenTheIntentAndTheCommitDeliversNothing$", killBeforeDeliveryCommitEnv+"="+string(encoded))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !killedBySIGKILL(exit) {
		if refused, ok := lineAfter(stdout, killCopyRefused); ok {
			t.Fatalf("the copy's comment write held no delivery intent in its own transaction before its commit, so no kill came between an intent and its commit "+
				"(dispatch://INFRA-7343's W2 adds delivery_intents, its W3 the comment's intent): %s", refused)
		}
		t.Fatalf("the copy ended (%v) rather than being killed at its write's seam before the commit:\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	held, ok := lineAfter(stdout, killCopyHeld)
	if !ok {
		t.Fatalf("the copy was killed before it wrote what its write's transaction held:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	comment, intents, _ := strings.Cut(held, " ")
	t.Logf("the copy's write of comment %s held the intents %s when it was killed", comment, intents)

	var comments, attempts int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments where id = $1 or body = $2),
		       (select count(*) from comment_deliveries where comment_id = $1)
	`, comment, marker.Body).Scan(&comments, &attempts); err != nil {
		t.Fatalf("read what the killed write left: %v", err)
	}
	if comments != 0 || attempts != 0 {
		t.Fatalf("the write killed before its commit left %d comments and %d attempts, want none", comments, attempts)
	}
	if left := intentsOf(t, rig.database, comment); len(left) > 0 {
		t.Fatalf("the write killed before its commit left its intents: %+v", left)
	}

	runRelayBeside(t, rig.served)
	testwait.Until(t, "the relay to go over every event of the issue and every delivery intent", func() (string, bool) {
		var unpublished, pending int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select (select count(*) from events where issue_key = $1 and published_at is null),
			       (select count(*) from delivery_intents where state = 'pending')
		`, rig.issue).Scan(&unpublished, &pending); err != nil {
			t.Fatalf("read what the relay has left: %v", err)
		}
		return fmt.Sprintf("%d events of %s unpublished, %d intents pending", unpublished, rig.issue, pending),
			unpublished == 0 && pending == 0
	})
	var sends []string
	for _, call := range rig.listened.since(0) {
		if call.path == "/v1/messages/send" {
			sends = append(sends, call.String())
		}
	}
	if len(sends) > 0 {
		t.Fatalf("the stand-in took %q after a write killed before its commit, want no send", sends)
	}
}

// killBeforeDeliveryCommit is the copy's run: on the parent's database, through the parent's
// listener stand-in, it writes a comment mentioning s-kill, and its beforeDeliveryCommit writes
// what the write's transaction holds of the comment's intents and kills the process. A write that
// holds none is ended in a rollback, and the copy then fails as a test does.
func killBeforeDeliveryCommit(t *testing.T, encoded string) {
	var marker killCopyMarker
	if err := json.Unmarshal([]byte(encoded), &marker); err != nil {
		t.Fatalf("decode the copy's marker %s: %v", killBeforeDeliveryCommitEnv, err)
	}
	database, err := store.Open(context.Background(), marker.Database, asof.WithCutDecorator(storetest.DoneHistoryGate()))
	if err != nil {
		t.Fatalf("open the parent's database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, envoyURL: marker.Listener, envoyTimeout: pastAnyRun,
	})
	served.beforeDeliveryCommit = func(ctx context.Context, tx pgx.Tx, write deliveryWrite) error {
		intents, err := readDeliveryIntents(ctx, tx, `post_id = $1`, write.PostID)
		if err != nil || len(intents) == 0 {
			if _, printErr := fmt.Fprintf(os.Stdout, "%s%v (%d intents of comment %s)\n", killCopyRefused, err, len(intents), write.PostID); printErr != nil {
				return fmt.Errorf("print the refusal for the parent: %w", printErr)
			}
			return errorf(apicode.DatabaseUnavailable, "the write held no delivery intent before its commit")
		}
		ids := make([]string, 0, len(intents))
		for _, intent := range intents {
			ids = append(ids, intent.ID)
		}
		if _, err := fmt.Fprintf(os.Stdout, "%s%s %s\n", killCopyHeld, write.PostID, strings.Join(ids, ",")); err != nil {
			return fmt.Errorf("print the held intents for the parent: %w", err)
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			return fmt.Errorf("send the copy SIGKILL: %w", err)
		}
		select {}
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+marker.Issue+"/comments", map[string]any{
		"body": marker.Body, "mentions": []map[string]any{{"target": "session:s-kill"}},
	}, "alice")
	t.Fatalf("the comment's write answered %d %s, and no kill came at its seam before its commit", response.Code, response.Body.String())
}

// killedBySIGKILL reports whether the process exit names ended on SIGKILL.
func killedBySIGKILL(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

// lineAfter is the rest of the first line of output that starts with prefix, and whether one does.
func lineAfter(output, prefix string) (string, bool) {
	for line := range strings.Lines(output) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSuffix(rest, "\n"), true
		}
	}
	return "", false
}
