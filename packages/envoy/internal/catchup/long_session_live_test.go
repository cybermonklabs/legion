//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The context of the longest session id (case 20): N's session id is NativeSessionIDMaxBytes long,
// at least 253 bytes, on servers that keep nats-server's default max_control_line. N registers 256
// topics of the longest subject with its authority in staged parts, as a registration in parts: the
// manifest of the new context takes the challenge, and the registration in parts sent again
// acknowledging it commits. N then unfollows one of those topics, follows a topic new to it, and its
// partition owner's retirement request retires it. Every part request is answered with each of its
// items stored, every manifest and change is answered and stored, and the owner's request is stored
// and commits the retirement. Each topic text key the bucket holds for N is at most 161 bytes, N's
// head key is as long as its head subject, and N's largest head, the confirmation of its
// registration in parts, is stored at its head key and, by the source, at its head subject.
func TestTheLongestSessionsContextRegistersInPartsFollowsUnfollowsAndRetires(t *testing.T) {
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	if len(longest) < 253 {
		t.Fatalf("the longest native session id holds %d bytes, want at least 253", len(longest))
	}
	r := newRig(t, rigConfig{sessions: []string{longest}})
	r.start("a", 0, recoveryReplicaConfig())
	projects := make([]string, 45000)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%09d", i)
	}
	c := r.contextClient(2, longest, native.ProjectScopePerson, projects...)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, projects)
	if err != nil || len(parts) < 2 {
		t.Fatalf("the authority has %d parts (%v), want more than one", len(parts), err)
	}
	topics := make([]string, 256)
	for i := range topics {
		prefix := fmt.Sprintf("notifications.%03d", i)
		topics[i] = prefix + strings.Repeat(`"`, native.SubjectMaxBytes-len(prefix))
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
				items = append(items, native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
			}
			sendContextPart(c, listenerwire.CatchupVerbRegister, change, items...)
		}
		for n, part := range parts {
			sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
		}
	}
	change := newChangeID()
	stage(change)
	challenge := challenged(t, "the manifest of the new context",
		askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), topics...)))
	acknowledged := newChangeID()
	stage(acknowledged)
	registered := admitted(t, "the acknowledged manifest",
		askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister,
			acknowledgingManifest(t, acknowledged, native.ContextChangeRegistration, uint64(len(parts)), &challenge.Challenge, topics...)))
	largest := testwait.Until(t, "the confirmation of N's registration at its head key", func() (catchuptest.StoredHead, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h, h.Value != nil && h.Value.Registration.ID == acknowledged && h.Value.Registration.ContextRetirementPair != nil
	})
	if v := largest.Value; v.Parts != uint64(len(parts)) || len(v.Registration.Accepted) != 256 || len(v.Change.Topics) != 256 ||
		!slices.Equal(r.headTopics(c.sid, c.ctx, v.Follows), topics) {
		t.Fatalf("the acknowledged manifest answered %+v and left %+v, want its registration of 256 topics and %d authority parts", registered.Commit, largest, len(parts))
	}
	authorityHolds(t, r, c, parts, "after the registration")
	client := &bus.Client{Conn: r.operator}
	key, err := client.MessageAt(testnats.Context(t), catchuptest.ContextRecordsStream, largest.Revision)
	if err != nil {
		t.Fatalf("read the confirmation at N's head key, revision %d: %v", largest.Revision, err)
	}
	subject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(key.Subject) != len(subject) || !strings.Contains(key.Subject, longest) {
		t.Fatalf("N's head key %s is %d bytes and its head subject %s %d, want both as long, the key naming the session", key.Subject, len(key.Subject), subject, len(subject))
	}
	landed := r.writer.Landed(c.sid, c.ctx, largest.Revision)
	sourced, err := client.MessageAt(testnats.Context(t), bus.Stream, landed)
	if err != nil {
		t.Fatalf("read the confirmation's record at %d: %v", landed, err)
	}
	t.Logf("N's largest head, its registration's confirmation, holds %d bytes at a head key of %d bytes", len(key.Data), len(key.Subject))
	if !slices.Equal(sourced.Data, key.Data) {
		t.Errorf("the confirmation's record at N's head subject holds %d bytes and its head key %d, want the same head", len(sourced.Data), len(key.Data))
	}

	newcomer := "notifications.256" + strings.Repeat(`"`, native.SubjectMaxBytes-len("notifications.256"))
	c.unfollowed(topics[0])
	c.followed(newcomer)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || !slices.Equal(r.headTopics(c.sid, c.ctx, h.Value.Follows), append(slices.Clone(topics[1:]), newcomer)) {
		t.Fatalf("the unfollow and the follow left %+v, want the 255 topics left and the new one followed", h)
	}

	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 1, Revision: r.writer.Head(c.sid, c.ctx).Revision}
	body := encode(t, request)
	seq := r.writer.Notification(native.RetirementRequestSubject(0), body)
	if stored, err := client.MessageAt(testnats.Context(t), bus.Stream, seq); err != nil || !slices.Equal(stored.Data, body) {
		t.Fatalf("the owner's retirement request of %d bytes is stored as %d bytes at %d (%v), want its body", len(body), len(stored.Data), seq, err)
	}
	consumer, err := r.js.Consumer(testnats.Context(t), bus.Stream, topology.CatchupRetirementsDurable)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the owner's retirement request to be acknowledged", func() (uint64, bool) {
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= seq
	})
	retired := r.writer.Head(c.sid, c.ctx)
	if retired.Value == nil {
		t.Fatalf("the owner's retirement request at %d, once acknowledged, left N's head at %d with no value, want its retirement of term %d on revision %d", seq, retired.Revision, request.Term, request.Revision)
	}
	if v := retired.Value; v.Status != listenerwire.CatchupStatusRetired || v.Retirement == nil || v.Retirement.Term != request.Term || v.Retirement.Revision != request.Revision {
		t.Fatalf("the owner's retirement request at %d, once acknowledged, left N's head at %d %s with retirement %+v, want its retirement of term %d on revision %d", seq, retired.Revision, v.Status, v.Retirement, request.Term, request.Revision)
	}
	retiredTail(t, r, c, "the tail check of N after its owner's retirement", r.writer.Landed(c.sid, c.ctx, retired.Revision))

	stream, err := r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(testnats.Context(t), jetstream.WithSubjectFilter("$KV."+native.ContextRecordsBucket+".>"))
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]int{}
	for _, digest := range topicDigests(t, append(slices.Clone(topics), newcomer)) {
		texts[digest] = 0
	}
	var long []string
	for subject := range info.State.Subjects {
		tokens := strings.Split(subject, ".")
		digest := tokens[len(tokens)-1]
		if _, ok := texts[digest]; !ok {
			continue
		}
		texts[digest]++
		if len(subject) > 161 {
			long = append(long, subject)
		}
	}
	if len(long) > 0 {
		t.Errorf("%d of N's topic text keys run past 161 bytes, %s among them with %d", len(long), long[0], len(long[0]))
	}
	for digest, keys := range texts {
		if keys != 1 {
			t.Errorf("the bucket holds %d keys of the topic text %s, want one", keys, digest)
		}
	}
}
