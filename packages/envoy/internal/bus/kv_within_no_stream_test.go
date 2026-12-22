package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// modernOpsNoStream drops only the selected modern method's first call. It does
// not invoke the real handle for that call, so no write is stored. Every later
// call delegates to the real jetstream handle with its context and arguments.
// The legacy handle stays unwrapped so its stated leader-read policy survives.
type modernOpsNoStream struct {
	jetstream.KeyValue
	method string
	sends  int
}

func (m *modernOpsNoStream) rejectFirst(method string) bool {
	if method != m.method {
		return false
	}
	m.sends++
	return m.sends == 1
}

func (m *modernOpsNoStream) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if m.rejectFirst("Create") {
		return 0, jetstream.ErrNoStreamResponse
	}
	return m.KeyValue.Create(ctx, key, value, opts...)
}

func (m *modernOpsNoStream) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if m.rejectFirst("Update") {
		return 0, jetstream.ErrNoStreamResponse
	}
	return m.KeyValue.Update(ctx, key, value, last)
}

func (m *modernOpsNoStream) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.rejectFirst("Delete") {
		return jetstream.ErrNoStreamResponse
	}
	return m.KeyValue.Delete(ctx, key, opts...)
}

func modernNoStreamBucket(t *testing.T, bucket string, opts ...ConnectOption) KeyValue {
	t.Helper()
	base := withinBucket(t, testnats.URL(t), bucket, func(config *nats.KeyValueConfig) {
		config.History = 8
	}, opts...)
	if revision, err := base.Legacy().Put("sentinel", []byte("untouched")); err != nil || revision != 1 {
		t.Fatalf("seed the unrelated key: revision %d, error %v", revision, err)
	}
	return base
}

func modernNoStreamHandle(base KeyValue, method string) (KeyValue, *modernOpsNoStream) {
	modern := &modernOpsNoStream{KeyValue: base.WatchHandle(), method: method}
	return NewKeyValue(base.Legacy(), modern, base.Streams()), modern
}

func modernNoStreamSeed(t *testing.T, base KeyValue, key, value string) uint64 {
	t.Helper()
	revision, err := base.Legacy().Put(key, []byte(value))
	if err != nil || revision == 0 {
		t.Fatalf("seed %s with %q: revision %d, error %v", key, value, revision, err)
	}
	return revision
}

func modernNoStreamEntry(entry nats.KeyValueEntry, err error, bucket, key, value string, revision uint64) bool {
	return err == nil && entry != nil && entry.Bucket() == bucket && entry.Key() == key &&
		entry.Operation() == nats.KeyValuePut && string(entry.Value()) == value && entry.Revision() == revision
}

func modernNoStreamSentinel(t *testing.T, base KeyValue) {
	t.Helper()
	entry, err := base.Legacy().Get("sentinel")
	if !modernNoStreamEntry(entry, err, base.Bucket(), "sentinel", "untouched", 1) {
		t.Fatalf("a modern operation changed the unrelated key: entry %v, error %v", entry, err)
	}
}

// A CreateWithin whose first modern call draws "no response from stream" is sent again and
// stored at the revision it returns, on a plain handle and on one that reads from the stream
// leader (WithStreamMessageReads), and a CreateWithin over the live key, whose first modern call
// draws the same answer, is still refused with the server's wrong-last-sequence error.
func TestACreateWithinNoStreamTookIsSentAgainAndStillRefusesALiveKey(t *testing.T) {
	t.Parallel()
	for _, leader := range []bool{false, true} {
		name := "plain"
		if leader {
			name = "leader"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var opts []ConnectOption
			if leader {
				opts = append(opts, WithStreamMessageReads())
			}
			base := modernNoStreamBucket(t, "kv_within_no_stream_create_"+name, opts...)
			method := "Create"
			if leader {
				// createOverMarker writes through the modern Update twin. Its
				// first no-stream answer reads a genuinely absent key, so the
				// callee cannot store over a marker before writtenWithin retries.
				method = "Update"
			}
			kv, fault := modernNoStreamHandle(base, method)
			if kv.readsFromLeader() != leader {
				t.Fatal("the modern fault wrapper changed the handle's leader-read policy")
			}
			ctx := testwait.Context(t)
			const key = "create.target"
			const value = "created\x00payload\nwith UTF-8: \u03bb"
			revision, writeErr := kv.CreateWithin(ctx, key, []byte(value))
			entry, readErr := base.Legacy().Get(key)
			if revision != 2 || writeErr != nil || !modernNoStreamEntry(entry, readErr, base.Bucket(), key, value, revision) {
				t.Fatalf("L1 CreateWithin: a no-stream create must store its value at the returned revision: revision %d, write %v, sends %d, entry %v, read %v", revision, writeErr, fault.sends, entry, readErr)
			}
			if fault.sends != 2 {
				t.Fatalf("CreateWithin must drop one modern call and delegate its retry: sends %d, want 2", fault.sends)
			}

			// A separately faulted live-key create must still lose at the real
			// server; returning success or replacing Create with Put cannot pass.
			conflicting, conflictFault := modernNoStreamHandle(base, method)
			conflictRevision, conflict := conflicting.CreateWithin(ctx, key, []byte("must not replace the created value"))
			kept, keptErr := base.Legacy().Get(key)
			var apiErr *nats.APIError
			if conflictRevision != 0 || !errors.Is(conflict, nats.ErrKeyExists) || !IsCASConflict(conflict) ||
				!errors.As(conflict, &apiErr) || apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence ||
				conflictFault.sends != 2 || !modernNoStreamEntry(kept, keptErr, base.Bucket(), key, value, revision) {
				t.Fatalf("L1 CreateWithin conflict: retry must refuse a live key and retain its value/revision: revision %d, conflict %v, sends %d, entry %v, read %v", conflictRevision, conflict, conflictFault.sends, kept, keptErr)
			}
			modernNoStreamSentinel(t, base)
		})
	}
}

// An UpdateWithin whose first modern call draws "no response from stream" is sent again with the
// last revision it was given: at the key's current revision it stores its value, and at a stale
// one the server refuses it with a revision mismatch and the key keeps its current value and
// revision.
func TestAnUpdateWithinNoStreamTookIsSentAgainWithItsLastRevision(t *testing.T) {
	t.Parallel()
	base := modernNoStreamBucket(t, "kv_within_no_stream_update")
	const key = "update.target"
	const value = "updated\x00payload\nwith UTF-8: \u03bb"
	older := modernNoStreamSeed(t, base, key, "older")
	current := modernNoStreamSeed(t, base, key, "current")
	kv, fault := modernNoStreamHandle(base, "Update")
	ctx := testwait.Context(t)
	revision, writeErr := kv.UpdateWithin(ctx, key, []byte(value), current)
	entry, readErr := base.Legacy().Get(key)
	if revision != current+1 || writeErr != nil || !modernNoStreamEntry(entry, readErr, base.Bucket(), key, value, revision) {
		t.Fatalf("L1 UpdateWithin: a no-stream update must store its value at the returned revision: revision %d, write %v, sends %d, entry %v, read %v", revision, writeErr, fault.sends, entry, readErr)
	}
	if fault.sends != 2 {
		t.Fatalf("UpdateWithin must drop one modern call and delegate its retry: sends %d, want 2", fault.sends)
	}

	// The real stream must reject the stale, nonzero last argument after its
	// own dropped first call. Zeroing last, using the current revision instead,
	// or replacing the operation with Put cannot preserve this result.
	conflicting, conflictFault := modernNoStreamHandle(base, "Update")
	conflictRevision, conflict := conflicting.UpdateWithin(ctx, key, []byte("must not replace the updated value"), older)
	kept, keptErr := base.Legacy().Get(key)
	var apiErr *nats.APIError
	if conflictRevision != 0 || !errors.Is(conflict, nats.ErrKeyRevisionMismatch) || !errors.Is(conflict, nats.ErrKeyExists) || !IsCASConflict(conflict) ||
		!errors.As(conflict, &apiErr) || apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence ||
		conflictFault.sends != 2 || !modernNoStreamEntry(kept, keptErr, base.Bucket(), key, value, revision) {
		t.Fatalf("L1 UpdateWithin last: retry must retain the stale nonzero revision and leave the current value/revision: revision %d, conflict %v, sends %d, entry %v, read %v", conflictRevision, conflict, conflictFault.sends, kept, keptErr)
	}
	modernNoStreamSentinel(t, base)
}

// A counting handle's UpdateWithin whose first send no stream takes and whose second lands counts
// both sends on its series, the one no stream took and the one sent again, and stores its value
// once. The same update through a handle given no series (CountingSends(nil)) counts nothing, and
// is sent again and stored the same.
func TestACountingHandleCountsEachSendOfAnUpdateNoStreamTook(t *testing.T) {
	t.Parallel()
	base := modernNoStreamBucket(t, "kv_within_no_stream_counted")
	for _, row := range []struct {
		name    string
		key     string
		counted bool
		want    int64
	}{
		{"counted", "counted.series", true, 2},
		{"no counter", "counted.none", false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := row.key
			const value = "updated"
			current := modernNoStreamSeed(t, base, key, "current")
			faulted, fault := modernNoStreamHandle(base, "Update")
			series := &sentCount{}
			var sent Sent
			if row.counted {
				sent = series
			}
			ctx := testwait.Context(t)
			revision, writeErr := faulted.CountingSends(sent).UpdateWithin(ctx, key, []byte(value), current)
			entry, readErr := base.Legacy().Get(key)
			if revision != current+1 || writeErr != nil || !modernNoStreamEntry(entry, readErr, base.Bucket(), key, value, revision) {
				t.Fatalf("UpdateWithin sent again must store its value at the returned revision: revision %d, write %v, sends %d, entry %v, read %v", revision, writeErr, fault.sends, entry, readErr)
			}
			if fault.sends != 2 {
				t.Fatalf("UpdateWithin must drop one modern call and delegate its retry: sends %d, want 2", fault.sends)
			}
			if got := series.count.Load(); got != row.want {
				t.Fatalf("the series counted %d sends of the update, want %d: the send no stream took and the send that landed", got, row.want)
			}
			history, err := base.ReadHistory(ctx, key)
			if err != nil || len(history) != 2 {
				t.Fatalf("the key holds %d entries (%v), want the seed and the one update that landed", len(history), err)
			}
			modernNoStreamSentinel(t, base)
		})
	}
}

func TestAKVWriteChecksAuthorityBeforeSendingAgain(t *testing.T) {
	t.Parallel()
	const bucket, key = "kv_within_authorized_retry", "target"
	base := modernNoStreamBucket(t, bucket)
	current := modernNoStreamSeed(t, base, key, "current")
	kv, fault := modernNoStreamHandle(base, "Delete")
	series := &sentCount{}
	refused := errors.New("write authority changed")
	ctx := WithKVWriteCheck(testwait.Context(t), bucket, key, func(context.Context) error {
		if fault.sends != 0 {
			return refused
		}
		return nil
	})

	_, err := kv.CountingSends(series).DeleteAtRead(ctx, key)
	if !errors.Is(err, refused) || fault.sends != 1 || series.count.Load() != 1 {
		t.Errorf("delete after refusal: error %v, %d calls, %d counted; want the refusal and one send", err, fault.sends, series.count.Load())
	}
	entry, readErr := base.Legacy().Get(key)
	if !modernNoStreamEntry(entry, readErr, bucket, key, "current", current) {
		t.Errorf("delete after refusal left %v (%v); want the pre-existing row at revision %d", entry, readErr, current)
	}
}

func TestAKVWriteCheckAppliesOnlyToItsBucketAndKey(t *testing.T) {
	t.Parallel()
	const bucket, key = "kv_within_authorized_scope", "target"
	base := modernNoStreamBucket(t, bucket)
	other := modernNoStreamBucket(t, bucket+"_other")
	current := modernNoStreamSeed(t, base, key, "current")
	otherRevision := modernNoStreamSeed(t, other, key, "current")
	refused := errors.New("write authority refused")
	series := &sentCount{}
	ctx := WithKVWriteCheck(testwait.Context(t), bucket, key, func(context.Context) error { return refused })

	if read, err := base.ReadFromLeader(ctx, key); err != nil || read.Revision != current {
		t.Errorf("leader read under write check: %+v (%v); want revision %d", read, err, current)
	}
	if _, err := base.CountingSends(series).UpdateWithin(ctx, key, []byte("forbidden"), current); !errors.Is(err, refused) || series.count.Load() != 0 {
		t.Errorf("guarded update: error %v, %d sends; want the refusal and no send", err, series.count.Load())
	}
	if _, err := base.UpdateWithin(ctx, "sentinel", []byte("another key"), 1); err != nil {
		t.Errorf("update another key in the bucket: %v", err)
	}
	if _, err := other.UpdateWithin(ctx, key, []byte("another bucket"), otherRevision); err != nil {
		t.Errorf("update the same key in another bucket: %v", err)
	}
	entry, readErr := base.Legacy().Get(key)
	if !modernNoStreamEntry(entry, readErr, bucket, key, "current", current) {
		t.Errorf("guarded row: %v (%v); want original value at revision %d", entry, readErr, current)
	}
}

// A write or delete through a counting handle whose context ended before its first send sends
// nothing, since nats.go answers the context's end before it publishes (nats.go v1.55.0
// context.go:47-51, reached from jetstream/publish.go:278), so it counts nothing on the handle's
// series and leaves the key as it was. Two contexts end so: a caller canceled before the call,
// and a caller whose deadline is nearer than noStreamMargin, whose first send's context ends at
// once (writtenWithin). Each of CreateWithin, UpdateWithin, PutWithin and DeleteWithin is driven
// under both; kvchunk.Write writes and deletes its chunks through CreateWithin and DeleteWithin on
// the handle it counts through. The same put under a live context counts its one send: the control
// that the series counts at all.
func TestACountingHandleCountsNoSendItsContextHadEndedFor(t *testing.T) {
	t.Parallel()
	base := modernNoStreamBucket(t, "kv_within_counted_ended")
	contexts := []struct {
		name, key string
		ended     func(t *testing.T) context.Context
	}{
		{"canceled", "canceled", func(t *testing.T) context.Context {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			cancel()
			return ctx
		}},
		{"deadline inside the margin", "margin", func(t *testing.T) context.Context {
			ctx, cancel := context.WithTimeout(testwait.Context(t), noStreamMargin/2)
			t.Cleanup(cancel)
			return ctx
		}},
	}
	writes := []struct {
		method string
		seeded bool
		write  func(ctx context.Context, kv KeyValue, key string, current uint64) error
	}{
		{"CreateWithin", false, func(ctx context.Context, kv KeyValue, key string, _ uint64) error {
			_, err := kv.CreateWithin(ctx, key, []byte("created"))
			return err
		}},
		{"UpdateWithin", true, func(ctx context.Context, kv KeyValue, key string, current uint64) error {
			_, err := kv.UpdateWithin(ctx, key, []byte("updated"), current)
			return err
		}},
		{"PutWithin", true, func(ctx context.Context, kv KeyValue, key string, _ uint64) error {
			_, err := kv.PutWithin(ctx, key, []byte("put"))
			return err
		}},
		{"DeleteWithin", true, func(ctx context.Context, kv KeyValue, key string, _ uint64) error {
			return kv.DeleteWithin(ctx, key)
		}},
	}
	for _, write := range writes {
		for _, ended := range contexts {
			t.Run(write.method+" "+ended.name, func(t *testing.T) {
				key := "ended." + write.method + "." + ended.key
				var current uint64
				if write.seeded {
					current = modernNoStreamSeed(t, base, key, "current")
				}
				series := &sentCount{}
				err := write.write(ended.ended(t), base.CountingSends(series), key, current)
				if err == nil {
					t.Fatalf("%s under a context that had ended must fail, as nats.go sends nothing", write.method)
				}
				if got := series.count.Load(); got != 0 {
					t.Fatalf("the series counted %d sends of %s under a context that had ended (%v), want 0: nothing was sent", got, write.method, err)
				}
				if !write.seeded {
					if entry, readErr := base.Legacy().Get(key); !errors.Is(readErr, nats.ErrKeyNotFound) {
						t.Fatalf("%s under an ended context stored %v (%v), want the key absent", write.method, entry, readErr)
					}
					return
				}
				history, readErr := base.ReadHistory(testwait.Context(t), key)
				if readErr != nil || len(history) != 1 {
					t.Fatalf("the key holds %d entries (%v), want the seed alone", len(history), readErr)
				}
			})
		}
	}
	t.Run("live control", func(t *testing.T) {
		series := &sentCount{}
		revision, err := base.CountingSends(series).PutWithin(testwait.Context(t), "ended.control", []byte("put"))
		if err != nil || revision == 0 || series.count.Load() != 1 {
			t.Fatalf("a put under a live context must be stored and count its one send: revision %d, error %v, counted %d", revision, err, series.count.Load())
		}
	})
}

// A counting handle's CreateWithin over a key whose newest entry is a delete or purge marker sends
// two writes, a create at revision 0 that the stream refuses and a write over the marker at the
// marker's revision, and counts each, since each bucket write counts when it is sent; it stores
// its value. Over an absent key it sends and counts one write, and over a live value one create
// that the stream refuses with nats.ErrKeyExists. Each row runs on a plain handle and on one that
// reads from the stream leader (WithStreamMessageReads, createOverMarker).
func TestACountingHandleCountsEachSendOfACreateWithin(t *testing.T) {
	t.Parallel()
	for _, leader := range []bool{false, true} {
		name := "plain"
		var opts []ConnectOption
		if leader {
			name = "leader"
			opts = append(opts, WithStreamMessageReads())
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := modernNoStreamBucket(t, "kv_within_counted_create_"+name, opts...)
			if base.readsFromLeader() != leader {
				t.Fatalf("the bucket reads from the leader: %v, want %v", base.readsFromLeader(), leader)
			}
			for _, row := range []struct {
				over    string
				want    int64
				refused bool
			}{
				{"delete", 2, false},
				{"purge", 2, false},
				{"absent", 1, false},
				{"live", 1, true},
			} {
				t.Run(row.over, func(t *testing.T) {
					key := "counted.create." + row.over
					if row.over != "absent" {
						modernNoStreamSeed(t, base, key, "seeded")
					}
					switch row.over {
					case "delete":
						if err := base.Legacy().Delete(key); err != nil {
							t.Fatalf("delete %s: %v", key, err)
						}
					case "purge":
						if err := base.Legacy().Purge(key); err != nil {
							t.Fatalf("purge %s: %v", key, err)
						}
					}
					series := &sentCount{}
					revision, err := base.CountingSends(series).CreateWithin(testwait.Context(t), key, []byte("created"))
					if row.refused {
						if revision != 0 || !errors.Is(err, nats.ErrKeyExists) {
							t.Fatalf("CreateWithin over a live value must be refused with nats.ErrKeyExists: revision %d, error %v", revision, err)
						}
					} else {
						entry, readErr := base.Legacy().Get(key)
						if err != nil || !modernNoStreamEntry(entry, readErr, base.Bucket(), key, "created", revision) {
							t.Fatalf("CreateWithin over a %s key must store its value: revision %d, error %v, entry %v, read %v", row.over, revision, err, entry, readErr)
						}
					}
					if got := series.count.Load(); got != row.want {
						t.Fatalf("CreateWithin over a %s key counted %d sends, want %d", row.over, got, row.want)
					}
				})
			}
		})
	}
}

// A counting handle's legacy Create counts each bucket write it sends as CreateWithin does: over a
// key whose newest entry is a delete or purge marker the refused create at revision 0 and the
// write over the marker, 2, and it stores its value; over an absent key 1; over a live value the
// one refused create, answered nats.ErrKeyExists. Each row runs on a plain handle and on one whose
// legacy handle reads from the stream leader (WithStreamMessageReads, streamMessageReads).
func TestACountingHandleCountsEachSendOfALegacyCreate(t *testing.T) {
	t.Parallel()
	for _, leader := range []bool{false, true} {
		name := "plain"
		var opts []ConnectOption
		if leader {
			name = "leader"
			opts = append(opts, WithStreamMessageReads())
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := modernNoStreamBucket(t, "kv_counted_legacy_create_"+name, opts...)
			if base.readsFromLeader() != leader {
				t.Fatalf("the bucket reads from the leader: %v, want %v", base.readsFromLeader(), leader)
			}
			for _, row := range []struct {
				over    string
				want    int64
				refused bool
			}{
				{"delete", 2, false},
				{"purge", 2, false},
				{"absent", 1, false},
				{"live", 1, true},
			} {
				t.Run(row.over, func(t *testing.T) {
					key := "counted.legacy.create." + row.over
					if row.over != "absent" {
						modernNoStreamSeed(t, base, key, "seeded")
					}
					switch row.over {
					case "delete":
						if err := base.Legacy().Delete(key); err != nil {
							t.Fatalf("delete %s: %v", key, err)
						}
					case "purge":
						if err := base.Legacy().Purge(key); err != nil {
							t.Fatalf("purge %s: %v", key, err)
						}
					}
					series := &sentCount{}
					revision, err := base.CountingSends(series).Create(key, []byte("created"))
					if row.refused {
						if revision != 0 || !errors.Is(err, nats.ErrKeyExists) {
							t.Fatalf("Create over a live value must be refused with nats.ErrKeyExists: revision %d, error %v", revision, err)
						}
					} else {
						entry, readErr := base.Legacy().Get(key)
						if err != nil || !modernNoStreamEntry(entry, readErr, base.Bucket(), key, "created", revision) {
							t.Fatalf("Create over a %s key must store its value: revision %d, error %v, entry %v, read %v", row.over, revision, err, entry, readErr)
						}
					}
					if got := series.count.Load(); got != row.want {
						t.Fatalf("Create over a %s key counted %d sends, want %d", row.over, got, row.want)
					}
				})
			}
		})
	}
}
