// The named key-value writes of one key of a bucket, as methods of a Client on its connection, for a
// caller that holds no bucket handle: UpdateKey, PutKey, UpdateKeyAtStreamSequence and
// CreateKeyAtStreamSequence. The catch-up service writes envoy_context_records through them: each
// write of a key that carries no Nats-TTL is one of them, and a deletion marker that must carry one
// is PublishIfLastSubjectSequence or PublishIfLastSubjectAndStreamSequence on the key's own subject.
//
// Each write is one publish to the key's subject, $KV.<bucket>.<key>, of the bucket's stream,
// KV_<bucket>, as nats.go's own writes of a key are, with Nats-Expected-Stream naming that stream
// and no Nats-Msg-Id, and it is sent once (storeOnce): a write whose answer is lost is
// ErrUnacknowledged, and its caller reads the key back. A write a condition refuses is
// ErrWrongLastSequence, and stores nothing.

package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// ErrZeroRevision is the refusal of UpdateKeyAtStreamSequence at revision 0, before anything is
// sent: an update names a value of its key that it replaces.
var ErrZeroRevision = errors.New("bus: an update at the stream's last sequence names revision 0 of its key")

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
