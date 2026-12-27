//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// The view takes each other context's floor from the copy's mailbox subject, whatever the session's
// context enumeration holds: a sibling mailbox whose context has no head key keeps the floor its
// position names under the current identity, so its copies at and below that mailbox_seq are
// excluded and its copy above it is in N's view, and the read enumerates no head key of the session.
func TestASiblingFloorComesFromTheCopysMailboxSubject(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	unheld := newContext()
	below := v.direct(unheld)
	at := v.direct(unheld)
	above := v.direct(unheld)
	v.r.writer.Position(rigSession, unheld, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: at})
	enumerated := sessionEnumerations(t, v.a, rigSession)
	if got, want := v.catchUp(0).handled, []uint64{above}; !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want %v: the copies %d and %d of a context with no head key are at or below the mailbox_seq %d its position names",
			got, want, below, at, at)
	}
	if enumerated() {
		t.Errorf("the merged read enumerated the head keys of session %s, want each floor taken from its copy's mailbox subject", rigSession)
	}
}

// A floor whose position key the read does not find is 0: every data copy of a sibling with no
// position key is in N's view, the copies the sibling's own read already handled among them, which
// reach N's library again as duplicates. The sibling sees a project N does not, so its id, which
// hashes its scope, is its own and its own read passes the check of its authority parts.
func TestAFloorWhosePositionKeyIsNotFoundIsZero(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	projects := []string{catchuptest.CopyProject, otherProject}
	sibling := catchuptest.ContextID(t, rigSession, projects...)
	registration := v.registration(sibling)
	registration.Projects = projects
	v.r.writer.ContextRecord(registration)
	handled := []uint64{v.direct(sibling), v.direct(sibling)}
	if got := v.r.client(1, sibling).catchUpMerged(v.identity, 0).handled; !slices.Equal(got, handled) {
		t.Fatalf("the sibling's own read handled %v, want its copies %v", got, handled)
	}
	want := append(slices.Clone(handled), v.direct(sibling))
	if got := v.catchUp(0).handled; !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want every copy %v of a sibling with no position key, the copies %v its own read handled included", got, want, handled)
	}
}

// sessionEnumerations watches both of a's connections, from the call on, for a request that
// enumerates session sid's head keys by their filter: a STREAM.INFO listing it or a message get
// reading by it. It reports whether one was sent. The proxies record subjects alone and the filter
// is in the request's body, so a Withhold reads it, and lets each request it matches cross at once.
func sessionEnumerations(t *testing.T, a *replica, sid string) func() bool {
	t.Helper()
	filter := `"$KV.` + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "." + sid + `.*"`
	var seen atomic.Bool
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	for _, proxy := range []*testnats.Proxy{a.proxy, a.pinned} {
		for _, api := range []string{"$JS.API.STREAM.INFO.", "$JS.API.STREAM.MSG.GET."} {
			held := proxy.Withhold(api+catchuptest.ContextRecordsStream, filter)
			go func() {
				select {
				case <-held.Held():
					seen.Store(true)
				case <-done:
				}
				held.Release()
			}()
		}
	}
	return seen.Load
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

// scopeVector is a row of the shared ScopePermits vectors,
// packages/contracts/fixtures/envoy-native/scope-permits.json, which the contracts' predicate and
// its TypeScript twin are held to: a token's scope, read_only, approve_only and projects, a copy's
// origin project, subject and visibility, and whether the token permits the copy.
type scopeVector struct {
	Name             string   `json:"name"`
	Scope            string   `json:"scope"`
	ReadOnly         bool     `json:"read_only"`
	ApproveOnly      bool     `json:"approve_only"`
	Projects         []string `json:"projects"`
	OriginProject    string   `json:"origin_project"`
	OriginSubject    string   `json:"origin_subject"`
	OriginVisibility string   `json:"origin_visibility"`
	Permitted        bool     `json:"permitted"`
	// visibility is OriginVisibility as the predicate takes it.
	visibility native.ProjectVisibility
}

// sharedScopeVectors is every row of the shared ScopePermits vectors.
func sharedScopeVectors(t *testing.T) []scopeVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "envoy-native", "scope-permits.json"))
	if err != nil {
		t.Fatalf("read the shared scope predicate vectors: %v", err)
	}
	var vectors struct {
		Copies []scopeVector `json:"copies"`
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
	for i, vector := range vectors.Copies {
		visibility, ok := visibilities[vector.OriginVisibility]
		if !ok {
			t.Fatalf("the vector %q names the visibility %q, which is none of public, private and unknown", vector.Name, vector.OriginVisibility)
		}
		vectors.Copies[i].visibility = visibility
	}
	return vectors.Copies
}

func TestCatchupScopeDecisionsAgreeWithTheSharedVectors(t *testing.T) {
	nothing := map[string]bool{"none": false, "results": false, "approve_only": false, "read_only": false}
	for _, vector := range sharedScopeVectors(t) {
		if got := catchup.ScopePermits(vector.Scope, vector.ReadOnly, vector.ApproveOnly, vector.Projects, vector.OriginProject, vector.OriginSubject, vector.visibility); got != vector.Permitted {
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

func TestTheMergedViewAgreesWithEverySharedScopeVector(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	identity, source := r.writer.MailboxIdentity(), r.writer.NotificationsIdentity()
	js, err := jetstream.New(r.cluster.Connect(t, 0, r.cluster.Writer), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	sibling := newContext()
	copyOf := func(vector scopeVector, ctx string) uint64 {
		t.Helper()
		mailbox, err := native.SessionMailboxSubject(rigSession, sibling)
		if err != nil {
			t.Fatalf("the sibling's mailbox: %v", err)
		}
		headers, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
			SourceSubject: vector.OriginSubject, SourceStreamID: source, SourceSeq: 1,
			Sender: "ses_catchup_sender", PublicationID: native.MsgIDPublicationID(id.New()),
			OriginProject: vector.OriginProject, MailboxSubject: mailbox, MailboxStreamID: identity,
			SessionContexts: []string{sibling, ctx}, ContextCap: catchuptest.ContextCap,
		})
		if err != nil {
			t.Fatalf("the header of the copy of the vector %q: %v", vector.Name, err)
		}
		header := natsgo.Header(headers.Map())
		header.Del(native.HeaderNatsExpectedLastSubjectSequence)
		header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
		ack, err := js.PublishMsg(testwait.Context(t), &natsgo.Msg{Subject: mailbox, Header: header})
		if err != nil {
			t.Fatalf("store the copy of the vector %q: %v", vector.Name, err)
		}
		return ack.Sequence
	}
	type scopeContext struct {
		id string
		c  *client
	}
	type vectorCopy struct {
		vector scopeVector
		ctx    *scopeContext
		seq    uint64
	}
	contexts := map[string]*scopeContext{}
	rounds := map[native.ProjectVisibility][]vectorCopy{}
	for _, vector := range sharedScopeVectors(t) {
		switch {
		case strings.HasPrefix(vector.OriginSubject, contracts.GithubTopicPrefix):
			continue
		case vector.ApproveOnly:
			continue
		case vector.Scope == "":
			if _, err := listenerwire.EncodeCatchupAuthorityParts(rigSession, vector.Scope, vector.ReadOnly, vector.Projects); err == nil {
				t.Fatalf("the vector %q names an empty scope, which a context's authority now holds: run it through the merged view", vector.Name)
			}
			continue
		}
		projects := slices.Sorted(slices.Values(vector.Projects))
		key := fmt.Sprintf("%q %t %q", vector.Scope, vector.ReadOnly, projects)
		sc := contexts[key]
		if sc == nil {
			cid, err := native.ContextID(rigSession, vector.Scope, vector.ReadOnly, projects)
			if err != nil {
				t.Fatalf("the context of the vector %q: %v", vector.Name, err)
			}
			r.writer.ContextRecord(listenerwire.CatchupContextRecord{
				SessionID:       rigSession,
				ContextID:       cid,
				Kind:            listenerwire.CatchupContextRegistration,
				Change:          newChangeID(),
				Scope:           vector.Scope,
				ReadOnly:        vector.ReadOnly,
				Projects:        projects,
				Topics:          []string{},
				MailboxStreamID: identity,
				TailSeq:         r.writer.MailboxTail(),
				TailAt:          time.Now(),
			})
			sc = &scopeContext{id: cid, c: r.client(1, cid)}
			contexts[key] = sc
		}
		round := native.ProjectVisibilityUnknown
		if vector.OriginProject != "" {
			round = vector.visibility
		}
		rounds[round] = append(rounds[round], vectorCopy{vector: vector, ctx: sc, seq: copyOf(vector, sc.id)})
	}
	for _, round := range []native.ProjectVisibility{native.ProjectVisibilityUnknown, native.ProjectVisibilityPublic, native.ProjectVisibilityPrivate} {
		if round != native.ProjectVisibilityUnknown {
			var lines []listenerwire.CatchupPassProject
			for _, vc := range rounds[round] {
				if !slices.ContainsFunc(lines, func(line listenerwire.CatchupPassProject) bool { return line.Project == vc.vector.OriginProject }) {
					lines = append(lines, passLine(vc.vector.OriginProject, listenerwire.CatchupPassSucceeded, round))
				}
			}
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: lines})
		}
		views := map[*scopeContext][]uint64{}
		for _, vc := range rounds[round] {
			handled, read := views[vc.ctx]
			if !read {
				r.idle(vc.ctx.id)
				handled = vc.ctx.c.catchUpMerged(identity, 0).handled
				views[vc.ctx] = handled
			}
			if in := slices.Contains(handled, vc.seq); in != vc.vector.Permitted {
				t.Errorf("with %s visibilities, the merged view of the context of the vector %q holds its copy %d: %t, want %t (the view handled %v)",
					cmp.Or(string(round), "unknown"), vc.vector.Name, vc.seq, in, vc.vector.Permitted, handled)
			}
		}
	}
}

// The projects of the visibility cases: A, which N's public scope lists, and C, D, E, F, G and H,
// which it does not.
const (
	visibilityListed       = "PROJA"
	visibilityFresh        = "PROJC"
	visibilityPrivate      = "PROJD"
	visibilityUnread       = "PROJE"
	visibilityStale        = "PROJF"
	visibilityFailed       = "PROJG"
	visibilityCipherFailed = "PROJH"
)

// visibilityCase is a rig whose public-scope context N lists project A alone and whose sibling
// context x holds the direct copies of the session a test stores (direct).
type visibilityCase struct {
	t        *testing.T
	r        *rig
	identity string
	n, x     string
	// index is the sequence of the empty authority index that each copy stored alone names, 0
	// until the first message notification stores.
	index uint64
}

func newVisibilityCase(t *testing.T) *visibilityCase {
	t.Helper()
	r := newRig(t, rigConfig{})
	v := &visibilityCase{t: t, r: r, identity: r.writer.MailboxIdentity(), x: newContext()}
	v.n = r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed).ctx
	r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       rigSession,
		ContextID:       v.n,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           native.ProjectScopePublic,
		Projects:        []string{visibilityListed},
		Topics:          []string{},
		MailboxStreamID: v.identity,
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	return v
}

// direct stores in x's mailbox a direct copy of the session in project, and returns its sequence.
func (v *visibilityCase) direct(project string) uint64 {
	v.t.Helper()
	return v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: v.x, OriginSubject: contracts.AgentSubject(project, rigSession)})
}

// storedAt is the time ENVOY_NOTIFICATIONS stored its message seq.
func (v *visibilityCase) storedAt(seq uint64) time.Time {
	v.t.Helper()
	stream, err := v.r.js.Stream(testwait.Context(v.t), bus.Stream)
	if err != nil {
		v.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	msg, err := stream.GetMsg(testwait.Context(v.t), seq)
	if err != nil {
		v.t.Fatalf("read the message at %d of %s: %v", seq, bus.Stream, err)
	}
	return msg.Time
}

// passLine is a pass record's line for project whose read had outcome and named visibility.
func passLine(project string, outcome listenerwire.CatchupPassOutcome, visibility native.ProjectVisibility) listenerwire.CatchupPassProject {
	return listenerwire.CatchupPassProject{Project: project, Outcome: outcome, Visibility: visibility}
}

// notification stores a message on a topic of ENVOY_NOTIFICATIONS that no context reads, and
// returns its sequence and when the stream stored it. The first stores before it the empty
// authority index that each copy stored alone names (copyAlone), so that no copy stores one after
// the message that it is judged against.
func (v *visibilityCase) notification(n int) (uint64, time.Time) {
	v.t.Helper()
	if v.index == 0 {
		v.index = v.r.writer.AuthorityIndex(listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}})
	}
	seq := v.r.writer.Notification("notifications.team.visibility", fmt.Appendf(nil, `{"newest":%d}`, n))
	return seq, v.storedAt(seq)
}

// copyAlone stores a copy alone in ENVOY_CONTROL, as fan-out stores one while its pass record
// waits, naming the authority index that notification stored and lines, whose covered stored time
// is coveredAt, or that of ENVOY_NOTIFICATIONS' newest message where coveredAt is zero, and returns
// its sequence.
func (v *visibilityCase) copyAlone(coveredAt time.Time, lines ...listenerwire.CatchupPassProject) uint64 {
	v.t.Helper()
	record := listenerwire.CatchupPassRecord{AuthorityIndexSeq: v.index, Projects: lines}
	if !coveredAt.IsZero() {
		record.CoveredSeq, record.CoveredAt = 1, coveredAt
	}
	return v.r.writer.PassCopy(record)
}

// view is N's merged view read through c, the mailbox sequence of each copy it handled, failing the
// test unless the message at newest is still the newest that ENVOY_NOTIFICATIONS holds after the
// read: the message each copy here is judged against.
func (v *visibilityCase) view(c *client, newest uint64) []uint64 {
	v.t.Helper()
	v.r.idle(v.n)
	handled := c.catchUpMerged(v.identity, 0).handled
	msg, err := (&bus.Client{Conn: v.r.operator}).LastBySubject(testwait.Context(v.t), bus.Stream, bus.NotificationTopicPrefix+">")
	if err != nil || msg.Sequence != newest {
		v.t.Fatalf("after N's read the newest message of %s is %d (%v), want %d", bus.Stream, msg.Sequence, err, newest)
	}
	return handled
}

// cVisible is a visibility case whose replica tells each copy it applies, with the direct copies of
// A and C in x's mailbox, after a pass that names C read and public, its copy covering
// ENVOY_NOTIFICATIONS' newest message and its pass record the newest message since: the C copy is
// in N's view.
type cVisible struct {
	*visibilityCase
	c             *client
	passes        *passesApplied
	listed, fresh uint64
	// pass is the sequence of the pass record, ENVOY_NOTIFICATIONS' newest message.
	pass uint64
}

func newCVisible(t *testing.T) *cVisible {
	t.Helper()
	v := newVisibilityCase(t)
	cv := &cVisible{visibilityCase: v, passes: &passesApplied{}, listed: v.direct(visibilityListed), fresh: v.direct(visibilityFresh)}
	cv.pass = v.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		passLine(visibilityFresh, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
	}})
	v.r.start("a", 0, cv.passes.config("a", &logLines{}))
	cv.passes.await(t, "a", v.r.writer.ControlIdentity(), v.r.writer.LastCopy())
	cv.c = v.r.client(1, v.n)
	if got, want := v.view(cv.c, cv.pass), []uint64{cv.listed, cv.fresh}; !slices.Equal(got, want) {
		t.Fatalf("under a fresh pass naming C public, N's merged view handled %v, want the copies of A and C %v", got, want)
	}
	return cv
}

// A public-scope context N listing project A sees, in a sibling mailbox of its session, the direct
// copies of A and of the public projects whose visibility is fresh, and the project-less copy. A
// project's visibility is the one the newest copy's line for it names, fresh while both identities
// the copy names are current and its covered stored time is at most 60 seconds before the newest
// message of ENVOY_NOTIFICATIONS; when the copy landed decides nothing. A copy stored alone, as
// fan-out stores one while its pass record waits, lands after the newest message, and names the
// covered stored time the test gives it.
//
// In the first run the newest copy covers a message 60 seconds before the newest one and names C
// read and public, D read and private, and E read with no visibility, as when the writer's Dispatch
// read of E's visibility fails, and names neither G nor H: N's view holds the A, C and project-less
// copies, and none of the D, E, G and H copies. In the second run the newest copy names F read and
// public and covers a message 61 seconds before the newest one, while it lands within 60 seconds of
// it: the F copy is not in the view (Verification's "stored 61 seconds before the newest message" is
// this covered stored time). In the third run a pass that names C read and public covers the newest
// message, its pass record the newest message since, and the read runs 61 seconds of the service's
// clock after that record: the C copy stays in the view.
//
// Each further subtest runs on a rig of its own. The newest copy names an identity of ENVOY_CONTROL
// that is not current, after ENVOY_CONTROL takes another, and C is hidden (stale_control_identity);
// and the same for ENVOY_NOTIFICATIONS, restored in place under another identity
// (stale_notifications_identity).
func TestOriginVisibilityIsFreshAgainstTheNewestStoredMessage(t *testing.T) {
	t.Run("covered stored time", func(t *testing.T) {
		v := newVisibilityCase(t)
		listed := v.direct(visibilityListed)
		fresh := v.direct(visibilityFresh)
		private := v.direct(visibilityPrivate)
		unread := v.direct(visibilityUnread)
		stale := v.direct(visibilityStale)
		failed := v.direct(visibilityFailed)
		cipherFailed := v.direct(visibilityCipherFailed)
		projectless := v.direct(contracts.NoProject)

		newest, newestAt := v.notification(1)
		v.copyAlone(newestAt.Add(-60*time.Second),
			passLine(visibilityFresh, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
			passLine(visibilityPrivate, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate),
			passLine(visibilityUnread, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityUnknown))
		if landed := lastCopyAt(v.r); !landed.After(newestAt) {
			t.Fatalf("the copy landed at %s, want after the newest message's %s", landed.Format(time.RFC3339Nano), newestAt.Format(time.RFC3339Nano))
		}
		clock := &testClock{}
		v.r.start("a", 0, replicaConfig{now: clock.now})
		c := v.r.client(1, v.n)
		want := []uint64{listed, fresh, projectless}
		if got := v.view(c, newest); !slices.Equal(got, want) {
			t.Errorf("with the newest copy covering a message 60 seconds before the newest, N's merged view handled %v, want the copies of A, of fresh public C and of no project %v; not the copies of private D %d, of E with no visibility %d, of unnamed G %d nor of unnamed H %d",
				got, want, private, unread, failed, cipherFailed)
		}

		newest, newestAt = v.notification(2)
		v.copyAlone(newestAt.Add(-61*time.Second), passLine(visibilityStale, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
		if landed := lastCopyAt(v.r).Sub(newestAt); landed <= 0 || landed > 60*time.Second {
			t.Fatalf("F's copy landed %s after the newest message, want within 60 seconds after it", landed)
		}
		if got := v.view(c, newest); !slices.Equal(got, []uint64{listed, projectless}) {
			t.Errorf("with F's copy covering a message 61 seconds before the newest, N's merged view handled %v, want the copies of A and of no project %v, not the copy of F %d", got, []uint64{listed, projectless}, stale)
		}

		again := v.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
			passLine(visibilityFresh, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
		}})
		clock.set(v.storedAt(again).Add(61 * time.Second))
		if got := v.view(c, again); !slices.Equal(got, want) {
			t.Errorf("with C's pass record the newest message and the read 61 seconds of the service's clock after it, N's merged view handled %v, want still %v", got, want)
		}
	})

	t.Run("stale control identity", func(t *testing.T) {
		cv := newCVisible(t)
		cv.r.writer.SetControlIdentity(id.New())
		cv.passes.await(t, "a", cv.r.writer.ControlIdentity(), cv.r.writer.LastCopy())
		if got := cv.view(cv.c, cv.pass); !slices.Equal(got, []uint64{cv.listed}) {
			t.Errorf("with the newest copy naming an identity of %s that is not current, N's merged view handled %v, want the copy of A %d alone, not the copy of C %d", native.ControlStream, got, cv.listed, cv.fresh)
		}
	})

	t.Run("stale notifications identity", func(t *testing.T) {
		cv := newCVisible(t)
		cv.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
			RecoveryID: "test-written-restore-after-the-pass", PreviousStreamID: cv.r.writer.NotificationsIdentity(),
			StreamID: "notifications-after-the-pass", RestoredThrough: cv.r.streamInfo(bus.Stream).State.LastSeq,
		})
		if got := cv.view(cv.c, cv.pass); !slices.Equal(got, []uint64{cv.listed}) {
			t.Errorf("with the newest copy naming an identity of %s that is not current, N's merged view handled %v, want the copy of A %d alone, not the copy of C %d", bus.Stream, got, cv.listed, cv.fresh)
		}
	})
}

// A project's visibility comes from the newest copy in ENVOY_CONTROL alone, each case on a rig of
// its own: a pass record stored alone in ENVOY_NOTIFICATIONS that names C public, with no copy in
// ENVOY_CONTROL, hides C (no_copy); and a newest copy that names no visibility for C hides it,
// though the copy before it names C public (older_copy_not_taken).
func TestOriginVisibilityComesFromTheNewestCopyAlone(t *testing.T) {
	t.Run("no copy", func(t *testing.T) {
		v := newVisibilityCase(t)
		listed := v.direct(visibilityListed)
		fresh := v.direct(visibilityFresh)
		revision := uint64(1)
		state := v.r.streamInfo(bus.Stream).State
		record, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{
			AuthorityIndexSeq: v.r.writer.AuthorityIndex(listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}}),
			Projects: []listenerwire.CatchupPassProject{
				{Project: visibilityFresh, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPublic, VisibilityRevision: &revision},
			},
			ControlStreamID: v.r.writer.ControlIdentity(), NotificationsStreamID: v.r.writer.NotificationsIdentity(),
			CoveredSeq: state.LastSeq, CoveredAt: state.LastTime,
		})
		if err != nil {
			t.Fatalf("encode a pass record: %v", err)
		}
		pass := v.r.writer.Notification(native.AuthorityPassSubject, record)
		if copied := v.r.writer.LastCopy(); copied != 0 {
			t.Fatalf("%s holds the copy %d on %s, want none", native.ControlStream, copied, native.ControlPassSubject)
		}
		v.r.start("a", 0, replicaConfig{})
		if got := v.view(v.r.client(1, v.n), pass); !slices.Equal(got, []uint64{listed}) {
			t.Errorf("with a pass record naming C public stored alone in %s, N's merged view handled %v, want the copy of A %d alone, not the copy of C %d", bus.Stream, got, listed, fresh)
		}
	})

	t.Run("older copy not taken", func(t *testing.T) {
		cv := newCVisible(t)
		pass := cv.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
			passLine(visibilityFresh, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityUnknown),
		}})
		if got := cv.view(cv.c, pass); !slices.Equal(got, []uint64{cv.listed}) {
			t.Errorf("with the newest copy naming no visibility for C after one naming C public, N's merged view handled %v, want the copy of A %d alone, not the copy of C %d", got, cv.listed, cv.fresh)
		}
	})
}

// At the default freshness, with no test window, the newest copy decides a project's visibility only
// while its covered stored time is at most 60 seconds before the newest message of
// ENVOY_NOTIFICATIONS. A copy stored alone after the newest message names F read and public and
// covers a message 61 seconds before the newest one: F's copy is not in N's view. The next copy,
// stored the same way, covers a message 60 seconds before it: F's copy is in the view. Each copy
// lands after the newest message, so when it landed would make both fresh.
func TestOriginVisibilityAtTheDefaultFreshnessHoldsFor60SecondsAndNot61(t *testing.T) {
	v := newVisibilityCase(t)
	listed := v.direct(visibilityListed)
	stale := v.direct(visibilityStale)
	newest, newestAt := v.notification(1)
	public := passLine(visibilityStale, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic)
	v.copyAlone(newestAt.Add(-61*time.Second), public)
	v.r.start("a", 0, replicaConfig{})
	c := v.r.client(1, v.n)
	if got := v.view(c, newest); !slices.Equal(got, []uint64{listed}) {
		t.Errorf("with F's copy covering a message 61 seconds before the newest, N's merged view handled %v, want the copy of A %d alone, not the copy of F %d", got, listed, stale)
	}
	v.copyAlone(newestAt.Add(-60*time.Second), public)
	if got := v.view(c, newest); !slices.Equal(got, []uint64{listed, stale}) {
		t.Errorf("with F's copy covering a message 60 seconds before the newest, N's merged view handled %v, want the copies of A and F %v", got, []uint64{listed, stale})
	}
}

// A copy's line that names no visibility leaves the project's visibility unknown, whatever an older
// pass names: the newest pass names G's read failed, with no visibility for G, and an earlier pass
// as G's last success, which names G public and whose copy covers a message well within the 60
// seconds before the newest message. G stays hidden because its newest line names no visibility: a
// public-scope context N that does not list G sees no copy of G. In a second run a newer pass names
// G public, and the same copy enters N's view.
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

// A failed Cipher read of a project keeps the visibility that the same pass's line gives it, a
// separate read of Dispatch, and only the newest copy decides, at the default 60 seconds of
// freshness. The earlier pass names C, E and G read and public, and H read and private, and covers a
// message 20 seconds before the newest; the newest pass names E read with no visibility, G's Cipher
// read failed with G private and H's Cipher read failed with H public, and no line for C, and covers
// a message 10 seconds before the newest, so both passes are fresh. A public-scope context N that
// lists A alone sees, in a sibling mailbox of its session, the copies of A and of H alone, in stream
// order: an older pass never stands in for the newest one, for a line with no visibility, a failed
// Cipher read or a project the newest names no line for.
func TestAFailedCipherReadKeepsThePassRecordsVisibility(t *testing.T) {
	v := newVisibilityCase(t)
	listed := v.direct(visibilityListed)
	fresh := v.direct(visibilityFresh)
	unread := v.direct(visibilityUnread)
	failed := v.direct(visibilityFailed)
	cipherFailed := v.direct(visibilityCipherFailed)
	_, anchor := v.notification(1)
	earlier := v.r.writer.PassRecord(listenerwire.CatchupPassRecord{CoveredSeq: 1, CoveredAt: anchor.Add(-20 * time.Second), Projects: []listenerwire.CatchupPassProject{
		passLine(visibilityFresh, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
		passLine(visibilityUnread, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
		passLine(visibilityFailed, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
		passLine(visibilityCipherFailed, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate),
	}})
	newestPass := v.r.writer.PassRecord(listenerwire.CatchupPassRecord{CoveredSeq: 1, CoveredAt: anchor.Add(-10 * time.Second), Projects: []listenerwire.CatchupPassProject{
		passLine(visibilityUnread, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityUnknown),
		{Project: visibilityFailed, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &earlier, Visibility: native.ProjectVisibilityPrivate},
		{Project: visibilityCipherFailed, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &earlier, Visibility: native.ProjectVisibilityPublic},
	}})
	newest := v.storedAt(newestPass)
	for what, seq := range map[string]uint64{"the earlier pass": earlier, "the newest pass": newestPass} {
		if age := newest.Sub(passCoveredAt(v.r, seq)); age <= 0 || age >= 60*time.Second {
			t.Fatalf("%s covers a message %s before the newest message, want within the 60 seconds of freshness", what, age)
		}
	}

	v.r.start("a", 0, replicaConfig{})
	c := v.r.client(1, v.n)
	want := []uint64{listed, cipherFailed}
	if got := v.view(c, newestPass); !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want the copies of A and of H %v, not the copies of unnamed C %d, of E with no visibility %d nor of private G %d: the newest pass decides, whatever its Cipher reads gave",
			got, want, fresh, unread, failed)
	}
}

// A context_unknown marker in N's own mailbox reaches N's merged read as its frame: stored, as
// fan-out stores one into every mailbox of the session, between two of N's own copies, naming a
// sibling context O and a loss identity, its frame comes between theirs in mailbox order, names O in
// Envoy-Gap-Context and carries the loss identity in Envoy-Gap-Loss.
func TestAContextUnknownMarkerFrameCarriesItsContextAndLoss(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	other, loss := newContext(), strings.Repeat("ab", 32)
	first := v.own()
	marker := v.r.writer.ContextUnknownMarker(rigSession, v.n, other, loss)
	second := v.own()
	_, frames := v.read(0)
	seqs := make([]uint64, 0, len(frames))
	for _, f := range frames {
		seqs = append(seqs, f.Sequence)
	}
	if !slices.Equal(seqs, []uint64{first, marker, second}) {
		t.Fatalf("N's merged read sent the frames %v, want its copy %d, the marker %d and its copy %d in that order", seqs, first, marker, second)
	}
	if gap := frames[1].Item.Gap; frames[1].Item.Type != native.ItemTypeGap || gap == nil || gap.Kind != native.GapKindContextUnknown || gap.Context != other || gap.Loss != loss {
		t.Errorf("the marker's frame carries %+v, want a %s gap naming the context %s and the loss %s", frames[1].Item, native.GapKindContextUnknown, other, loss)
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

func TestAnUnacceptedProjectTopicDoesNotWaitForALowerVisibilityRevision(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigConfig{})
	replica := r.start("a", 0, replicaConfig{})
	identity := r.writer.MailboxIdentity()
	const topic = "notifications.dispatch.issue.PROJC.PROJC-7.updated"
	sibling := r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed, visibilityFresh)
	sibling.registered(topic)
	body := []byte(`{"copy":"unaccepted project topic"}`)
	source := r.writer.Notification(topic, body)
	excluded := r.writer.SessionCopy(catchuptest.SessionCopy{
		SessionID: rigSession, ContextID: sibling.ctx, OriginSubject: topic,
		SourceSeq: source, SessionContexts: []string{sibling.ctx}, Data: body,
	})
	n := r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed)
	registration := n.registered(alphaTopic)
	if source >= registration.Commit.RegistrationSeq {
		t.Fatalf("the unaccepted topic's source %d is not before N's cut %d", source, registration.Commit.RegistrationSeq)
	}
	direct := contracts.AgentSubject(visibilityListed, rigSession)
	laterBody := []byte(`{"copy":"later eligible direct mail"}`)
	laterSource := r.writer.Notification(direct, laterBody)
	eligible := r.writer.SessionCopy(catchuptest.SessionCopy{
		SessionID: rigSession, ContextID: sibling.ctx, OriginSubject: direct,
		SourceSeq: laterSource, SessionContexts: []string{sibling.ctx}, Data: laterBody,
	})
	control := r.writer.ControlIdentity()
	higher := r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		line(visibilityFresh, native.ProjectVisibilityPublic, 11),
	}})
	requireApplied(t, replica, control, higher)
	if visibility, verdict := catchup.AppliedForTest(replica.service).Visibility(visibilityFresh); visibility != native.ProjectVisibilityPublic || verdict != catchup.PassDecided {
		t.Fatalf("the applied revision 11 decides %s %q (%s), want public and decided", visibilityFresh, visibility, verdict)
	}
	lower := r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		line(visibilityFresh, native.ProjectVisibilityPublic, 10),
	}})
	requireApplied(t, replica, control, lower)
	applied := catchup.AppliedForTest(replica.service)
	if visibility, verdict := applied.Visibility(visibilityFresh); visibility != native.ProjectVisibilityUnknown || verdict != catchup.PassStale {
		t.Fatalf("the newest applied revision 10 decides %s %q (%s), want unknown and stale below applied revision 11", visibilityFresh, visibility, verdict)
	}
	newest := r.streamInfo(bus.Stream).State
	if applied.Record.ControlStreamID != control || applied.Record.NotificationsStreamID != r.writer.NotificationsIdentity() ||
		applied.Record.CoveredSeq != newest.LastSeq || !applied.Record.CoveredAt.Equal(newest.LastTime) {
		t.Fatalf("the lower-revision copy must name both current identities and cover the newest notification at %d (%s): %+v", newest.LastSeq, newest.LastTime, applied.Record)
	}
	reader := r.clientOf(1, rigSession, n.ctx)
	tail := r.writer.MailboxTail()
	r.idle(n.ctx)
	id := newRequestID()
	reader.send(merged(id, identity, 0))
	answer, at := reader.answerOf(id)
	result := resultOf(t, "the merged read past an unaccepted project topic with a lower visibility revision", id, answer)
	frames := reader.framesOf(id, at)
	if len(frames) != 1 {
		t.Fatalf("the merged read sent %d frames, want only later eligible copy %d, not unaccepted topic copy %d", len(frames), eligible, excluded)
	}
	frame := frames[0].frame
	mailbox := must(native.SessionMailboxSubject(rigSession, sibling.ctx))
	if frame.Sequence != eligible || frame.Subject != mailbox || frame.LastSequence != 0 ||
		frame.Item.Type != native.ItemTypeCopy || frame.Item.Copy == nil || frame.Item.Copy.OriginSubject != direct ||
		frame.Item.Copy.OriginProject != visibilityListed || string(frames[0].msg.Data) != string(laterBody) {
		t.Errorf("the merged read sent frame %+v with body %q, want later eligible copy %d from %s with body %q", frame, frames[0].msg.Data, eligible, mailbox, laterBody)
	}
	if result.TailSeq != tail || result.LastFrameSeq != eligible || result.BoundEnded || result.Gap != nil || result.MailboxStreamID != identity {
		t.Errorf("the merged read did not reach captured tail %d with eligible copy %d last and no gap under %s: %+v", tail, eligible, identity, result)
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

// N's cut counts in the ENVOY_NOTIFICATIONS identity its resolved pair names, found by walking the
// recorded restores back from the stream's identity now. After a restore gives the stream a new
// identity, a sibling copy of N's accepted topic below the cut under the identity N registered under
// stays in N's view, and one under the new identity, below the cut by number, is excluded: no
// recorded restore leads from it back to N's identity. Once N registers again with a
// registration_stream of an identity no restore on that walk names, the resolver takes the
// registration's own record, retained under the identity now, so the cut is that record's pair and
// both copies, each below it along the walk, are in the view: the descriptor's registration_stream
// does not decide the cut.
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
	if got, want := v.catchUp(0).handled, []uint64{underLanded, underNew}; !slices.Equal(got, want) {
		t.Errorf("with a registration_stream no recorded identity has, N's merged view handled %v, want both copies %v before the cut of the registration's own record", got, want)
	}
}

// A merged read whose registration cannot be resolved, because ENVOY_NOTIFICATIONS' chain of restores
// cannot be read, is answered unavailable with its retry, with no copy admitted or passed over: here
// the stream holds a recovery record while its identity is one native.ValidStreamID refuses, so the
// chain's decoder refuses it. Direct mail needs no chain for its own admission, but the read
// resolves the registration in force first, so a view of direct mail alone is refused the same way.
func TestARefusedRecoveryChainAnswersAPreCutReadUnavailable(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	landed := v.r.writer.NotificationsIdentity()
	v.direct(v.x)
	v.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       "notifications-restore",
		PreviousStreamID: landed,
		StreamID:         "notifications-after-restore",
		RestoredThrough:  v.cut,
	})
	v.r.writer.SetNotificationsIdentity(strings.Repeat("i", native.StreamIDMaxBytes+1))
	refusal := v.refusal(v.n, v.c)
	if refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("a merged read of direct mail alone with the chain refused was refused %+v, want unavailable with its retry", *refusal)
	}
	v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: alphaTopic, SourceStreamID: landed, SourceSeq: v.cut - 1})
	refusal = v.refusal(v.n, v.c)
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

// Direct mail is the session's agent subject in a form contracts.TopicForms gives it: under a
// project key or NoProject, or in the old form. A copy of notifications.agent.<token>.<sid> whose
// token is neither, from after N's cut and stamped for X alone, is no direct mail and is not in
// N's view, while the copies under a project and under NoProject are.
func TestAnAgentSubjectUnderATokenThatIsNoProjectIsNoDirectMail(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	notProject := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentTopicPrefix + "lowercase." + rigSession, SourceSeq: v.cut + 1})
	want := []uint64{
		v.direct(v.x),
		v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject(contracts.NoProject, rigSession), SourceSeq: v.cut + 1}),
	}
	if got := v.catchUp(0); !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want the direct mail under a project and under NoProject %v, not the copy under a token that is no project %d", got.handled, want, notProject)
	}
}

// A copy of another mailbox from before N's cut, stamped for X alone, matches a topic N's
// registration accepted in either of the topic's forms (contracts.TopicForms): N accepted one
// issue's topic in the old form and another's in the form naming its project, and the copy of each
// in its other form is in N's view, while the copy of a third issue is not.
func TestATopicCopyBeforeTheCutMatchesItsAcceptedTopicInEitherForm(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, "notifications.dispatch.issue.INFRA-12.>", "notifications.dispatch.issue.INFRA.INFRA-13.>")
	ofOldForm := v.topic(v.x, "notifications.dispatch.issue.INFRA.INFRA-12.comment.created", v.cut-1)
	ofProjectForm := v.topic(v.x, "notifications.dispatch.issue.INFRA-13.comment.created", v.cut-1)
	unaccepted := v.topic(v.x, "notifications.dispatch.issue.INFRA.INFRA-14.comment.created", v.cut-1)
	if got, want := v.catchUp(0).handled, []uint64{ofOldForm, ofProjectForm}; !slices.Equal(got, want) {
		t.Errorf("N's merged view handled %v, want the copy of each accepted topic in its other form %v, not the copy of an issue N did not accept %d", got, want, unaccepted)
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

// After N's activation point its reads name mailbox_seq, so they read N's own mailbox alone, even
// while a sibling mailbox of the session holds an unread copy N's merged view admits.
func TestAnOwnMailboxReadAfterActivationReturnsNoCopyOfAnotherMailbox(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	activation := v.r.writer.RegistrationMarker(rigSession, v.n, v.cut)
	handled := v.own()
	eligible := v.direct(v.x)
	outstanding := v.own()
	v.r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: handled, RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(), ReadSeq: activation})
	// The merged read first proves the sibling's copy is in N's view, so its absence below comes
	// from the own-mailbox read and not from the view.
	if viewed := v.catchUp(handled).handled; !slices.Contains(viewed, eligible) {
		t.Fatalf("N's merged read from %d handled %v, want the sibling's copy %d in it", handled, viewed, eligible)
	}
	v.r.idle(v.n)
	if got := v.c.catchUp(handled).handled; !slices.Equal(got, []uint64{outstanding}) {
		t.Errorf("N's own-mailbox read from mailbox_seq %d after its activation handled %v, want its own copy %d alone, not the sibling's copy %d", handled, got, outstanding, eligible)
	}
}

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
	outsideInput := must(native.AgentInputSubject(must(listenerwire.LegionProjectToken(unseenProject)), rigSession, native.AgentInputInstruction))
	outside := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: outsideInput, SourceSeq: v.cut - 1, SessionContexts: []string{v.x, v.n}})
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{addressed}) {
		t.Errorf("N's merged view handled %v, want the family copy addressed to its session %d alone, not other-session copies %d and %d or the unlisted-project copy %d",
			got.handled, addressed, other, elsewhere, outside)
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

// resolvedCut builds (24d)'s state with N's registration accepting alphaTopic, whose text the bucket
// holds, and a sibling context's mailbox holding two copies of alphaTopic stamped for the sibling
// alone: one of the source new37, before the resolved pair new40, and one of a source past it. It
// returns the state and the new37 copy's sequence.
func resolvedCut(t *testing.T, r *rig) (resolutionState, uint64) {
	t.Helper()
	state := testWrittenResolution(t, r, "24d")
	c := state.c
	digest := topicDigests(t, []string{alphaTopic})[0]
	text, err := listenerwire.EncodeCatchupTopicText(alphaTopic)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextTopicKey(c.sid, c.ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.WriteKey(key, text, 0)
	h := r.writer.Head(c.sid, c.ctx)
	v := *h.Value
	v.Registration.Accepted, v.Follows = []string{digest}, []string{digest}
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
	sibling := newContext()
	before := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: sibling, OriginSubject: alphaTopic, SourceSeq: 37})
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: sibling, OriginSubject: alphaTopic, SourceSeq: 41})
	return state, before
}

// The merged view's cut is the resolved pair after a restore ((24d) with a topic copy): N's merged
// read, the first reader after the restore, resolves new40, writes it as the witness, and returns
// the sibling's copy of the source new37 alone, which the descriptor's old35 would exclude, and not
// the copy past new40. Once every record through it has expired and a later sync has landed, which
// proves the head landed by reads alone, a fresh replica's merged read resolves new40 from the
// witness and returns the same copy.
func TestTheMergedViewCutIsTheResolvedPairAfterARestore(t *testing.T) {
	r := newRig(t, rigConfig{})
	state, before := resolvedCut(t, r)
	c := state.c
	identity := r.writer.MailboxIdentity()
	a := r.start("a", 0, replicaConfig{})
	n := r.client(1, c.ctx)
	r.idle(c.ctx)
	if got := n.catchUpMerged(identity, 0).handled; !slices.Equal(got, []uint64{before}) {
		t.Errorf("the first merged read after the restore handled %v, want the copy of new37 %d alone", got, before)
	}
	if w := r.writer.Head(c.sid, c.ctx).Value.Registration.Witness; w == nil || w.Seq != 40 || w.Stream != r.writer.RegistrationStream() {
		t.Fatalf("the first merged read left the witness %+v, want new40 under %s", w, r.writer.RegistrationStream())
	}
	state.expireThrough = r.streamInfo(bus.Stream).State.LastSeq
	state.expireRecords(t, r)
	landSync(t, r)
	if err := a.service.Stop(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("b", 2, replicaConfig{})
	r.idle(c.ctx)
	if got := n.catchUpMerged(identity, 0).handled; !slices.Equal(got, []uint64{before}) {
		t.Errorf("the fresh replica's merged read handled %v, want the copy of new37 %d alone", got, before)
	}
}

func TestGitHubCopiesAndGapMarkersAfterScopeChange(t *testing.T) {
	t.Parallel()
	const secondSession = "ses_catchup_scope_second"
	r := newRig(t, rigConfig{sessions: []string{secondSession}})
	replica := r.start("a", 0, replicaConfig{})
	for _, row := range []struct {
		name, sid string
		acceptW   bool
	}{
		{"ineligible_unknown", rigSession, false},
		{"eligible_unknown", secondSession, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := r.on(t)
			identity := r.writer.MailboxIdentity()
			a := contracts.GithubSubject("acme", "a_b", "push.branch.main")
			b := contracts.GithubSubject("acme", "b", "push.branch.main")
			c := contracts.GithubSubject("acme", "c", "push.branch.main")
			w := contracts.GithubSubject("acme", "w", "push.branch.main")
			for _, repository := range []struct{ repo, project string }{
				{"a_b", closingListed}, {"b", closingP}, {"c", closingQ}, {"w", waitW},
			} {
				r.writer.AuthorityRecord("acme", repository.repo, listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{
					{Owner: "acme", Repo: repository.repo, Projects: []string{repository.project}},
				}})
			}
			o := r.contextClient(1, row.sid, native.ProjectScopePublic, closingListed, closingP)
			older := o.registered(a, b, c, w)
			mailbox := must(native.SessionMailboxSubject(row.sid, o.ctx))
			third := must(native.ContextID(row.sid, native.ProjectScopePublic, false, []string{closingListed, closingP, closingQ}))
			loss := newContext()
			var seq, source [18]uint64
			bodies := map[uint64]string{}
			marker := func(kind string) uint64 {
				t.Helper()
				item := native.FanoutMarker{Kind: kind, MailboxSubject: mailbox, MailboxStreamID: identity}
				switch kind {
				case native.GapKindContextUnknown:
					item.GapContext, item.GapLoss = third, loss
				case native.MarkerRebuildComplete:
					item.RecoveryID = newRequestID()
				default:
					item.GapStreamID, item.GapFirstSeq = identity, r.writer.MailboxTail()+1
				}
				headers := must(native.BuildFanoutMarkerHeader(item))
				header := natsgo.Header(headers.Map())
				header.Del(native.HeaderNatsExpectedLastSubjectSequence)
				header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
				ack, err := r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: mailbox, Header: header})
				if err != nil {
					t.Fatalf("store the %s marker in O's mailbox: %v", kind, err)
				}
				return ack.Sequence
			}
			put := func(number int, subject, repository string, stamped ...string) {
				t.Helper()
				body := repositoryEvent(t, subject, repository)
				source[number] = r.writer.Notification(subject, body)
				seq[number] = r.writer.SessionCopy(catchuptest.SessionCopy{
					SessionID: row.sid, ContextID: o.ctx, OriginSubject: subject,
					SourceSeq: source[number], Data: body, SessionContexts: stamped,
				})
				bodies[seq[number]] = string(body)
			}
			seq[17] = marker(native.GapKindRetention)
			put(5, a, "acme/a_b")
			r.writer.Position(row.sid, o.ctx, native.NativePosition{MailboxStreamID: identity, MailboxSeq: seq[5]})
			put(1, a, "acme/a_b")
			put(2, c, "acme/c")
			put(3, b, "acme/b")
			put(4, a, "acme/a.b")
			put(6, contracts.GithubSubject("acme", "a_b", "push.branch.other"), "acme/a_b")
			put(9, w, "acme/w")
			seq[10] = marker(native.GapKindRetention)
			seq[11] = marker(native.GapKindRepositoryWithheld)
			seq[12] = marker(native.GapKindStreamReplaced)
			seq[13] = marker(native.GapKindContextUnknown)
			n := r.contextClient(2, row.sid, native.ProjectScopePublic, closingListed)
			accepted := []string{a, b, c}
			if row.acceptW {
				accepted = append(accepted, w)
			}
			registration := n.registered(accepted...)
			before := r.writer.Head(row.sid, n.ctx)
			if before.Value == nil {
				t.Fatal("N's registered head is missing")
			}
			r.writer.Position(row.sid, n.ctx, native.NativePosition{MailboxStreamID: identity, RegistrationSeq: registration.Commit.RegistrationSeq, RegistrationStream: r.writer.RegistrationStream()})
			position := r.positionOf(row.sid, n.ctx)
			for _, number := range []int{1, 2, 3, 4, 5, 6, 9} {
				if source[number] >= registration.Commit.RegistrationSeq {
					t.Fatalf("copy (%d)'s source %d is not before N's cut %d", number, source[number], registration.Commit.RegistrationSeq)
				}
			}
			put(7, a, "acme/a_b")
			put(8, a, "acme/a_b", o.ctx, n.ctx)
			for _, number := range []int{7, 8} {
				if source[number] <= registration.Commit.RegistrationSeq {
					t.Fatalf("copy (%d)'s source %d is not after N's cut %d", number, source[number], registration.Commit.RegistrationSeq)
				}
			}
			seq[14] = r.writer.RegistrationMarker(row.sid, o.ctx, older.Commit.RegistrationSeq)
			seq[15] = marker(native.MarkerRebuildComplete)
			seq[16] = r.writer.TermMarker(row.sid, o.ctx, *r.named(seq[15]))
			gaps := map[uint64]native.FrameGap{
				seq[10]: {Kind: native.GapKindRetention},
				seq[11]: {Kind: native.GapKindRepositoryWithheld},
				seq[12]: {Kind: native.GapKindStreamReplaced},
				seq[13]: {Kind: native.GapKindContextUnknown, Context: third, Loss: loss},
			}
			pass := func(knownW bool) {
				t.Helper()
				lines := []listenerwire.CatchupPassProject{
					line(closingListed, native.ProjectVisibilityPublic, 1),
					line(closingP, native.ProjectVisibilityPrivate, 1),
					line(closingQ, native.ProjectVisibilityPublic, 1),
					{Project: waitW, Outcome: listenerwire.CatchupPassFailed},
				}
				if knownW {
					lines[3] = line(waitW, native.ProjectVisibilityPublic, 1)
				}
				r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: lines})
				requireApplied(t, replica, r.writer.ControlIdentity(), r.writer.LastCopy())
			}
			pass(false)
			reader := r.clientOf(1, row.sid, n.ctx)
			read := func(cursor uint64) (listenerwire.CatchupCatchupAnswer, []delivery) {
				t.Helper()
				r.idleOf(row.sid, n.ctx)
				id := newRequestID()
				reader.send(merged(id, identity, cursor))
				answer, at := reader.answerOf(id)
				after := r.writer.Head(row.sid, n.ctx)
				if after.Value == nil || after.Value.Status != listenerwire.CatchupStatusRegistered || !reflect.DeepEqual(after.Value.Registration, before.Value.Registration) {
					t.Errorf("the merged read changed N's registration: before %+v, after %+v", before.Value, after.Value)
				}
				if after := r.positionOf(row.sid, n.ctx); after != position {
					t.Errorf("the merged read moved N's position: before %+v, after %+v", position, after)
				}
				return answer, reader.framesOf(id, at)
			}
			requireFrames := func(when string, frames []delivery, cursor uint64, numbers ...int) {
				t.Helper()
				var got, want []uint64
				for _, number := range numbers {
					want = append(want, seq[number])
				}
				last := cursor
				for _, d := range frames {
					frame := d.frame
					got = append(got, frame.Sequence)
					if frame.Subject != mailbox || frame.LastSequence != last {
						t.Errorf("%s sent frame %d from %s after %d, want O's mailbox %s after %d", when, frame.Sequence, frame.Subject, frame.LastSequence, mailbox, last)
					}
					last = frame.Sequence
					if gap, held := gaps[frame.Sequence]; held {
						if frame.Item.Type != native.ItemTypeGap || frame.Item.Gap == nil || *frame.Item.Gap != gap || len(d.msg.Data) != 0 {
							t.Errorf("%s changed the %s marker at %d: item %+v, body %q", when, gap.Kind, frame.Sequence, frame.Item, d.msg.Data)
						}
					} else {
						body, held := bodies[frame.Sequence]
						if !held || frame.Item.Type != native.ItemTypeCopy || frame.Item.Copy == nil || string(d.msg.Data) != body {
							t.Errorf("%s did not send the stored copy at %d: item %+v, body %q", when, frame.Sequence, frame.Item, d.msg.Data)
						}
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s sent mailbox sequences %v, want items %v at %v in mailbox order", when, got, numbers, want)
				}
			}
			answer, frames := read(0)
			if row.acceptW {
				refusedUnavailable(t, "eligible GitHub copy (9) of unknown visibility", answer.RequestID, answer)
				requireFrames("before W is public", frames, 0, 1, 2)
				pass(true)
				answer, frames = read(seq[2])
				requireFrames("after W is public", frames, seq[2], 9, 10, 11, 12, 13, 8)
			} else {
				requireFrames("ineligible W must not hold later mail", frames, 0, 1, 2, 10, 11, 12, 13, 8)
			}
			result := resultOf(t, "merged scope-change read", answer.RequestID, answer)
			if result.BoundEnded || result.TailSeq != seq[16] || result.LastFrameSeq != seq[8] {
				t.Errorf("merged scope-change read did not reach its captured tail %d with copy (8) last: %+v", seq[16], result)
			}
			if result.Gap != nil || result.MailboxStreamID != identity {
				t.Errorf("stored gap markers changed the answer's gap or mailbox identity: %+v, want no gap and identity %s", result, identity)
			}
			if letters := r.messagesOn(must(native.DeadLetterSubject(row.sid, n.ctx))); len(letters) != 0 {
				t.Errorf("merged scope-change read stored %d dead letters", len(letters))
			}
		})
	}
}

func TestEachLaneIsDirectMailInTheMergedView(t *testing.T) {
	for _, sid := range []string{rigSession, "ci", "stream", "pr"} {
		t.Run(sid, func(t *testing.T) {
			var sessions []string
			if sid != rigSession {
				sessions = []string{sid}
			}
			r := newRig(t, rigConfig{sessions: sessions})
			r.start("a", 0, replicaConfig{})
			n := r.publicContext(sid, closingListed)
			c := r.clientOf(1, sid, n)
			x := newContext()
			r.writer.AuthorityRecord("acme", "a.b.c", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{
				{Owner: "acme", Repo: "a.b.c", Projects: []string{closingListed}},
				{Owner: "acme", Repo: "a.b_c", Projects: []string{closingP}},
			}})
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
				line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 1),
			}})
			put := func(subject, repo string, floor bool, stamped ...string) uint64 {
				contexts := append([]string{x}, stamped...)
				data := []byte("lane body")
				if repo != "" {
					data = repositoryEvent(t, subject, repo)
				}
				seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: x, OriginSubject: subject, Data: data, SessionContexts: contexts})
				if floor {
					r.writer.Position(sid, x, native.NativePosition{MailboxStreamID: r.writer.MailboxIdentity(), MailboxSeq: seq})
				}
				return seq
			}
			put(must(native.NoticeSubject(closingListed, sid)), "", true)
			var want []uint64
			for _, project := range []string{closingListed, "_"} {
				want = append(want, put(must(native.NoticeSubject(project, sid)), "", false))
			}
			want = append(want, put(must(native.BrokerWakeSubject(sid)), "", false))
			for _, project := range []string{closingListed, "_"} {
				want = append(want, put(must(native.DispatchAgentSubject(project, sid)), "", false))
			}
			merge := must(native.MergeStateSubject("acme", "a.b.c", "7", sid))
			want = append(want, put(merge, "acme/a.b.c", false))
			for _, subject := range []string{must(native.NoticeSubject(closingListed, "ses_other")), must(native.BrokerWakeSubject("ses_other")), must(native.MergeStateSubject("acme", "a.b.c", "7", "ses_other"))} {
				put(subject, "acme/a.b.c", false, n)
			}
			put(must(native.DispatchAgentSubject(closingListed, "ses_other")), "", false, n)
			put(must(native.NoticeSubject(closingP, sid)), "", false)
			put(must(native.DispatchAgentSubject(closingP, sid)), "", false)
			put(merge, "acme/a.b_c", false)
			put(merge, "acme/a_b_c", false)
			put("notifications.team.PROJA."+sid, "", false)
			id := newRequestID()
			c.send(merged(id, r.writer.MailboxIdentity(), 0))
			answer, at := c.answerOf(id)
			resultOf(t, "lane merged read", id, answer)
			var got []uint64
			for _, d := range c.framesOf(id, at) {
				got = append(got, d.frame.Sequence)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("merged lanes sent %v, want %v", got, want)
			}
			if letters := r.messagesOn(must(native.DeadLetterSubject(sid, n))); len(letters) != 0 {
				t.Fatalf("lane read stored %d dead letters", len(letters))
			}
		})
	}
}
