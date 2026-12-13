//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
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
	manifest := native.ContextManifest{Change: change, Kind: kind, Parts: parts, Topics: []native.ContextManifestTopic{}}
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

func forgetContextKey(t *testing.T, r *rig, subject string) {
	t.Helper()
	msg, err := catchup.LastBySubject(testnats.Context(t), r.js, catchuptest.ContextRecordsStream, subject)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(testnats.Context(t), msg.Sequence); err != nil {
		t.Fatal(err)
	}
}

func TestMultipartRegistrationReplaysBeforeReadingCollectedParts(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{env: []string{catchup.ClockSkewSetting + "=0s"}})
	r.start("b", 1, replicaConfig{env: []string{catchup.ClockSkewSetting + "=0s"}})
	projects := make([]string, 6000)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%06d%s", i, strings.Repeat("X", 85))
	}
	c := r.contextClient(2, rigSession, native.ProjectScopePerson, projects...)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, projects)
	if err != nil || len(parts) != 3 {
		t.Fatalf("authority has %d parts (%v), want three", len(parts), err)
	}
	change := newChangeID()
	alpha, _ := listenerwire.EncodeCatchupTopicText(alphaTopic)
	beta, _ := listenerwire.EncodeCatchupTopicText(betaTopic)
	sendContextPart(c, listenerwire.CatchupVerbRegister, change,
		native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: alpha},
		native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: beta})
	if head := r.writer.Head(c.sid, c.ctx); head.Creation == nil || head.Value != nil {
		t.Fatalf("staging holds head %+v, want only the creation record", head)
	}
	for n, part := range parts {
		sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
	}
	beforeRetry := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: 0, Bytes: parts[0]})
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != beforeRetry {
		t.Errorf("retry of an acknowledged part wrote revision %d after %d", after, beforeRetry)
	}
	manifest := manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), alphaTopic, betaTopic)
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
