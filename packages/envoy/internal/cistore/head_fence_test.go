package cistore

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// evidenceWrites are the methods a handle of the evidence bucket writes it by, the KV writes and the
// stream publishes, each with the place of its key among its arguments: after the context in a KV
// write that takes one.
var evidenceWrites = map[string]int{
	"Put": 0, "PutString": 0, "Create": 0, "Update": 0, "Delete": 0, "Purge": 0,
	"PutWithin": 1, "CreateWithin": 1, "UpdateWithin": 1, "DeleteWithin": 1, "DeleteAt": 1, "DeleteAtRead": 1,
	"PublishMsg": 0, "Publish": 0, "PublishMsgAsync": 0, "PublishAsync": 0,
}

// fencedHeadWriter is the one function of the package that writes a head's state (changeHead's
// publish); controlWriters are the functions that write the evidence bucket's control keys, each by a
// compare-and-swap of its own key, never a head's, and controlKeys those keys.
var (
	fencedHeadWriter = "commitHead"
	controlWriters   = []string{"keepLease", "releaseLease", "markPublishing", "refreshPublishing", "recordSetting", "writeCut"}
	controlKeys      = []string{"revisionLeaseKey", "publishingKey", "cutKey"}
)

// Every write of the evidence bucket's head keys carries the head fence (D3): series creation, a
// source change, a join, a first send, a failure, an acknowledgement, an expiry receipt and the
// series made again after it each publish one value under the expectation of the head's whole
// filter, on the bucket's stream, through the one helper. The inventory reads the package's source:
// a function that writes through a handle of the evidence bucket is commitHead, whose publish names
// the filter expectation, or one of the control keys' writers, whose every write names a control key;
// any other writer, or a head write with another expectation, fails it.
func TestEveryEvidenceBucketWriteCarriesTheHeadFence(t *testing.T) {
	t.Run("the package's writers", func(t *testing.T) {
		files, err := filepath.Glob("*.go")
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		writers := map[string]bool{}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := parser.ParseFile(fset, file, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range parsed.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				// handles is each local the function binds to the evidence bucket's handle (kv :=
				// l.store.evidence): a write through one of them, or through an expression that reaches
				// the store's evidence field itself, is a write of the evidence bucket. A function that
				// only names the contract (cievidence.AskKey) writes no evidence bucket.
				handles := map[string]bool{}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					assign, ok := node.(*ast.AssignStmt)
					if !ok {
						return true
					}
					if len(assign.Lhs) != len(assign.Rhs) {
						return true
					}
					for i, rhs := range assign.Rhs {
						if id, ok := assign.Lhs[i].(*ast.Ident); ok && reachesEvidenceHandle(rhs) {
							handles[id.Name] = true
						}
					}
					return true
				})
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					keyAt, ok := evidenceWrites[sel.Sel.Name]
					if !ok {
						return true
					}
					if id, ok := sel.X.(*ast.Ident); !reachesEvidenceHandle(sel.X) && (!ok || !handles[id.Name]) {
						return true
					}
					writers[fn.Name.Name] = true
					switch {
					case fn.Name.Name == fencedHeadWriter:
						args := string(src[fset.Position(call.Pos()).Offset:fset.Position(call.End()).Offset])
						if sel.Sel.Name != "PublishMsg" || !strings.Contains(args, "jetstream.WithExpectLastSequenceForSubject(frontier, evidenceFilter(head))") ||
							!strings.Contains(args, "jetstream.WithExpectStream(evidenceStream)") {
							t.Errorf("%s writes a head with %s, want PublishMsg under the head's filter expectation", fn.Name.Name, args)
						}
					case slices.Contains(controlWriters, fn.Name.Name):
						if len(call.Args) <= keyAt {
							t.Errorf("%s calls %s with no key", fn.Name.Name, sel.Sel.Name)
							break
						}
						if key, ok := call.Args[keyAt].(*ast.Ident); !ok || !slices.Contains(controlKeys, key.Name) {
							t.Errorf("%s writes %s, want a control key alone", fn.Name.Name, string(src[fset.Position(call.Args[keyAt].Pos()).Offset:fset.Position(call.Args[keyAt].End()).Offset]))
						}
					default:
						t.Errorf("%s (%s) writes the evidence bucket with %s outside the head fence", fn.Name.Name, file, sel.Sel.Name)
					}
					return true
				})
			}
		}
		if !writers[fencedHeadWriter] {
			t.Errorf("found no head write in %s: the inventory reads nothing", fencedHeadWriter)
		}
		for _, writer := range controlWriters {
			if !writers[writer] {
				t.Errorf("found no write of a control key in %s: the inventory reads nothing of it", writer)
			}
		}
	})

	t.Run("each transition on the wire", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		writes := watchHeadWrites(t, r.conn)
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		rev, _, err := r.store.startSend(testwait.Context(t), head)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.failSend(testwait.Context(t), head, rev, failTimeout); err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.ackSend(testwait.Context(t), head, rev, false, false); err != nil {
			t.Fatal(err)
		}
		// A sweep whose clock reads past the series' deadline writes its receipt, and the next change
		// makes the series again.
		sweeper := r.reopen(t)
		sweeper.clock = clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(evidenceLifetime) })
		if outcome, err := sweeper.expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep of the due series answered %v, %v; want its receipt written", outcome, err)
		}
		observeEvidence(t, r.store, capturedRunAt(t, "completed"))
		testwait.Eventually(t, "the eight writes of the head", func() bool { return len(writes.all()) == 8 })
		ledgered := writes.ledgered()
		var kinds []string
		for _, msg := range writes.all() {
			kind := "written key"
			if slices.Contains(ledgered, msg) {
				ledger := ledgerOf(t, msg)
				kind = ledger.Delta.Kind
				if ledger.Transition == 1 {
					kind = "series creation"
				}
			}
			kinds = append(kinds, kind)
			if msg.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != evidenceFilter(head) || msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader) == "" ||
				msg.Header.Get(jetstream.ExpectedStreamHeader) != evidenceStream || msg.Header.Get(jetstream.ExpectedLastSeqHeader) != "" {
				t.Errorf("the %s write of %s carries %v, want the head's filter expectation on the bucket's stream", kind, msg.Subject, msg.Header)
			}
		}
		if want := []string{"series creation", "written key", transitionJoin, transitionSend, transitionFail, transitionAck, transitionExpire, "series creation"}; !slices.Equal(kinds, want) {
			t.Fatalf("the head's writes were %v, want %v", kinds, want)
		}
	})
}

// reachesEvidenceHandle reports whether expr reaches a store's evidence bucket handle, the field
// evidence of a Store or its options (s.evidence, l.store.evidence, s.evidence.Streams()).
func reachesEvidenceHandle(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == "evidence" {
			found = true
		}
		return !found
	})
	return found
}

// A JetStream API error's code, where err carries one.
func apiErrorCode(err error) jetstream.ErrorCode {
	var api *jetstream.APIError
	if errors.As(err, &api) {
		return api.ErrorCode
	}
	return 0
}

// fencedStreams is the evidence bucket's stream handle with the test's hand on each publish: before
// runs ahead of the publish and after once the stream acknowledged it, where they are set, and an
// error after returns stands in for the lost acknowledgement.
type fencedStreams struct {
	jetstream.JetStream
	mu            sync.Mutex
	before, after func() error
	publishes     int
}

func (f *fencedStreams) PublishMsg(ctx context.Context, msg *natsgo.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	f.mu.Lock()
	f.publishes++
	before, after := f.before, f.after
	f.before, f.after = nil, nil
	f.mu.Unlock()
	if before != nil {
		if err := before(); err != nil {
			return nil, err
		}
	}
	ack, err := f.JetStream.PublishMsg(ctx, msg, opts...)
	if err == nil && after != nil {
		return nil, after()
	}
	return ack, err
}

// The head fence holds on a bucket of three copies (D3), each row on testnats.Cluster with the
// client on the stream leader's member: a source change, a first send, a failure and an
// acknowledgement each sent while a filtered write of the same head is still being replicated
// (testnats.Cluster.HoldReplicatingFilteredWrite) are refused 10164, read the head again and commit
// once it lands, counted once; a write whose head another write moved between its read and its
// publish is refused 10071; a write whose acknowledgement is lost finds its own commit and writes no
// second; and after the stream's leader moves, the new leader holds the same fence. Its negative
// control: a literal update of one key held in process (HoldReplicatingWrite) is no competitor of a
// filtered write, which commits beside it, so a head writer that used one would escape the fence.
func TestTheHeadFenceHoldsOnThreeCopies(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	conn := bustest.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: cievidence.EvidenceBucketName, History: 1, Storage: jetstream.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("make the evidence bucket of three copies: %v", err)
	}
	cluster.MoveStreamLeader(t, evidenceStream, 0)
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := bus.OpenKeyValue(t.Context(), conn, legacy, cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatal(err)
	}
	store := openStore(t, conn, WithEvidenceBucket(handle))
	conflicts := make(chan error, 64)
	store.fenceHook = func(_ cievidence.Head, err error) { conflicts <- err }
	streams := &fencedStreams{JetStream: handle.Streams()}
	store.evidence = bus.NewKeyValue(handle.Legacy(), handle.WatchHandle(), streams)

	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	change := func(ctx context.Context, status string) error {
		run := o
		run.Status = status
		_, _, err := store.changeEvidence(ctx, head, foldRuns([]contracts.CIObservation{run}))
		return err
	}
	if err := change(testwait.Context(t), "queued"); err != nil {
		t.Fatal(err)
	}
	read := func(t *testing.T) headSnapshot {
		t.Helper()
		snap, err := store.readHead(testwait.Context(t), head)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	held := func(t *testing.T, literal bool) func() {
		t.Helper()
		source := evidenceSubject(head, sourceKeyPrefix+read(t).source.Series)
		if literal {
			return cluster.HoldReplicatingWrite(t, evidenceStream, source)
		}
		return cluster.HoldReplicatingFilteredWrite(t, evidenceStream, source, evidenceFilter(head))
	}
	drain := func() {
		for {
			select {
			case <-conflicts:
			default:
				return
			}
		}
	}

	var rev pendingRevision
	for _, row := range []struct {
		name       string
		transition func(ctx context.Context) error
		counted    func(before, after headSnapshot) bool
	}{
		{"a source change", func(ctx context.Context) error { return change(ctx, "in_progress") },
			func(before, after headSnapshot) bool { return after.source.Ledger.Changes == before.ledger().Changes+1 }},
		{"a first send", func(ctx context.Context) error {
			var err error
			rev, _, err = store.startSend(ctx, head)
			return err
		}, func(_, after headSnapshot) bool { return after.sending() != nil && *after.sending() == rev.owedRange }},
		{"a failure", func(ctx context.Context) error { _, err := store.failSend(ctx, head, rev, failTimeout); return err },
			func(before, after headSnapshot) bool {
				return after.sent.Ledger.Failed.Timeout == before.sent.Ledger.Failed.Timeout+1
			}},
		{"an acknowledgement", func(ctx context.Context) error { _, err := store.ackSend(ctx, head, rev, false, false); return err },
			func(before, after headSnapshot) bool {
				return after.sent.Ledger.Published.Neither == before.ledger().Published.Neither+1 && after.acked() == rev.Seq
			}},
	} {
		t.Run(row.name+" against a filtered write being replicated", func(t *testing.T) {
			drain()
			before := read(t)
			release := held(t, false)
			defer release()
			done := make(chan error, 1)
			go func() { done <- row.transition(testwait.Context(t)) }()
			select {
			case err := <-conflicts:
				if code := apiErrorCode(err); code != jetstream.JSErrCodeStreamWrongLastSequenceConstant {
					t.Fatalf("the transition's write was refused %v (code %d), want 10164", err, code)
				}
			case err := <-done:
				t.Fatalf("the transition returned (%v) while a write of its head was being replicated, want it refused 10164 and waiting", err)
			case <-testwait.Context(t).Done():
				t.Fatal("no refusal of the transition's write")
			}
			release()
			if err := testwait.Receive(t, "the transition once the held write landed", done); err != nil {
				t.Fatalf("the transition failed: %v", err)
			}
			if after := read(t); !row.counted(before, after) {
				t.Fatalf("the transition is not counted once: before %+v, after %+v", before.ledger(), after.ledger())
			}
		})
	}

	t.Run("a write another commit moved the head under is refused 10071", func(t *testing.T) {
		drain()
		streams.mu.Lock()
		streams.before = func() error {
			_, _, err := store.changeEvidence(testwait.Context(t), head, foldStatus(contracts.StatusObservation{Owner: head.Owner, Repo: head.Repo, SHA: head.SHA,
				ID: "77", Context: "ci/raced", State: "pending", CreatedAt: "2026-12-07T12:00:00Z", CreatorLogin: "ci-bot", CreatorID: "5", Webhook: true}))
			return err
		}
		streams.mu.Unlock()
		before := read(t)
		if err := change(testwait.Context(t), "completed"); err != nil {
			t.Fatal(err)
		}
		if code := apiErrorCode(testwait.Receive(t, "the refusal of the raced write", conflicts)); code != jetstream.JSErrCodeStreamWrongLastSequence {
			t.Fatalf("the raced write was refused with code %d, want 10071", code)
		}
		if after := read(t); after.source.Ledger.Changes != before.ledger().Changes+2 || len(after.source.Record.Statuses) != 1 {
			t.Fatalf("the raced writes left %+v, want both changes, each counted once", after.source.Ledger)
		}
	})

	// settle sends and marks every revision the head owes, so the next change has a slot.
	settle := func(t *testing.T) {
		t.Helper()
		for {
			next, ok, err := store.startSend(testwait.Context(t), head)
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				return
			}
			if _, err := store.ackSend(testwait.Context(t), head, next, false, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	nextRun := o.CheckRunID
	newRun := func(t *testing.T) {
		t.Helper()
		nextRun++
		run := o
		run.CheckRunID = nextRun
		if _, _, err := store.changeEvidence(testwait.Context(t), head, foldRuns([]contracts.CIObservation{run})); err != nil {
			t.Fatalf("a change of the head: %v", err)
		}
	}

	t.Run("a lost acknowledgement", func(t *testing.T) {
		settle(t)
		before := read(t)
		streams.mu.Lock()
		streams.publishes = 0
		streams.after = func() error { return context.DeadlineExceeded }
		streams.mu.Unlock()
		newRun(t)
		after := read(t)
		streams.mu.Lock()
		publishes := streams.publishes
		streams.mu.Unlock()
		if publishes != 1 || after.source.Ledger.Changes != before.ledger().Changes+1 || after.source.Ledger.Transition != before.ledger().Transition+1 {
			t.Fatalf("the change whose acknowledgement was lost published %d times and moved the ledger from %+v to %+v, want one commit counted once", publishes, before.ledger(), after.source.Ledger)
		}
	})

	t.Run("a leader change", func(t *testing.T) {
		settle(t)
		stale := read(t).frontier
		newRun(t)
		settle(t)
		cluster.MoveStreamLeader(t, evidenceStream, 1)
		newRun(t)
		_, err := handle.Streams().PublishMsg(testwait.Context(t), &natsgo.Msg{Subject: evidenceSubject(head, sentKey), Data: []byte(`{}`)},
			jetstream.WithExpectLastSequenceForSubject(stale, evidenceFilter(head)), jetstream.WithExpectStream(evidenceStream))
		if !evidenceConflict(err) || apiErrorCode(err) != jetstream.JSErrCodeStreamWrongLastSequence {
			t.Fatalf("a write at the frontier before the leader moved was answered %v, want refused 10071", err)
		}
		settle(t)
		cluster.MoveStreamLeader(t, evidenceStream, 0)
	})

	// The negative control sends the head's sending state again, unchanged, under the head's filter
	// expectation at its frontier: against a filtered write of the head in process the leader refuses
	// it 10164 at once, and against a literal update of the head's source key in process it proposes
	// it, so it waits, unanswered while the routes are frozen, and lands beside the literal update. A
	// probe of the head's filter at a sequence the filter does not hold shows the proposal: the leader
	// refuses it 10164 while a write naming the filter is in process, and 10071 before. The routes
	// thaw as soon as the probe says so. A freeze that outlasts a Raft election timeout (4 s at the
	// least) can start an election of the JetStream metadata leader, and a member that knows no such
	// leader answers each JetStream API request, a read of the head among them, 503 (nats-server's
	// isLeaderless).
	t.Run("negative control: a literal update is no competitor", func(t *testing.T) {
		newRun(t)
		if _, _, err := store.startSend(testwait.Context(t), head); err != nil {
			t.Fatal(err)
		}
		sent, ok, err := store.lastOnLeader(testwait.Context(t), evidenceSubject(head, sentKey))
		if err != nil || !ok {
			t.Fatalf("read the sending state: %v", err)
		}
		send := func(ctx context.Context, frontier uint64) error {
			_, err := handle.Streams().PublishMsg(ctx, &natsgo.Msg{Subject: sent.Subject, Data: sent.Data},
				jetstream.WithExpectLastSequenceForSubject(frontier, evidenceFilter(head)), jetstream.WithExpectStream(evidenceStream))
			return err
		}
		release := held(t, false)
		filtered := read(t).frontier
		refusal, cancel := context.WithTimeout(testwait.Context(t), 2*recordBudget)
		code := apiErrorCode(send(refusal, filtered))
		cancel()
		if code != jetstream.JSErrCodeStreamWrongLastSequenceConstant {
			release()
			t.Fatalf("a filtered write in process left the head's write refused with code %d, want 10164", code)
		}
		release()

		before := read(t)
		release = held(t, true)
		answered := make(chan error, 1)
		go func() { answered <- send(testwait.Context(t), before.frontier) }()
		var early bool
		var earlyErr error
		testwait.Until(t, "a probe of the head's filter refused 10164, the filtered write in process beside the literal update", func() (error, bool) {
			select {
			case earlyErr = <-answered:
				early = true
				return earlyErr, true
			default:
			}
			probe, cancel := context.WithTimeout(testwait.Context(t), recordBudget)
			defer cancel()
			err := send(probe, before.frontier+1)
			return err, apiErrorCode(err) == jetstream.JSErrCodeStreamWrongLastSequenceConstant
		})
		if early {
			release()
			t.Fatalf("a literal update in process answered the head's filtered write %v (code %d), want it proposed and waiting for the frozen routes", earlyErr, apiErrorCode(earlyErr))
		}
		release()
		if err := testwait.Receive(t, "the head's filtered write once the routes thawed", answered); err != nil {
			t.Fatalf("the head's filtered write, proposed beside the literal update, was answered %v once the routes thawed", err)
		}
		after := read(t)
		if after.frontier != before.frontier+2 || after.sentAt != after.frontier || after.sourceAt != before.frontier+1 {
			t.Fatalf("the literal update (%d) and the filtered write (%d) did not both land after %d, the frontier at %d", after.sourceAt, after.sentAt, before.frontier, after.frontier)
		}
	})
}
