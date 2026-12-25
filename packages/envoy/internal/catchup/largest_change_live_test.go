//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// bucketLatency is what V84's case (45) adds to the servers' own time for each request a replica
// sends to the bucket.
const bucketLatency = 10 * time.Millisecond

// halfRequestTime is the most each request of the largest change takes at the default
// request_time (R7).
const halfRequestTime = catchup.DefaultRequestTime / 2

// delayBucket makes each request of p to the cluster, the bucket's among them, take bucketLatency
// more than the servers' own time: the proxies of its storage and pinned connections hold what
// crosses them half of it each way, and its answering connection reaches the cluster through the
// storage connection's proxy.
func delayBucket(p *replica) {
	p.proxy.SetLatency(bucketLatency)
	p.pinned.SetLatency(bucketLatency)
}

// largestTopics is the 256 topics of the largest change, each length bytes long: notifications.,
// a three-digit index, and for a third of them a * token, filled to length with fill.
func largestTopics(length int, fill string) []string {
	topics := make([]string, listenerwire.CatchupTopicsMax)
	for i := range topics {
		prefix := fmt.Sprintf("notifications.%03d", i)
		if i%3 == 1 {
			prefix += ".*."
		}
		topics[i] = prefix + strings.Repeat(fill, length-len(prefix))
	}
	return topics
}

// timedRequest sends body on c's verb subject and answers the reply, failing t where the reply came
// later than halfRequestTime after the send.
func timedRequest(t *testing.T, c *contextClient, what string, verb listenerwire.CatchupVerb, body []byte) *natsgo.Msg {
	t.Helper()
	if len(body) > native.ContextPartRequestMaxBytes {
		t.Fatalf("%s holds %d bytes, past the body's %d", what, len(body), native.ContextPartRequestMaxBytes)
	}
	sent := time.Now()
	msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(verb), body)
	took := time.Since(sent).Round(time.Millisecond)
	if err != nil {
		t.Fatalf("%s, of %d bytes, ended %v after %s", what, len(body), err, took)
	}
	if took > halfRequestTime {
		t.Fatalf("%s, of %d bytes, was answered after %s, past half of request_time, %s", what, len(body), took, halfRequestTime)
	}
	t.Logf("%s, of %d bytes, was answered after %s", what, len(body), took)
	return msg
}

// registrationAnswer is msg, the reply to a registration or its manifest, decoded.
func registrationAnswer(t *testing.T, msg *natsgo.Msg) registrationReply {
	t.Helper()
	answer, err := decodeContextReply[listenerwire.CatchupRegisterResult](msg)
	if err != nil {
		t.Fatalf("decode the registration's answer %q: %v", msg.Data, err)
	}
	return answer
}

// stageLargest sends c's registration in parts under change, each request timed (timedRequest):
// topics' texts in part requests each as full as native.ContextPartRequestMaxBytes holds, then each
// of parts, the context's authority, as a staged part of its own.
func stageLargest(t *testing.T, c *contextClient, change string, topics []string, parts [][]byte) {
	t.Helper()
	requests := 0
	send := func(items []native.ContextPartItem) {
		t.Helper()
		body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: items})
		if err != nil {
			t.Fatal(err)
		}
		requests++
		what := fmt.Sprintf("part request %d of change %s, of %d items", requests, change, len(items))
		msg := timedRequest(t, c, what, listenerwire.CatchupVerbRegister, body)
		answer, err := native.DecodeContextPartAnswer(msg.Data)
		if err != nil {
			refusal, decodeErr := native.DecodeContextRefusal(msg.Data)
			t.Fatalf("%s was answered %q, %+v (%v); want its part answer", what, msg.Data, refusal, decodeErr)
		}
		if answer.Change != change || answer.Stored != uint64(len(items)) {
			t.Fatalf("%s was answered %+v, want %d stored for %s", what, answer, len(items), change)
		}
	}
	var items []native.ContextPartItem
	for _, topic := range topics {
		text, err := listenerwire.EncodeCatchupTopicText(topic)
		if err != nil {
			t.Fatal(err)
		}
		item := native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text}
		if _, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: append(items, item)}); err != nil {
			send(items)
			items = nil
		}
		items = append(items, item)
	}
	send(items)
	for n, part := range parts {
		send([]native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part}})
	}
}

// largestBody is request with largestTopics of the longest length, filled with x, at which the
// request encodes within native.ContextPartRequestMaxBytes, and its first topics one x longer each,
// so that the request encodes in exactly native.ContextPartRequestMaxBytes.
func largestBody(t *testing.T, request listenerwire.CatchupRegisterRequest) listenerwire.CatchupRegisterRequest {
	t.Helper()
	low, high := len("notifications.000.*.")+1, native.SubjectMaxBytes
	for low < high {
		mid := (low + high + 1) / 2
		request.Topics = largestTopics(mid, "x")
		if len(encode(t, request)) <= native.ContextPartRequestMaxBytes {
			low = mid
		} else {
			high = mid - 1
		}
	}
	request.Topics = largestTopics(low, "x")
	short := native.ContextPartRequestMaxBytes - len(encode(t, request))
	if short < 0 || short >= len(request.Topics) {
		t.Fatalf("topics of %d bytes leave a registration %d bytes short of the body's %d, want 0 to %d", low, short, native.ContextPartRequestMaxBytes, len(request.Topics)-1)
	}
	for n := range short {
		request.Topics[n] += "x"
	}
	if body := encode(t, request); len(body) != native.ContextPartRequestMaxBytes {
		t.Fatalf("the largest registration holds %d bytes, want the body's %d", len(body), native.ContextPartRequestMaxBytes)
	}
	return request
}

// requireLargestStored fails t unless c's head holds the registration of change in force, with
// parts authority parts and topics accepted, each text held with its follower index key and, for a
// topic with a * token, its pattern index key.
func requireLargestStored(t *testing.T, r *rig, c *contextClient, change string, parts uint64, topics []string) {
	t.Helper()
	head := r.writer.Head(c.sid, c.ctx)
	if head.Value == nil || head.Value.Registration.ID != change || head.Value.Parts != parts ||
		len(head.Value.Registration.Accepted) != len(topics) || !slices.Equal(r.headTopics(c.sid, c.ctx, head.Value.Follows), slices.Sorted(slices.Values(topics))) {
		t.Fatalf("the largest registration left %+v; want change %s in force with its %d topics and %d authority parts", head, change, len(topics), parts)
	}
	for _, topic := range topics {
		pattern := slices.Contains(strings.Split(topic, "."), "*")
		follower, patternKey := indexKeysOf(t, c, topic, pattern)
		collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
		collectionPresent(t, r, follower)
		if pattern {
			collectionPresent(t, r, patternKey)
		}
	}
}

// The largest change under added latency (V84, catchup-v-records case 45), in parts. The rig delays
// every request of the replica to the bucket by 10 milliseconds (delayBucket). Each request of a
// registration of 256 topics, a third of them with a * token, is answered within half of the
// default request_time, 20 seconds, and the registration commits with no unavailable answer. The
// topics are of contracts.SubjectMaxBytes bytes of ", which the registration's encoder writes as two
// bytes, so the registration as one request is past twice the 524,288-byte body, and the authority
// array is of three parts; the registration is staged in part requests each as full as the body
// holds and in three staged parts, its manifest takes the new context's challenge, and the
// registration staged again under a change that acknowledges that challenge commits by its
// manifest.
func TestTheLargestChangeInPartsAnswersEachRequestWithinHalfItsRequestTime(t *testing.T) {
	r := newRig(t, rigConfig{bound: []testnats.SessionContext{boundContext(t, rigSession, native.ProjectScopePerson, wideProjects()...)}})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
	c, parts := wideContext(t, r)
	topics := largestTopics(native.SubjectMaxBytes, `"`)
	if whole := encode(t, c.registerRequest(topics...)); len(whole) <= 2*native.ContextPartRequestMaxBytes {
		t.Fatalf("the registration as one request holds %d bytes, want past twice the body's %d", len(whole), native.ContextPartRequestMaxBytes)
	}
	delayBucket(a)

	change := newChangeID()
	stageLargest(t, c, change, topics, parts)
	challenge := challenged(t, "the largest manifest without acknowledges", registrationAnswer(t,
		timedRequest(t, c, "the manifest of change "+change, listenerwire.CatchupVerbRegister,
			manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), topics...))))
	acknowledged := newChangeID()
	stageLargest(t, c, acknowledged, topics, parts)
	admitted(t, "the largest acknowledged manifest", registrationAnswer(t,
		timedRequest(t, c, "the manifest of change "+acknowledged, listenerwire.CatchupVerbRegister,
			acknowledgingManifest(t, acknowledged, native.ContextChangeRegistration, uint64(len(parts)), &challenge.Challenge, topics...))))
	requireLargestStored(t, r, c, acknowledged, uint64(len(parts)), topics)
}

// The largest change under added latency (V84, catchup-v-records case 45), in one request. The rig
// delays every request of the replica to the bucket by 10 milliseconds (delayBucket). Each request
// of a registration of 256 topics, a third of them with a * token, as long as the largest body of
// at most 524,288 bytes holds, is answered within half of the default request_time, 20 seconds,
// the first request taking the challenge and the one that acknowledges it committing with no
// unavailable answer.
func TestTheLargestChangeInOneRequestAnswersEachRequestWithinHalfItsRequestTime(t *testing.T) {
	r := newRig(t, rigConfig{bound: []testnats.SessionContext{boundContext(t, rigSession, "person", contextProjects(0)...)}})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
	c := r.contextOf(1, rigSession, 0)
	delayBucket(a)

	first := largestBody(t, c.registerRequest())
	challenge := challenged(t, "the largest registration without acknowledges", registrationAnswer(t,
		timedRequest(t, c, "the registration of change "+first.Change, listenerwire.CatchupVerbRegister, encode(t, first))))
	request := largestBody(t, acknowledging(first, challenge.Challenge))
	admitted(t, "the largest acknowledged registration", registrationAnswer(t,
		timedRequest(t, c, "the registration of change "+request.Change, listenerwire.CatchupVerbRegister, encode(t, request))))
	requireLargestStored(t, r, c, request.Change, 1, request.Topics)
}
