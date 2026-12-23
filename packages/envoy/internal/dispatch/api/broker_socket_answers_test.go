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

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestABrokerInitialUpgradeRefusesAnAnswerDeliveredAtOrAfterExpiry(t *testing.T) {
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
					expires := opened.Add(time.Second)
					answer.ExpiresAt = expires.Unix()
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
					requireUpgradeRefused(t, rig.served, upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the initial upgrade whose active answer arrived at or after expiry")
					testwait.Receive(t, "the refused initial upgrade's handler to finish", rig.sockets.done("expired-initial-upgrade"))
					if got := spends.Load(); got != 0 {
						t.Fatalf("the initial upgrade spent its proof %d times after its token expired, want 0", got)
					}
					if got := rig.broker.Count(); got != 1 {
						t.Fatalf("the initial upgrade sent %d introspections, want 1", got)
					}
				})
			}
		})
	}
}

func TestABrokerFreshUpgradeRefusesAnAnswerDeliveredAtOrAfterExpiry(t *testing.T) {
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
					held := upgradeAskingAfresh(t, check, document)
					asked := held.rig.broker.Count()
					answer := liveNamedTokenAt(held.caller.jkt, held.resolved)
					if document {
						answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
					}
					expires := held.resolved.Truncate(time.Second).Add(time.Second)
					answer.ExpiresAt = expires.Unix()
					started, release := holdBrokerSocketAnswer(t, held.rig, held.token, answer)
					held.answer()
					testwait.Receive(t, "the broker to hold the fresh upgrade's active answer", started)
					awaitArmedAt(t, held.fake, "the fresh ask's actual deadline", held.resolved.Add(check))
					held.fake.Set(expires.Add(boundary.past))
					if ended(held.upgrade.answered) {
						t.Fatalf("the fresh upgrade was answered %s while the broker held its answer before the check deadline", held.upgrade.answer())
					}
					release()
					testwait.Receive(t, "the fresh upgrade's answer after its token expired", held.upgrade.answered)
					requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the fresh upgrade whose active answer arrived at or after expiry")
					if got := held.rig.broker.Count() - asked; got != 1 {
						t.Fatalf("the fresh upgrade sent %d introspections after its proof spend, want 1", got)
					}
				})
			}
		})
	}
}

func TestABrokerEstablishedSocketRefusesAnAnswerDeliveredAtOrAfterExpiry(t *testing.T) {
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
					expires := opened.Add(6 * time.Second)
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
					keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)
					awaitArmedAt(t, fake, "the established socket's check at its kept end", keptEnd)
					started, release := holdBrokerSocketAnswer(t, rig, token, answer)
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
					if err := testwait.Receive(t, "the established socket's result for the expired active answer", results); !errors.Is(err, ciphertoken.ErrNotActive) {
						t.Fatalf("the established socket's check answered %v for an active answer delivered at or after expiry, want ErrNotActive before its deadline", err)
					}
					if document {
						testwait.Receive(t, "the document socket to refuse the active answer delivered at or after expiry", peer.connection().Ended)
						testwait.Receive(t, "the refused document socket's handler to finish", rig.sockets.done(peer.socketID))
						dropped, err := peer.connection().DroppedWithoutCloseFrame()
						if code := peer.connection().CloseFrame(); code != 0 || !dropped {
							t.Fatalf("the expired document socket ended with close code %d and dropped=%v (%v), want no close frame and a transport disconnect", code, dropped, err)
						}
					} else if code, messages := client.closeCode(t); code != gws.ClosePolicyViolation || messages != 0 {
						t.Fatalf("the expired live socket closed with %d after %d frames, want 1008 after 0 frames", code, messages)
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
					held := upgradeAskingAfresh(t, check, document)
					asked := held.rig.broker.Count()
					held.rig.broker.Answers(held.token, func(w http.ResponseWriter) {
						if retryAfter != "" {
							w.Header().Set("Retry-After", retryAfter)
						}
						http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
					})
					held.answer()
					testwait.Receive(t, "the fresh upgrade's answer to the prompt broker outage", held.upgrade.answered)
					requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose broker promptly answered 503")
					if got := held.upgrade.response.Header.Get("Retry-After"); got != retryAfter {
						t.Fatalf("the fresh upgrade's Retry-After = %q, want %q", got, retryAfter)
					}
					if got := held.rig.broker.Count() - asked; got != 1 {
						t.Fatalf("the refused fresh upgrade sent %d introspections after its proof spend, want 1", got)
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
			keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)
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
			keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)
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
			requireUpgradeRefused(t, rig.served, upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the live upgrade whose check promptly received 503 while its read waited")
			if got := upgrade.response.Header.Get("Retry-After"); got != "90" {
				t.Fatalf("the waiting live upgrade's Retry-After = %q, want 90", got)
			}
			if got := spends.Load(); got != 1 {
				t.Fatalf("the waiting live upgrade spent its proof %d times, want only its original 1 spend", got)
			}
			if got := rig.broker.Count() - asked; got != 1 {
				t.Fatalf("the waiting live upgrade sent %d introspections at its kept end, want 1", got)
			}
			release()
		})
	}
}

func TestABrokerFreshUpgradeKeepsAnIntrospectionTimeoutDistinctFromItsOwnDeadline(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, document)
			held.transport.failWith(context.DeadlineExceeded)
			held.answer()
			testwait.Receive(t, "the fresh upgrade's answer to an introspection timeout before its own deadline", held.upgrade.answered)
			requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose introspection timed out before the check")
			if got := held.upgrade.response.Header.Get("Retry-After"); got != "" {
				t.Fatalf("the introspection timeout's Retry-After = %q, want none", got)
			}
		})
	}
}
