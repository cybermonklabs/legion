package buckets

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/jsm.go"
	jsmbackup "github.com/nats-io/jsm.go/backup"
)

// snapshot takes stream's snapshot into bucketDir. jsm.go waits for the hub's end marker with no
// bound of its own, and a reconnect of the connection can lose that marker, so a snapshot that
// receives nothing more for w.request ends here.
func snapshot(ctx context.Context, w waits, stream *jsm.Stream, bucketDir string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silence := w.clock.AfterFunc(w.request, func() {
		cancel(fmt.Errorf("the hub sent nothing more for %s, and its end marker has not come: the bucket is unchanged, so run the backup again into a new directory", w.request))
	})
	defer silence.Stop()
	var received atomic.Uint64
	received.Store(math.MaxUint64)
	_, err := stream.SnapshotToDirectory(ctx, bucketDir, jsm.SnapshotNotify(func(p jsm.SnapshotProgress) {
		// jsm.go also notifies once a second while nothing arrives.
		if bytes := p.BytesReceived(); received.Swap(bytes) != bytes {
			silence.Reset(w.request)
		}
	}))
	if cause := context.Cause(ctx); err != nil && cause != nil {
		return cause
	}
	return err
}

// proveArchive reads the archive in bucketDir, whose files readArchive read as a, to its end marker,
// and returns it with what a restore of it gives: the messages the archive itself holds and, for a
// bucket with an age, when each of them expires. The state in the meta file is of the snapshot's
// start, and a message that expired before the snapshot reached it is in that state's count alone.
// An archive that does not read to its end, or whose restore the count and the last sequence cannot
// judge, is an error, so that neither `buckets restore` nor `buckets recreate` deletes a bucket for it.
func proveArchive(bucketDir string, a Archive) (Archive, error) {
	if a.ownLifetimes {
		return Archive{}, errors.New("its stream allows a message a lifetime of its own, so no count shows whether a restore of it is whole")
	}
	path, err := jsm.SnapshotDataPath(bucketDir)
	if err != nil {
		return Archive{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Archive{}, err
	}
	defer func() { _ = f.Close() }()
	a.Messages, a.expires, a.firstSeq = 0, nil, a.LastSeq+1
	var lastSeq uint64
	decoder := jsmbackup.NewDecoder(f)
	for {
		item, err := decoder.Next()
		if err != nil {
			return Archive{}, fmt.Errorf("it does not read to its end: %w", err)
		}
		switch item := item.(type) {
		case *jsmbackup.State:
			lastSeq = item.State.LastSeq
		case *jsmbackup.Message:
			a.firstSeq = min(a.firstSeq, item.Seq)
			a.Messages++
			lastSeq = max(lastSeq, item.Seq)
			if a.maxAge > 0 {
				a.expires = append(a.expires, item.Ts+a.maxAge.Nanoseconds())
			}
		case jsmbackup.End:
			if lastSeq != a.LastSeq {
				return Archive{}, fmt.Errorf("a restore of it ends at seq %d, and its meta file records seq %d", lastSeq, a.LastSeq)
			}
			slices.Sort(a.expires)
			return a, nil
		}
	}
}

// holdsItsStream is an error when proved, the archive as proveArchive returned it, holds another
// number of messages than its stream's state counted, which is read's. The hub leaves a record that it
// cannot read out of a snapshot and reports no error, and another server's copy may hold it. Fewer
// messages are right only for a bucket whose oldest had passed the age by now, and only as many as lay
// before the first that the archive holds: the hub removes expired messages oldest first.
func holdsItsStream(read, proved Archive, now time.Time) error {
	var expired uint64
	if read.maxAge > 0 && !read.oldest.IsZero() && read.oldest.Add(read.maxAge).Before(now.Add(clockAllowance)) {
		expired = max(proved.firstSeq, read.firstSeq) - read.firstSeq
	}
	if proved.Messages <= read.Messages && read.Messages-proved.Messages <= expired {
		return nil
	}
	return fmt.Errorf("holds %d messages, and the stream's state counts %d: the server that leads the stream may not be able to read one. The bucket is unchanged. Once every copy of the stream is current, delete the pod of the server that leads it, so that another server leads, then run the backup again into a new directory", proved.Messages, read.Messages)
}

// unexpired is how many of a's messages have not passed the bucket's age at the time at: a restored
// bucket holds at least these, since the server removes each message that has.
func (a Archive) unexpired(at time.Time) uint64 {
	expired, _ := slices.BinarySearch(a.expires, at.UnixNano()+1)
	return a.Messages - uint64(expired)
}
