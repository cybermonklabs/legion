package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func holdBrokerSocketAnswer(t *testing.T, rig *documentSocketTokenRig, token string, answer ciphertoken.Introspection) (<-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{}, 1)
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	rig.broker.Answers(token, func(w http.ResponseWriter) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-held
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	return started, release
}

// A broker token's initial upgrade whose active answer runs out on its way is refused before any
// 101 and spends no proof: the broker writes the answer's validity to end at least a second before
// the token's expiry (oauthwire's valid_for), here one second for an expiry two seconds after the
// send, and holds the answer until the clock reaches that expiry, or a quarter second past it. The
// verifier holds each caller to the send plus that validity (ciphertoken.Exhausted), so the upgrade
// is answered 503 BROKER_UNAVAILABLE after one introspection, and its caller comes back to the
// broker's own answer.
//
// Control: Verifier.live with no check of the answer's deadline admits both upgrades, which spend
// their proof, and each subtest fails at its count of proof spends.
func TestABrokerInitialUpgradeRefusesAnAnswerThatExpiredOnItsWay(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, boundary := range []struct {
				name string
				past time.Duration
			}{{"at expiry", 0}, {"past expiry", 250 * time.Millisecond}} {
				t.Run(boundary.name, func(t *testing.T) {
					fake := clocktest.New(time.Now().Truncate(time.Second))
					opened := fake.Now()
					var spends atomic.Int64
					rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
						o.Replay = countingProofStore{asked: &spends}
					}))
					rig.served.socketCheckBound = time.Hour
					path := liveSocketPattern
					if document {
						rig.createSpec(t)
						path = "/ws/doc/" + rig.artifactID
					}
					caller := newBrokerCaller(t)
					const token = "a-token-expiring-before-its-initial-upgrade-answer-arrives"
					answer := liveNamedTokenAt(caller.jkt, opened)
					if document {
						answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
					}
					expires := opened.Add(2 * time.Second)
					answer.ExpiresAt, answer.ValidFor = expires.Unix(), new(int64(1))
					started, release := holdBrokerSocketAnswer(t, rig, token, answer)
					header := presentedHeaders(caller.presenting(t, http.MethodGet, path, token, nil))
					header.Set(socketHeader, "expired-initial-upgrade")
					upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+path, header)
					testwait.Receive(t, "the broker to hold the initial upgrade's active answer", started)
					if ended(upgrade.answered) {
						t.Fatalf("the initial upgrade was answered %s before the broker delivered its answer", upgrade.answer())
					}
					fake.Set(expires.Add(boundary.past))
					release()
					testwait.Receive(t, "the initial upgrade's answer after its token expired", upgrade.answered)
					if got := spends.Load(); got != 0 {
						t.Fatalf("the initial upgrade spent its proof %d times after its token expired, want 0", got)
					}
					if got := rig.broker.Count(); got != 1 {
						t.Fatalf("the initial upgrade sent %d introspections, want 1", got)
					}
					requireUpgradeRefused(t, rig.served, upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the initial upgrade whose active answer ran out on its way")
					testwait.Receive(t, "the refused initial upgrade's handler to finish", rig.sockets.done("expired-initial-upgrade"))
				})
			}
		})
	}
}

// A broker token's upgrade whose kept answer ended during its spend, and whose second answer runs
// out on its way, is refused 503 BROKER_UNAVAILABLE before any 101, as the initial upgrade in
// TestABrokerInitialUpgradeRefusesAnAnswerThatExpiredOnItsWay is: the upgrade is held in its
// second ask (upgradeAskingAfresh), the broker's answer holds one second of an expiry at least two
// seconds after the send, and the broker holds it until the clock reaches that expiry, or a
// quarter second past it.
//
// Control: Verifier.live with no check of the answer's deadline, and Verifier.Recheck admitting the
// second answer without its check, admit both upgrades. Either check alone refuses them.
func TestABrokerFreshUpgradeRefusesAnAnswerThatExpiredOnItsWay(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, boundary := range []struct {
				name string
				past time.Duration
			}{{"at expiry", 0}, {"past expiry", 250 * time.Millisecond}} {
				t.Run(boundary.name, func(t *testing.T) {
					held := upgradeAskingAfresh(t, check, document, check/2)
					asked := held.rig.broker.Count()
					answer := liveNamedTokenAt(held.caller.jkt, held.resolved)
					if document {
						answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
					}
					expires := held.resolved.Truncate(time.Second).Add(3 * time.Second)
					answer.ExpiresAt, answer.ValidFor = expires.Unix(), new(int64(1))
					started, release := holdBrokerSocketAnswer(t, held.rig, held.token, answer)
					held.answer()
					testwait.Receive(t, "the broker to hold the fresh upgrade's active answer", started)
					held.fake.Set(expires.Add(boundary.past))
					if ended(held.upgrade.answered) {
						t.Fatalf("the fresh upgrade was answered %s while the broker held its answer", held.upgrade.answer())
					}
					release()
					testwait.Receive(t, "the fresh upgrade's answer after its token expired", held.upgrade.answered)
					if got := held.rig.broker.Count() - asked; got != 1 {
						t.Fatalf("the fresh upgrade sent %d introspections after its proof spend, want 1", got)
					}
					requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose active answer ran out on its way")
				})
			}
		})
	}
}

// A broker token's open socket whose check at its kept end gets an active answer that ran out on
// its way closes for a reopen, as on any broker failure, and writes no frame: the check's answer
// holds one second of an expiry two seconds after its send (the broker's valid_for), and the broker
// holds it until the clock reaches that expiry, or a quarter second past it, still inside the
// check's own deadline. The live socket closes 4001 and the document socket 4412, and the reopened
// upgrade asks the broker afresh.
//
// Control: Verifier.live with no check of the answer's deadline keeps both sockets open on that
// answer.
func TestABrokerEstablishedSocketReopensOnAnAnswerThatExpiredOnItsWay(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, boundary := range []struct {
				name string
				past time.Duration
			}{{"at expiry", 0}, {"past expiry", 250 * time.Millisecond}} {
				t.Run(boundary.name, func(t *testing.T) {
					fake := clocktest.New(time.Now().Truncate(time.Second))
					opened := fake.Now()
					var spends atomic.Int64
					rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
						o.Replay = countingProofStore{asked: &spends}
					}))
					rig.served.socketCheckBound = time.Hour
					results := make(chan error, 2)
					rig.served.brokerTokenCheck = func(r *http.Request) error {
						err := rig.served.brokerTokenStillLive(r)
						results <- err
						return err
					}
					caller := newBrokerCaller(t)
					const token = "a-token-expiring-while-its-established-socket-waits-for-an-answer"
					answer := liveNamedTokenAt(caller.jkt, opened)
					if document {
						answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
					}
					expires := opened.Add(brokerAnswerHolds() + check/2)
					answer.ExpiresAt = expires.Unix()
					rig.broker.Says(token, answer)
					var client *socketClient
					var peer *syncedPeer
					if document {
						rig.createSpec(t)
						peer = rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
					} else {
						client = rig.openLiveSocket(t, caller, token)
						registeredLiveSocket(t, rig)
					}
					asked := rig.broker.Count()
					awaitArmedAt(t, fake, "the established socket's first cache-hit check", opened.Add(check))
					checked := rig.served.heartbeatChecks.Load()
					fake.Set(opened.Add(check))
					checksReturn(t, rig.served, "the established socket's first cache-hit check to finish", checked, 1, nil)
					if err := testwait.Receive(t, "the established socket's cache-hit check result", results); err != nil {
						t.Fatalf("the established socket's cache-hit check: %v, want no refusal", err)
					}
					keptEnd := opened.Add(brokerAnswerHolds())
					awaitArmedAt(t, fake, "the established socket's check at its kept end", keptEnd)
					late := answer
					late.ValidFor = new(int64(1))
					started, release := holdBrokerSocketAnswer(t, rig, token, late)
					fake.Set(keptEnd)
					testwait.Receive(t, "the broker to hold the established socket's active answer", started)
					awaitArmedAt(t, fake, "the established check's actual deadline", keptEnd.Add(check))
					fake.Set(expires.Add(boundary.past))
					if document {
						if ended(peer.connection().Ended) {
							t.Fatal("the document socket closed while the broker held its answer before the check deadline")
						}
					} else if !client.open() {
						t.Fatal("the live socket closed while the broker held its answer before the check deadline")
					}
					release()
					if err := testwait.Receive(t, "the established socket's result for the answer that ran out on its way", results); !errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
						t.Fatalf("the established socket's check answered %v for an active answer that ran out on its way, want ErrBrokerUnreachable before its deadline", err)
					}
					if document {
						testwait.Receive(t, "the document socket to close for a reopen", peer.connection().Ended)
						testwait.Receive(t, "the document socket's handler to finish", rig.sockets.done(peer.socketID))
						if code := peer.connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
							t.Fatalf("the document socket closed with %d, want %d for a reopen", code, contracts.DocumentAdmissionRevokedCloseCode)
						}
					} else if code, messages := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
						t.Fatalf("the live socket closed with %d after %d frames, want %d after 0 frames for a reopen", code, messages, contracts.LiveSocketMaxAgeClose)
					}
					if got := spends.Load(); got != 1 {
						t.Fatalf("the established socket spent its proof %d times, want only its upgrade's 1 spend", got)
					}
					if got := rig.broker.Count() - asked; got != 1 {
						t.Fatalf("the established socket sent %d introspections after opening, want 1", got)
					}
				})
			}
		})
	}
}

func TestABrokerFreshUpgradeKeepsAPrompt503AndRetryAfter(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, retryAfter := range []string{"90", ""} {
				name := "with Retry-After"
				if retryAfter == "" {
					name = "without Retry-After"
				}
				t.Run(name, func(t *testing.T) {
					held := upgradeAskingAfresh(t, check, document, check/2)
					asked := held.rig.broker.Count()
					held.rig.broker.Answers(held.token, func(w http.ResponseWriter) {
						if retryAfter != "" {
							w.Header().Set("Retry-After", retryAfter)
						}
						http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
					})
					held.answer()
					testwait.Receive(t, "the fresh upgrade's answer to the prompt broker outage", held.upgrade.answered)
					if got := held.rig.broker.Count() - asked; got != 1 {
						t.Fatalf("the refused fresh upgrade sent %d introspections after its proof spend, want 1", got)
					}
					requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose broker promptly answered 503")
					if got := held.upgrade.response.Header.Get("Retry-After"); got != retryAfter {
						t.Fatalf("the fresh upgrade's Retry-After = %q, want %q", got, retryAfter)
					}
				})
			}
		})
	}
}

func TestABrokerEstablishedSocketReconnectsOnAPrompt503(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			fake := clocktest.New(time.Now().Truncate(time.Second))
			opened := fake.Now()
			var spends atomic.Int64
			rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
				o.Replay = countingProofStore{asked: &spends}
			}))
			rig.served.socketCheckBound = time.Hour
			caller := newBrokerCaller(t)
			const token = "a-token-whose-established-socket-gets-a-prompt-broker-outage"
			answer := liveNamedTokenAt(caller.jkt, opened)
			if document {
				answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
			}
			rig.broker.Says(token, answer)
			var client *socketClient
			var peer *syncedPeer
			if document {
				rig.createSpec(t)
				peer = rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
			} else {
				client = rig.openLiveSocket(t, caller, token)
				registeredLiveSocket(t, rig)
			}
			asked := rig.broker.Count()
			awaitArmedAt(t, fake, "the established socket's first cache-hit check", opened.Add(check))
			checked := rig.served.heartbeatChecks.Load()
			fake.Set(opened.Add(check))
			checksReturn(t, rig.served, "the established socket's first cache-hit check to finish", checked, 1, nil)
			keptEnd := opened.Add(brokerAnswerHolds())
			awaitArmedAt(t, fake, "the established socket's check at its kept end", keptEnd)
			rig.broker.Answers(token, func(w http.ResponseWriter) {
				w.Header().Set("Retry-After", "90")
				http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
			})
			fake.Set(keptEnd)
			if document {
				testwait.Receive(t, "the document socket to close for a reconnect on the prompt broker outage", peer.connection().Ended)
				testwait.Receive(t, "the document socket's handler to finish after the prompt broker outage", rig.sockets.done(peer.socketID))
				if code := peer.connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
					t.Fatalf("the document socket closed with %d, want %d for a reconnect", code, contracts.DocumentAdmissionRevokedCloseCode)
				}
			} else if code, messages := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
				t.Fatalf("the live socket closed with %d after %d frames, want %d after 0 frames for a reconnect", code, messages, contracts.LiveSocketMaxAgeClose)
			}
			if got := spends.Load(); got != 1 {
				t.Fatalf("the established socket spent its proof %d times, want only its upgrade's 1 spend", got)
			}
			if got := rig.broker.Count() - asked; got != 1 {
				t.Fatalf("the established socket sent %d introspections after opening, want 1", got)
			}
		})
	}
}

func TestABrokerLiveUpgradeKeepsAPrompt503WhileItsReadWaits(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, build := range []bool{false, true} {
		name := "viewer read"
		if build {
			name = "build read"
		}
		t.Run(name, func(t *testing.T) {
			fake := clocktest.New(time.Now().Truncate(time.Second))
			opened := fake.Now()
			var spends atomic.Int64
			rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
				o.Replay = countingProofStore{asked: &spends}
			}))
			rig.served.socketCheckBound = time.Hour
			caller := newBrokerCaller(t)
			const token = "a-token-whose-live-upgrade-read-waits-during-a-prompt-broker-outage"
			rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
			var upgrade *heldUpgrade
			var release func()
			if build {
				const entry = "/assets/index-live.js"
				publishBuild(t, rig.database, "build-live", entry)
				registerProcess(t, rig.database, "build-live", 0)
				upgrade, release = holdLiveUpgradeRead(t, rig.database, "dashboard_builds", "read of its page's build", func() *heldUpgrade {
					return dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+liveSocketPattern+"?"+contracts.LiveSocketWebBuildParam+"="+entry,
						presentedHeaders(caller.presenting(t, http.MethodGet, liveSocketPattern, token, nil)))
				})
			} else {
				upgrade, release = liveUpgradeHeld(t, rig, caller, token)
			}
			keptEnd := opened.Add(brokerAnswerHolds())
			awaitArmedAt(t, fake, "the waiting live upgrade's first cache-hit check", opened.Add(check))
			checked := rig.served.heartbeatChecks.Load()
			fake.Set(opened.Add(check))
			checksReturn(t, rig.served, "the waiting live upgrade's cache-hit check to finish", checked, 1, nil)
			awaitArmedAt(t, fake, "the waiting live upgrade's check at its kept end", keptEnd)
			asked := rig.broker.Count()
			rig.broker.Answers(token, func(w http.ResponseWriter) {
				w.Header().Set("Retry-After", "90")
				http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
			})
			fake.Set(keptEnd)
			testwait.Receive(t, "the live upgrade's answer to a prompt broker outage while its read stays locked", upgrade.answered)
			if got := spends.Load(); got != 1 {
				t.Fatalf("the waiting live upgrade spent its proof %d times, want only its original 1 spend", got)
			}
			if got := rig.broker.Count() - asked; got != 1 {
				t.Fatalf("the waiting live upgrade sent %d introspections at its kept end, want 1", got)
			}
			requireUpgradeRefused(t, rig.served, upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the live upgrade whose check promptly received 503 while its read waited")
			if got := upgrade.response.Header.Get("Retry-After"); got != "90" {
				t.Fatalf("the waiting live upgrade's Retry-After = %q, want 90", got)
			}
			release()
		})
	}
}

// A live upgrade's check at its kept end that meets an introspection which timed out on its own,
// while the upgrade waits in its viewer read, refuses the upgrade 503 BROKER_UNAVAILABLE with no
// Retry-After: the check's own deadline (brokerTokenLiveFrom's context) has not passed, so the
// timeout is the broker's failure, not the check's.
//
// Control, a planted edit: brokerTokenLiveFrom taking a deadline in the error's chain for the
// check's own answers 500 INTERNAL, and the row fails at its refusal.
func TestABrokerLiveUpgradeAnswersATimedOutIntrospection503WhileItsViewerReadWaits(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	fake := clocktest.New(time.Now().Truncate(time.Second))
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	rig.served.socketCheckBound = time.Hour
	caller := newBrokerCaller(t)
	const token = "a-token-whose-live-check-times-out-while-its-viewer-read-waits"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	keptEnd := opened.Add(brokerAnswerHolds())
	awaitArmedAt(t, fake, "the waiting live upgrade's first cache-hit check", opened.Add(check))
	checked := rig.served.heartbeatChecks.Load()
	fake.Set(opened.Add(check))
	checksReturn(t, rig.served, "the waiting live upgrade's cache-hit check to finish", checked, 1, nil)
	awaitArmedAt(t, fake, "the waiting live upgrade's check at its kept end", keptEnd)
	transport.failWith(context.DeadlineExceeded)
	fake.Set(keptEnd)
	testwait.Receive(t, "the live upgrade's answer to a timed-out introspection while its viewer read waits", upgrade.answered)
	requireUpgradeRefused(t, rig.served, upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the live upgrade whose check's introspection timed out while its viewer read waited")
	if got := upgrade.response.Header.Get("Retry-After"); got != "" {
		t.Fatalf("the timed-out check's Retry-After = %q, want none", got)
	}
	release()
}

func TestABrokerFreshUpgradeAnswersATimedOutIntrospection503(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, document, check/2)
			held.transport.failWith(context.DeadlineExceeded)
			held.answer()
			testwait.Receive(t, "the fresh upgrade's answer to a timed-out introspection", held.upgrade.answered)
			requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose introspection timed out")
			if got := held.upgrade.response.Header.Get("Retry-After"); got != "" {
				t.Fatalf("the introspection timeout's Retry-After = %q, want none", got)
			}
		})
	}
}
