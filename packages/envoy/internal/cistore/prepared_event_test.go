package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func editPayload(t *testing.T, p *settlementPublication, edit func(map[string]json.RawMessage)) {
	t.Helper()
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(p.Envelope.Payload), &fields); err != nil {
		t.Fatalf("decode the stored event: %v", err)
	}
	if len(fields["check_run_details"]) == 0 {
		t.Fatalf("the stored event has no run details, or this case tests nothing: %s", p.Envelope.Payload)
	}
	edit(fields)
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the stored event: %v", err)
	}
	p.Envelope.Payload = string(payload)
}

func (h *windowHead) updateRecord(t *testing.T, change func(*State)) {
	t.Helper()
	before, _ := recordRunsStored(t, h.s)
	if _, err := h.s.update(t.Context(), recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, "", func(st *State) bool {
		change(st)
		return true
	}); err != nil {
		t.Fatalf("change the record: %v", err)
	}
	if after, _ := recordRunsStored(t, h.s); after.Generation != before.Generation || after.Hash() != before.Hash() {
		t.Fatalf("the change moved the record from generation %d to %d, or its snapshot, so this case tests nothing", before.Generation, after.Generation)
	}
}

func TestAPreparedSettlementIsSentAgainOnlyWhileTheRecordReportsTheSame(t *testing.T) {
	t.Parallel()
	const moved = "https://github.com/example-org/example-repo/actions/runs/9/job/1"
	for _, tc := range []struct {
		name     string
		change   func(*testing.T, *windowHead)
		edit     func(*testing.T, *settlementPublication)
		takeover bool
		again    bool
		followed bool
		unread   bool
	}{
		{name: "nothing changed", again: true},
		{name: "a run of the merge window arrived", again: true, followed: true, change: func(t *testing.T, h *windowHead) {
			h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		}},
		{name: "a run of the merge window arrived and another listener took over", takeover: true, again: true, followed: true, change: func(t *testing.T, h *windowHead) {
			h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		}},
		{name: "the repository's id became known", again: true, change: func(t *testing.T, h *windowHead) {
			h.updateRecord(t, func(st *State) { st.RepositoryID = "12345" })
		}},
		{name: "a run's link changed", change: func(t *testing.T, h *windowHead) {
			h.updateRecord(t, func(st *State) {
				run := st.Checks["ci-ok"]
				run.URL = moved
				st.Checks["ci-ok"] = run
			})
		}},
		{name: "an earlier listener prepared it", takeover: true, edit: func(t *testing.T, p *settlementPublication) {
			p.ReportHash = ""
			editPayload(t, p, func(fields map[string]json.RawMessage) {
				for _, field := range []string{"check_run_details", "run_counts", "superseded_run_ids"} {
					delete(fields, field)
				}
			})
		}},
		{name: "its run details cannot be read", edit: func(t *testing.T, p *settlementPublication) {
			editPayload(t, p, func(fields map[string]json.RawMessage) { fields["check_run_details"] = json.RawMessage(`"unreadable"`) })
		}},
		{name: "a run detail names no run", edit: func(t *testing.T, p *settlementPublication) {
			editPayload(t, p, func(fields map[string]json.RawMessage) { fields["check_run_details"] = json.RawMessage(`[{}]`) })
		}},
		{name: "the stream lists it and cannot read it", unread: true},
		{name: "the stream lists it and cannot read it, and another listener took over", unread: true, takeover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := claimWindowHead(t, windowApp)
			h.answer(t, h.request, h.ciOK, h.window)
			var sent []contracts.Envelope
			pub := settlementCopyPublisher(func(env contracts.Envelope, _ func(string, bool, bool)) error {
				sent = append(sent, env)
				if len(sent) == 1 {
					return bus.ErrUnacknowledged
				}
				return nil
			})
			logger := logging.New("test")
			h.z.pass(t.Context(), pub, logger, h.fake.Now().UnixMilli())
			first, _ := recordRunsStored(t, h.s)
			if len(sent) != 1 || first.Claim == nil || first.SettledEmitted {
				t.Fatalf("the unacknowledged publish left %d sends, claim %+v and settled=%t, want one send and the claim", len(sent), first.Claim, first.SettledEmitted)
			}
			if tc.edit != nil {
				key := settlementPublicationPrefix + first.Claim.ID
				entry, err := h.s.kv().GetFromLeader(t.Context(), key)
				if err != nil {
					t.Fatalf("read the prepared settlement: %v", err)
				}
				var stored settlementPublication
				if err := json.Unmarshal(entry.Value(), &stored); err != nil {
					t.Fatalf("decode the prepared settlement: %v", err)
				}
				tc.edit(t, &stored)
				value, err := json.Marshal(stored)
				if err != nil {
					t.Fatalf("encode the prepared settlement: %v", err)
				}
				if _, err := h.s.kv().UpdateWithin(t.Context(), key, value, entry.Revision()); err != nil {
					t.Fatalf("write the prepared settlement: %v", err)
				}
			}
			if tc.change != nil {
				tc.change(t, h)
			}

			conn := h.conn
			if tc.unread {
				unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
				conn = testnats.Connect(t, unread.URL())
				h.s.kv = openStore(t, conn).kv
				unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, settlementPublicationPrefix+first.Claim.ID), -1)
			}
			if tc.takeover {
				h.fake.Advance(verifyClaimWindow + time.Minute)
				h.s = openStoreLogging(t, conn, logging.New("listener"), WithTTL(time.Hour), WithVerify(true), WithClock(stampsOn(t, h.fake)), WithMergeWindowApp(windowApp))
				waitHeadCached(t, func(cached State) bool { return cached.Claim != nil }, h.s)
				h.z = testSummarizer(h.s, 0)
				h.z.pass(t.Context(), pub, logger, h.fake.Now().UnixMilli())
			}
			if released := tc.takeover && tc.unread; !released {
				h.fake.Advance(authorizationRetry)
				h.z.pass(t.Context(), pub, logger, h.fake.Now().UnixMilli())
			}

			st, _ := recordRunsStored(t, h.s)
			if tc.again {
				if len(sent) != 2 || !reflect.DeepEqual(sent[1], sent[0]) || st.Claim != nil || st.SettledEmitted == tc.followed {
					t.Fatalf("the retry made %d sends and left claim %+v and settled=%t, want the prepared settlement sent once more as it was", len(sent), st.Claim, st.SettledEmitted)
				}
				if tc.followed {
					waitHeadCached(t, func(cached State) bool { return cached.Generation == st.Generation && cached.Claim == nil }, h.s)
					h.z.pass(t.Context(), pub, logger, h.fake.Now().UnixMilli())
					if len(sent) != 3 || !strings.Contains(sent[2].Payload, `"id":3`) || sent[2].DedupeKey == sent[0].DedupeKey {
						t.Fatalf("after the merge window's run the head made %d sends, want a third with run 3 and a dedupe key of its own", len(sent))
					}
				}
				return
			}
			if len(sent) != 1 || st.Claim != nil || st.SettledEmitted || st.Generation <= first.Generation {
				t.Fatalf("the retry made %d sends and left claim %+v, settled=%t and generation %d after %d, want no send and the claim released",
					len(sent), st.Claim, st.SettledEmitted, st.Generation, first.Generation)
			}
			waitHeadCached(t, func(cached State) bool { return cached.Generation == st.Generation && cached.Claim == nil }, h.s)
			h.z.pass(t.Context(), pub, logger, h.fake.Now().UnixMilli())
			answer(t, h.writer, asked(t, h.z), h.s)
			h.z.pass(t.Context(), pub, logger, h.fake.Now().UnixMilli())
			if len(sent) != 2 || sent[1].DedupeKey == sent[0].DedupeKey || !strings.Contains(sent[1].Payload, `"check_run_details":[`) {
				t.Fatalf("the settlement made again took %d sends, want a second one with run details and a dedupe key of its own", len(sent))
			}
			if linked := strings.Contains(sent[1].Payload, moved); linked != (tc.change != nil) {
				t.Fatalf("the settlement made again names the changed link %t: %s", linked, sent[1].Payload)
			}
		})
	}
}

type createdWatch struct {
	jetstream.KeyValue
	created func(key string)
}

func (k createdWatch) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	revision, err := k.KeyValue.Create(ctx, key, value, opts...)
	k.created(key)
	return revision, err
}

func TestAMergeWindowRunBetweenTheTwoReadsOfAFirstSendGetsASettlement(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp)
	h.answer(t, h.request, h.ciOK, h.window)
	base, arrived := h.s.kv(), false
	handle := bus.NewKeyValue(base.Legacy(), createdWatch{base.WatchHandle(), func(key string) {
		if strings.HasPrefix(key, settlementPublicationPrefix) && !arrived {
			arrived = true
			h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
		}
	}}, base.Streams())
	h.s.kv = func() bus.KeyValue { return handle }

	h.pass()
	st, _ := recordRunsStored(t, h.s)
	if !arrived || h.pub.count() != 1 || strings.Contains(h.pub.last().Payload, `"id":3`) {
		t.Fatalf("with the run arrived %t the head published %d settlements, want one, built before the run", arrived, h.pub.count())
	}
	waitHeadCached(t, func(cached State) bool { return cached.Generation == st.Generation && cached.Claim == nil }, h.s)
	h.pass()
	if h.pub.count() != 2 || !strings.Contains(h.pub.last().Payload, `"id":3`) {
		t.Fatalf("the head published %d settlements, want a second one with run 3", h.pub.count())
	}
}

func TestAMergeWindowRunBeforeARefusedRetryGetsASettlement(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp)
	h.answer(t, h.request, h.ciOK, h.window)
	var sent []contracts.Envelope
	pub := settlementCopyPublisher(func(env contracts.Envelope, _ func(string, bool, bool)) error {
		sent = append(sent, env)
		switch len(sent) {
		case 1:
			return bus.ErrUnacknowledged
		case 2:
			return bus.ErrRefused
		}
		return nil
	})
	logger := logging.New("test")
	pass := func() { h.z.pass(t.Context(), pub, logger, h.fake.Now().UnixMilli()) }
	pass()
	h.observe(t, windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp))
	h.fake.Advance(authorizationRetry)
	pass()
	st, _ := recordRunsStored(t, h.s)
	if len(sent) != 2 || strings.Contains(sent[1].Payload, `"id":3`) || st.Claim != nil {
		t.Fatalf("the head made %d sends and left claim %+v, want the prepared settlement, built before the run, refused at its retry", len(sent), st.Claim)
	}
	if st.RefusedHash != "" {
		t.Fatal("the refusal of an event built before the merge window's run holds back the event with that run")
	}
	waitHeadCached(t, func(cached State) bool { return cached.Generation == st.Generation && cached.Claim == nil }, h.s)
	pass()
	answer(t, h.writer, asked(t, h.z), h.s)
	pass()
	if len(sent) != 3 || !strings.Contains(sent[2].Payload, `"id":3`) {
		t.Fatalf("after the refusal the head made %d sends, want a third with the merge window's run", len(sent))
	}
}

func TestAVerifiedEventPastItsBoundIsNeitherPreparedNorTriedAgain(t *testing.T) {
	t.Parallel()
	h := claimWindowHead(t, windowApp)
	h.answer(t, h.request, h.ciOK, h.window)
	key := Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	entry, err := h.s.kv().GetFromLeader(t.Context(), key)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	run := st.Checks["merge-window"]
	run.URL = "https://github.com/" + strings.Repeat(`"`, 124_000)
	st.Checks["merge-window"] = run
	if size, err := settlementSize(st); err != nil || size <= maxSettlementBytes {
		t.Fatalf("the event has %d bytes (%v), want more than its bound of %d, or this case tests nothing", size, err, maxSettlementBytes)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	if _, err := h.s.kv().UpdateWithin(t.Context(), key, raw, entry.Revision()); err != nil {
		t.Fatalf("write a record whose event no write measured: %v", err)
	}
	waitHeadCached(t, func(cached State) bool { return cached.Checks["merge-window"].URL == run.URL }, h.s)

	h.pass()
	if st, _ := recordRunsStored(t, h.s); h.pub.count() != 0 || st.RefusedHash != st.Hash() || st.Claim != nil || st.Overflowed {
		t.Fatalf("the head published %d settlements, its record refused %q under the claim %+v and overflowed %t; want none, the snapshot %s refused, no claim and no overflow",
			h.pub.count(), st.RefusedHash, st.Claim, st.Overflowed, st.Hash())
	}
	if _, err := h.s.kv().GetFromLeader(t.Context(), settlementPublicationPrefix+h.claimed.Claim.ID); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the settlement past its bound was prepared: %v", err)
	}
	if wait, held := waiting(h.z); held {
		t.Fatalf("the summary loop still waits to send the settlement again: %+v", wait)
	}
}
