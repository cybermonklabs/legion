//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

type answerHubReply struct {
	msg *natsgo.Msg
	err error
}

func answerHubRequest(t *testing.T, conn *natsgo.Conn, subject string, body []byte) <-chan answerHubReply {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	t.Cleanup(cancel)
	replied := make(chan answerHubReply, 1)
	go func() {
		msg, err := conn.RequestWithContext(ctx, subject, body)
		replied <- answerHubReply{msg, err}
	}()
	return replied
}

func requireHubUnanswered(t *testing.T, a *replica, logs *logLines, subject string, replies <-chan answerHubReply) {
	t.Helper()
	testwait.Until(t, "the answer to be withheld or reach its caller", func() (string, bool) {
		select {
		case got := <-replies:
			if got.err != nil {
				t.Fatalf("the caller's request ended before the answer was withheld: %v", got.err)
			}
			t.Fatalf("the caller received an answer while the hub check refused: %q (%v)", got.msg.Data, got.msg.Header)
		default:
		}
		logs.mu.Lock()
		defer logs.mu.Unlock()
		for line := range strings.Lines(logs.buf.String()) {
			var fields map[string]any
			if json.Unmarshal([]byte(line), &fields) == nil && fields["msg"] == "catch-up answer failed" && fields["subject"] == subject {
				return line, true
			}
		}
		return "", false
	})
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatal(err)
	}
	if err := catchup.FlushSendingForTest(testnats.Context(t), a.service); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-replies:
		t.Fatalf("the caller received a withheld answer: %+v", got)
	default:
	}
}

func TestAdmittedAnswersSendNothingAfterTheHubRefusesButHealthyStopAnswersPart1Of2(t *testing.T) {
	admittedAnswers(t, "direct", "context", "context_error")
}

func TestAdmittedAnswersSendNothingAfterTheHubRefusesButHealthyStopAnswersPart2Of2(t *testing.T) {
	admittedAnswers(t, "daemon", "stored_refusal")
}

func admittedAnswers(t *testing.T, paths ...string) {
	for _, path := range paths {
		for _, refuses := range []bool{true, false} {
			name := "healthy_stop"
			if refuses {
				name = "refused_hub"
			}
			t.Run(path+"/"+name, func(t *testing.T) {
				r := newRig(t, rigConfig{daemonTokens: []string{infraToken}})
				wire := newLeaseWire(t, r.cluster.URLs()[0])
				logs := &logLines{}
				held, released := make(chan context.Context, 1), make(chan struct{})
				release := sync.OnceFunc(func() { close(released) })
				t.Cleanup(release)
				goroutine := make(chan uint64, 1)
				var armed, refuse atomic.Bool
				hold := func(ctx context.Context) {
					if armed.CompareAndSwap(true, false) {
						goroutine <- goroutinetest.ID()
						held <- ctx
						<-released
					}
				}
				hooks := catchup.Hooks{SendingURLs: []string{wire.url}}
				check := holdHubCheck(t, natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{{Version: "0.0.0", GitCommit: "refused"}}})
				t.Cleanup(check.release)
				hubGate := refusingHubGate(t, &refuse)
				if refuses && (path == "direct" || path == "daemon" || path == "stored_refusal") {
					hubGate = check.gate
				}
				switch path {
				case "direct":
					hooks.TextsPublishing = hold
				case "context", "context_error":
					hooks.ChangeStarted = func(ctx context.Context, _, _ string) { hold(ctx) }
				case "stored_refusal":
					hooks.SendHeld = func(ctx context.Context, msg bus.SubjectWrite) {
						if bytes.Contains(msg.Data, []byte(listenerwire.CatchupRefusalRestrictedLane)) {
							hold(ctx)
						}
					}
				}
				a := r.start("answer", 0, replicaConfig{hooks: hooks, hubGate: hubGate, logger: slog.New(slog.NewJSONHandler(logs, nil))})
				r.cover(a)
				c := r.contextOf(1, rigSession, 0)
				c.registered(alphaTopic)
				conn, subject := c.conn, c.subject(listenerwire.CatchupVerbTexts)
				request := listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: topicDigests(t, []string{alphaTopic})}
				body := encode(t, request)
				var copied uint64
				switch path {
				case "context":
					subject = c.subject(listenerwire.CatchupVerbFollow)
					body = encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}})
				case "context_error":
					subject = c.subject(listenerwire.CatchupVerbFollow)
					body = []byte(`{}`)
				case "daemon":
					copied = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx, OriginSubject: contracts.AgentSubject(catchuptest.CopyProject, rigSession)})
					t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
						msg, err := leader()
						if err == nil && read.Stream == native.MailboxStream && read.Subject == "" && read.Seq == copied {
							hold(context.Background())
						}
						return msg, err
					}))
					conn = r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))
					subject = must(native.DaemonReadSubject(infraToken))
					zero := uint64(0)
					body = encode(t, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: c.ctx, StreamID: r.writer.MailboxIdentity(), AfterSeq: &zero, Max: 10})
				case "stored_refusal":
					subject = c.subject(listenerwire.CatchupVerbRead)
					body = encode(t, readAfter(native.AuthorityPassSubject, r.writer.NotificationsIdentity(), 0, 10))
				}
				published := len(a.subjects(t))
				wireAt := len(wire.sent())
				armed.Store(true)
				replies := answerHubRequest(t, conn, subject, body)
				requestContext := testwait.Receive(t, "the admitted answer before its last hub check", held)
				run := testwait.Receive(t, "the admitted answer's goroutine", goroutine)
				var stopped chan error
				if refuses {
					if path == "direct" || path == "daemon" || path == "stored_refusal" {
						check.armed.Store(true)
						a.proxy.Cut()
						a.proxy.Restore()
						check.arm(a.service)
						release()
						testwait.Until(t, "the answer's own fresh hub check or an answer sent without one", func() (string, bool) {
							select {
							case got := <-replies:
								t.Fatalf("the answer was sent while its changed-connection check was held: %+v", got)
							default:
							}
							stack, live := goroutinetest.Trace(run)
							if !live {
								t.Fatal("the answer ended without asking its own fresh hub check")
							}
							return stack, strings.Contains(stack, ".(*Service).checkHub(") && strings.Contains(stack, ".(*Service).holdAnswer(")
						})
						check.release()
					} else {
						refuseHub(t, a, &refuse)
					}
				} else {
					stopped = make(chan error, 1)
					go func() { stopped <- a.service.Stop(testnats.Context(t)) }()
					testwait.Until(t, "the healthy stop to begin", func() (bool, bool) {
						stopping := catchup.StoppingForTest(a.service)
						return stopping, stopping
					})
					if path == "direct" || path == "context" || path == "context_error" {
						testwait.Receive(t, "the stopped handler's context to end", requestContext.Done())
					}
				}
				release()
				if refuses {
					requireHubUnanswered(t, a, logs, subject, replies)
					for _, sent := range a.subjects(t)[published:] {
						if strings.HasPrefix(sent, listenerwire.CatchupImportReplyPrefix) {
							t.Errorf("the refused answer published on %s", sent)
						}
					}
					for _, sent := range wire.sent()[wireAt:] {
						if strings.HasPrefix(sent.subject, listenerwire.CatchupImportReplyPrefix) || strings.HasPrefix(sent.subject, must(native.DaemonReplyPrefix(infraToken))) {
							t.Errorf("the refused answer reached the sending socket on %s", sent.subject)
						}
					}
					return
				}
				got := testwait.Receive(t, "the healthy drain's answer", replies)
				if got.err != nil {
					t.Fatal(got.err)
				}
				switch path {
				case "direct":
					answer, err := listenerwire.DecodeCatchupTextsAnswer(got.msg.Data, request)
					if err != nil || answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
						t.Fatalf("healthy drain's texts answer: %+v (%v)", answer, err)
					}
				case "context":
					answer, err := native.DecodeContextRefusal(got.msg.Data)
					if err != nil || answer.Refused != native.ContextRefusalUnavailable {
						t.Fatalf("healthy drain's cancelled change answered %q (%v), want unavailable", got.msg.Data, err)
					}
				case "context_error":
					if got.msg.Header.Get("Nats-Service-Error-Code") != "400" || got.msg.Header.Get("Nats-Service-Error") != "bad_request" {
						t.Fatalf("healthy drain's invalid change answered %q (%v), want bad_request", got.msg.Data, got.msg.Header)
					}
				case "daemon":
					answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDaemonReadAnswer](got.msg.Data)
					if err != nil || answer.Result == nil || !slices.Contains(seqsOf(answer.Result.Page), copied) {
						t.Fatalf("healthy drain's daemon page: %+v (%v), want copy %d", answer, err, copied)
					}
				case "stored_refusal":
					answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](got.msg.Data)
					if err != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalRestrictedLane {
						t.Fatalf("healthy drain's stored-read answer: %+v (%v), want restricted_lane", answer, err)
					}
				}
				if err := testwait.Receive(t, "the healthy drain to finish", stopped); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestAStoredAnswerRedecidesWhenTheAppliedCopyMovesDuringItsUnlockedHubCheck(t *testing.T) {
	var armed, checking atomic.Bool
	held, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	answerRun := make(chan uint64, 1)
	gate := func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		if checking.CompareAndSwap(true, false) {
			close(held)
			<-released
		}
		return bus.NewHubGateForTest(t, service, natsversion.HubRule{}, clients...)
	}
	var rc *readCase
	rc = newReadCaseWith(t, replicaConfig{hubGate: gate, hooks: catchup.Hooks{HandoverHeld: func(_ context.Context, _ bus.SubjectWrite) {
		if armed.CompareAndSwap(true, false) {
			answerRun <- goroutinetest.ID()
			checking.Store(true)
			forgotten := make(chan struct{})
			go func() {
				catchup.ForgetHubVerdictForTest(rc.a.service)
				close(forgotten)
			}()
			select {
			case <-forgotten:
			case <-held:
			}
		}
	}}})
	n := rc.r.client(1, rc.r.publicContext(rigSession, closingListed))
	subject := "notifications.github.acme.a_b.push.branch.main"
	rc.r.writer.AuthorityRecord("acme", "a.b", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "a.b", Projects: []string{closingListed}}, {Owner: "acme", Repo: "a_b", Projects: []string{closingP}}}})
	first := rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a.b"))
	rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a_b"))
	rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPublic, 10)}})
	requireApplied(t, rc.a, rc.r.writer.ControlIdentity(), rc.r.writer.LastCopy())
	armed.Store(true)
	answers := n.storedReadLater(readAfter(subject, rc.identity, 0, 10))
	run := testwait.Receive(t, "the stored answer's goroutine", answerRun)
	testwait.Until(t, "the answer to enter its hub check rather than send its old decision", func() (bool, bool) {
		select {
		case got := <-answers:
			t.Fatalf("the answer was sent before its fresh hub check: %+v (%v)", got.answer, got.err)
		default:
		}
		select {
		case <-held:
			stack, live := goroutinetest.Trace(run)
			return true, live && strings.Contains(stack, ".(*Service).checkHub(")
		default:
			return false, false
		}
	})
	flushed := make(chan error, 1)
	go func() { flushed <- catchup.FlushSendingForTest(testnats.Context(t), rc.a.service) }()
	if err := testwait.Receive(t, "another send-side operation while the hub check waits", flushed); err != nil {
		t.Fatal(err)
	}
	rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 11)}})
	requireApplied(t, rc.a, rc.r.writer.ControlIdentity(), rc.r.writer.LastCopy())
	release()
	got := testwait.Receive(t, "the answer decided under the newer applied copy", answers)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if page := pageOf(t, "the answer after its unlocked check", got.answer); !slices.Equal(seqsOf(page), []uint64{first}) {
		t.Fatalf("the answer retained a copy that became private during its hub check: %v, want %d alone", seqsOf(page), first)
	}
}
