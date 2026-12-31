//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// admissionServe points rig's repository reader at a stand-in that answers for the projects
// in served, where the shared rig's stand-in answers for PRIV alone: the fixture's repositories
// (edgeRepositoryFixture: PRIV holds acme/pub and acme/two, INFRA holds acme/priv), and none for any
// other project it serves; it refuses a project it does not serve with a 403. Then it has the rig's
// refresh read every project's answer from it (edgeRig.tick). The rest of rig stays the shared
// rig's (newEdgeRigServing). The stand-in's list is not changed in place, because its handler reads
// the list outside its lock, on the server's goroutine. The reader's broker URL is read only by the
// refresh loop and by the registrations this test sends: the first tick orders the loop's reads
// before the change (the loop takes the tick, then counts the pass it ends, which tick waits on), and
// the loop reads it again only after the next tick. So call it before any registration of the rig.
func admissionServe(t *testing.T, rig *edgeRig, served ...string) {
	t.Helper()
	rig.tick(t)
	stand := newRepositoryStandIn(t, served, edgeRepositoryFixture())
	rig.reader.brokerURL = stand.server.URL
	rig.repositories = stand
	rig.tick(t)
}

// admissionRowWrite runs after once, right after the first write of key's interest row that
// lands while it is installed and whose value does not hold lacks: a write that removed that topic.
type admissionRowWrite struct {
	jetstream.KeyValue
	key   string
	lacks []byte
	armed *atomic.Bool
	after func()
}

func (j admissionRowWrite) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	written, err := j.KeyValue.Update(ctx, key, value, revision)
	if err == nil && key == j.key && !bytes.Contains(value, j.lacks) && j.armed.CompareAndSwap(true, false) {
		j.after()
	}
	return written, err
}

// admissionAfterRemovalWrite installs admissionRowWrite on registry's handle of the
// interest bucket, so after runs right after registry's next write of sessionID's row that no
// longer holds lacks lands, before the writer acts on its answer.
func admissionAfterRemovalWrite(t *testing.T, registry *store.Registry, sessionID, lacks string, after func()) {
	t.Helper()
	armed := &atomic.Bool{}
	armed.Store(true)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		hooked := admissionRowWrite{KeyValue: current.WatchHandle(), key: sessionID, lacks: []byte(lacks), armed: armed, after: after}
		return bus.NewKeyValue(current.Legacy(), hooked, current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
}

// admissionAnswers records the first answer a session consumer's reader sent the server for
// each stream sequence the consumer delivered: "+ACK" (taken: relayed, or withheld for good) or
// "-NAK" (given back, so the server delivers it again).
type admissionAnswers struct {
	mu    sync.Mutex
	first map[uint64]string
}

func watchAdmissionAnswers(t *testing.T, conn *natsgo.Conn, sessionID string) *admissionAnswers {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("UNKNOWN: %s names no session consumer", sessionID)
	}
	answers := &admissionAnswers{first: map[uint64]string{}}
	sub, err := conn.Subscribe("$JS.ACK."+bus.Stream+"."+name+".>", func(msg *natsgo.Msg) {
		kind := string(msg.Data)
		switch {
		case strings.HasPrefix(kind, "-NAK"):
			kind = "-NAK"
		case kind != "+ACK":
			return
		}
		ack := *msg
		ack.Reply = msg.Subject
		meta, err := ack.Metadata()
		if err != nil {
			return
		}
		answers.mu.Lock()
		defer answers.mu.Unlock()
		if _, seen := answers.first[meta.Sequence.Stream]; !seen {
			answers.first[meta.Sequence.Stream] = kind
		}
	})
	if err != nil {
		t.Fatalf("watch the answers to %s's consumer: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("start watching the answers to %s's consumer: %v", sessionID, err)
	}
	return answers
}

func (a *admissionAnswers) of(seq uint64) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.first[seq]
}

// admissionCopiedClaim answers the session that registry's own copy of the role claims names
// as role's holder, and the revision of role's claim record that copy holds (roleClaimCopy): what
// the registry's role watch has applied, not what the bucket holds.
func admissionCopiedClaim(t *testing.T, registry *store.Registry, role string) (string, uint64) {
	t.Helper()
	guard, roleCopy, watcher := roleClaimCopy(t, registry)
	guard.RLock()
	defer guard.RUnlock()
	holder, _ := roleCopy.Get(role)
	return holder, roleCopy.FenceFor(watcher.Epoch(), role)
}

// Witness for finding B1 of the reviewer's joint pass at aef8ccfb (session_relay.go:2739 gives a
// withheld frame back only where the settled admission drops it, and the frameAnswerUnknown of
// edge_repositories.go:264 is acknowledged at session_relay.go:2535-2542). Schedule: on an edge
// listener serving PRIV and SECOND, a session registered at order 4 under a SECOND token is
// admitted to SECOND. A registration at order 5 under a PRIV token adds the GitHub topic of
// acme/pub, a repository of PRIV, and is held right after its row write lands
// (registrationHeldAfterRowWrite), with PRIV pending. A GitHub event of acme/pub is stored then,
// and a marker after it, which the relay delivers in that window. The relay judges the event by
// SECOND alone, whose repository answer is unknown (the shared rig's broker stand-in refuses the
// read of SECOND), so SECOND alone cannot decide it; SECOND and PRIV pass it. The event must not be
// acknowledged: after the registration's 200 it reaches the session, before a marker stored after
// the answer or within 10 s of that marker (a frame given back returns after its delay, out of
// stream order). At aef8ccfb the relay acknowledges it with a gap mark
// (envoy_edge_github_withheld_total{reason="answer_unknown"}), and it never reaches the session.
// Control: SECOND's answer is complete and names no acme/pub (admissionServe), so SECOND alone
// drops the event; the relay gives it back, and it reaches the session after the win.
func TestAFrameAPendingProjectAdmitsIsGivenBackWhenTheSettledProjectsRepositoryAnswerIsUnknown(t *testing.T) {
	t.Parallel()
	const secondIssues, pubRepo = "notifications.dispatch.issue.SECOND.>", "notifications.github.acme.pub.>"
	for _, tc := range []struct {
		name         string
		session      string
		servesSecond bool
	}{
		{name: "SECOND's repository answer is unknown, so SECOND alone cannot decide the event", session: "ses_pending_answer_unknown"},
		{name: "control: SECOND's repository answer is complete and names no acme/pub, so SECOND alone drops the event", session: "ses_pending_answer_drops", servesSecond: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV", "SECOND"}, shortenEdgeNakLadder)
			if tc.servesSecond {
				admissionServe(t, rig, "PRIV", "SECOND")
			}
			agent := contracts.LegacyAgentSubject(tc.session)
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			requireStatus(t, rig.call(t, http.MethodPost, rig.projectsToken(tc.session, "second", "SECOND"), "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, secondIssues)),
				http.StatusOK, "the registration at order 4 under a SECOND token")
			warmSession(t, rig, standIn, tc.session)
			rig.tick(t)
			reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 5, rig.projectsToken(tc.session, "priv", "PRIV"), orderedRegistration(t, tc.session, 5, pubRepo))
			awaitHold(t, reached, answered, "the registration at order 5 under a PRIV token adding acme/pub's GitHub topic")
			event := rig.storeGithubEvent(t, "acme/pub", "pr.1")
			mark, _ := rig.storeEvent(t, agent)
			window, pulled := framesThrough(standIn, mark.EventID, listenerWaitBound(t))
			release()
			answer := testwait.Receive(t, "the answer of the registration at order 5", answered)
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if !pulled {
				t.Fatalf("UNKNOWN: the marker %s stored after acme/pub's event %s did not reach the session while the registration at order 5 was held after its row write (frames %v; it answered %s), so the relay did not judge the event while PRIV was pending",
					mark.EventID, event.EventID, frameEvents(window), outcome)
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 5 under a PRIV token answered %s, want 200", outcome)
			}
			marker, _ := rig.storeEvent(t, agent)
			frames := slices.Concat(window, receiveThrough(t, standIn, marker.EventID))
			if !framesCarry(frames, event.EventID) {
				more, _ := framesThrough(standIn, event.EventID, 10*time.Second)
				frames = append(frames, more...)
			}
			if !framesCarry(frames, event.EventID) {
				t.Errorf("acme/pub's GitHub event %s, stored while the registration at order 5 under a PRIV token was pending (it then answered %s), never reached the session (frames %v, through the marker %s and 10 s after it; %d events withheld as answer_unknown): the relay acknowledged an event the pending project admits because the settled project's repository answer was unknown",
					event.EventID, outcome, frameEvents(frames), marker.EventID, rig.withheld(t, "answer_unknown"))
			}
		})
	}
}

// Witness for finding B2 of the reviewer's joint pass at aef8ccfb (project_scope.go:864: the edge
// prune reads the settled admission alone, and its removal at :888 carries order 0). Schedule: on
// an edge listener serving INFRA and PRIV whose repository answers are complete (PRIV holds
// acme/pub and acme/two, INFRA holds acme/priv), a session registered at order 4 under a PRIV token
// is admitted to PRIV. A registration at order 5 under an INFRA and PRIV token adds the GitHub
// topic of acme/priv, a repository INFRA alone holds, and is held right after its row write lands
// (INFRA pending). Once the listener's copy holds that row, a prune pass runs (pruneEdgeInterests,
// the first step of each repository refresh). A write the pass makes to the session's row is held
// right after it lands (admissionAfterRemovalWrite), so the pass's known-session record write
// and refollow come after the registration's answer, as a slow pass's would. After the
// registration's 200 and the end of the pass, the leader's row must still hold acme/priv's topic,
// and an acme/priv event stored then must reach the session before a marker stored after it. At
// aef8ccfb the pass judges the row by PRIV alone and removes the topic, the registration still
// answers 200, and its filter follows the pruned row. Control: the pass runs after the
// registration's answer, when INFRA is admitted.
func TestTheEdgePruneLeavesATopicThatAPendingRegistrationsWinningRowCommitted(t *testing.T) {
	t.Parallel()
	const privIssues, privRepo = "notifications.dispatch.issue.PRIV.>", "notifications.github.acme.priv.>"
	for _, tc := range []struct {
		name    string
		session string
		pending bool
	}{
		{name: "the prune pass runs right after the registration's row write, before its admission settles", session: "ses_prune_pending_row", pending: true},
		{name: "control: the prune pass runs after the registration's answer", session: "ses_prune_after_answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			admissionServe(t, rig, "INFRA", "PRIV")
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			requireStatus(t, rig.call(t, http.MethodPost, rig.projectsToken(tc.session, "priv", "PRIV"), "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssues)),
				http.StatusOK, "the registration at order 4 under a PRIV token")
			warmSession(t, rig, standIn, tc.session)
			wide, body := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV"), orderedRegistration(t, tc.session, 5, privIssues, privRepo)
			var answer *httptest.ResponseRecorder
			pass := "the prune pass ran after the registration's answer"
			if tc.pending {
				reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 5, wide, body)
				awaitHold(t, reached, answered, "the registration at order 5 under an INFRA and PRIV token adding acme/priv's GitHub topic")
				testwait.Eventually(t, "UNKNOWN where it never does: the listener's copy of the session's row to hold "+privRepo+" after the registration at order 5 wrote it", func() bool {
					row, held := rig.deps.registry.Cached(tc.session)
					return held && slices.Contains(row.Topics, privRepo)
				})
				wrote, resume := make(chan struct{}), make(chan struct{})
				admissionAfterRemovalWrite(t, rig.deps.registry, tc.session, "notifications.github.acme.priv.", func() {
					close(wrote)
					<-resume
				})
				resumePass := sync.OnceFunc(func() { close(resume) })
				t.Cleanup(resumePass)
				pruned := make(chan struct{})
				go func() {
					defer close(pruned)
					pruneEdgeInterests(context.Background(), rig.deps, "test-machine")
				}()
				select {
				case <-wrote:
					pass = "the prune pass removed a topic from the session's row while the registration was held after its row write"
				case <-pruned:
					pass = "the prune pass ended without a write to the session's row while the registration was held after its row write"
				case <-time.After(listenerWaitBound(t)):
					pass = "the prune pass neither wrote the session's row nor ended while the registration was held after its row write: it waited on that registration"
				}
				t.Log(pass)
				release()
				answer = testwait.Receive(t, "the answer of the registration at order 5", answered)
				resumePass()
				testwait.Receive(t, "the end of the prune pass", pruned)
			} else {
				answer = rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", body)
				pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
			}
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if answer.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 5 under an INFRA and PRIV token answered %s, want 200 (%s)", outcome, pass)
			}
			row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's row from the leader: %v", tc.session, err)
			}
			event := rig.storeGithubEvent(t, "acme/priv", "pr.1")
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			frames := receiveThrough(t, standIn, marker.EventID)
			filters := "unread"
			if info, err := rig.consumers.Info(testwait.Context(t), tc.session); err == nil {
				filters = fmt.Sprint(info.Config.FilterSubjects)
			}
			if !slices.Contains(row.Topics, privRepo) {
				t.Errorf("the registration at order 5 under an INFRA and PRIV token answered %s (%s), and the leader's row of the session then holds %v at order %d, without %s: the edge prune removed a topic the winning row committed, judging it by the settled admission before the registration's admission settled",
					outcome, pass, row.Topics, row.InterestOrder, privRepo)
			}
			if !framesCarry(frames, event.EventID) {
				t.Errorf("after the registration at order 5 under an INFRA and PRIV token answered %s (%s), acme/priv's GitHub event %s did not reach the session before the marker stored after it (frames %v; the consumer filters on %s)",
					outcome, pass, event.EventID, frameEvents(frames), filters)
			}
		})
	}
}

// Witness for finding B3 of the reviewer's joint pass at aef8ccfb (security: a standing claim's
// project is flattened into the admission, session_delivery.go:254-261 and edge_frames.go:297-300,
// and stays there after the claim ends). Schedule: on an edge listener serving PRIV and SECOND, a
// session registered at order 6 under a PRIV and SECOND token claims SECOND's role
// SECOND.lead-reviewer for its process. A registration at order 7 under a PRIV token wins its row;
// right after its row write lands (afterRowWrite: after every decision read the registration makes,
// before its release) the session claims the role again through POST /v1/roles/set on another
// replica of the edge (otherEdgeListener), so the claim waits on no lock the registering listener
// holds for the session. That claim writes a new grant, so a release judged on any snapshot the
// registration took leaves the claim standing, and the win admits SECOND beside PRIV: once the
// registering listener's own copy of the claims holds the new claim (admissionCopiedClaim), a
// message on the session's SECOND agent subject reaches it before a marker (checked; UNKNOWN
// otherwise). The claim then ends. In one case an unsubscribe at order 8 of the role's lane that
// names the claim's process releases it. In the other the role reaper of the other replica frees it
// as expired (ageRoleClaim, then ReapRoleClaims reading the holder as silent). That replica stamped
// the claim's renewal on its own clock, so the claim is aged and judged on that clock; each rig's
// registry runs on a clock frozen when the rig was built. Neither the session's token (PRIV) nor any
// claim grants SECOND now, so once the registering listener's own copy of the claims names no role
// of the session (its role watch has seen the end), a message on the session's SECOND agent subject
// must not reach it before a marker stored after it. At aef8ccfb the admission keeps SECOND until
// the session's next registration, and the message reaches the session. Control: the claim stays
// held, and the message reaches the session.
func TestAStandingClaimsProjectLeavesTheAdmissionOnceTheClaimEnds(t *testing.T) {
	t.Parallel()
	const role, process, privIssues = "SECOND.lead-reviewer", "process-standing-claim", "notifications.dispatch.issue.PRIV.PRIV-1.>"
	lane := contracts.RoleSubject("SECOND", "lead-reviewer")
	for _, tc := range []struct {
		name    string
		session string
		ends    string
	}{
		{name: "an unsubscribe of the role's lane naming the claim's process releases the claim", session: "ses_standing_unsubscribed", ends: "unsubscribe"},
		{name: "the role reaper frees the claim as expired", session: "ses_standing_reaped", ends: "reap"},
		{name: "control: the claim stays held", session: "ses_standing_held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, wide := edgeSessionAt6(t, tc.session, nil)
			other := otherEdgeListener(t, rig)
			claimBody := fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, tc.session, role, process)
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", claimBody), http.StatusOK, "the session's claim of "+role)
			first, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil || first.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v (%v), want %s's", role, first, err, tc.session)
			}
			warmSession(t, rig, standIn, tc.session)
			reclaim := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/roles/set", wide, claimBody)
			var again *httptest.ResponseRecorder
			afterRowWrite(t, rig.deps.registry, tc.session, 7, func() {
				again = sendOnRig(other, reclaim)
			})
			narrow := rig.projectsToken(tc.session, "narrow", "PRIV")
			answer := rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 7, privIssues))
			switch {
			case again == nil:
				t.Fatalf("UNKNOWN: the registration at order 7 (answered %d %s) landed no row write at its order through the registering listener, so no claim was made after its row write", answer.Code, answer.Body.String())
			case again.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the claim through the other replica right after the registration's row write answered %d %s, want 200", again.Code, again.Body.String())
			case answer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 7 under a PRIV token answered %d %s, want 200", answer.Code, answer.Body.String())
			}
			standing, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil || standing.HolderSessionID != tc.session || standing.Revision <= first.Revision {
				t.Fatalf("UNKNOWN: after the registration at order 7 %s's claim reads %+v (%v), want %s's above revision %d: the claim made right after its row write does not stand", role, standing, err, tc.session, first.Revision)
			}
			testwait.Eventually(t, fmt.Sprintf("UNKNOWN where it never does: the registering listener's own copy of the role claims to hold %s's claim of %s at revision %d or later", tc.session, role, standing.Revision), func() bool {
				holder, revision := admissionCopiedClaim(t, rig.deps.registry, role)
				return holder == tc.session && revision >= standing.Revision
			})
			if reached, frames := secondFrameFirst(t, rig, standIn, tc.session); !reached {
				t.Fatalf("UNKNOWN: while %s's claim stands after the registration at order 7, a message on the session's SECOND agent subject did not reach it before the marker stored after it (frames %v): the standing claim's project was never admitted", role, frameEvents(frames))
			}
			ended := "the claim stayed held"
			switch tc.ends {
			case "unsubscribe":
				unsubscribed := rig.call(t, http.MethodPost, narrow, "/v1/interests/unsubscribe",
					fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":%q,"interest_order":8}`, tc.session, lane, process))
				if unsubscribed.Code != http.StatusOK {
					t.Fatalf("UNKNOWN: the unsubscribe at order 8 of %s naming the claim's process answered %d %s, want 200", lane, unsubscribed.Code, unsubscribed.Body.String())
				}
				ended = "an unsubscribe at order 8 of " + lane + " released the claim"
			case "reap":
				ageRoleClaim(t, other.deps, role, 2*other.deps.sessions.TTL())
				silent := func(string) bool { return false }
				if sweep, err := other.deps.registry.ReapRoleClaims(testwait.Context(t), silent, other.deps.sessions.TTL(), other.deps.sessions.TTL()); err != nil || sweep.Reaped != 1 {
					t.Fatalf("UNKNOWN: the other replica's reap of the role claims = %+v, %v; want %s's claim of %s ended", sweep, err, tc.session, role)
				}
				ended = "the role reaper of the other replica freed the claim as expired"
			}
			after, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			switch {
			case err != nil:
				t.Fatalf("UNKNOWN: read %s's claim after %s: %v", role, ended, err)
			case tc.ends != "" && after.HolderSessionID == tc.session:
				t.Fatalf("UNKNOWN: %s, yet %s's claim still names %s: %+v", ended, role, tc.session, after)
			case tc.ends == "" && after.HolderSessionID != tc.session:
				t.Fatalf("UNKNOWN: %s's claim reads %+v, want it held by %s", role, after, tc.session)
			}
			if tc.ends != "" {
				testwait.Eventually(t, "UNKNOWN where it never does: the listener's own copy of the role claims to name no role held by "+tc.session+" after "+ended, func() bool {
					held, err := rig.deps.registry.RolesHeldBy(tc.session)
					return err == nil && len(held) == 0
				})
			}
			reached, frames := secondFrameFirst(t, rig, standIn, tc.session)
			if tc.ends != "" && reached {
				t.Errorf("after %s, a message on the session's SECOND agent subject reached it before the marker stored after it (frames %v), though neither its token (PRIV) nor any claim grants SECOND: the standing claim's project outlived the claim", ended, frameEvents(frames))
			}
			if tc.ends == "" && !reached {
				t.Errorf("control: while %s's claim stays held, a message on the session's SECOND agent subject did not reach it before the marker stored after it (frames %v)", role, frameEvents(frames))
			}
		})
	}
}

// On a shared listener where PRIV is private, a session registered at order 6 under an INFRA and
// PRIV token claims PRIV's role, and a message published to the role reaches it (checked; UNKNOWN
// otherwise). A registration at order 7 under an INFRA token wins its row, and its release of the
// PRIV claim fails: the role bucket refuses the claim's delete (failRoleDeletes), and the
// registration answers 503. The claim still names the session, so a message published to the role
// then is forwarded to the session's agent subject. While the release is unresolved that message must
// not be withheld and acknowledged: it reaches the session before a marker stored after it, or the
// relay gives it back (its first answer to the server for the message is a NAK). Two more cases hold
// the same: the registration at order 7 goes through another shared listener whose copy of the session
// entries never held the session's entry, so only the bucket's leader holds the PRIV it found; and the
// check of PRIV that the order 6 token carries has aged past mailProjectCheckLifetime by the
// registration at order 7, whose own check is fresh, so the message must neither reach the session nor
// be acknowledged: PRIV is held by its own check, which no longer proves it. Control: the release
// succeeds and the claim ends, so a message published to the role does not reach the session; and a
// Dispatch event of the PRIV issue PRIV-1 stored on the session's agent subject then, a frame of a
// project neither its token nor any claim of it names, must be withheld for good: it does not reach
// the session before a marker, the relay's first answer to the server for it is an ACK, and
// envoy_private_frames_withheld_total{reason="private_project_not_named"} rises by one, so a change
// that gives every such frame back forever fails the control. The control's frame is not a copy of
// the role's message: once the session holds no claim of the role, the relay takes a role message on
// its agent subject over (a copy to the role's kept lane, then an ACK) before the private rule judges
// it, so such a copy never reaches private_project_not_named.
func TestASharedListenerKeepsAStandingPrivateClaimsMailAfterAFailedRelease(t *testing.T) {
	t.Parallel()
	const own = "notifications.dispatch.issue.INFRA.INFRA-3.comment.created"
	lane := contracts.RoleSubject("PRIV", privRole)
	for _, tc := range []struct {
		name    string
		session string
		fails   bool
		cold    bool
		expired bool
	}{
		{name: "the release of the PRIV claim fails after the registration's win", session: "ses_shared_release_fails", fails: true},
		{name: "the release fails after the win of a registration through a listener whose copy never held the session's entry", session: "ses_shared_release_fails_cold", fails: true, cold: true},
		{name: "the release fails after the win of a registration while the check of PRIV that the session's entry holds has expired", session: "ses_shared_release_fails_expired", fails: true, expired: true},
		{name: "control: the release of the PRIV claim succeeds", session: "ses_shared_release_succeeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			offset := &atomic.Int64{}
			rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
			rig.makePrivate(t, "PRIV")
			registering := rig
			if tc.cold {
				registering = coldPrivateListener(t, rig)
			}
			sender := tc.session + "_sender"
			agent := contracts.LegacyAgentSubject(tc.session)
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			both := rig.projectsToken(tc.session, "both", "INFRA", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, both, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 6, own)),
				http.StatusOK, "the registration at order 6 under an INFRA and PRIV token")
			requireStatus(t, rig.call(t, http.MethodPost, both, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, privRole)),
				http.StatusOK, "the session's claim of "+privRole)
			requireStatus(t, rig.subscribe(t, rig.namedToken(sender, "PRIV"), sender), http.StatusOK, "the registration of the session that publishes to "+privRole)
			warmSession(t, rig.edgeRig, standIn, tc.session)
			answers := watchAdmissionAnswers(t, rig.harness.client.Conn, tc.session)
			publish := func(what string) (string, string) {
				t.Helper()
				published := rig.call(t, http.MethodPost, rig.namedToken(sender, "PRIV"), "/v1/messages/publish",
					fmt.Sprintf(`{"topic":%q,"message":%q,"source":"agent","source_session":%q}`, lane, what, sender))
				var sent listenerwire.PublishResponse
				_ = json.Unmarshal(published.Body.Bytes(), &sent)
				return sent.EventID, fmt.Sprintf("%d %s", published.Code, strings.TrimSpace(published.Body.String()))
			}
			before, beforeAnswer := publish("for PRIV's architect before the registration at order 7")
			beforeMarker, _ := rig.storeEvent(t, agent)
			if frames := receiveThrough(t, standIn, beforeMarker.EventID); before == "" || !framesCarry(frames, before) {
				t.Fatalf("UNKNOWN: a message published to %s while the session holds its claim (answered %s) did not reach the session before the marker stored after it (frames %v)", lane, beforeAnswer, frameEvents(frames))
			}
			if tc.expired {
				offset.Store(int64(mailProjectCheckLifetime + time.Minute))
				rig.read(t)
			}
			infraAnswer := sessionAnswer(tc.session, "outside@example.com", rig.caller.JKT())
			infraAnswer.Projects, infraAnswer.ProjectsCheckedAt = []string{"INFRA"}, time.Now().Add(time.Duration(offset.Load())).UnixMilli()
			infra := "access-token-of-" + tc.session + "-infra"
			rig.broker.Says(infra, infraAnswer)
			armed, hits := failRoleDeletes(t, registering.deps.registry, privRole)
			armed.Store(tc.fails)
			answer := registering.call(t, http.MethodPost, infra, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 7, own))
			armed.Store(false)
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 7 {
				t.Fatalf("UNKNOWN: after the registration at order 7 (answered %s) the leader's row is at order %d (%v), want 7: it did not win", outcome, row.InterestOrder, err)
			}
			claim, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), privRole)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the registration at order 7: %v", privRole, err)
			}
			switch {
			case tc.fails && (hits.Load() == 0 || claim.HolderSessionID != tc.session):
				t.Fatalf("UNKNOWN: the registration at order 7 (answered %s) made %d refused deletes of %s's claim, which reads %+v: its release did not fail on that claim", outcome, hits.Load(), privRole, claim)
			case tc.fails && answer.Code != http.StatusServiceUnavailable:
				t.Fatalf("UNKNOWN: the registration at order 7 whose release failed after its win answered %s, want a 503", outcome)
			case !tc.fails && (answer.Code != http.StatusOK || claim.HolderSessionID == tc.session):
				t.Fatalf("UNKNOWN: the registration at order 7 answered %s and %s's claim reads %+v, want 200 and the claim released", outcome, privRole, claim)
			}
			mail, mailAnswer := publish("for PRIV's architect after the registration at order 7")
			var seq uint64
			var unnamed contracts.Envelope
			var withheldBefore int64
			if tc.fails {
				stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, agent)
				var item contracts.Envelope
				if err == nil {
					_ = json.Unmarshal(stored.Data, &item)
				}
				if mail == "" || err != nil || item.EventID != mail {
					t.Fatalf("UNKNOWN: a message published to %s after the registration at order 7 (answered %s) was not stored on the session's agent subject %s (the last message there reads %q, %v): the role's mail was not forwarded to the claim's holder", lane, mailAnswer, agent, item.EventID, err)
				}
				seq = stored.Sequence
			} else {
				withheldBefore = max(rig.withheld(t, "private_project_not_named"), 0)
				data := routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private")), agent, "")
				if err := json.Unmarshal(data, &unnamed); err != nil {
					t.Fatalf("UNKNOWN: decode the Dispatch event of PRIV-1: %v", err)
				}
				stored, err := rig.harness.client.JS().Publish(agent, data)
				if err != nil {
					t.Fatalf("UNKNOWN: store a Dispatch event of PRIV-1 on %s: %v", agent, err)
				}
				seq = stored.Sequence
			}
			marker, _ := rig.storeEvent(t, agent)
			frames := receiveThrough(t, standIn, marker.EventID)
			delivered := mail != "" && framesCarry(frames, mail)
			if !tc.fails {
				if delivered {
					t.Errorf("control: after the registration at order 7 released %s (answered %s), a message published to the role reached the session (frames %v)", privRole, outcome, frameEvents(frames))
				}
				if framesCarry(frames, unnamed.EventID) {
					t.Errorf("control: after the registration at order 7 under an INFRA token released %s (answered %s), a Dispatch event of PRIV-1 on the session's agent subject reached it (frames %v)", privRole, outcome, frameEvents(frames))
				}
				first := testwait.Until(t, fmt.Sprintf("UNKNOWN where none comes: the relay's first answer to the server for the Dispatch event of PRIV-1 (stream sequence %d)", seq), func() (string, bool) {
					kind := answers.of(seq)
					return kind, kind != ""
				})
				if first != "+ACK" {
					t.Errorf("control: after the registration at order 7 under an INFRA token released %s (answered %s), the relay's first answer to a Dispatch event of PRIV-1 on the session's agent subject was %s, want +ACK (%d frames withheld as private_project_not_named): a frame of a project neither the token nor a claim names was not withheld for good",
						privRole, outcome, first, rig.withheld(t, "private_project_not_named"))
				}
				if after := max(rig.withheld(t, "private_project_not_named"), 0); after != withheldBefore+1 {
					t.Errorf("control: after the registration at order 7 under an INFRA token released %s (answered %s), the relay answered %s to a Dispatch event of PRIV-1 on the session's agent subject, and envoy_private_frames_withheld_total{reason=\"private_project_not_named\"} went from %d to %d, want one more: the frame was not withheld as a frame of a private project the session may not see",
						privRole, outcome, first, withheldBefore, after)
				}
				return
			}
			if delivered && tc.expired {
				t.Errorf("after the registration at order 7 under a freshly checked INFRA token answered %s, its release of %s having failed after its win, a message published to the role (answered %s) reached the session before the marker stored after it (frames %v), though the only check of PRIV the session's entry held had expired: PRIV passed under the new token's check",
					outcome, privRole, mailAnswer, frameEvents(frames))
			}
			if delivered {
				return
			}
			first := testwait.Until(t, fmt.Sprintf("UNKNOWN where none comes: the relay's first answer to the server for the role's message %s (stream sequence %d)", mail, seq), func() (string, bool) {
				kind := answers.of(seq)
				return kind, kind != ""
			})
			if first == "+ACK" {
				t.Errorf("after the registration at order 7 under an INFRA token answered %s, its release of %s having failed after its win, a message published to the role (answered %s), which the claim still held by the session routed to it, did not reach the session before the marker stored after it (frames %v), and the relay acknowledged it (%d frames withheld as private_project_not_named): the claim's mail was dropped while the release was unresolved",
					outcome, privRole, mailAnswer, frameEvents(frames), rig.withheld(t, "private_project_not_named"))
			}
		})
	}
}

// coldPrivateListener is another shared listener on rig's bus, with rig's broker and caller, whose
// relay serves no session and whose copy of the session entries stops before it takes any entry:
// it reads a session's entry only from the bucket, as a listener whose copy lags the session's.
func coldPrivateListener(t *testing.T, rig *privateRig) *privateRig {
	t.Helper()
	cold := newPrivateRigWith(t, privateRigOptions{url: rig.url, noBucket: true})
	cold.relays.setOwned(false)
	cold.broker, cold.caller = rig.broker, rig.caller
	cold.brokers = listenerBrokerTokens(t, rig.broker)
	cold.rebuildRoutes()
	cold.read(t)
	stopSessionWatch(cold.deps.sessions)
	return cold
}

// On a shared listener where PRIV and THIRD are private, a session registered at order 6 under an
// INFRA and PRIV token claims PRIV's role. A registration at order 7 under an INFRA token wins and
// writes its entry, and right before its release deletes the PRIV claim, a claim of THIRD's role
// through another listener, under an INFRA and THIRD token, lands: it keeps the registration's
// admission token and records its own token's projects on the entry, and writes no known-session
// record, since that listener's known-session store is not open. The registration's release then
// succeeds and it answers 200. The entry must still name THIRD, and a Dispatch event of THIRD stored
// on the session's agent subject must reach the session before a marker stored after it: whatever the
// registration narrows once its release succeeded, it leaves the credential the claim recorded.
// Control: the claim lands after the registration's answer.
func TestARoleClaimsCredentialRecordedBeforeARegistrationsReleaseOutlivesThatRelease(t *testing.T) {
	t.Parallel()
	const own, thirdRole = "notifications.dispatch.issue.INFRA.INFRA-3.comment.created", "legion-third-third-1-reviewer"
	for _, tc := range []struct {
		name     string
		session  string
		inWindow bool
	}{
		{name: "the claim lands between the registration's entry write and its release", session: "ses_claim_before_release", inWindow: true},
		{name: "control: the claim lands after the registration's answer", session: "ses_claim_after_answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.makePrivate(t, "PRIV")
			rig.makePrivate(t, "THIRD")
			other := otherEdgeListener(t, rig.edgeRig)
			agent := contracts.LegacyAgentSubject(tc.session)
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			both, infra, third := rig.projectsToken(tc.session, "both", "INFRA", "PRIV"), rig.projectsToken(tc.session, "infra", "INFRA"), rig.projectsToken(tc.session, "third", "INFRA", "THIRD")
			requireStatus(t, rig.call(t, http.MethodPost, both, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 6, own)),
				http.StatusOK, "the registration at order 6 under an INFRA and PRIV token")
			requireStatus(t, rig.call(t, http.MethodPost, both, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, privRole)),
				http.StatusOK, "the session's claim of "+privRole)
			warmSession(t, rig.edgeRig, standIn, tc.session)
			var claimed *httptest.ResponseRecorder
			claim := func() {
				claimed = other.call(t, http.MethodPost, third, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, thirdRole))
			}
			var deletes *atomic.Int32
			if tc.inWindow {
				deletes = beforeRoleDelete(t, rig.deps.registry, privRole, claim)
			}
			answer := rig.call(t, http.MethodPost, infra, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 7, own))
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if !tc.inWindow {
				claim()
			}
			switch {
			case answer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 7 under an INFRA token answered %s, want 200", outcome)
			case claimed == nil:
				t.Fatalf("UNKNOWN: the registration at order 7 (answered %s) sent no delete of %s's claim, so no claim of %s landed before its release", outcome, privRole, thirdRole)
			case claimed.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the claim of %s through the other listener answered %d %s, want 200", thirdRole, claimed.Code, claimed.Body.String())
			case deletes != nil && deletes.Load() == 0:
				t.Fatalf("UNKNOWN: the registration at order 7 (answered %s) sent no delete of %s's claim", outcome, privRole)
			}
			if holder := rig.holder(t, privRole); holder == tc.session {
				t.Fatalf("UNKNOWN: after the registration at order 7 (answered %s) %s is still held by %s: its release did not free it", outcome, privRole, tc.session)
			}
			if entry := leaderEntry(t, rig, tc.session); !slices.Contains(entry.Projects, "THIRD") {
				t.Errorf("after the registration at order 7 answered %s, the session's entry names %v: the claim of %s under an INFRA and THIRD token recorded THIRD, and the entry lost it", outcome, entry.Projects, thirdRole)
			}
			data := routed(t, issueEvent("THIRD", "comment.created", comment("THIRD-1", "private")), agent, "")
			var event contracts.Envelope
			if err := json.Unmarshal(data, &event); err != nil {
				t.Fatalf("UNKNOWN: decode the Dispatch event of THIRD-1: %v", err)
			}
			if _, err := rig.harness.client.JS().Publish(agent, data); err != nil {
				t.Fatalf("UNKNOWN: store a Dispatch event of THIRD-1 on %s: %v", agent, err)
			}
			marker, _ := rig.storeEvent(t, agent)
			if frames := receiveThrough(t, standIn, marker.EventID); !framesCarry(frames, event.EventID) {
				t.Errorf("after the registration at order 7 answered %s and the claim of %s recorded THIRD, a Dispatch event of THIRD-1 on the session's agent subject did not reach it before the marker stored after it (frames %v)", outcome, thirdRole, frameEvents(frames))
			}
		})
	}
}

// On an edge listener serving PRIV and SECOND, a session admitted to PRIV holds SECOND's role
// standing: a registration at order 7 under a PRIV token could not release the claim, which another
// replica claimed again right after that registration's row write. A registration at order 8 under a
// PRIV and SECOND token is held right after its row write, and the claim then ends: the other replica's
// reaper frees it as expired. A message on the session's SECOND agent subject stored then must not be
// withheld and acknowledged while the registration is undecided: SECOND is a project of its token,
// whatever claim admitted it before. After the registration's 200 the message reaches the session.
// Control: the claim stays held, and the message reaches the session while the registration is held.
func TestAProjectAnUndecidedRegistrationsTokenNamesIsHeldWhenTheStandingClaimOnItEnds(t *testing.T) {
	t.Parallel()
	const role, process, privIssues = "SECOND.lead-reviewer", "process-pending-standing", "notifications.dispatch.issue.PRIV.PRIV-1.>"
	for _, tc := range []struct {
		name    string
		session string
		ends    bool
	}{
		{name: "the standing claim ends while the registration is held", session: "ses_pending_standing_ends", ends: true},
		{name: "control: the standing claim stays held", session: "ses_pending_standing_held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, wide := edgeSessionAt6(t, tc.session, nil)
			other := otherEdgeListener(t, rig)
			claimBody := fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, tc.session, role, process)
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", claimBody), http.StatusOK, "the session's claim of "+role)
			first, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil || first.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v (%v), want %s's", role, first, err, tc.session)
			}
			warmSession(t, rig, standIn, tc.session)
			reclaim := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/roles/set", wide, claimBody)
			var again *httptest.ResponseRecorder
			afterRowWrite(t, rig.deps.registry, tc.session, 7, func() {
				again = sendOnRig(other, reclaim)
			})
			narrow := rig.projectsToken(tc.session, "narrow", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 7, privIssues)), http.StatusOK, "the registration at order 7 under a PRIV token")
			if again == nil || again.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: no claim of %s through the other replica landed right after the row write of the registration at order 7 (%v)", role, again)
			}
			standing, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil || standing.HolderSessionID != tc.session || standing.Revision <= first.Revision {
				t.Fatalf("UNKNOWN: after the registration at order 7 %s's claim reads %+v (%v), want %s's above revision %d: the claim does not stand", role, standing, err, tc.session, first.Revision)
			}
			testwait.Eventually(t, fmt.Sprintf("UNKNOWN where it never does: the listener's own copy of the role claims to hold %s's claim of %s at revision %d or later", tc.session, role, standing.Revision), func() bool {
				holder, revision := admissionCopiedClaim(t, rig.deps.registry, role)
				return holder == tc.session && revision >= standing.Revision
			})
			answers := watchRelayAnswers(t, rig, tc.session)
			reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 8, wide, orderedRegistration(t, tc.session, 8, privIssues))
			awaitHold(t, reached, answered, "the registration at order 8 under a PRIV and SECOND token")
			if tc.ends {
				ageRoleClaim(t, other.deps, role, 2*other.deps.sessions.TTL())
				silent := func(string) bool { return false }
				if sweep, err := other.deps.registry.ReapRoleClaims(testwait.Context(t), silent, other.deps.sessions.TTL(), other.deps.sessions.TTL()); err != nil || sweep.Reaped != 1 {
					t.Fatalf("UNKNOWN: the other replica's reap of the role claims = %+v, %v; want %s's claim of %s ended", sweep, err, tc.session, role)
				}
				testwait.Eventually(t, "UNKNOWN where it never does: the listener's own copy of the role claims to name no role held by "+tc.session+" after the reap", func() bool {
					held, err := rig.deps.registry.RolesHeldBy(tc.session)
					return err == nil && len(held) == 0
				})
			}
			second, secondSeq := rig.storeEvent(t, contracts.AgentSubject("SECOND", tc.session))
			if !tc.ends {
				marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
				if frames := receiveThrough(t, standIn, marker.EventID); !framesCarry(frames, second.EventID) {
					t.Errorf("control: while %s's claim stands and the registration at order 8 is held, a message on the session's SECOND agent subject did not reach it before the marker stored after it (frames %v)", role, frameEvents(frames))
				}
				release()
				requireStatus(t, testwait.Receive(t, "the answer of the registration at order 8", answered), http.StatusOK, "the registration at order 8")
				return
			}
			testwait.Eventually(t, fmt.Sprintf("UNKNOWN where none comes: the relay's first answer to the server for the SECOND message %s (stream sequence %d)", second.EventID, secondSeq), func() bool {
				back, acknowledged := answers.of(t, secondSeq)
				return back+acknowledged > 0
			})
			if _, acknowledged := answers.of(t, secondSeq); acknowledged > 0 {
				t.Errorf("while the registration at order 8 under a PRIV and SECOND token was held after its row write and %s's claim had ended, the relay acknowledged the message %s on the session's SECOND agent subject: a frame of a project the undecided registration's token names was withheld for good", role, second.EventID)
			}
			release()
			requireStatus(t, testwait.Receive(t, "the answer of the registration at order 8", answered), http.StatusOK, "the registration at order 8")
			if frames, came := framesThrough(standIn, second.EventID, listenerWaitBound(t)); !came {
				t.Errorf("after the registration at order 8 under a PRIV and SECOND token answered 200, the message %s on the session's SECOND agent subject, stored while it was held, did not reach the session (frames %v)", second.EventID, frameEvents(frames))
			}
		})
	}
}

// On an edge listener serving PRIV and SECOND, a session admitted to PRIV and SECOND claims SECOND's
// role, and a registration at order 7 under a token that names PRIV and SECOND, of which Dispatch
// refused SECOND, cannot release that claim: another replica claims it again right after the
// registration's row write. The claim stands, but the check of the session's current token refuses
// SECOND, so a message on the session's SECOND agent subject must not reach the session before a
// marker stored after it, and a frame of SECOND's role stored on its agent subject must not reach it
// either and must be given back to the server, not acknowledged. Control: the token of the
// registration at order 7 names PRIV alone, refusing nothing, so while the claim stands both reach
// the session.
func TestAStandingClaimsProjectThatTheCurrentCheckRefusesReachesNoSubscriber(t *testing.T) {
	t.Parallel()
	const role, process, privIssues = "SECOND.lead-reviewer", "process-refused-standing", "notifications.dispatch.issue.PRIV.PRIV-1.>"
	for _, tc := range []struct {
		name    string
		session string
		refused bool
	}{
		{name: "the token names SECOND and Dispatch refused it", session: "ses_refused_standing", refused: true},
		{name: "control: the token names PRIV alone", session: "ses_unnamed_standing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, wide := edgeSessionAt6(t, tc.session, nil)
			other := otherEdgeListener(t, rig)
			claimBody := fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, tc.session, role, process)
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", claimBody), http.StatusOK, "the session's claim of "+role)
			first, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil || first.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v (%v), want %s's", role, first, err, tc.session)
			}
			warmSession(t, rig, standIn, tc.session)
			reclaim := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/roles/set", wide, claimBody)
			var again *httptest.ResponseRecorder
			afterRowWrite(t, rig.deps.registry, tc.session, 7, func() {
				again = sendOnRig(other, reclaim)
			})
			current := rig.projectsToken(tc.session, "current", "PRIV")
			if tc.refused {
				answer := sessionAnswer(tc.session, "outside@example.com", rig.caller.JKT())
				answer.Projects, answer.IssuedProjects = []string{"PRIV"}, []string{"PRIV", "SECOND"}
				current = "access-token-of-" + tc.session + "-refused"
				rig.broker.Says(current, answer)
			}
			requireStatus(t, rig.call(t, http.MethodPost, current, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 7, privIssues)), http.StatusOK, "the registration at order 7")
			if again == nil || again.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: no claim of %s through the other replica landed right after the row write of the registration at order 7 (%v)", role, again)
			}
			standing, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil || standing.HolderSessionID != tc.session || standing.Revision <= first.Revision {
				t.Fatalf("UNKNOWN: after the registration at order 7 %s's claim reads %+v (%v), want %s's above revision %d: the claim does not stand", role, standing, err, tc.session, first.Revision)
			}
			testwait.Eventually(t, fmt.Sprintf("UNKNOWN where it never does: the listener's own copy of the role claims to hold %s's claim of %s at revision %d or later", tc.session, role, standing.Revision), func() bool {
				holder, revision := admissionCopiedClaim(t, rig.deps.registry, role)
				return holder == tc.session && revision >= standing.Revision
			})
			answers := watchRelayAnswers(t, rig, tc.session)
			agent := contracts.LegacyAgentSubject(tc.session)
			second, _ := rig.storeEvent(t, contracts.AgentSubject("SECOND", tc.session))
			roleFrame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "refused-standing-role-frame-"+tc.session)
			stored, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, roleFrame))
			if err != nil {
				t.Fatalf("UNKNOWN: store a frame of %s on %s: %v", role, agent, err)
			}
			marker, _ := rig.storeEvent(t, agent)
			frames := receiveThrough(t, standIn, marker.EventID)
			if !tc.refused {
				if !framesCarry(frames, second.EventID) || !framesCarry(frames, roleFrame.EventID) {
					t.Errorf("control: while %s's claim stands under a token naming PRIV alone, the SECOND message %s and the frame %s of the role did not both reach the session before the marker stored after them (frames %v)", role, second.EventID, roleFrame.EventID, frameEvents(frames))
				}
				return
			}
			if framesCarry(frames, second.EventID) {
				t.Errorf("while %s's claim stands and the session's current token names SECOND, which Dispatch refused, the message %s on the session's SECOND agent subject reached it (frames %v): the standing claim outweighed the current check's refusal", role, second.EventID, frameEvents(frames))
			}
			if framesCarry(frames, roleFrame.EventID) {
				t.Errorf("while %s's claim stands and the session's current token names SECOND, which Dispatch refused, the frame %s of the role reached the session (frames %v)", role, roleFrame.EventID, frameEvents(frames))
			}
			testwait.Eventually(t, fmt.Sprintf("UNKNOWN where none comes: the relay's first answer to the server for the frame %s of %s (stream sequence %d)", roleFrame.EventID, role, stored.Sequence), func() bool {
				back, acknowledged := answers.of(t, stored.Sequence)
				return back+acknowledged > 0
			})
			if _, acknowledged := answers.of(t, stored.Sequence); acknowledged > 0 {
				t.Errorf("while %s's claim stands and the session's current token names SECOND, which Dispatch refused, the relay acknowledged the frame %s of the role: a role frame withheld for the refusal was withheld for good, not given back", role, roleFrame.EventID)
			}
		})
	}
}
