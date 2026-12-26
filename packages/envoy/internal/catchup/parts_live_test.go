//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func sendContextPart(c *contextClient, verb listenerwire.CatchupVerb, change string, items ...native.ContextPartItem) native.ContextPartAnswer {
	c.t.Helper()
	body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: items})
	if err != nil {
		c.t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), c.subject(verb), body)
	if err != nil {
		c.t.Fatal(err)
	}
	answer, err := native.DecodeContextPartAnswer(msg.Data)
	if err != nil || answer.Change != change || answer.Stored != uint64(len(items)) {
		c.t.Fatalf("part answer %q = %+v (%v); want %d stored for %s", msg.Data, answer, err, len(items), change)
	}
	return answer
}

func manifestBody(t *testing.T, change, kind string, parts uint64, topics ...string) []byte {
	t.Helper()
	return acknowledgingManifest(t, change, kind, parts, nil, topics...)
}

// acknowledgingManifest is manifestBody's manifest with acknowledges set to binding where it is not
// nil, as a library sends a registration in parts again after a challenge's report.
func acknowledgingManifest(t *testing.T, change, kind string, parts uint64, binding *native.ContextBinding, topics ...string) []byte {
	t.Helper()
	manifest := native.ContextManifest{Change: change, Kind: kind, Parts: parts, Topics: []native.ContextManifestTopic{}, Acknowledges: binding}
	for _, topic := range topics {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Topics = append(manifest.Topics, native.ContextManifestTopic{Digest: digest, Follows: kind != native.ContextChangeUnfollow})
	}
	body, err := native.EncodeContextManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// stageRegistration sends c's registration in parts under change: alpha's and beta's texts in one
// part request and each of parts, the context's authority, as a staged part of its own.
func stageRegistration(c *contextClient, change string, parts [][]byte) {
	c.t.Helper()
	alpha, _ := listenerwire.EncodeCatchupTopicText(alphaTopic)
	beta, _ := listenerwire.EncodeCatchupTopicText(betaTopic)
	sendContextPart(c, listenerwire.CatchupVerbRegister, change,
		native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: alpha},
		native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: beta})
	for n, part := range parts {
		sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
	}
}

func wideProjects() []string {
	projects := make([]string, 45000)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%09d", i)
	}
	return projects
}

// wideContext is a context of rigSession whose authority takes three parts: 45,000 ten-byte project
// keys, the longest a key may be, in ascending order, encode past two authority parts and within
// three.
func wideContext(t *testing.T, r *rig) (*contextClient, [][]byte) {
	t.Helper()
	projects := wideProjects()
	c := r.contextClient(2, rigSession, native.ProjectScopePerson, projects...)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.authority)
	if err != nil || len(parts) != 3 {
		t.Fatalf("authority has %d parts (%v), want three", len(parts), err)
	}
	return c, parts
}

// A part request of a registration writes the creation record, and its manifest takes the
// challenge (case 1): the first part request of a new context's registration in parts writes the
// creation record, its parts store under that record, and its manifest is answered the challenge
// of that creation record with no write but the landing wait's sync. The registration in parts
// sent again under a new change id, with acknowledges set to that binding, stores its parts under
// the same creation record, and its manifest commits on that record's revision: the commit is the
// head key's next write after it, and the registration takes effect with its three authority parts
// and both topics. With the publish of each authority part's copy held back from the stream in turn,
// step 2 sends that copy again and goes no further, nor answers, until the stream has stored it:
// step 2 has each copy acknowledged before the commit. Held just before its write, the commit finds
// each authority part stored with its staged part's bytes at the bucket stream's leader: step 2
// copied each part, and each copy was stored, before the commit.
func TestAPartRequestWritesTheCreationRecordAndItsManifestTakesTheChallenge(t *testing.T) {
	r := newRig(t, rigConfig{})
	var commit atomic.Pointer[string]
	release := make(chan struct{})
	releaseCommit := sync.OnceFunc(func() { close(release) })
	steps := make(chan string, 8)
	var copying sync.Mutex
	copies, sends := map[string]int{}, map[string]int{}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		ClockSkew: new(time.Duration),
		BucketWriting: func(_ context.Context, subject string) {
			copying.Lock()
			defer copying.Unlock()
			n, armed := copies[subject]
			if !armed {
				return
			}
			if sends[subject]++; sends[subject] == 2 {
				steps <- fmt.Sprintf("authority part %d's copy sent again", n)
			}
		},
		RecordWriting: func(ctx context.Context, subject string) {
			if armed := commit.Load(); armed == nil || *armed != subject || !commit.CompareAndSwap(armed, nil) {
				return
			}
			steps <- "its commit"
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
	}})
	t.Cleanup(releaseCommit)
	c, parts := wideContext(t, r)
	change := newChangeID()
	stageRegistration(c, change, parts)
	created := r.writer.Head(c.sid, c.ctx)
	if created.Creation == nil || created.Value != nil {
		t.Fatalf("the first part request left the head %+v, want the creation record alone", created)
	}
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	fences := publishesOn(t, r, fenceSubject(t, c.sid))
	reply := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), alphaTopic, betaTopic))
	challenge := challenged(t, "the manifest over the creation record", reply)
	if challenge.Change != change || challenge.Challenge.Reason != native.ContextChallengeUnknown || challenge.Challenge.Revision != created.Revision || challenge.Challenge.State != headState(t, r, c) {
		t.Errorf("the manifest was answered %+v, want the unknown challenge of the creation record at %d", challenge, created.Revision)
	}
	fencedNothing(t, r, c, "the manifest over the creation record", created.Revision, before, fences, 1)

	acknowledged := newChangeID()
	stageRegistration(c, acknowledged, parts)
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != created.Revision {
		t.Fatalf("the acknowledged registration's part requests moved the head from %d to %d", created.Revision, h.Revision)
	}
	subject := c.contextSubject()
	commit.Store(&subject)
	withheld := make([]*testnats.Withheld, len(parts))
	copying.Lock()
	for n := range parts {
		key, err := native.ContextAuthorityKeySubject(c.sid, c.ctx, uint64(n))
		if err != nil {
			t.Fatal(err)
		}
		copies[key] = n
		withheld[n] = a.pinned.Withhold(key, "")
		t.Cleanup(withheld[n].Release)
	}
	copying.Unlock()
	answer := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		acknowledgingManifest(t, acknowledged, native.ContextChangeRegistration, uint64(len(parts)), &challenge.Challenge, alphaTopic, betaTopic))
	next := func() string {
		t.Helper()
		return testwait.Until(t, "the acknowledged manifest's next step", func() (string, bool) {
			select {
			case step := <-steps:
				return step, true
			case got := <-answer:
				return fmt.Sprintf("its answer %+v (%v)", got.answer, got.err), true
			default:
				return "", false
			}
		})
	}
	for n := range parts {
		if step, want := next(), fmt.Sprintf("authority part %d's copy sent again", n); step != want {
			t.Fatalf("with the copy of authority part %d held back from the stream, the acknowledged manifest reached %s, want %s", n, step, want)
		}
		withheld[n].Release()
	}
	if step := next(); step != "its commit" {
		t.Fatalf("with each authority part's copy stored, the acknowledged manifest reached %s, want its commit", step)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != created.Revision {
		t.Errorf("the head key moved from the creation record at %d to %d before the held commit", created.Revision, h.Revision)
	}
	authorityHolds(t, r, c, parts, "before the commit")
	releaseCommit()
	got := testwait.Receive(t, "the acknowledged manifest's answer", answer)
	if got.err != nil {
		t.Fatalf("the acknowledged manifest: %v", got.err)
	}
	result := admitted(t, "the acknowledged manifest", got.answer)
	head := r.writer.Head(c.sid, c.ctx)
	if result.Commit.Change != acknowledged || head.Value == nil || head.Value.Registration.ID != acknowledged || head.Value.Parts != 3 ||
		!slices.Equal(r.headTopics(c.sid, c.ctx, head.Value.Follows), []string{alphaTopic, betaTopic}) {
		t.Fatalf("the acknowledged manifest answered %+v and stored %+v, want its registration with three authority parts and two topics", result.Commit, head)
	}
	records := r.writer.Records(c.sid, c.ctx)
	if len(records) < 2 || records[0].Creation == nil || records[0].Revision != created.Revision ||
		records[1].Value == nil || records[1].Value.Registration.ID != acknowledged || records[1].Value.Registration.ContextRetirementPair != nil || records[1].Seq != result.Commit.Seq {
		t.Fatalf("the head subject holds %+v, want the creation record at %d and then the acknowledged registration's commit at %d", records, created.Revision, result.Commit.Seq)
	}
	authorityHolds(t, r, c, parts, "after the commit")
}

// A registration in parts of a session whose token answer names owner legion-infra and binding
// generation 3, its staged authority parts among its part requests, takes the challenge at its first
// manifest and commits at its manifest sent again under acknowledges: its authority parts are the
// staged parts' bytes, which a registration in one message stores too, and they decode against its
// context id to that owner and generation.
func TestARegistrationInPartsStoresItsOwnerAndGenerationInItsAuthorityParts(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextClientOf(1, rigSession, ownedAuthority())
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.authority)
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	stageRegistration(c, change, parts)
	challenge := challenged(t, "the manifest over the creation record", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), alphaTopic, betaTopic)))
	acknowledged := newChangeID()
	stageRegistration(c, acknowledged, parts)
	admitted(t, "the acknowledged manifest", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		acknowledgingManifest(t, acknowledged, native.ContextChangeRegistration, uint64(len(parts)), &challenge.Challenge, alphaTopic, betaTopic)))
	authorityHolds(t, r, c, parts, "after the commit")
	if got := storedAuthority(t, r, c.sid, c.ctx); got.Owner() != "legion-infra" || got.BindingGeneration() != 3 {
		t.Errorf("the registration in parts left authority parts of owner %q and generation %d, want legion-infra and 3", got.Owner(), got.BindingGeneration())
	}
}

// A registration in parts on the context id of no owner and generation 0 whose staged parts hold
// the seven-element text of owner legion-a takes the challenge at its first manifest, and is
// answered authority_mismatch at its manifest sent again under acknowledges: the head key holds
// only the creation record its part requests stored, and no authority key exists.
func TestARegistrationInPartsWhoseStagedOwnerTheContextIDDoesNotHashIsRefusedAtItsManifest(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, native.NewContextAuthority(c.authority.Scope(), c.authority.ReadOnly(), c.authority.Projects(), "legion-a", 0))
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	stageRegistration(c, change, parts)
	created := r.writer.Head(c.sid, c.ctx)
	if created.Creation == nil || created.Value != nil {
		t.Fatalf("the first part request left the head %+v, want the creation record alone", created)
	}
	challenge := challenged(t, "the manifest over the creation record", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), alphaTopic, betaTopic)))
	acknowledged := newChangeID()
	stageRegistration(c, acknowledged, parts)
	answer := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		acknowledgingManifest(t, acknowledged, native.ContextChangeRegistration, uint64(len(parts)), &challenge.Challenge, alphaTopic, betaTopic))
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
		raw, _ := json.Marshal(answer)
		t.Errorf("the acknowledged manifest over staged parts of owner legion-a was answered %s, want authority_mismatch", raw)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Creation == nil || h.Value != nil || h.Revision != created.Revision {
		t.Errorf("the refused manifest left the head %+v, want the creation record at %d alone", h, created.Revision)
	}
	noAuthorityParts(t, r, c, "the refused manifest")
}

// A registration in parts over the topics of the registration in force, whose staged parts hold the
// seven-element text of owner legion-a under the context id of no owner and generation 0, is
// answered authority_mismatch at its manifest, as the same registration in one message is, not the
// registration in force: that registration and its authority parts stay in force. The same
// registration in parts with the authority in force staged is answered the registration in force.
func TestARegistrationInPartsEqualToTheOneInForceIsRefusedWhereItsStagedOwnerTheContextIDDoesNotHash(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic, betaTopic)
	head := r.writer.Head(c.sid, c.ctx)
	inForce, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.authority)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, native.NewContextAuthority(c.authority.Scope(), c.authority.ReadOnly(), c.authority.Projects(), "legion-a", 0))
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	stageRegistration(c, change, staged)
	answer := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		manifestBody(t, change, native.ContextChangeRegistration, uint64(len(staged)), alphaTopic, betaTopic))
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
		raw, _ := json.Marshal(answer)
		t.Errorf("the manifest over staged parts of owner legion-a, equal in topics to the registration in force, was answered %s, want authority_mismatch", raw)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != head.Value.Registration.ID || h.Revision != head.Revision {
		t.Errorf("the refused manifest left the head %+v, want the registration %s in force at revision %d", h, head.Value.Registration.ID, head.Revision)
	}
	authorityHolds(t, r, c, inForce, "after the refused manifest")
	equal := newChangeID()
	stageRegistration(c, equal, inForce)
	for _, topic := range []string{alphaTopic, betaTopic} {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			t.Fatal(err)
		}
		key, err := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		forgetContextKey(t, r, key)
	}
	result := admitted(t, "the registration in parts equal to the one in force", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		manifestBody(t, equal, native.ContextChangeRegistration, uint64(len(inForce)), alphaTopic, betaTopic)))
	if result.Commit.Change != head.Value.Registration.ID {
		t.Errorf("the equal registration in parts was answered change %s, want the change in force %s", result.Commit.Change, head.Value.Registration.ID)
	}
}

// authorityHolds fails t unless each authority key of c holds, at the bucket stream's leader, the
// bytes of its part of parts, when names when the test reads them.
func authorityHolds(t *testing.T, r *rig, c *contextClient, parts [][]byte, when string) {
	t.Helper()
	for n := range parts {
		key, err := native.ContextAuthorityKeySubject(c.sid, c.ctx, uint64(n))
		if err != nil {
			t.Fatal(err)
		}
		part, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, key)
		if err != nil || !slices.Equal(part.Data, parts[n]) {
			t.Errorf("%s the authority part %d holds %d bytes (%v), want the staged part's %d", when, n, len(part.Data), err, len(parts[n]))
		}
	}
}

// forgetContextKey deletes subject's key as collection does: a deletion marker with its time to
// live, conditional on the key's last revision. The bucket's stream denies a message delete.
func forgetContextKey(t *testing.T, r *rig, subject string) {
	t.Helper()
	msg, err := catchup.LastBySubject(testnats.Context(t), r.js, catchuptest.ContextRecordsStream, subject)
	if err != nil {
		t.Fatal(err)
	}
	marker := bus.SubjectWrite{Subject: subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", msg.Sequence); err != nil {
		t.Fatal(err)
	}
}

func TestMultipartRegistrationReplaysBeforeReadingCollectedParts(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
	r.start("b", 1, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
	c, parts := wideContext(t, r)
	challengedChange := newChangeID()
	stageRegistration(c, challengedChange, parts)
	if head := r.writer.Head(c.sid, c.ctx); head.Creation == nil || head.Value != nil {
		t.Fatalf("staging holds head %+v, want only the creation record", head)
	}
	challenge := challenged(t, "the manifest of a new context", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		manifestBody(t, challengedChange, native.ContextChangeRegistration, uint64(len(parts)), alphaTopic, betaTopic)))
	change := newChangeID()
	stageRegistration(c, change, parts)
	beforeRetry := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: 0, Bytes: parts[0]})
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != beforeRetry {
		t.Errorf("retry of an acknowledged part wrote revision %d after %d", after, beforeRetry)
	}
	manifest := acknowledgingManifest(t, change, native.ContextChangeRegistration, uint64(len(parts)), &challenge.Challenge, alphaTopic, betaTopic)
	first := admitted(t, "multipart registration", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifest))
	head := r.writer.Head(c.sid, c.ctx)
	if head.Value == nil || head.Value.Parts != 3 || !slices.Equal(r.headTopics(c.sid, c.ctx, head.Value.Follows), []string{alphaTopic, betaTopic}) {
		t.Fatalf("multipart registration stored %+v, want its three authority parts and two topics", head)
	}
	for n := range parts {
		key, err := native.ContextStagedKeySubject(c.sid, c.ctx, change, uint64(n))
		if err != nil {
			t.Fatal(err)
		}
		forgetContextKey(t, r, key)
	}
	retry := admitted(t, "manifest retry after staging collection", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifest))
	if !sameCommit(first.Commit, retry.Commit) {
		t.Fatalf("manifest retry returned %+v, want original %+v", retry.Commit, first.Commit)
	}
	laterChange := newChangeID()
	for n, part := range parts {
		sendContextPart(c, listenerwire.CatchupVerbRegister, laterChange, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
	}
	later := admitted(t, "later multipart registration", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
		manifestBody(t, laterChange, native.ContextChangeRegistration, uint64(len(parts)), betaTopic)))
	alphaDigest, _ := native.TopicDigest(alphaTopic)
	alphaKey, _ := native.ContextTopicKeySubject(c.sid, c.ctx, alphaDigest)
	forgetContextKey(t, r, alphaKey)
	retry = admitted(t, "old manifest after a later registration", askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifest))
	if !sameCommit(first.Commit, retry.Commit) || r.writer.Head(c.sid, c.ctx).Value.Registration.ID != later.Commit.Change {
		t.Fatalf("old manifest returned %+v and changed the newer registration; want original %+v and latest %s", retry.Commit, first.Commit, later.Commit.Change)
	}
}

func TestTheLargestRegistrationInPartsCommitsAllTopicsAndAuthorityParts(t *testing.T) {
	r := newRig(t, rigConfig{storeRoom: 24 << 20})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
	c, parts := wideContext(t, r)
	topics := make([]string, 256)
	for i := range topics {
		prefix := fmt.Sprintf("notifications.%03d", i)
		topics[i] = prefix + strings.Repeat(`"`, native.SubjectMaxBytes-len(prefix))
	}
	// The client refuses at once a publish past the server's max_payload; the bound guards a send that
	// went out, which a handler that never answers would otherwise hold to the test's deadline.
	whole := encode(t, c.registerRequest(topics...))
	sendCtx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
	_, err := c.conn.RequestWithContext(sendCtx, c.subject(listenerwire.CatchupVerbRegister), whole)
	cancel()
	if !errors.Is(err, natsgo.ErrMaxPayload) {
		t.Fatalf("case 1's registration sent as one register request of %d bytes ended %v, want the refusal of the server's max_payload, %d bytes", len(whole), err, c.conn.MaxPayload())
	}
	stage := func(change string) {
		t.Helper()
		for from := 0; from < len(topics); from += 120 {
			items := make([]native.ContextPartItem, 0, 120)
			for _, topic := range topics[from:min(from+120, len(topics))] {
				text, err := listenerwire.EncodeCatchupTopicText(topic)
				if err != nil {
					t.Fatal(err)
				}
				if len(text) != 4032 {
					t.Fatalf("a maximum topic text holds %d bytes, want 4032", len(text))
				}
				items = append(items, native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
			}
			body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: items})
			if err != nil || len(body) > 524288 {
				t.Fatalf("a topic part request holds %d bytes, %v; want at most 524288", len(body), err)
			}
			sendContextPart(c, listenerwire.CatchupVerbRegister, change, items...)
		}
		for n, part := range parts {
			sendContextPart(c, listenerwire.CatchupVerbRegister, change,
				native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
		}
	}
	change := newChangeID()
	stage(change)
	created := r.writer.Head(c.sid, c.ctx)
	if created.Creation == nil || created.Value != nil {
		t.Fatalf("the staged registration left %+v, want only its creation record", created)
	}
	challenge := challenged(t, "the largest manifest without acknowledges",
		askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
			manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), topics...)))
	if challenge.Challenge.Revision != created.Revision {
		t.Fatalf("the manifest challenged revision %d, want its creation record at %d", challenge.Challenge.Revision, created.Revision)
	}
	acknowledged := newChangeID()
	stage(acknowledged)
	result := admitted(t, "the largest acknowledged manifest",
		askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
			acknowledgingManifest(t, acknowledged, native.ContextChangeRegistration, uint64(len(parts)), &challenge.Challenge, topics...)))
	current := r.writer.Head(c.sid, c.ctx)
	if current.Value == nil || current.Value.Parts != 3 || len(current.Value.Registration.Accepted) != 256 ||
		!slices.Equal(r.headTopics(c.sid, c.ctx, current.Value.Follows), topics) {
		t.Fatalf("the largest registration answered %+v and left %+v; want all 256 topics and three authority parts", result.Commit, current)
	}
	body, err := listenerwire.EncodeCatchup(*current.Value)
	if err != nil || len(body) > listenerwire.CatchupContextHeadMaxBytes {
		t.Fatalf("the committed head holds %d bytes, %v; want at most %d", len(body), err, listenerwire.CatchupContextHeadMaxBytes)
	}
	for n, want := range parts {
		key, err := native.ContextAuthorityKeySubject(c.sid, c.ctx, uint64(n))
		if err != nil {
			t.Fatal(err)
		}
		part, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, key)
		if err != nil || !slices.Equal(part.Data, want) {
			t.Errorf("authority part %d holds %d bytes, %v; want its %d staged bytes", n, len(part.Data), err, len(want))
		}
	}
	tail := c.tailCheck()
	if tail.Result == nil || tail.Result.Registration.Change != acknowledged || tail.Result.Registration.Seq != result.Commit.RegistrationSeq {
		t.Fatalf("the tail check answered %+v, want the largest committed registration %+v", tail, result.Commit)
	}
	client := &bus.Client{Conn: r.operator}
	head := catchuptest.HeadKey(t, c.sid, c.ctx)
	keys := map[uint64]string{}
	for from := uint64(1); ; {
		msg, err := client.NextBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, ">", from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("read %s from %d: %v", catchuptest.ContextRecordsStream, from, err)
		}
		from = msg.Sequence + 1
		if msg.Subject != head && msg.Subject != native.ContextSyncKeySubject {
			keys[msg.Sequence] = msg.Subject
		}
	}
	for from := uint64(1); ; {
		msg, err := client.NextBySubject(testnats.Context(t), bus.Stream, ">", from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("read %s from %d: %v", bus.Stream, from, err)
		}
		from = msg.Sequence + 1
		for _, source := range msg.Header["Nats-Stream-Source"] {
			if origin, ok := contextstate.ReadSourceOrigin(source, catchuptest.ContextRecordsStream, ""); ok && keys[origin.Revision] != "" {
				t.Errorf("%s holds at %d, on %s, the key %s, want no topic, authority or staged-part key among the sourced messages", bus.Stream, msg.Sequence, msg.Subject, keys[origin.Revision])
			}
		}
	}
}
