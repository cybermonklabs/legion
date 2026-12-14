package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// stubAnswerer plays the processor's side of the coverage protocol on a test's NATS: while it
// holds the reconcile lease it answers each ask with answer, and otherwise sends nothing, as a
// processor without the lease does (handover.Answerer). held answers into a hold of its own
// instead, for a row that delivers an answer late.
type stubAnswerer struct {
	conn   *natsgo.Conn
	lease  atomic.Bool
	answer atomic.Pointer[coverageAnswer]
	asks   atomic.Int64
	held   chan *natsgo.Msg
}

func newStubAnswerer(t *testing.T, url string) *stubAnswerer {
	t.Helper()
	stub := &stubAnswerer{conn: testnats.Connect(t, url)}
	stub.lease.Store(true)
	stub.answer.Store(&coverageAnswer{})
	sub, err := stub.conn.Subscribe(bus.IntakeCoverageAskSubject, func(ask *natsgo.Msg) {
		stub.asks.Add(1)
		if !stub.lease.Load() || ask.Reply == "" {
			return
		}
		if stub.held != nil {
			stub.held <- ask
			return
		}
		stub.reply(t, ask.Reply)
	})
	if err != nil {
		t.Fatalf("subscribe the coverage ask: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := stub.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return stub
}

func (s *stubAnswerer) reply(t *testing.T, subject string) {
	body, err := json.Marshal(s.answer.Load())
	if err != nil {
		t.Errorf("encode the stub's answer: %v", err)
		return
	}
	if err := s.conn.Publish(subject, body); err != nil {
		t.Errorf("publish the stub's answer: %v", err)
	}
	_ = s.conn.Flush()
}

// covers makes the stub's next answers name covered covered and ended ended.
func (s *stubAnswerer) covers(covered, ended []string) {
	s.answer.Store(&coverageAnswer{Covered: covered, Ended: ended})
}

// coverageRig is one row's NATS server, the replica's coverage view on a fake clock and the
// processor's stub.
type coverageRig struct {
	view  *coverageView
	clock *clocktest.Fake
	stub  *stubAnswerer
	url   string
}

func newCoverageRig(t *testing.T, url string, start time.Time) *coverageRig {
	t.Helper()
	conn := testnats.Connect(t, url)
	clk := clocktest.New(start)
	view := newCoverageView(func() *natsgo.Conn { return conn }, bus.IntakeCoverageAskSubject, bus.IntakeCoverageReplyPrefix(ciLoopsMachineID), clk, slog.Default())
	t.Cleanup(view.unsubscribe)
	return &coverageRig{view: view, clock: clk, stub: newStubAnswerer(t, url), url: url}
}

// ask sends one ask and returns once the stub has received it.
func (r *coverageRig) ask(t *testing.T) {
	t.Helper()
	before := r.stub.asks.Load()
	r.view.Ask()
	testwait.Until(t, "the stub to receive the ask", func() (string, bool) {
		return fmt.Sprintf("asks %d", r.stub.asks.Load()), r.stub.asks.Load() > before
	})
}

// becomes waits until the view takes repository as covered, or not, as want says.
func (r *coverageRig) becomes(t *testing.T, repository string, want bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the view to take %s as covered=%t", repository, want), func() (string, bool) {
		got := r.view.Covered(repository)
		return strconv.FormatBool(got), got == want
	})
}

// stays requires that the view keeps repository uncovered over a span in which an answer the stub
// sent would have been read.
func (r *coverageRig) staysUncovered(t *testing.T, repository, what string) {
	t.Helper()
	testwait.Span(t, 500*time.Millisecond, what)
	if r.view.Covered(repository) {
		t.Fatalf("%s: the view takes %s as covered", what, repository)
	}
}

const coveredRepository = "Acme/Widgets"

// The coverage view of a replica under DISPATCH_CI_LOOPS=intake, its rows of R11's coverage table
// on Dispatch's side: a repository is covered only by an answer to an ask the replica sent, for 2
// minutes of the replica's own clock after the newest ask an answer names it covered in, ended at
// once by a later ask's answer that names it ended and no answer of that ask names covered, and by
// nothing else: not a foreign answer, not an answer to an ask older than 2 minutes, not a clock
// skewed from the server's and not a stale stream leader, since coverage rests on no store read.
// Its row read spans takeover holds the view's one use that a read can outlast: a head the verify
// loop read from GitHub while its repository was not covered is not written once the view covers
// it, since the coverage gate asks again just before each write (readSpansTakeover).
func TestDispatchKeepsTheRepositoriesIntakeDoesNotCover(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	t.Run("first acquisition: no covering answer is no coverage, and the first one covers", func(t *testing.T) {
		rig := newCoverageRig(t, url, now)
		if rig.view.Covered(coveredRepository) {
			t.Fatal("a view that has had no answer takes a repository as covered")
		}
		rig.ask(t)
		rig.staysUncovered(t, coveredRepository, "an answer that names nothing covered")
		rig.stub.covers([]string{"acme/widgets"}, nil)
		rig.ask(t)
		rig.becomes(t, coveredRepository, true)
		if rig.view.Covered("Acme/Gadgets") {
			t.Error("a repository no answer names is covered")
		}
	})
	t.Run("no lease: a processor that sends no answer covers nothing", func(t *testing.T) {
		rig := newCoverageRig(t, url, now)
		rig.stub.covers([]string{"acme/widgets"}, nil)
		rig.stub.lease.Store(false)
		rig.ask(t)
		rig.staysUncovered(t, coveredRepository, "an ask the processor without the lease left unanswered")
	})
	t.Run("stale coverage: the processor stops, and coverage ends 2 minutes after the newest covering ask", func(t *testing.T) {
		rig := newCoverageRig(t, url, now)
		rig.stub.covers([]string{"acme/widgets"}, nil)
		rig.ask(t)
		rig.becomes(t, coveredRepository, true)
		rig.stub.lease.Store(false)
		rig.clock.Advance(coverageLasts - time.Second)
		rig.ask(t)
		if !rig.view.Covered(coveredRepository) {
			t.Fatal("coverage ended before 2 minutes after its newest covering ask")
		}
		rig.clock.Advance(time.Second)
		if rig.view.Covered(coveredRepository) {
			t.Fatal("coverage lasted 2 minutes past the newest covering ask with no answer since")
		}
	})
	t.Run("orderly end: an answer to a later ask that names it ended ends it at once, unless that ask's other answer covers it", func(t *testing.T) {
		rig := newCoverageRig(t, url, now)
		rig.stub.covers([]string{"acme/widgets"}, nil)
		rig.ask(t)
		rig.becomes(t, coveredRepository, true)
		rig.stub.covers(nil, []string{"acme/widgets"})
		rig.clock.Advance(time.Second)
		rig.ask(t)
		rig.becomes(t, coveredRepository, false)
		second := newStubAnswerer(t, url)
		second.covers([]string{"acme/widgets"}, nil)
		rig.clock.Advance(time.Second)
		rig.ask(t)
		rig.becomes(t, coveredRepository, true)
	})
	t.Run("late answer: an answer to an ask older than 2 minutes counts nothing", func(t *testing.T) {
		rig := newCoverageRig(t, url, now)
		rig.stub.held = make(chan *natsgo.Msg, 1)
		rig.stub.covers([]string{"acme/widgets"}, nil)
		rig.ask(t)
		late := testwait.Receive(t, "the held ask", rig.stub.held)
		rig.clock.Advance(coverageLasts)
		rig.stub.reply(t, late.Reply)
		rig.staysUncovered(t, coveredRepository, "an answer delivered 2 minutes after its ask")
	})
	t.Run("foreign answer: an answer on a nonce the replica did not send counts nothing", func(t *testing.T) {
		rig := newCoverageRig(t, url, now)
		rig.stub.lease.Store(false)
		rig.ask(t)
		rig.stub.covers([]string{"acme/widgets"}, nil)
		rig.stub.reply(t, bus.IntakeCoverageReplyPrefix(ciLoopsMachineID)+".ffffffffffffffffffffffffffffffff")
		rig.staysUncovered(t, coveredRepository, "an answer to an ask the replica never sent")
	})
	for name, skew := range map[string]time.Duration{"clock ahead": 5 * time.Minute, "clock behind": -5 * time.Minute} {
		t.Run(name+": the view is the view with no skew", func(t *testing.T) {
			rig := newCoverageRig(t, url, time.Now().Add(skew))
			rig.stub.covers([]string{"acme/widgets"}, nil)
			rig.ask(t)
			rig.becomes(t, coveredRepository, true)
			rig.clock.Advance(coverageLasts)
			if rig.view.Covered(coveredRepository) {
				t.Errorf("under a clock %v off the server's, coverage lasted 2 minutes past its covering ask", skew)
			}
		})
	}
	t.Run("stale leader: on a three-server cluster, no answer past the last makes coverage last past 2 minutes", func(t *testing.T) {
		cluster := testnats.StartCluster(t, 3)
		rig := newCoverageRig(t, cluster.URLs()[0], now)
		rig.stub.covers([]string{"acme/widgets"}, nil)
		rig.ask(t)
		rig.becomes(t, coveredRepository, true)
		rig.stub.lease.Store(false)
		rig.clock.Advance(coverageLasts)
		rig.ask(t)
		if rig.view.Covered(coveredRepository) {
			t.Error("coverage lasted 2 minutes past the replica's last answered ask")
		}
	})
	t.Run("read spans takeover: a head read before coverage begins is not written after it", func(t *testing.T) {
		readSpansTakeover(t, now)
	})
}

// Subscription setup, replacement and teardown may wait on NATS. Neither a coverage gate nor
// the receipt of another answer may wait with them.
func TestCoverageReadsAndAnswersDoNotWaitForSubscriptionIO(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"subscribe", "flush", "unsubscribe"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			rig := newCoverageRig(t, url, time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
			rig.stub.covers([]string{"acme/widgets"}, nil)
			rig.ask(t)
			rig.becomes(t, coveredRepository, true)
			rig.view.mu.Lock()
			var nonce string
			for key := range rig.view.asks {
				nonce = key
			}
			rig.view.mu.Unlock()

			hold := testnats.StartHandshakeHold(t, url)
			conn := testnats.Connect(t, hold.URL())
			var release func()
			switch operation {
			case "unsubscribe":
				if err := rig.view.subscribe(conn); err != nil {
					t.Fatal(err)
				}
				rig.view.subMu.Lock()
				sub := rig.view.sub
				rig.view.subMu.Unlock()
				release = testnats.HoldSubscriptionLock(t, sub)
			case "flush":
				hold.FreezeServerReplies()
				release = hold.Restore
			default:
				release = hold.HoldWriteLockUnfrozen(t, conn)
			}
			t.Cleanup(release)
			done := make(chan error, 1)
			finished := make(chan struct{})
			t.Cleanup(func() {
				release()
				testwait.Receive(t, "the held subscription operation to return after release", finished)
			})
			go func() {
				defer close(finished)
				if operation == "unsubscribe" {
					rig.view.unsubscribe()
					done <- nil
				} else {
					done <- rig.view.subscribe(conn)
				}
			}()
			testwait.Until(t, "the subscription lifecycle to enter the held NATS operation", func() (string, bool) {
				if rig.view.subMu.TryLock() {
					rig.view.subMu.Unlock()
					return "not entered", false
				}
				return operation + " holds the lifecycle lock", true
			})
			covered := make(chan bool, 1)
			go func() { covered <- rig.view.Covered(coveredRepository) }()
			if !testwait.Receive(t, "the coverage gate while subscription I/O is held", covered) {
				t.Fatal("the network hold ended valid coverage")
			}
			answered := make(chan struct{})
			go func() {
				rig.view.answered(&natsgo.Msg{Subject: rig.view.replyPrefix + "." + nonce, Data: []byte(`{"covered":["acme/gadgets"],"ended":[]}`)})
				close(answered)
			}()
			testwait.Receive(t, "the answer callback while subscription I/O is held", answered)
			if !rig.view.Covered("acme/gadgets") {
				t.Fatal("the answer received during subscription I/O was not counted")
			}
			rig.clock.Advance(coverageLasts)
			if rig.view.Covered(coveredRepository) || rig.view.Covered("acme/gadgets") {
				t.Fatal("subscription I/O extended coverage past the ask's lifetime")
			}

			// Teardown racing a connection replacement waits for that replacement, then removes
			// its subscription too. No answer-map lock participates in that wait.
			stopped := make(chan struct{})
			t.Cleanup(func() {
				release()
				testwait.Receive(t, "the racing subscription teardown to return after release", stopped)
			})
			go func() {
				rig.view.unsubscribe()
				close(stopped)
			}()
			release()
			if err := testwait.Receive(t, "the held subscription operation", done); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "subscription teardown after replacement", stopped)
			rig.view.subMu.Lock()
			sub, subscribed := rig.view.sub, rig.view.subscribed
			rig.view.subMu.Unlock()
			if sub != nil || subscribed != nil {
				t.Fatal("teardown left a reply subscription installed")
			}
		})
	}
}

// readSpansTakeover is the row read spans takeover of TestDispatchKeepsTheRepositoriesIntakeDoesNotCover,
// on a NATS server of its own: a verify pass of a replica under DISPATCH_CI_LOOPS=intake, through
// the fallback writer and the replica's coverage view (cireconcile.Reconciler.Covered), answers a
// verify request of the covered repository and one of a repository no answer covers. The fake
// GitHub holds the covered head's read of its check runs until the stub's covering answer has
// reached the view: the read began before coverage, and the write comes after it, so the coverage
// gate refuses that write and the request's delete (cireconcile.ErrCovered), and nothing of the
// covered head is written. The other repository's head is written, marked dispatch-fallback, by the
// same pass: the control that the pass writes.
func readSpansTakeover(t *testing.T, now time.Time) {
	t.Helper()
	_, url := testnats.Start(t)
	makeCIStateBucket(t, url)
	client := connectSettingsBus(t, url)
	rig := newCoverageRig(t, url, now)
	covered := contracts.CIHead{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: "abcdef1234567890abcdef1234567890abcdef12"}
	uncovered := contracts.CIHead{Owner: "Acme", Repo: "Gadgets", Number: "8", SHA: "0123456789abcdef0123456789abcdef01234567"}
	reading, release := make(chan struct{}), make(chan struct{})
	var held, released sync.Once
	releaseRead := func() { released.Do(func() { close(release) }) }
	t.Cleanup(releaseRead)
	write := func(w http.ResponseWriter, status int, payload any) {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("encode the fake GitHub's answer: %v", err)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "takeover", "permissions": map[string]string{"checks": "read", "pull_requests": "read", "contents": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusCreated, map[string]any{"token": "ghs_takeover", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.PathValue("repo"), covered.Repo) {
			held.Do(func() {
				close(reading)
				<-release
			})
		}
		write(w, http.StatusOK, map[string]any{"total_count": 1, "check_runs": []map[string]any{{
			"id": 11, "name": "build", "head_sha": r.PathValue("sha"), "status": "completed", "conclusion": "success",
			"completed_at": "2026-12-07T11:59:00Z", "app": map[string]any{"id": 777},
		}}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"total_count": 0, "check_suites": []any{}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	})
	github := githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := githubapptest.Key(t)
	app, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.takeover", PEM: pemText}, github.URL)
	if err != nil {
		t.Fatalf("the App's GitHub client: %v", err)
	}
	logs := &logtest.Buffer{}
	reconciler := &cireconcile.Reconciler{
		GitHub: app, Open: fallbackOpen(client, newCIVerifyWatch()), Logger: slog.New(slog.NewJSONHandler(logs, nil)),
		Covered: rig.view.Covered,
	}
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	key := func(head contracts.CIHead) string { return cistore.Key(head.Owner, head.Repo, head.Number, head.SHA) }
	for _, head := range []contracts.CIHead{covered, uncovered} {
		request, err := json.Marshal(map[string]any{"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bucket.Put("verify."+key(head), request); err != nil {
			t.Fatalf("write the verify request of %s/%s, as the listener writes one: %v", head.Owner, head.Repo, err)
		}
	}
	verified := make(chan struct{})
	go func() {
		defer close(verified)
		reconciler.Verify(context.Background())
	}()
	testwait.Receive(t, "the verify pass to read the covered repository's head from GitHub", reading)
	if rig.view.Covered(coveredRepository) {
		t.Fatal("the view covered the repository before the read began")
	}
	rig.stub.covers([]string{"acme/widgets"}, nil)
	rig.ask(t)
	rig.becomes(t, coveredRepository, true)
	releaseRead()
	testwait.Receive(t, "the verify pass to end", verified)

	if _, err := bucket.Get(key(covered)); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the verify pass wrote the head of %s, which came to be covered after its read began (%v):\n%s", coveredRepository, err, logs.String())
	}
	if _, err := bucket.Get("verify." + key(covered)); err != nil {
		t.Errorf("the verify pass deleted the covered head's request after coverage began: %v", err)
	}
	if !strings.Contains(logs.String(), cireconcile.ErrCovered.Error()) {
		t.Errorf("no refused write of the covered head names the coverage gate:\n%s", logs.String())
	}
	record, err := js.GetLastMsg("KV_"+bus.CIStateBucket, "$KV."+bus.CIStateBucket+"."+key(uncovered))
	if err != nil {
		t.Fatalf("the verify pass wrote no record of %s/%s, which no answer covers: %v\n%s", uncovered.Owner, uncovered.Repo, err, logs.String())
	}
	if got := record.Header.Get(bus.WriterHeader); got != bus.DispatchFallbackMark.String() {
		t.Errorf("the record of %s/%s carries %s %q, want %s", uncovered.Owner, uncovered.Repo, bus.WriterHeader, got, bus.DispatchFallbackMark)
	}
}

// Each write and request delete of a replica under DISPATCH_CI_LOOPS=intake goes through the
// fallback writer cireconcile binds (fallbackOpen, cireconcile.Reconciler.Open), and lands with
// `Envoy-Writer: dispatch-fallback` and the expected-revision header the call names: a record's
// first write at revision 0, and a read request's delete at the revision it was listed at.
func TestDispatchsFallbackWritesCarryItsMark(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	makeCIStateBucket(t, url)
	client := connectSettingsBus(t, url)
	writer, err := fallbackOpen(client, newCIVerifyWatch())()
	if err != nil {
		t.Fatalf("bind the fallback writer: %v", err)
	}
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	stored := func(key string) *natsgo.RawStreamMsg {
		t.Helper()
		msg, err := js.GetLastMsg("KV_"+bus.CIStateBucket, "$KV."+bus.CIStateBucket+"."+key)
		if err != nil {
			t.Fatalf("read the newest message of %s: %v", key, err)
		}
		return msg
	}
	head := contracts.CIHead{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: "abcdef1234567890abcdef1234567890abcdef12"}
	if _, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{{
		Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, CheckName: "build",
		CheckRunID: 11, Status: "completed", Conclusion: "success", ObservedAt: time.Now().Format(time.RFC3339),
	}}); err != nil {
		t.Fatalf("record a run through the fallback writer: %v", err)
	}
	record := stored(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA))
	if got := record.Header.Get(bus.WriterHeader); got != "dispatch-fallback" {
		t.Errorf("the record write's %s = %q, want dispatch-fallback", bus.WriterHeader, got)
	}
	if record.Header.Get(natsgo.ExpectedLastSubjSeqHdr) == "" {
		t.Errorf("the record write carries no %s", natsgo.ExpectedLastSubjSeqHdr)
	}
	plain, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	readKey := "read." + cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
	revision, err := plain.Put(readKey, []byte(`{}`))
	if err != nil {
		t.Fatalf("write the listener's read request: %v", err)
	}
	if err := writer.DoneReading(t.Context(), head, revision); err != nil {
		t.Fatalf("delete the read request through the fallback writer: %v", err)
	}
	deleted := stored(readKey)
	if got := deleted.Header.Get(bus.WriterHeader); got != "dispatch-fallback" {
		t.Errorf("the request delete's %s = %q, want dispatch-fallback", bus.WriterHeader, got)
	}
	if got := deleted.Header.Get(natsgo.ExpectedLastSubjSeqHdr); got != strconv.FormatUint(revision, 10) {
		t.Errorf("the request delete's %s = %q, want the listed revision %d", natsgo.ExpectedLastSubjSeqHdr, got, revision)
	}
	if got := deleted.Header.Get("KV-Operation"); got != "DEL" {
		t.Errorf("the request delete's KV-Operation = %q, want DEL", got)
	}
}

// coverageGrants is every grant natsgrant renders, keyed by the call that builds it, as
// natsgrant's own grantTable keys them. natsgrantGrants holds it to natsgrant's source, so a grant
// function added to natsgrant fails TestOnlyDispatchAndTheProcessorHoldTheCoverageAsk until it has
// a row here too, beside its row there (natsgrant's TestTheGrantTableNamesEveryGrant).
func coverageGrants(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	session, err := natsgrant.Session("ses_a")
	if err != nil {
		t.Fatal(err)
	}
	frontier, err := natsgrant.ProofFrontier([]string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	grants := map[string]natsgrant.Permissions{
		"SessionPattern()":    natsgrant.SessionPattern(),
		"Session(ses_a)":      session,
		"Daemon()":            natsgrant.Daemon(),
		"Measure()":           natsgrant.Measure(),
		"JSRead()":            natsgrant.JSRead(),
		"ProofFrontier(PRIV)": frontier,
		"StepDown()":          natsgrant.StepDown(),
		"OSSVFind()":          natsgrant.OSSVFind(),
		"OSSVFindConsumers()": natsgrant.OSSVFindConsumers(),
		"Topology()":          natsgrant.Topology(),
		"HoldProbe()":         natsgrant.HoldProbe(),
		"IntakeReceiver()":    natsgrant.IntakeReceiver(),
		"IntakeProcessor()":   natsgrant.IntakeProcessor(),
		"Operator(released)":  natsgrant.Operator(natsgrant.OperatorPhaseReleased),
		"Operator(prepare)":   natsgrant.Operator(natsgrant.OperatorPhasePrepare),
		"Operator(held)":      natsgrant.Operator(natsgrant.OperatorPhaseHeld),
	}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		grants["Listener("+id+")"] = natsgrant.Listener(id)
		grants["WebhookListener("+id+")"] = natsgrant.WebhookListener(id)
		grants["WebhookListenerHost("+id+")"] = natsgrant.WebhookListenerHost(id)
		grants["ListenerHost("+id+")"] = natsgrant.ListenerHost(id)
		grants["Dispatch("+id+")"] = natsgrant.Dispatch(id)
		grants["Host("+id+")"] = natsgrant.Host(id)
		edge, err := natsgrant.Edge(id, []string{"PRIV"})
		if err != nil {
			t.Fatal(err)
		}
		grants["Edge("+id+", PRIV)"] = edge
	}
	return grants
}

// natsgrantGrants is each exported function a non-test Go file of natsgrant declares that returns
// Permissions, by the file that declares it, read from the source by go/ast as natsgrant's own
// TestTheGrantTableNamesEveryGrant reads it (dispatch_test's data holds natsgrant's go_files).
func natsgrantGrants(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join("..", "..", "natsgrant")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list natsgrant's files: %v", err)
	}
	files := token.NewFileSet()
	declared := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse natsgrant's %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Results == nil {
				continue
			}
			if result, ok := fn.Type.Results.List[0].Type.(*ast.Ident); ok && result.Name == "Permissions" {
				declared[fn.Name.Name] = name
			}
		}
	}
	if len(declared) == 0 {
		t.Fatalf("natsgrant's files in %s declare no grant function: the reading enumerated nothing", dir)
	}
	return declared
}

// reachingSubject is each entry of allow, a subscribe entry's queue group left out, that admits a
// subject pattern also matches, unless an entry of deny refuses every subject pattern matches.
func reachingSubject(allow, deny []string, pattern string) []string {
	if slices.ContainsFunc(deny, func(entry string) bool { return bus.SubjectContains(entry, pattern) }) {
		return nil
	}
	var found []string
	for _, entry := range allow {
		subject, _, _ := strings.Cut(entry, " ")
		if natsserver.SubjectsCollide(subject, pattern) {
			found = append(found, entry)
		}
	}
	return found
}

// Dispatch's grant and the processor's alone hold the coverage ask, each its own half of it:
// Dispatch publishes the ask and subscribes its own machine's reply family, which no other
// machine's reply reaches, and holds no subject of the processor's state bucket; the processor
// subscribes the ask and publishes every answer. The walk takes every grant natsgrant renders: each
// exported grant function natsgrant's source declares is a row of coverageGrants, and each row
// names one, so a grant added to natsgrant fails here until the walk takes it. The control is a
// grant of every subject, which holds both halves.
func TestOnlyDispatchAndTheProcessorHoldTheCoverageAsk(t *testing.T) {
	t.Parallel()
	ask := bus.IntakeCoverageAskSubject
	replies := bus.IntakeCoverageReplySubjects + ".>"
	type halves struct{ publishAsk, subscribeAsk, publishReply, subscribeReply []string }
	held := func(grant natsgrant.Permissions) halves {
		return halves{
			publishAsk:     reachingSubject(grant.Publish, grant.PublishDeny, ask),
			subscribeAsk:   reachingSubject(grant.Subscribe, grant.SubscribeDeny, ask),
			publishReply:   reachingSubject(grant.Publish, grant.PublishDeny, replies),
			subscribeReply: reachingSubject(grant.Subscribe, grant.SubscribeDeny, replies),
		}
	}
	grants := coverageGrants(t)
	walked := map[string]bool{}
	for call := range grants {
		name, _, _ := strings.Cut(call, "(")
		walked[name] = true
	}
	declared := natsgrantGrants(t)
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if !walked[name] {
			t.Errorf("natsgrant's %s declares the grant %s, which the walk does not take: add its row to coverageGrants", declared[name], name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(walked)) {
		if declared[name] == "" {
			t.Errorf("the walk takes %s, which natsgrant declares as no grant", name)
		}
	}
	var machines []string
	for _, call := range slices.Sorted(maps.Keys(grants)) {
		name, argument, _ := strings.Cut(call, "(")
		machine := strings.TrimSuffix(argument, ")")
		got, want := held(grants[call]), halves{}
		switch name {
		case "Dispatch":
			machines = append(machines, machine)
			want = halves{publishAsk: []string{ask}, subscribeReply: []string{bus.IntakeCoverageReplyPrefix(machine) + ".>"}}
			for _, entry := range slices.Concat(grants[call].Publish, grants[call].Subscribe) {
				if strings.Contains(entry, bus.IntakeStateBucket) {
					t.Errorf("%s holds %q, a subject of the processor's state bucket", call, entry)
				}
			}
		case "IntakeProcessor":
			want = halves{subscribeAsk: []string{ask}, publishReply: []string{replies}}
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s's half of the coverage ask = %+v, want %+v", call, got, want)
		}
	}
	if len(machines) != 3 {
		t.Fatalf("the walk held %d Dispatch grants, want 3", len(machines))
	}
	for _, machine := range machines {
		for _, other := range machines {
			grant := natsgrant.Dispatch(machine)
			if reply := bus.IntakeCoverageReplyPrefix(other) + ".nonce"; other != machine && len(reachingSubject(grant.Subscribe, grant.SubscribeDeny, reply)) > 0 {
				t.Errorf("Dispatch(%s) hears %s, Dispatch(%s)'s answer", machine, reply, other)
			}
		}
	}
	dotted := natsgrant.Dispatch("dispatch.example.internal")
	if got := bus.IntakeCoverageReplyPrefix("dispatch.example.internal"); got != bus.IntakeCoverageReplySubjects+".dispatch%2Eexample%2Einternal" ||
		len(reachingSubject(dotted.Subscribe, dotted.SubscribeDeny, got+".nonce")) == 0 {
		t.Errorf("a dotted machine id is not one token of its reply family: %s", got)
	}
	all := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	if got := held(all); fmt.Sprint(got) != fmt.Sprint(halves{publishAsk: []string{">"}, subscribeAsk: []string{">"}, publishReply: []string{">"}, subscribeReply: []string{">"}}) {
		t.Errorf("control: a grant of every subject holds %+v, want both halves", got)
	}
}
