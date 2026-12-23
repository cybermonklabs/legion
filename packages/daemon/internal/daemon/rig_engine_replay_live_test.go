//go:build e2e

package daemon

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() {
	registerEngineContractCase("engine-replay", testEngineReplay)
	registerEngineContractCase("replay", testEngineReplay)
}

func testEngineReplay(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_HOLD_PUBLISH_TYPES=issue.status_changed")
	tap := r.startTap(true)
	issue := createScratchDispatchIssue(t, d.base)
	for _, target := range []string{"todo", "backlog", "todo"} {
		status, answer := dispatchAnswerAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]string{"status": target}, asPerson)
		if status != http.StatusOK {
			t.Fatalf("move %s to %s: HTTP %d: %s", issue, target, status, answer)
		}
	}
	credentials := rankCredentials{t: t}
	token, key, _ := credentials.mintWithKey(ciphertest.Introspection{
		Session: "legion-daemon:LEGION", Scope: "legion-status", Person: "smoke@example.test",
		ProjectScope: "named", Projects: []string{"LEGION"},
	})
	home := t.TempDir()
	tokenFile, keyFile := filepath.Join(home, "token"), filepath.Join(home, "key.pem")
	writeProofFile(t, tokenFile, token+"\n")
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, keyFile, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	for _, caller := range []func(*http.Request){r.token("worker", "LEGION"), r.token("daemon", "OTHER")} {
		status, body := dispatchAnswerWith(t, d.base, http.MethodGet, "/api/v2/engine/snapshot?project=LEGION", nil, caller)
		if status != http.StatusForbidden {
			t.Fatalf("an unassigned snapshot reader got HTTP %d: %s", status, body)
		}
	}
	read := func(command string, flags ...string) []byte {
		t.Helper()
		args := append([]string{"run", "packages/envoy-client/bin/dispatch.ts", "engine", command, "--project", "LEGION"}, flags...)
		cmd := exec.CommandContext(testwait.Context(t), "bun", args...)
		cmd.Dir = r.root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home,
			"DISPATCH_URL=" + d.base, "DISPATCH_BROKER_TOKEN_FILE=" + tokenFile, "DISPATCH_BROKER_DPOP_KEY_FILE=" + keyFile}
		answer, err := cmd.Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				t.Fatalf("dispatch engine %s %v: %v\n%s\n%s", command, flags, err, answer, exit.Stderr)
			}
			t.Fatal(err)
		}
		return answer
	}
	events := func(after int64) engineevent.EngineEventsPage {
		t.Helper()
		answer := read("events", "--after", strconv.FormatInt(after, 10))
		var page engineevent.EngineEventsPage
		if err := json.Unmarshal(answer, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	page := events(0)
	if len(page.Events) != 3 || page.NextAfter != 3 {
		t.Fatalf("replay = %+v, want three status facts through cursor 3", page)
	}
	var snapshot engineevent.EngineSnapshot
	if err := json.Unmarshal(read("snapshot"), &snapshot); err != nil || snapshot.Watermark != page.NextAfter ||
		len(snapshot.Issues) != 1 || snapshot.Issues[0].IssueKey != issue ||
		snapshot.Issues[0].RunEpoch != 2 || snapshot.Issues[0].Status != "todo" {
		t.Fatalf("snapshot did not observe the resumed run: %+v (%v)", snapshot, err)
	}
	if later := events(snapshot.Watermark); len(later.Events) != 0 || later.NextAfter != snapshot.Watermark {
		t.Fatalf("replay after the snapshot repeated an absorbed event: %+v", later)
	}
	if later := events(2); len(later.Events) != 1 || later.NextAfter != 3 || string(later.Events[0]) != string(page.Events[2]) {
		t.Fatalf("replay after cursor 2 did not return only the same third fact: %+v", later)
	}
	r.restartDispatch()
	subject := "notifications.dispatch.engine.LEGION." + issue + ".issue.status_changed"
	for i, raw := range page.Events {
		var event engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.IssueKey != issue || event.Mode != "a1" || event.RunEpoch != []int64{1, 2, 2}[i] || event.EventSeq != int64(i)+1 {
			t.Fatalf("unexpected status fact: %s", raw)
		}
		observed := tap.await(subject, event.EventID)
		if observed.EventSeq != event.EventSeq || tap.count(subject, event.EventID) != 1 {
			t.Fatalf("restarted outbox did not deliver %s once at sequence %d: %+v", event.EventID, event.EventSeq, observed)
		}
	}
	assertEngineDaemonGrant(t, r, subject)
}

func assertEngineDaemonGrant(t *testing.T, r *engineContractRig, subject string) {
	t.Helper()
	credential, err := natsgo.NkeyOptionFromSeed(r.nats.daemonSeedFile)
	if err != nil {
		t.Fatal(err)
	}
	refused := make(chan error, 4)
	conn, err := natsgo.Connect(r.nats.url, credential, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		refused <- err
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	const stream = "ENVOY_NOTIFICATIONS"
	const durable = "legion-go-LEGION-engine"
	consumer, err := js.CreateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable: durable, FilterSubject: "notifications.dispatch.engine.LEGION.>", AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("daemon could not create an engine consumer: %v", err)
	}
	msg, err := consumer.Next()
	if err != nil || msg.Subject() != subject {
		t.Fatalf("daemon did not receive the engine status subject: %v", err)
	}
	if err := msg.Ack(); err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []string{
		"$JS.API.CONSUMER.CREATE." + stream + "." + durable + ".notifications.dispatch.issue.>",
		"$JS.API.STREAM.MSG.GET." + stream,
	} {
		if err := conn.Publish(blocked, nil); err != nil {
			t.Fatal(err)
		}
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatal(err)
		}
		if e := testwait.Receive(t, "denial of "+blocked, refused); !strings.Contains(e.Error(), `Publish to "`+blocked+`"`) {
			t.Fatalf("wrong refusal for %s: %v", blocked, e)
		}
	}
}
