// The named key-value writes of one key of a bucket, as methods of a Client on its connection, for a
// caller that holds no bucket handle: UpdateKey, PutKey, UpdateKeyAtStreamSequence,
// CreateKeyAtStreamSequence, PutKeyIfSubjectAt and PutKeyIfSubjectEmpty. The catch-up service writes
// envoy_context_records through them: each write of a key that carries no Nats-TTL is one of them,
// and a deletion marker that must carry one is PublishIfLastSubjectSequence on the key's own
// subject.
//
// Each write is one publish to the key's subject, $KV.<bucket>.<key>, of the bucket's stream,
// KV_<bucket>, as nats.go's own writes of a key are, with Nats-Expected-Stream naming that stream
// and no Nats-Msg-Id, and it is sent once (storeOnce): a write whose answer is lost is
// ErrUnacknowledged, and its caller reads the key back. A write a condition refuses is
// ErrWrongLastSequence, or for PutKeyIfSubjectAt and PutKeyIfSubjectEmpty ErrSubjectInFlight, one
// the bucket's stream refuses at its byte limit is ErrBucketFull beside ErrStreamRefused, and none
// stores anything.

package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// ErrZeroRevision is the refusal of a write that names revision 0 of the key it replaces
// (UpdateKeyAtStreamSequence) or of the subject it stores under (PutKeyIfSubjectAt), before
// anything is sent.
var ErrZeroRevision = errors.New("bus: a write names revision 0 of the key it replaces or stores under")

// ErrSubjectInFlight is PutKeyIfSubjectAt refused because another write that expects the same
// subject is still in flight at the stream's leader, which refuses a second expectation of one
// subject until the first is applied (nats-server v2.15.4 server/jetstream_batching.go 823-835,
// error 10164): the subject may be unchanged, so the caller reads it again before it sends again.
var ErrSubjectInFlight = errors.New("bus: another write that expects the same subject is still in flight")

// PutKeyIfSubjectAt stores value under key of bucket, whatever the key holds, only while subject,
// another subject of the bucket's stream, holds last as its last sequence: one publish to the key's
// subject carrying Nats-Expected-Last-Subject-Sequence last and
// Nats-Expected-Last-Subject-Sequence-Subject subject. A write of any other subject leaves it able
// to store; a write of subject since last refuses it with ErrWrongLastSequence, and one still in
// flight with ErrSubjectInFlight. last 0 is ErrZeroRevision, refused before anything is sent:
// nothing stores under a subject that holds no message. Its other refusals are UpdateKey's, and a
// subject NATS does not accept is ErrInvalidSubject, refused before anything is sent.
func (c *Client) PutKeyIfSubjectAt(ctx context.Context, bucket, key string, value []byte, subject string, last uint64) (uint64, error) {
	if last == 0 {
		return 0, fmt.Errorf("bus: write %s of bucket %s while %s is at 0: %w", key, bucket, subject, ErrZeroRevision)
	}
	return c.putKeyIfSubject(ctx, bucket, key, value, subject, last)
}

// PutKeyIfSubjectEmpty stores value under key of bucket, whatever the key holds, only while
// subject, another subject of the bucket's stream, holds no message: one publish to the key's
// subject carrying Nats-Expected-Last-Subject-Sequence 0 and Nats-Expected-Last-Subject-Sequence-
// Subject subject. Any message of subject, a delete marker included, refuses it with
// ErrWrongLastSequence, and a write of subject still in flight with ErrSubjectInFlight; its other
// refusals are PutKeyIfSubjectAt's. The leader can take an expectation of 0 over a record it
// cannot read (nats-io/nats-server#9072), so a caller sends it through the guard (CreateIfAbsent)
// on subject.
func (c *Client) PutKeyIfSubjectEmpty(ctx context.Context, bucket, key string, value []byte, subject string) (uint64, error) {
	return c.putKeyIfSubject(ctx, bucket, key, value, subject, 0)
}

// putKeyIfSubject stores value under key of bucket only while subject holds last as its last
// sequence, 0 for no message.
func (c *Client) putKeyIfSubject(ctx context.Context, bucket, key string, value []byte, subject string, last uint64) (uint64, error) {
	what := fmt.Sprintf("while %s is at %d", subject, last)
	if err := checkSubject(subject); err != nil {
		return 0, fmt.Errorf("bus: write %s of bucket %s %s: %w", key, bucket, what, err)
	}
	stored, err := c.writeKey(ctx, bucket, key, value, what, func(header nats.Header) {
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(last, 10))
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, subject)
	})
	if refusal := (*jetstream.APIError)(nil); errors.As(err, &refusal) && refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant {
		return 0, fmt.Errorf("bus: write %s of bucket %s %s: %w: %w", key, bucket, what, ErrSubjectInFlight, refusal)
	}
	return stored, err
}

// UpdateKey stores value under key of bucket only while the key's last revision, the last sequence
// of its subject in the bucket's stream, is revision: 0 while the key holds no message, and a
// delete or purge marker's revision while one stands. It answers the revision it stored. A key
// outside nats.go's alphabet is ErrInvalidKey and a bucket name that would not stay one token is
// ErrInvalidSubject, each refused before anything is sent; its other errors are storeOnce's.
func (c *Client) UpdateKey(ctx context.Context, bucket, key string, value []byte, revision uint64) (uint64, error) {
	return c.writeKey(ctx, bucket, key, value, fmt.Sprintf("at its revision %d", revision), func(header nats.Header) {
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(revision, 10))
	})
}

// PutKey stores value under key of bucket whatever the key holds, and answers the revision it
// stored. Its refusals are UpdateKey's.
func (c *Client) PutKey(ctx context.Context, bucket, key string, value []byte) (uint64, error) {
	return c.writeKey(ctx, bucket, key, value, "whatever it holds", nil)
}

// UpdateKeyAtStreamSequence is UpdateKey at revision on the one append that is conditional on the
// bucket stream's last sequence streamLast too: a write of any key of the bucket since streamLast
// refuses it, as a write of its own key since revision does, each with ErrWrongLastSequence.
// Revision 0 is ErrZeroRevision, refused before anything is sent.
func (c *Client) UpdateKeyAtStreamSequence(ctx context.Context, bucket, key string, value []byte, revision, streamLast uint64) (uint64, error) {
	if revision == 0 {
		return 0, fmt.Errorf("bus: write %s of bucket %s at the stream's last sequence %d: %w", key, bucket, streamLast, ErrZeroRevision)
	}
	return c.writeKey(ctx, bucket, key, value, fmt.Sprintf("at its revision %d and the stream's last sequence %d", revision, streamLast), func(header nats.Header) {
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(revision, 10))
		header.Set(jetstream.ExpectedLastSeqHeader, strconv.FormatUint(streamLast, 10))
	})
}

// CreateKeyAtStreamSequence stores value under key of bucket only while the key holds no message,
// a delete marker included, on the one append that is conditional on the bucket stream's last
// sequence streamLast too: the create UpdateKeyAtStreamSequence refuses, at revision 0. A write of
// any key of the bucket since streamLast refuses it, as any message of key does, each with
// ErrWrongLastSequence. Its other refusals are UpdateKey's.
func (c *Client) CreateKeyAtStreamSequence(ctx context.Context, bucket, key string, value []byte, streamLast uint64) (uint64, error) {
	return c.writeKey(ctx, bucket, key, value, fmt.Sprintf("while it holds nothing and at the stream's last sequence %d", streamLast), func(header nats.Header) {
		header.Set(jetstream.ExpectedLastSubjSeqHeader, "0")
		header.Set(jetstream.ExpectedLastSeqHeader, strconv.FormatUint(streamLast, 10))
	})
}

// writeKey sends value to key's subject of bucket's stream under the conditions condition sets on
// its headers, none where condition is nil, and names each error by the key, the bucket and what.
func (c *Client) writeKey(ctx context.Context, bucket, key string, value []byte, what string, condition func(nats.Header)) (uint64, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: write %s of bucket %s %s: %w", key, bucket, what, err)
	}
	if err := checkName("bucket", bucket); err != nil {
		return 0, named(err)
	}
	if !natsKeyValid(key) {
		return 0, named(fmt.Errorf("%w: %q", ErrInvalidKey, key))
	}
	subject := "$KV." + bucket + "." + key
	if err := checkSubject(subject); err != nil {
		return 0, named(err)
	}
	stream := "KV_" + bucket
	header := nats.Header{}
	header.Set(jetstream.ExpectedStreamHeader, stream)
	if condition != nil {
		condition(header)
	}
	ack, err := c.storeOnce(ctx, stream, &nats.Msg{Subject: subject, Header: header, Data: value}, named)
	return ack.Sequence, err
}
