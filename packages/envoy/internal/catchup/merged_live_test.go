//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Topics of no project, which every scope sees, for the topic copies of the merged-view cases.
const (
	alphaTopic = "notifications.team.alpha"
	betaTopic  = "notifications.team.beta"
	gammaTopic = "notifications.team.gamma"
)

// viewCase is a merged-view case: a rig with one replica, the context N whose merged view the test
// reads through N's client, and a sibling context X of the same session. X registered first and N
// after it, each seeing catchuptest.CopyProject, so N's cut, the sequence of N's registration
// record, is above 1 and a source before it names a sequence.
type viewCase struct {
	t        *testing.T
	r        *rig
	a        *replica
	n, x     string
	identity string
	cut      uint64
	c        *client
}

// newViewCase starts a merged-view case whose replica runs with config and whose N accepts
// accepted.
func newViewCase(t *testing.T, config replicaConfig, accepted ...string) *viewCase {
	t.Helper()
	v := newSiblingCase(t, config)
	v.registerN(accepted...)
	return v
}

// newSiblingCase starts the rig, replica and X of a merged-view case before N registers, so a test
// can change ENVOY_NOTIFICATIONS before N's registration lands.
func newSiblingCase(t *testing.T, config replicaConfig) *viewCase {
	t.Helper()
	r := newRig(t, rigConfig{})
	v := &viewCase{t: t, r: r, a: r.start("a", 0, config), n: catchuptest.ContextID(t, rigSession, catchuptest.CopyProject), x: newContext(), identity: r.writer.MailboxIdentity()}
	r.writer.ContextRecord(v.registration(v.x))
	return v
}

// registerN stores N's registration accepting accepted, whose sequence is N's cut, and connects N.
func (v *viewCase) registerN(accepted ...string) {
	v.t.Helper()
	v.cut = v.r.writer.ContextRecord(v.registration(v.n, accepted...))
	v.c = v.r.client(1, v.n)
}

// registration is a registration record of the rig session's context ctx that sees
// catchuptest.CopyProject and accepts topics, with the pair a registration keeps: ENVOY_MAILBOXES'
// identity and tail, and the time now.
func (v *viewCase) registration(ctx string, topics ...string) listenerwire.CatchupContextRecord {
	v.t.Helper()
	return listenerwire.CatchupContextRecord{
		SessionID:       rigSession,
		ContextID:       ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           native.ProjectScopePerson,
		Projects:        []string{catchuptest.CopyProject},
		Topics:          append([]string{}, topics...),
		MailboxStreamID: v.identity,
		TailSeq:         v.r.writer.MailboxTail(),
		TailAt:          time.Now(),
	}
}

// change is a record of kind, a follow, an unfollow or a retirement, of ctx under its registration
// at registrationSeq, whose current topic set is topics.
func (v *viewCase) change(ctx string, kind listenerwire.CatchupContextRecordKind, registrationSeq uint64, topics ...string) listenerwire.CatchupContextRecord {
	v.t.Helper()
	record := v.registration(ctx, topics...)
	record.Kind, record.RegistrationSeq = kind, &registrationSeq
	return record
}

// copyIn stores c in the mailbox of the rig session's context ctx.
func (v *viewCase) copyIn(ctx string, c catchuptest.SessionCopy) uint64 {
	v.t.Helper()
	c.SessionID, c.ContextID = rigSession, ctx
	return v.r.writer.SessionCopy(c)
}

// own stores a direct copy of the session in N's own mailbox.
func (v *viewCase) own() uint64 {
	v.t.Helper()
	return v.copyIn(v.n, catchuptest.SessionCopy{SourceSeq: v.cut + 1})
}

// direct stores in ctx's mailbox a direct copy of the session, of a source after N's cut, stamped
// for ctx alone.
func (v *viewCase) direct(ctx string) uint64 {
	v.t.Helper()
	return v.copyIn(ctx, catchuptest.SessionCopy{SourceSeq: v.cut + 1})
}

// topic stores in ctx's mailbox a copy of topic of a source at sourceSeq, stamped for ctx and for
// each of stamped.
func (v *viewCase) topic(ctx, topic string, sourceSeq uint64, stamped ...string) uint64 {
	v.t.Helper()
	return v.copyIn(ctx, catchuptest.SessionCopy{OriginSubject: topic, SourceSeq: sourceSeq, SessionContexts: append([]string{ctx}, stamped...)})
}

// excluded stores in X's mailbox a copy N's view excludes: a copy of a topic of a source after N's
// cut, stamped for X alone.
func (v *viewCase) excluded() uint64 {
	v.t.Helper()
	return v.topic(v.x, betaTopic, v.cut+1)
}

// read reads N's merged view from readSeq under a fresh request id, and returns the answer's result
// and the frames that came before it.
func (v *viewCase) read(readSeq uint64) (listenerwire.CatchupFramesResult, []native.Frame) {
	v.t.Helper()
	id := newRequestID()
	v.r.idle(v.n)
	v.c.send(merged(id, v.identity, readSeq))
	answer, at := v.c.answerOf(id)
	result := resultOf(v.t, "a merged read", id, answer)
	var frames []native.Frame
	for _, f := range v.c.framesOf(id, at) {
		frames = append(frames, f.frame)
	}
	return result, frames
}

// catchUp catches N's merged view up from readSeq as the library does (client.catchUpMerged).
func (v *viewCase) catchUp(readSeq uint64) caughtUp {
	v.t.Helper()
	v.r.idle(v.n)
	return v.c.catchUpMerged(v.identity, readSeq)
}

// refusal sends a merged read from 0 of the rig session's context ctx through its client c, and
// returns the refusal it is answered, failing the test on a result.
func (v *viewCase) refusal(ctx string, c *client) *listenerwire.CatchupRefusal {
	v.t.Helper()
	id := newRequestID()
	v.r.idle(ctx)
	c.send(merged(id, v.identity, 0))
	answer, _ := c.answerOf(id)
	if answer.RequestID != id || answer.Refusal == nil {
		v.t.Fatalf("the merged read %s was answered %+v, want a refusal", id, answer)
	}
	return answer.Refusal
}

// A merged read names the mailbox stream identity and read_seq, and reads every session mailbox of
// its session through one reader to one captured tail: its frames are N's own copies and the
// other mailboxes' copies of its view up to the tail it captured, and none stored after the
// capture; every reader the replica makes is filtered on all of the session's mailboxes, never on
// one; the answer names the captured tail; the reader is deleted once the read ends; and the next
// read takes the copies stored after the capture.
func TestAMergedReadUsesOneReaderToOneTail(t *testing.T) {
	id := newRequestID()
	captured := make(chan uint64, 1)
	written := make(chan struct{})
	var once sync.Once
	v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{Captured: func(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64) {
		if request.Request.RequestID != id {
			return
		}
		once.Do(func() {
			captured <- tail
			select {
			case <-written:
			case <-ctx.Done():
			}
		})
	}}})
	third := newContext()
	want := []uint64{v.own(), v.direct(v.x), v.direct(third), v.own()}
	v.c.send(merged(id, v.identity, 0))
	tail := testwait.Receive(t, "the merged read's capture", captured)
	later := []uint64{v.direct(v.x), v.own()}
	close(written)
	answer, at := v.c.answerOf(id)
	result := resultOf(t, "the merged read", id, answer)
	var sent []native.Frame
	for _, f := range v.c.framesOf(id, at) {
		sent = append(sent, f.frame)
	}
	if got := sequences(sent); !slices.Equal(got, want) {
		t.Errorf("the merged read sent the frames %v, want the copies of its view to its captured tail %v and not the later copies %v", got, want, later)
	}
	if result.TailSeq != tail || result.BoundEnded || result.LastFrameSeq != want[len(want)-1] || result.MailboxStreamID != v.identity {
		t.Errorf("the answer names tail %d, bound ended %v, last frame %d and identity %q; want the captured tail %d, no bound, the last copy %d and %q",
			result.TailSeq, result.BoundEnded, result.LastFrameSeq, result.MailboxStreamID, tail, want[len(want)-1], v.identity)
	}
	session := native.SessionMailboxPrefix + rigSession + ".*"
	creates := 0
	for _, subject := range v.a.subjects(t) {
		if !strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+native.MailboxStream+".") {
			continue
		}
		creates++
		if !strings.HasSuffix(subject, "."+session) {
			t.Errorf("the replica made the reader %s, want one reader of every mailbox of the session, filtered on %s", subject, session)
		}
	}
	if creates == 0 {
		t.Errorf("the replica made no reader of %s", native.MailboxStream)
	}
	if readers := v.r.readers(); len(readers) != 0 {
		t.Errorf("ENVOY_MAILBOXES still holds the consumers %v once the answer came, want the reader deleted", readers)
	}
	if next := v.catchUp(result.TailSeq); !slices.Equal(next.handled, later) {
		t.Errorf("the next merged read handled %v, want the copies stored after the capture %v", next.handled, later)
	}
}

// Another mailbox's floor is its mailbox_seq only while its position names the current mailbox
// stream identity: under an old identity it counts as 0, so X's copies at and below the
// mailbox_seq its position names are in N's view.
func TestAFloorUnderAnOldStreamIdentityCountsAsZero(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	handled := []uint64{v.direct(v.x), v.direct(v.x)}
	v.r.writer.Position(rigSession, v.x, native.NativePosition{MailboxStreamID: "old-identity", MailboxSeq: handled[1]})
	if got := v.catchUp(0); !slices.Equal(got.handled, handled) {
		t.Errorf("N's merged view handled %v, want X's copies %v, which a floor under an old identity does not exclude", got.handled, handled)
	}
}

// Under the current identity another mailbox's floor is its mailbox_seq: X's copy at the floor,
// which X handled, is excluded and accounted for, and its copy above it is in N's view.
func TestAFloorUnderTheCurrentIdentityExcludesHandledCopies(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	handled := v.direct(v.x)
	unhandled := v.direct(v.x)
	v.r.writer.Position(rigSession, v.x, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: handled})
	own := v.own()
	got := v.catchUp(0)
	if want := []uint64{unhandled, own}; !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want %v: X's copy %d is at X's floor", got.handled, want, handled)
	}
	if got.cursor < own {
		t.Errorf("N's read_seq ended at %d, want the read's tail, at or above %d", got.cursor, own)
	}
}

// N's scope decides every copy of another mailbox: a direct copy of the session, a copy of an
// accepted topic from before N's cut and a copy stamped for N are each excluded when N's scope does
// not see their origin project, and in the view when it does.
func TestACopyOutsideTheScopeIsExcluded(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, "notifications.dispatch.issue.>")
	before, after := v.cut-1, v.cut+1
	var want []uint64
	v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject("OTHER", rigSession), SourceSeq: after})
	want = append(want, v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject(catchuptest.CopyProject, rigSession), SourceSeq: after}))
	v.topic(v.x, "notifications.dispatch.issue.OTHER.OTHER-7.updated", before)
	want = append(want, v.topic(v.x, "notifications.dispatch.issue.INFRA.INFRA-7.updated", before))
	v.topic(v.x, "notifications.dispatch.issue.OTHER.OTHER-8.updated", after, v.n)
	want = append(want, v.topic(v.x, "notifications.dispatch.issue.INFRA.INFRA-8.updated", after, v.n))
	if got := v.catchUp(0); !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want only the copies of a project its scope sees %v", got.handled, want)
	}
}

// The shared ScopePermits vectors, packages/contracts/fixtures/envoy-native/scope-permits.json,
// which the contracts' predicate and its TypeScript twin are held to, run through catch-up's own
// call: the one scope decision the merged view, the stored read and the oldest-owed age each make
// (catchup.ScopePermits). It agrees with every vector: named, person and consented scopes with
// listed projects and with none, a public scope with a public, a private and an unknown visibility,
// and the none, results, approve-only and read-only cases, each of which permits nothing, project-
// less mail included.
func TestCatchupScopeDecisionsAgreeWithTheSharedVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "envoy-native", "scope-permits.json"))
	if err != nil {
		t.Fatalf("read the shared scope predicate vectors: %v", err)
	}
	var vectors struct {
		Copies []struct {
			Name             string   `json:"name"`
			Scope            string   `json:"scope"`
			ReadOnly         bool     `json:"read_only"`
			ApproveOnly      bool     `json:"approve_only"`
			Projects         []string `json:"projects"`
			OriginProject    string   `json:"origin_project"`
			OriginSubject    string   `json:"origin_subject"`
			OriginVisibility string   `json:"origin_visibility"`
			Permitted        bool     `json:"permitted"`
		} `json:"copies"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the shared scope predicate vectors: %v", err)
	}
	// A read that finds a handful of rows, or none, would pass while covering nothing: the
	// vectors held 79 rows when this was written.
	if len(vectors.Copies) < 79 {
		t.Fatalf("the shared scope predicate vectors hold %d rows, want at least 79", len(vectors.Copies))
	}
	visibilities := map[string]native.ProjectVisibility{
		"public":  native.ProjectVisibilityPublic,
		"private": native.ProjectVisibilityPrivate,
		"unknown": native.ProjectVisibilityUnknown,
	}
	// Each case the check names that permits nothing has a vector of project-less mail.
	nothing := map[string]bool{"none": false, "results": false, "approve_only": false, "read_only": false}
	for _, vector := range vectors.Copies {
		visibility, ok := visibilities[vector.OriginVisibility]
		if !ok {
			t.Fatalf("the vector %q names the visibility %q, which is none of public, private and unknown", vector.Name, vector.OriginVisibility)
		}
		if got := catchup.ScopePermits(vector.Scope, vector.ReadOnly, vector.ApproveOnly, vector.Projects, vector.OriginProject, vector.OriginSubject, visibility); got != vector.Permitted {
			t.Errorf("catch-up's scope decision of the vector %q permits %t, want %t", vector.Name, got, vector.Permitted)
		}
		if vector.OriginProject != "" || vector.Permitted {
			continue
		}
		switch {
		case vector.ApproveOnly:
			nothing["approve_only"] = true
		case vector.ReadOnly:
			nothing["read_only"] = true
		case vector.Scope == native.ProjectScopeNone, vector.Scope == native.ProjectScopeResults:
			nothing[vector.Scope] = true
		}
	}
	for name, held := range nothing {
		if !held {
			t.Errorf("the shared vectors hold no row of project-less mail for the %s case", name)
		}
	}
}

// The projects of the visibility cases: A, which N's public scope lists, and C, D, E, F and G, which
// it does not.
const (
	visibilityListed  = "PROJA"
	visibilityFresh   = "PROJC"
	visibilityPrivate = "PROJD"
	visibilityUnread  = "PROJE"
	visibilityStale   = "PROJF"
	visibilityFailed  = "PROJG"
)

// A public-scope context N listing project A sees, in a sibling mailbox of its session, the direct
// copies of A and of the public projects whose visibility is fresh, and the project-less copy. Each
// other project's visibility is the one the newest pass record that names it as read names, fresh
// when that record was stored at most the window before the newest message of ENVOY_NOTIFICATIONS,
// both the stream's own stored times; the replica's window is set to what the test-written records
// hold, since only waiting moves a stored time. The newest pass names C public, stored exactly the
// window before the newest message; D private; E as read with no visibility, as when the writer's
// read of E's project record failed; and F failed, naming as F's last success an earlier pass, which
// names F public and was stored a second more than the window before the newest message. N's view
// holds the A, C and project-less copies, and none of the D, E and F copies. In a second run C's
// pass record is the newest message of ENVOY_NOTIFICATIONS, and the read runs 61 seconds of the
// service's clock after it, past the window and the 60 seconds alike: the C copy stays in the view.
func TestOriginVisibilityIsFreshAgainstTheNewestStoredMessage(t *testing.T) {
	r := newRig(t, rigConfig{})
	identity := r.writer.MailboxIdentity()
	n, x := r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed).ctx, newContext()
	r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       rigSession,
		ContextID:       n,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           native.ProjectScopePublic,
		Projects:        []string{visibilityListed},
		Topics:          []string{},
		MailboxStreamID: identity,
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	direct := func(project string) uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: x, OriginSubject: contracts.AgentSubject(project, rigSession)})
	}
	listed := direct(visibilityListed)
	fresh := direct(visibilityFresh)
	private := direct(visibilityPrivate)
	unread := direct(visibilityUnread)
	stale := direct(visibilityStale)
	projectless := direct(contracts.NoProject)

	read := func(project string, visibility native.ProjectVisibility) listenerwire.CatchupPassProject {
		return listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded, Visibility: visibility}
	}
	storedAt := func(seq uint64) time.Time {
		t.Helper()
		stream, err := r.js.Stream(testwait.Context(t), bus.Stream)
		if err != nil {
			t.Fatalf("read %s: %v", bus.Stream, err)
		}
		msg, err := stream.GetMsg(testwait.Context(t), seq)
		if err != nil {
			t.Fatalf("read the message at %d of %s: %v", seq, bus.Stream, err)
		}
		return msg.Time
	}
	earlier := r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		read(visibilityFresh, native.ProjectVisibilityPublic),
		read(visibilityPrivate, native.ProjectVisibilityPrivate),
		read(visibilityUnread, native.ProjectVisibilityUnknown),
		read(visibilityStale, native.ProjectVisibilityPublic),
	}})
	testwait.Span(t, time.Second, "a pass record's stored time is ENVOY_NOTIFICATIONS' own clock, which only waiting moves: F's last success must be stored a second before the newest pass")
	newestPass := r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		read(visibilityFresh, native.ProjectVisibilityPublic),
		read(visibilityPrivate, native.ProjectVisibilityPrivate),
		read(visibilityUnread, native.ProjectVisibilityUnknown),
		{Project: visibilityStale, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &earlier},
	}})
	newest := storedAt(r.writer.Notification("notifications.team.visibility", []byte(`{"newest":1}`)))
	window := newest.Sub(storedAt(newestPass))
	if window <= 0 {
		t.Fatalf("the newest message was stored %s after the newest pass, want a later time, which the window is", window)
	}
	if staleBy := newest.Sub(storedAt(earlier)); staleBy <= window {
		t.Fatalf("F's last success was stored %s before the newest message, want more than the window %s", staleBy, window)
	}

	clock := &testClock{}
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{VisibilityFreshness: window}, now: clock.now})
	c := r.client(1, n)
	want := []uint64{listed, fresh, projectless}
	r.idle(n)
	if got := c.catchUpMerged(identity, 0).handled; !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want the copies of A, of fresh public C and of no project %v; not the copies of private D %d, of E with no visibility %d nor of stale F %d",
			got, want, private, unread, stale)
	}

	again := r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{read(visibilityFresh, native.ProjectVisibilityPublic)}})
	clock.set(storedAt(again).Add(61 * time.Second))
	r.idle(n)
	if got := c.catchUpMerged(identity, 0).handled; !slices.Equal(got, want) {
		t.Errorf("with C's pass record the newest message and the read 61 seconds of the service's clock after it, N's merged view handled %v, want still %v", got, want)
	}
}

// A failed visibility read leaves the project's visibility unknown, whatever an older pass record
// names: the newest pass names G's read failed, with an earlier pass as G's last success, which names
// G public and was stored well within the 60 seconds before the newest message. A public-scope
// context N that does not list G sees no copy of G. In a second run a newer pass names G public, and
// the same copy enters N's view.
func TestAFailedVisibilityReadTakesNoOlderPassRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	identity := r.writer.MailboxIdentity()
	n, x := r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed).ctx, newContext()
	r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       rigSession,
		ContextID:       n,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           native.ProjectScopePublic,
		Projects:        []string{visibilityListed},
		Topics:          []string{},
		MailboxStreamID: identity,
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	direct := func(project string) uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: x, OriginSubject: contracts.AgentSubject(project, rigSession)})
	}
	listed := direct(visibilityListed)
	failed := direct(visibilityFailed)
	public := listenerwire.CatchupPassProject{Project: visibilityFailed, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPublic}
	earlier := r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{public}})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: visibilityFailed, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &earlier},
	}})
	r.writer.Notification("notifications.team.visibility", []byte(`{"newest":1}`))

	r.start("a", 0, replicaConfig{})
	c := r.client(1, n)
	r.idle(n)
	if got := c.catchUpMerged(identity, 0).handled; !slices.Equal(got, []uint64{listed}) {
		t.Errorf("N's merged view handled %v, want the copy of A %d alone, not the copy of G %d, whose newest visibility read failed", got, listed, failed)
	}

	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{public}})
	r.writer.Notification("notifications.team.visibility", []byte(`{"newest":2}`))
	r.idle(n)
	if got := c.catchUpMerged(identity, 0).handled; !slices.Equal(got, []uint64{listed, failed}) {
		t.Errorf("with a newer pass naming G public, N's merged view handled %v, want the copies of A and G %v", got, []uint64{listed, failed})
	}
}

// A copy of a topic from before N's cut, stamped for another context alone, is in N's view only
// when its topic is in the topic set N's registration in force accepted: one outside that set is
// excluded.
func TestATopicCopyBeforeTheCutIsExcluded(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	accepted := v.topic(v.x, alphaTopic, v.cut-1)
	outside := v.topic(v.x, betaTopic, v.cut-1)
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted}) {
		t.Errorf("N's merged view handled %v, want the copy of its accepted topic %d alone, not the copy of a topic outside its accepted set %d", got.handled, accepted, outside)
	}
}

// A copy of another mailbox is in N's view by its Envoy-Session-Contexts stamp, from before and from
// after N's newest cut, whatever its topic; and, of three sibling copies of topics whose floor and
// scope N passes, one from after the cut with no stamp for N and a topic N follows now but did not
// follow at the source's position, and one from after the cut stamped for another context alone,
// are excluded, while one from before the cut of a topic N's registration accepted, stamped for
// another context alone, is in the view.
func TestATopicCopyInsideAndOutsideItsIntervals(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, alphaTopic, betaTopic))
	other := newContext()
	stampedBefore := v.topic(v.x, gammaTopic, v.cut-1, v.n)
	followedLater := v.topic(v.x, betaTopic, v.cut+1)
	stampedAfter := v.topic(v.x, gammaTopic, v.cut+1, v.n)
	stampedOtherAfter := v.topic(v.x, alphaTopic, v.cut+1, other)
	stampedOtherBefore := v.topic(v.x, alphaTopic, v.cut-1, other)
	got := v.catchUp(0)
	if want := []uint64{stampedBefore, stampedAfter, stampedOtherBefore}; !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want the copies stamped for N before and after its cut and the copy of its accepted topic from before its cut %v; not the copy of a topic N follows only now %d nor the copy stamped for another context from after the cut %d",
			got.handled, want, followedLater, stampedOtherAfter)
	}
}

// A later follow or unfollow changes no pre-registration copy's place in N's view: after N unfollows
// a topic its registration accepted, the copy of it from before the cut stays, and after N follows
// a topic, the copy of it from before the cut stays out. A copy stamped for N stays in the view
// after N registers again without its topic, while a copy that only the earlier registration's
// accepted set admitted leaves it with that registration.
func TestALaterFollowChangeMovesNoPreRegistrationCopy(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic, gammaTopic)
	accepted := v.topic(v.x, alphaTopic, v.cut-1)
	notAccepted := v.topic(v.x, betaTopic, v.cut-1)
	stamped := v.topic(v.x, gammaTopic, v.cut+1, v.n)
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted, stamped}) {
		t.Fatalf("before any follow change, N's merged view handled %v, want %v", got.handled, []uint64{accepted, stamped})
	}
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextUnfollow, v.cut, gammaTopic))
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, betaTopic, gammaTopic))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted, stamped}) {
		t.Errorf("after N unfollowed %s and followed %s, its merged view handled %v, want still %v and not the copy of the newly followed topic %d",
			alphaTopic, betaTopic, got.handled, []uint64{accepted, stamped}, notAccepted)
	}
	v.r.writer.ContextRecord(v.registration(v.n))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{stamped}) {
		t.Errorf("after N registered again without %s, its merged view handled %v, want the copy stamped for N %d alone", gammaTopic, got.handled, stamped)
	}
}

// After a restore of ENVOY_NOTIFICATIONS, recorded by a test-written recovery record that names the
// previous identity and restored_through, N registers under the new identity. Unstamped sibling
// copies of N's accepted topic compare with N's cut only along that record: the copy of a source at
// restored_through under the previous identity is before the cut and in N's view, while the planted
// copy of a source above restored_through under the previous identity, below the cut by number, and
// a copy under an identity no restore names, of source sequence 1, are excluded. A copy under the
// new identity below the cut compares by number as before.
func TestAPreCutCopyUnderThePreviousIdentityComparesThroughItsRestore(t *testing.T) {
	v := newSiblingCase(t, replicaConfig{})
	previous := v.r.writer.NotificationsIdentity()
	restoredThrough := v.r.writer.Notification(alphaTopic, []byte(`{"source":"restored"}`))
	v.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       "notifications-restore",
		PreviousStreamID: previous,
		StreamID:         "notifications-after-restore",
		RestoredThrough:  restoredThrough,
	})
	// Writers resume after the restore, so the next source takes the sequence above
	// restored_through, which a source the restore lost under the previous identity held too.
	v.r.writer.Notification(alphaTopic, []byte(`{"source":"after the restore"}`))
	v.registerN(alphaTopic)
	if v.cut <= restoredThrough+1 {
		t.Fatalf("N's cut %d is not above the sequence %d after restored_through, so no planted copy lies below the cut", v.cut, restoredThrough+1)
	}
	planted := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: alphaTopic, SourceStreamID: previous, SourceSeq: restoredThrough + 1})
	unrelated := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: alphaTopic, SourceStreamID: "an-identity-no-restore-names", SourceSeq: 1})
	kept := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: alphaTopic, SourceStreamID: previous, SourceSeq: restoredThrough})
	current := v.topic(v.x, alphaTopic, v.cut-1)
	if got, want := v.catchUp(0).handled, []uint64{kept, current}; !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want %v: the kept copy at restored_through under the previous identity and the copy under the new identity below the cut; not the planted copy above restored_through under the previous identity %d nor the copy under an identity no restore names %d",
			got, want, planted, unrelated)
	}
}

// N's cut counts in the ENVOY_NOTIFICATIONS identity its registration_stream names, found by
// walking the recorded restores back from the stream's identity now. After a restore gives the
// stream a new identity, a sibling copy of N's accepted topic below the cut under the identity N
// registered under stays in N's view, and one under the new identity, below the cut by number, is
// excluded: no recorded restore leads from it back to N's identity. Once N registers again under a
// registration_stream of an identity no restore on that walk names, neither copy is before the cut.
func TestTheCutCountsInTheIdentityItsRegistrationStreamNames(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	landed := v.r.writer.NotificationsIdentity()
	v.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       "notifications-restore",
		PreviousStreamID: landed,
		StreamID:         "notifications-after-restore",
		RestoredThrough:  v.cut,
	})
	underLanded := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: alphaTopic, SourceStreamID: landed, SourceSeq: v.cut - 1})
	underNew := v.topic(v.x, alphaTopic, v.cut-1)
	if got, want := v.catchUp(0).handled, []uint64{underLanded}; !slices.Equal(got, want) {
		t.Errorf("after the restore, N's merged view handled %v, want the copy under the identity N registered under %v, not the copy under the new identity %d", got, want, underNew)
	}
	unnamed, err := native.RegistrationStream("an-identity-no-restore-names")
	if err != nil {
		t.Fatalf("the registration_stream of an unnamed identity: %v", err)
	}
	again := v.registration(v.n, alphaTopic)
	again.RegistrationStream = unnamed
	v.r.writer.ContextRecord(again)
	if got := v.catchUp(0).handled; len(got) != 0 {
		t.Errorf("under a registration_stream no recorded identity has, N's merged view handled %v, want neither the copy %d nor the copy %d before its cut", got, underLanded, underNew)
	}
}

// A merged read whose view needs ENVOY_NOTIFICATIONS' chain of restores and cannot take it is
// answered unavailable with its retry, with no copy admitted or passed over: here the stream holds a
// recovery record while its identity is one native.ValidStreamID refuses, so the chain's decoder
// refuses it. Direct mail needs no chain, so a view of direct mail alone reads as before.
func TestARefusedRecoveryChainAnswersAPreCutReadUnavailable(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	landed := v.r.writer.NotificationsIdentity()
	direct := v.direct(v.x)
	v.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       "notifications-restore",
		PreviousStreamID: landed,
		StreamID:         "notifications-after-restore",
		RestoredThrough:  v.cut,
	})
	v.r.writer.SetNotificationsIdentity(strings.Repeat("i", native.StreamIDMaxBytes+1))
	if got := v.catchUp(0).handled; !slices.Equal(got, []uint64{direct}) {
		t.Fatalf("with the chain refused, N's merged view of direct mail alone handled %v, want %v", got, []uint64{direct})
	}
	v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: alphaTopic, SourceStreamID: landed, SourceSeq: v.cut - 1})
	refusal := v.refusal(v.n, v.c)
	if refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("a merged read whose pre-cut candidate needs the refused chain was refused %+v, want unavailable with its retry", *refusal)
	}
}

// Direct mail of the session in another mailbox is in N's view whatever N follows: a copy of the
// session's agent subject under a project, and one in the old form that names no project, in X's
// mailbox and in the mailbox of a context that holds no record.
func TestDirectMailIsInTheView(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	third := newContext()
	want := []uint64{
		v.direct(v.x),
		v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.LegacyAgentSubject(rigSession), SourceSeq: v.cut + 1}),
		v.direct(third),
		v.own(),
	}
	if got := v.catchUp(0); !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want the direct mail of every mailbox of the session %v", got.handled, want)
	}
}

// The merged view's copies come in mailbox stream order across the session's mailboxes, N's own and
// two others, each frame chaining from the one before it.
func TestMergedCopiesComeInMailboxStreamOrder(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	third := newContext()
	want := []uint64{
		v.own(),
		v.direct(v.x),
		v.direct(third),
		v.own(),
		v.topic(v.x, alphaTopic, v.cut-1),
		v.topic(third, gammaTopic, v.cut+1, v.n),
		v.direct(v.x),
	}
	result, frames := v.read(0)
	if got := sequences(frames); !slices.Equal(got, want) || result.BoundEnded {
		t.Errorf("the merged read sent %v (bound ended %v), want the view's copies in stream order %v", got, result.BoundEnded, want)
	}
	last := uint64(0)
	for _, frame := range frames {
		if frame.LastSequence != last {
			t.Errorf("the frame of %d names the predecessor %d, want the frame before it, %d", frame.Sequence, frame.LastSequence, last)
		}
		last = frame.Sequence
	}
}

// An excluded copy before a returned one is accounted for: the read passes it, returns the eligible
// copy after it with the start cursor as its chain predecessor, and reaches its tail, so the cursor
// moves past both and past an excluded copy after them, and the next read from it returns nothing.
func TestAnExcludedCopyBeforeAReturnedOneIsAccountedFor(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	before := v.excluded()
	returned := v.direct(v.x)
	trailing := v.excluded()
	result, frames := v.read(0)
	if got := sequences(frames); !slices.Equal(got, []uint64{returned}) {
		t.Fatalf("the merged read sent %v, want the eligible copy %d alone after passing the excluded copy %d", got, returned, before)
	}
	if frames[0].LastSequence != 0 {
		t.Errorf("the frame of %d names the predecessor %d, want the start cursor 0", returned, frames[0].LastSequence)
	}
	if result.BoundEnded || result.LastFrameSeq != returned || result.TailSeq < trailing {
		t.Errorf("the answer names bound ended %v, last frame %d and tail %d; want a read that reached its tail, at or above the excluded copy %d, with the last frame %d",
			result.BoundEnded, result.LastFrameSeq, result.TailSeq, trailing, returned)
	}
	next, frames := v.read(result.TailSeq)
	if len(frames) != 0 || next.BoundEnded {
		t.Errorf("the read from the tail %d sent %v (bound ended %v), want nothing: every copy up to it is returned or accounted for", result.TailSeq, sequences(frames), next.BoundEnded)
	}
}

// An interval of excluded copies alone, of another mailbox's topics outside N's view, outside N's
// scope and at another mailbox's floor, reaches its captured tail with no data returned: the answer
// names that tail and the start cursor as its last frame, and does not say it ended before the tail.
func TestAnAllExcludedIntervalReachesItsTailWithNoData(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	cursor := v.own()
	handled := v.direct(v.x)
	v.r.writer.Position(rigSession, v.x, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: handled})
	v.excluded()
	v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject("OTHER", rigSession), SourceSeq: v.cut + 1})
	last := v.excluded()
	result, frames := v.read(cursor)
	if len(frames) != 0 {
		t.Errorf("the merged read sent %v, want no data from an interval of excluded copies", sequences(frames))
	}
	if result.BoundEnded || result.TailSeq != last || result.LastFrameSeq != cursor {
		t.Errorf("the answer names bound ended %v, tail %d and last frame %d; want the captured tail %d reached, with the start cursor %d as the last frame",
			result.BoundEnded, result.TailSeq, result.LastFrameSeq, last, cursor)
	}
}

// A page ends on its byte budget before the eligible copy whose frame would carry it past the
// budget: the answer names the last frame sent and says the read ended before its tail, so the
// cursor stays before the held copy, and the continuation from that frame returns it.
func TestAByteLimitedEligibleCopyRemainsForTheContinuation(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	budget, err := native.StoredReadPageBudgetBytes(v.r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	// Two such bodies and their headers fit the budget, and three do not.
	body := []byte(strings.Repeat("b", int(budget*2/5)))
	first := v.copyIn(v.n, catchuptest.SessionCopy{SourceSeq: v.cut + 1, Data: body})
	second := v.copyIn(v.x, catchuptest.SessionCopy{SourceSeq: v.cut + 1, Data: body})
	v.excluded()
	held := v.copyIn(v.x, catchuptest.SessionCopy{SourceSeq: v.cut + 1, Data: body})
	result, frames := v.read(0)
	if got := sequences(frames); !slices.Equal(got, []uint64{first, second}) {
		t.Errorf("the first page sent %v, want the copies its byte budget of %d bytes holds, %v", got, budget, []uint64{first, second})
	}
	if !result.BoundEnded || result.LastFrameSeq != second {
		t.Fatalf("the first page's answer names bound ended %v and last frame %d, want a read that ended before its tail at its last frame %d, so the cursor stays before the held copy %d",
			result.BoundEnded, result.LastFrameSeq, second, held)
	}
	next, frames := v.read(result.LastFrameSeq)
	if got := sequences(frames); !slices.Equal(got, []uint64{held}) || next.BoundEnded {
		t.Errorf("the continuation from %d sent %v (bound ended %v), want the held copy %d", result.LastFrameSeq, got, next.BoundEnded, held)
	}
}

// When ENVOY_MAILBOXES is replicated and the read's R1 reader consumer is placed on a follower
// whose copy has not yet applied the held copy the leader already acknowledged and captured as
// tail, the first page still hits the byte budget at that held copy instead of reporting its tail
// reached early, and a continuation whose reader also lands on that lagging follower still returns
// the held copy.
func TestAByteLimitedEligibleCopyRemainsWhenTheReaderLandsOnALaggingFollower(t *testing.T) {
	answerSeed, answerPub := testnats.User(t)
	storeSeed, storePub := testnats.User(t)
	writerSeed, writerPub := testnats.User(t)
	auth := fmt.Sprintf("authorization {\n  users: [\n    { nkey: %q }\n    { nkey: %q }\n    { nkey: %q }\n    { user: \"open\" }\n  ]\n}\nno_auth_user: \"open\"\n",
		answerPub, storePub, writerPub)
	cluster := testnats.StartClusterConfig(t, 3, auth)
	admin := cluster.JetStream(t)
	cc := &testnats.CatchupCluster{
		Cluster:  cluster,
		Answerer: testnats.CatchupUser{Seed: answerSeed, Public: answerPub},
		Storage:  testnats.CatchupUser{Seed: storeSeed, Public: storePub},
		Operator: testnats.CatchupUser{Seed: writerSeed, Public: writerPub},
		Writer:   testnats.CatchupUser{Seed: writerSeed, Public: writerPub},
	}
	// The stores are made as catchuptest.Create makes them, in the global account that
	// HoldMemberBehind reads, which Create's wait for the store account cannot name.
	for _, store := range catchuptest.Stores() {
		if store.Stream != nil && store.Stream.Name == native.MailboxStream {
			store.Stream.AllowDirect = true
		}
		cfg := store.Config()
		testwait.Eventually(t, "the meta leader to place "+cfg.Name, func() bool {
			cluster.AwaitStatistics(t)
			_, err := admin.AddStream(&cfg, natsgo.Context(testnats.Context(t)))
			var refusal *natsgo.APIError
			if errors.As(err, &refusal) && refusal.ErrorCode == 10005 && strings.Contains(refusal.Description, "peer offline") {
				return false
			}
			if err != nil {
				t.Fatalf("make %s: %v", cfg.Name, err)
			}
			return true
		})
		cluster.AwaitStreamApplied(t, "$G", cfg.Name)
		for _, consumer := range store.Consumers {
			durable := consumer.Config
			if _, err := admin.AddConsumer(cfg.Name, &durable, natsgo.Context(testnats.Context(t))); err != nil {
				t.Fatalf("make the durable %s of %s: %v", durable.Durable, cfg.Name, err)
			}
		}
		if cfg.Name == catchuptest.ContextRecordsStream {
			catchuptest.AttachHeadSource(t, cc, 1, 1)
		}
	}

	var (
		hostMu      sync.Mutex
		createReply = map[string]bool{}
		readerHosts []string
	)
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), testnats.WithOperationRecorder(func(op testnats.ProxyOperation) {
		switch {
		case op.Direction == testnats.FromClient && (op.Verb == "PUB" || op.Verb == "HPUB") &&
			strings.HasPrefix(op.Subject, "$JS.API.CONSUMER.CREATE."+native.MailboxStream+".") && op.Reply != "":
			hostMu.Lock()
			createReply[op.Reply] = true
			hostMu.Unlock()
		case op.Direction == testnats.FromServer && (op.Verb == "MSG" || op.Verb == "HMSG"):
			hostMu.Lock()
			matched := createReply[op.Subject]
			if matched {
				delete(createReply, op.Subject)
			}
			hostMu.Unlock()
			if !matched {
				return
			}
			var answer struct {
				Cluster *struct {
					Leader string `json:"leader"`
				} `json:"cluster"`
			}
			if err := json.Unmarshal(op.Payload, &answer); err == nil && answer.Cluster != nil && answer.Cluster.Leader != "" {
				hostMu.Lock()
				readerHosts = append(readerHosts, answer.Cluster.Leader)
				hostMu.Unlock()
			}
		}
	}))
	takeHost := func() string {
		hostMu.Lock()
		defer hostMu.Unlock()
		if len(readerHosts) == 0 {
			return ""
		}
		last := readerHosts[len(readerHosts)-1]
		readerHosts = readerHosts[:0]
		return last
	}

	service := catchuptest.NewWith(t, cc, nil, catchup.NATSURLsSetting+"="+proxy.URL())
	if err := service.Start(testnats.Context(t)); err != nil {
		t.Fatalf("start the catch-up service: %v", err)
	}

	writer := catchuptest.NewWriter(t, cc)
	identity := writer.MailboxIdentity()
	n, x := catchuptest.ContextID(t, rigSession, catchuptest.CopyProject), newContext()
	register := func(ctx string) uint64 {
		return writer.ContextRecord(listenerwire.CatchupContextRecord{
			SessionID:       rigSession,
			ContextID:       ctx,
			Kind:            listenerwire.CatchupContextRegistration,
			Change:          newChangeID(),
			Scope:           native.ProjectScopePerson,
			Projects:        []string{catchuptest.CopyProject},
			Topics:          []string{},
			MailboxStreamID: identity,
			TailSeq:         writer.MailboxTail(),
			TailAt:          time.Now(),
		})
	}
	register(x)
	cut := register(n)

	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream on member 0: %v", err)
	}
	live, err := native.SessionLiveSubject(rigSession, n)
	if err != nil {
		t.Fatalf("the live subject: %v", err)
	}
	catchupSubject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbCatchup), rigSession, n)
	if err != nil {
		t.Fatalf("the catch-up subject: %v", err)
	}
	cluster.AwaitInterest(t, catchupSubject)

	c := &client{t: t, conn: conn, sid: rigSession, ctx: n, live: live, catchups: operatorInbox + ".lag", log: &recorder[delivery]{}}
	deliveries := make(chan *natsgo.Msg, 8192)
	for _, subject := range []string{live, c.catchups + ".>"} {
		if _, err := conn.ChanSubscribe(subject, deliveries); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for msg := range deliveries {
			c.log.add(c.read(msg))
		}
	}()
	t.Cleanup(func() {
		conn.Close()
		close(deliveries)
		<-done
	})
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the client's subscriptions: %v", err)
	}
	cluster.AwaitInterest(t, live)

	budget, err := native.StoredReadPageBudgetBytes(conn.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	body := []byte(strings.Repeat("b", int(budget*2/5)))
	first := writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: n, SourceSeq: cut + 1, Data: body})
	second := writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: x, SourceSeq: cut + 1, Data: body})
	excl := writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: x, OriginSubject: betaTopic, SourceSeq: cut + 1, SessionContexts: []string{x}})
	cluster.AwaitStreamStored(t, "$G", native.MailboxStream, 3, excl)

	cluster.MoveStreamLeader(t, native.MailboxStream, 0)
	lagging := cluster.Name(2)
	release := cluster.HoldMemberBehind(t, 2, auth, native.MailboxStream)
	defer release()

	held := writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: x, SourceSeq: cut + 1, Data: body})

	queueSubject := topology.CatchupRequestsSubjectPrefix + rigSession + "." + n
	readMerged := func(readSeq uint64) (listenerwire.CatchupFramesResult, []native.Frame, string) {
		t.Helper()
		testwait.Eventually(t, "the context's earlier request to leave the queue", func() bool {
			stream, err := js.Stream(testnats.Context(t), topology.CatchupRequestsStream)
			if err != nil {
				t.Fatalf("read %s: %v", topology.CatchupRequestsStream, err)
			}
			info, err := stream.Info(testnats.Context(t), jetstream.WithSubjectFilter(queueSubject))
			if err != nil {
				t.Fatalf("read %s's information: %v", topology.CatchupRequestsStream, err)
			}
			return info.State.Subjects[queueSubject] == 0
		})
		id := newRequestID()
		c.send(merged(id, identity, readSeq))
		answer, at := c.answerOf(id)
		result := resultOf(t, "a merged read with a lagging follower", id, answer)
		var frames []native.Frame
		for _, f := range c.framesOf(id, at) {
			frames = append(frames, f.frame)
		}
		return result, frames, takeHost()
	}

	const maxAttempts = 60
	hitLaggingFirst := false
	for attempt := 1; attempt <= maxAttempts && !hitLaggingFirst; attempt++ {
		result, frames, host := readMerged(0)
		if got := sequences(frames); !slices.Equal(got, []uint64{first, second}) {
			t.Fatalf("attempt %d (reader on %s): first page sent %v, want %v", attempt, host, got, []uint64{first, second})
		}
		if !result.BoundEnded || result.LastFrameSeq != second || result.TailSeq != held {
			t.Fatalf("attempt %d (reader on %s): the first page's answer names bound ended %v, last frame %d and tail %d, want a read that ended before its tail %d at its last frame %d, so the cursor stays before the held copy %d",
				attempt, host, result.BoundEnded, result.LastFrameSeq, result.TailSeq, held, second, held)
		}
		if host == lagging {
			hitLaggingFirst = true
			t.Logf("first page exercised lagging follower %s on attempt %d: frames=%v result=%+v", lagging, attempt, sequences(frames), result)
		}
	}
	if !hitLaggingFirst {
		t.Fatalf("none of %d first-page reads placed its R1 reader consumer on the held-behind follower %s", maxAttempts, lagging)
	}

	hitLaggingNext := false
	for attempt := 1; attempt <= maxAttempts && !hitLaggingNext; attempt++ {
		next, frames, host := readMerged(second)
		if got := sequences(frames); !slices.Equal(got, []uint64{held}) || next.BoundEnded || next.LastFrameSeq != held || next.TailSeq != held {
			t.Fatalf("continuation attempt %d (reader on %s): sent %v (bound ended %v, last frame %d, tail %d), want the held copy %d alone reaching tail %d",
				attempt, host, got, next.BoundEnded, next.LastFrameSeq, next.TailSeq, held, held)
		}
		if host == lagging {
			hitLaggingNext = true
			t.Logf("continuation exercised lagging follower %s on attempt %d: frames=%v result=%+v", lagging, attempt, sequences(frames), next)
		}
	}
	if !hitLaggingNext {
		t.Fatalf("none of %d continuation reads placed its R1 reader consumer on the held-behind follower %s", maxAttempts, lagging)
	}
}

// Writes to another mailbox and to N's own mailbox after a read appear in the next read, from the
// cursor the first left.
func TestWritesBetweenTwoPagesAppearInTheNextRead(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	early := []uint64{v.direct(v.x), v.own()}
	first := v.catchUp(0)
	if !slices.Equal(first.handled, early) {
		t.Fatalf("the first read handled %v, want %v", first.handled, early)
	}
	late := []uint64{v.direct(v.x), v.own()}
	if next := v.catchUp(first.cursor); !slices.Equal(next.handled, late) {
		t.Errorf("the read after the late writes, from %d, handled %v, want the late copies %v", first.cursor, next.handled, late)
	}
}

// A copy of the daemon's agent-input family in another mailbox of the session is in N's view as
// direct mail of its own session; a family copy addressed to another session is in no view, stamped
// for N or not, and so is a family copy in another session's mailbox.
func TestAnAgentInputCopyIsDirectMailOfItsOwnSessionOnly(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	const otherSession = "ses_catchup_other"
	token, err := listenerwire.LegionProjectToken(catchuptest.CopyProject)
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	ownInput, err := native.AgentInputSubject(token, rigSession, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	otherInput, err := native.AgentInputSubject(token, otherSession, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	addressed := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: ownInput, SourceSeq: v.cut + 1})
	other := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: otherInput, SourceSeq: v.cut - 1, SessionContexts: []string{v.x, v.n}})
	elsewhere := v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: otherSession, ContextID: newContext(), OriginSubject: otherInput, SourceSeq: v.cut + 1})
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{addressed}) {
		t.Errorf("N's merged view handled %v, want the family copy addressed to its session %d alone, not the copy addressed to another session %d nor the copy in another session's mailbox %d",
			got.handled, addressed, other, elsewhere)
	}
}

// A family copy addressed to N's session in another mailbox is direct mail, which no follow
// matches: it is in N's view before and after N follows and unfollows topics.
func TestAnAgentInputCopyStaysAfterAFollowChange(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	token, err := listenerwire.LegionProjectToken(catchuptest.CopyProject)
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	input, err := native.AgentInputSubject(token, rigSession, native.AgentInputControl)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	addressed := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: input, SourceSeq: v.cut + 1})
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{addressed}) {
		t.Fatalf("N's merged view handled %v, want the family copy %d", got.handled, addressed)
	}
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, alphaTopic, betaTopic))
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextUnfollow, v.cut, betaTopic))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{addressed}) {
		t.Errorf("after N's follow changes its merged view handled %v, want the family copy %d still", got.handled, addressed)
	}
}

// A project-less direct copy of the session (notifications.agent._.<sid>, of no origin project) in
// a wider context's mailbox is in the view of a narrower context of the session, whose scope does
// not see a direct copy of a project of the wider context's.
func TestAProjectlessDirectCopyReachesANarrowerContextOfItsSession(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	wider := newContext()
	record := v.registration(wider)
	record.Projects = []string{catchuptest.CopyProject, "OTHER"}
	v.r.writer.ContextRecord(record)
	projectless := v.copyIn(wider, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject(contracts.NoProject, rigSession), SourceSeq: v.cut + 1})
	otherProject := v.copyIn(wider, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject("OTHER", rigSession), SourceSeq: v.cut + 1})
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{projectless}) {
		t.Errorf("the narrower context's merged view handled %v, want the project-less direct copy %d alone, not the direct copy of a project its scope does not see %d", got.handled, projectless, otherProject)
	}
}

// A merged read takes the view of the context's record in force: a context whose subject holds no
// record is refused unknown, and one whose record in force is a retirement retired, naming it; an
// owner's retirement takes effect only when the record it names comes just before it, so one that
// names an older record leaves the record before it in force, whose registration's view the read
// takes.
func TestAMergedReadTakesTheRecordInForce(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	accepted := v.topic(v.x, alphaTopic, v.cut-1)
	retiredAs := func(what, ctx string, want uint64) {
		t.Helper()
		refusal := v.refusal(ctx, v.r.client(1, ctx))
		if refusal.Code != listenerwire.CatchupRefusalRetired || refusal.RetirementSeq == nil || *refusal.RetirementSeq != want {
			t.Errorf("%s was refused %+v, want retired naming the record %d", what, *refusal, want)
		}
	}
	owner := func(ctx string, registered, named uint64) listenerwire.CatchupContextRecord {
		record := v.change(ctx, listenerwire.CatchupContextOwnerRetirement, registered, alphaTopic)
		term := uint64(1)
		record.Change, record.Term, record.NamedSeq = "", &term, &named
		return record
	}

	unknown := newContext()
	if refusal := v.refusal(unknown, v.r.client(1, unknown)); refusal.Code != listenerwire.CatchupRefusalUnknown {
		t.Errorf("a context with no record was refused %+v, want unknown", *refusal)
	}

	retired := newContext()
	registered := v.r.writer.ContextRecord(v.registration(retired, alphaTopic))
	retiredAs("a retired context", retired, v.r.writer.ContextRecord(v.change(retired, listenerwire.CatchupContextRetirement, registered, alphaTopic)))

	ownerRetired := newContext()
	registered = v.r.writer.ContextRecord(v.registration(ownerRetired, alphaTopic))
	retiredAs("a context whose owner's retirement names the record before it", ownerRetired, v.r.writer.ContextRecord(owner(ownerRetired, registered, registered)))

	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, alphaTopic, betaTopic))
	v.r.writer.ContextRecord(owner(v.n, v.cut, v.cut))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted}) {
		t.Errorf("under an owner's retirement that names an older record than the one before it, N's merged view handled %v, want the view of its registration %v", got.handled, []uint64{accepted})
	}
}
