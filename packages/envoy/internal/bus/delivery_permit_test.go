package bus

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAReservedNotificationCommitNeedsItsStoredPermit(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"cancel", "delete", "no_change"} {
		t.Run(change, func(t *testing.T) {
			ctx := testwait.Context(t)
			_, uri := testnats.Start(t)
			operator := testnats.Connect(t, uri)
			js, err := jetstream.New(operator)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
				Name: Stream, Subjects: StreamCarriedSubjects(), Storage: jetstream.FileStorage,
				Retention: jetstream.LimitsPolicy,
			})
			if err != nil {
				t.Fatal(err)
			}
			target := KeptRoleOrdinaryCursorSubject("guarded-ordinary-role")
			base, err := js.Publish(ctx, target, []byte("claiming"))
			if err != nil || base.Sequence == 0 {
				t.Fatalf("store the existing cursor: %+v, %v", base, err)
			}
			blocked := testnats.StartUnansweredRelayOn(t, uri, target)
			client := serverClient(t, blocked.URL())
			reader := serverClient(t, uri)
			permit, err := client.PrepareDeliveryPermit(ctx, change)
			if err != nil || permit.Sequence == 0 {
				t.Fatalf("store the real permit: %+v, %v", permit, err)
			}
			permitSubject := ControllerDeliveryPermits + permit.ID
			pending, err := stream.GetLastMsgForSubject(ctx, permitSubject)
			if err != nil || pending.Sequence != permit.Sequence || string(pending.Data) != "pending" {
				t.Fatalf("the original permit is absent or differs: %+v, %v", pending, err)
			}
			release := make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			blocked.HoldNext(release)
			type result struct {
				ack StoredAck
				err error
			}
			answers := make(chan result, 1)
			go func() {
				ack, err := client.CommitDeliveryPermit(ctx, permit, nats.Msg{Subject: target, Data: []byte("complete")})
				answers <- result{ack, err}
			}()
			testwait.Eventually(t, "the sealed permit's effect to reach its broker write", func() bool { return blocked.Sent() == 1 })
			wantCursor := "claiming"
			switch change {
			case "cancel":
				if result, err := reader.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCanceled {
					t.Fatalf("cancel before commit: %q, %v", result, err)
				}
			case "delete":
				if err := stream.Purge(ctx, jetstream.WithPurgeSubject(permitSubject)); err != nil {
					t.Fatal(err)
				}
				if _, err := stream.GetLastMsgForSubject(ctx, permitSubject); !errors.Is(err, jetstream.ErrMsgNotFound) {
					t.Fatalf("the permit has gone, expected verified absence: %v", err)
				}
			case "no_change":
				wantCursor = "complete"
			}
			close(release)
			answer := testwait.Receive(t, "the guarded write's final acknowledgement", answers)
			stored, err := stream.GetLastMsgForSubject(ctx, target)
			if err != nil || string(stored.Data) != wantCursor {
				t.Fatalf("cursor after commit = %+v, %v, want %q", stored, err, wantCursor)
			}
			if change == "no_change" {
				if answer.err != nil || answer.ack.Sequence != stored.Sequence {
					t.Fatalf("the permitted cursor change was not acknowledged: %+v, %v", answer.ack, answer.err)
				}
				if result, err := reader.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCommitted {
					t.Fatalf("read the committed result after a late cancellation: %q, %v", result, err)
				}
			} else if !errors.Is(answer.err, ErrDeliveryPermitLost) || answer.ack.Sequence != 0 {
				t.Fatalf("stale operation returned %+v, %v, want a definite permit refusal", answer.ack, answer.err)
			}
		})
	}
	t.Run("an effect with its own sequence condition", func(t *testing.T) {
		ctx := testwait.Context(t)
		_, uri := testnats.Start(t)
		client := serverClient(t, uri)
		js, err := jetstream.New(client.Connection())
		if err != nil {
			t.Fatal(err)
		}
		stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
			Name: Stream, Subjects: StreamCarriedSubjects(), Storage: jetstream.MemoryStorage,
		})
		if err != nil {
			t.Fatal(err)
		}
		target := KeptRoleOrdinaryCursorSubject("fenced-ordinary-role")
		base, err := js.Publish(ctx, target, []byte("claiming"))
		if err != nil {
			t.Fatal(err)
		}
		permit, err := client.PrepareDeliveryPermit(ctx, "fenced")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.CommitDeliveryPermit(ctx, permit, nats.Msg{
			Subject: target, Header: expectLastSubjectSequence(base.Sequence), Data: []byte("complete"),
		}); err == nil {
			t.Fatal("a commit without the stream's last sequence took an effect with its own sequence condition")
		}
		info, err := stream.Info(ctx)
		if err != nil || info.State.LastSeq != permit.Sequence {
			t.Fatalf("the refused commit wrote to the stream: %+v, %v", info, err)
		}
	})
}

func TestADeliveryPermitCommitsOnTheNoticeLaneAndRefusesASubjectNoStreamTakes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, uri := testnats.Start(t)
	js, err := jetstream.New(testnats.Connect(t, uri))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: Stream, Subjects: append(StreamCarriedSubjects(), native.NoticePrefix+">"), Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	lane, err := native.NoticeSubject(contracts.NoProject, "ses_permit_notice")
	if err != nil {
		t.Fatal(err)
	}
	const outside = "outside.every.stream.ses_permit_notice"
	if StreamCaptures(lane) || !streamCanCapture(lane) || streamCanCapture(outside) {
		t.Fatalf("UNKNOWN: the rows need %s on a lane only StreamCapturableSubjects names, and %s on no subject", lane, outside)
	}
	client := serverClient(t, uri)
	for _, row := range []struct {
		name, subject string
		commits       bool
	}{
		{name: "notice-lane", subject: lane, commits: true},
		{name: "outside", subject: outside},
	} {
		permit, err := client.PrepareDeliveryPermit(ctx, row.name)
		if err != nil || permit.Sequence == 0 {
			t.Fatalf("%s: store the permit: %+v, %v", row.name, permit, err)
		}
		ack, err := client.CommitDeliveryPermit(ctx, permit, nats.Msg{Subject: row.subject, Data: []byte("the notice")})
		verdict, readErr := stream.GetLastMsgForSubject(ctx, ControllerDeliveryPermits+permit.ID)
		if readErr != nil {
			t.Fatalf("%s: read the permit: %v", row.name, readErr)
		}
		if !row.commits {
			if err == nil || !strings.Contains(err.Error(), "invalid reserved notification subject") || ack.Sequence != 0 || string(verdict.Data) != "pending" {
				t.Fatalf("%s: commit on %s answered %+v, %v and left the permit %q; want a refusal before any write", row.name, row.subject, ack, err, verdict.Data)
			}
			continue
		}
		if err != nil || ack.Sequence == 0 || string(verdict.Data) != string(DeliveryPermitCommitted) {
			t.Fatalf("%s: commit on %s answered %+v, %v and left the permit %q; want the effect and the committed verdict", row.name, row.subject, ack, err, verdict.Data)
		}
		stored, err := stream.GetMsg(ctx, ack.Sequence)
		if err != nil || stored.Subject != row.subject || string(stored.Data) != "the notice" {
			t.Fatalf("%s: the acknowledged sequence %d holds %+v, %v; want the notice on %s", row.name, ack.Sequence, stored, err, row.subject)
		}
	}
}

func TestAutomaticDeliveryBatchKeepsOrdinaryCopiesInOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	client := serverClient(t, url)
	proxy := testnats.StartProxy(t, url)
	sender := serverClient(t, proxy.URL())
	js, err := jetstream.New(client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{
		Name: Stream, Subjects: StreamCarriedSubjects(), Storage: jetstream.MemoryStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	reservations := make(chan ControllerDeliveryBatchReserveRequest, 2)
	settlements := make(chan ControllerDeliveryBatchFinishRequest, 2)
	individualSettlements := make(chan ControllerDeliveryFinishRequest, 1)
	_, err = client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, data []byte) ControllerDeliveryAnswer {
		switch operation {
		case ControllerDeliveryBatchReserveOperation:
			var request ControllerDeliveryBatchReserveRequest
			if err := json.Unmarshal(data, &request); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			reservations <- request
			admissions := make([]ControllerDeliveryBatchAdmission, len(request.Reservations))
			for i, reservation := range request.Reservations {
				switch reservation.SessionID {
				case "ses_reader":
					admissions[i].Epoch = 7
				case "ses_other_reader":
					admissions[i].Epoch = 11
				case "ses_controller":
					admissions[i].Controller = true
				case "ses_pending":
					admissions[i].Pending = true
				default:
					return ControllerDeliveryAnswer{Error: "unexpected synthetic recipient"}
				}
			}
			encoded, err := json.Marshal(admissions)
			if err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			return ControllerDeliveryAnswer{Value: encoded}
		case ControllerDeliveryBatchFinishOperation:
			var request ControllerDeliveryBatchFinishRequest
			if err := json.Unmarshal(data, &request); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			settlements <- request
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		case ControllerDeliveryFinishOperation:
			var request ControllerDeliveryFinishRequest
			if err := json.Unmarshal(data, &request); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			individualSettlements <- request
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return ControllerDeliveryAnswer{Error: "unexpected operation"}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().FlushTimeout(PublishBound); err != nil {
		t.Fatal(err)
	}
	item := func(session, event string) AutomaticDeliveryBatchItem {
		return AutomaticDeliveryBatchItem{
			SessionID: session,
			MessageID: session + "-" + event,
			Envelope: contracts.Envelope{
				EventID: event, Source: "dispatch", SourceEventID: event, DedupeKey: event,
				Topic: contracts.LegacyAgentSubject(session), ControllerDelivery: ControllerDeliveryRoutine,
			},
		}
	}
	items := []AutomaticDeliveryBatchItem{
		item("ses_reader", "first"),
		item("ses_controller", "suppressed"),
		item("ses_pending", "deferred"),
		item("ses_other_reader", "other"),
		item("ses_reader", "second"),
	}
	for attempt := 1; attempt <= 2; attempt++ {
		sends := sender.PublishAutomaticBatchUntil(ctx, items, nil)
		for i, want := range []error{nil, ErrAutomaticDeliveryIneligible, ErrAutomaticDeliveryNotStarted, nil, nil} {
			if got := testwait.Receive(t, "the mixed batch item answer", sends.Answers[i]); !errors.Is(got, want) {
				t.Errorf("attempt %d, item %d: got %v, want %v", attempt, i, got, want)
			}
		}
		// The second attempt finds each marker of the first, whose permit committed, so it hands
		// no effect to NATS.
		wantSent := 3
		if attempt == 2 {
			wantSent = 0
		}
		outcome := testwait.Receive(t, "the mixed batch outcome", sends.Outcome)
		if outcome.Sent != wantSent || outcome.Stored != 1 {
			t.Errorf("attempt %d: got %+v, want %d handoffs and one accepted item before the first suppression", attempt, outcome, wantSent)
		}
		reserved := testwait.Receive(t, "one reservation request for the five effects", reservations)
		finished := testwait.Receive(t, "one finish request for the admitted effects", settlements)
		if len(reserved.Reservations) != 5 || len(finished.Results) != 3 {
			t.Fatalf("attempt %d: got %d reservations and %d results, want 5 and 3", attempt, len(reserved.Reservations), len(finished.Results))
		}
		wantResult := DeliveryPermitCommitted
		if attempt == 2 {
			wantResult = DeliveryPermitCanceled
		}
		for i, pos := range []int{0, 3, 4} {
			if got := finished.Results[i]; got.Permit != reserved.Reservations[pos].Permit || got.Result != wantResult {
				t.Errorf("attempt %d: finish result %d = %+v, want %s for reservation %d", attempt, i, got, wantResult, pos)
			}
		}
	}
	for _, session := range []string{"ses_controller", "ses_pending"} {
		if _, err := client.LastStoredMessage(ctx, contracts.LegacyAgentSubject(session)); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Errorf("stored a copy for %s or could not establish absence: %v", session, err)
		}
	}
	subject := contracts.LegacyAgentSubject("ses_reader")
	var start uint64 = 1
	for _, want := range []string{"first", "second"} {
		msg, err := client.NextStoredMessage(ctx, subject, start)
		if err != nil {
			t.Fatalf("read %s: %v", want, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil || item.EventID != want {
			t.Fatalf("after sequence %d: got %s, %v, want %s", start-1, item.EventID, err, want)
		}
		start = msg.Sequence + 1
	}
	if _, err := client.NextStoredMessage(ctx, subject, start); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read past both copies: %v", err)
	}
	other, err := client.LastStoredMessage(ctx, contracts.LegacyAgentSubject("ses_other_reader"))
	if err != nil {
		t.Fatal(err)
	}
	headers, err := nats.DecodeHeadersMsg(other.HeaderBlock)
	if err != nil || headers.Get(ControllerDeliveryEpochHeader) != "11" || other.MsgID != "ses_other_reader-other" {
		t.Fatalf("read the other ordinary recipient's copy: %v, epoch %q, ID %q", err, headers.Get(ControllerDeliveryEpochHeader), other.MsgID)
	}

	held := proxy.Withhold(subject, "race-last")
	defer held.Drop()
	sends := sender.PublishAutomaticBatchUntil(ctx, []AutomaticDeliveryBatchItem{
		item("ses_reader", "race-first"), item("ses_reader", "race-last"),
	}, nil)
	testwait.Receive(t, "the second effect held after the first was stored", held.Held())
	reserved := testwait.Receive(t, "the broker permits bound for the two effects", reservations)
	if len(reserved.Reservations) != 2 {
		t.Fatalf("got %d reservations for two effects", len(reserved.Reservations))
	}
	first, permit := reserved.Reservations[0].Permit, reserved.Reservations[1].Permit
	if result, err := client.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCanceled {
		t.Fatalf("resolve the held effect's permit: %s, %v", result, err)
	}
	held.Release()
	if err := testwait.Receive(t, "the effect stored before the resolve", sends.Answers[0]); err != nil {
		t.Errorf("the stored copy answered %v", err)
	}
	if err := testwait.Receive(t, "the effect whose permit was canceled", sends.Answers[1]); !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrBatchStopped) {
		t.Errorf("canceled copy answered %v, want ErrUnsent and ErrBatchStopped", err)
	}
	outcome := testwait.Receive(t, "the partly canceled batch outcome", sends.Outcome)
	if outcome.Sent != 2 || outcome.Stored != 1 {
		t.Errorf("partly canceled batch = %+v, want two handoffs and one stored effect", outcome)
	}
	finished := testwait.Receive(t, "the two permits' finish request", settlements)
	if want := []ControllerDeliveryFinishRequest{{Permit: first, Result: DeliveryPermitCommitted}, {Permit: permit, Result: DeliveryPermitCanceled}}; !slices.Equal(finished.Results, want) {
		t.Errorf("finish after the broker canceled the second effect = %+v, want %+v", finished.Results, want)
	}
	raced, err := client.NextStoredMessage(ctx, subject, start)
	if err != nil || raced.MsgID != "ses_reader-race-first" {
		t.Fatalf("read the effect stored before the resolve: %+v, %v", raced, err)
	}
	start = raced.Sequence + 1
	if _, err := client.NextStoredMessage(ctx, subject, start); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read past the stored effect after canceling the second: %v", err)
	}

	t.Run("lost reservation reply", func(t *testing.T) {
		hold := testnats.StartReplyHold(t, url)
		sender := serverClient(t, hold.URL())
		withheld := hold.Hold(ControllerDeliveryServicePrefix + ControllerDeliveryBatchReserveOperation)
		attempt, cancel := context.WithCancel(ctx)
		defer cancel()
		sends := sender.PublishAutomaticBatchUntil(attempt, []AutomaticDeliveryBatchItem{
			item("ses_reader", "lost-reserve"),
		}, nil)
		testwait.Receive(t, "the authority's reservation reply withheld from the sender", withheld.Withheld())
		reserved := testwait.Receive(t, "the unanswered reservation", reservations)
		if len(reserved.Reservations) != 1 {
			t.Fatalf("got %d reservations, want one", len(reserved.Reservations))
		}
		permit := reserved.Reservations[0].Permit
		cancel()
		if err := testwait.Receive(t, "the copy whose reservation was unanswered", sends.Answers[0]); !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrAutomaticDeliveryNotStarted) {
			t.Errorf("unanswered reservation gave %v, want ErrUnsent and ErrAutomaticDeliveryNotStarted", err)
		}
		outcome := testwait.Receive(t, "the unanswered reservation outcome", sends.Outcome)
		if outcome.Sent != 0 || outcome.Stored != 0 {
			t.Errorf("unanswered reservation = %+v, want no effect handoffs or storage", outcome)
		}
		finished := testwait.Receive(t, "the individual finish of the possibly bound permit", individualSettlements)
		if want := (ControllerDeliveryFinishRequest{Permit: permit, Result: DeliveryPermitCanceled}); finished != want {
			t.Errorf("individual finish = %+v, want %+v", finished, want)
		}
		witness, err := client.LastStoredMessage(ctx, ControllerDeliveryPermits+permit.ID)
		if err != nil || string(witness.Data) != string(DeliveryPermitCanceled) {
			t.Fatalf("the possibly bound permit has no cancellation witness: %+v, %v", witness, err)
		}
		if _, err := client.NextStoredMessage(ctx, subject, start); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("read past the original copies after the lost reservation reply: %v", err)
		}
	})

	for _, row := range []struct {
		name  string
		stall bool
	}{
		{"lost commit reply and repeated read unavailable", false},
		{"lost commit reply and one unread permit", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stream, err := js.Stream(ctx, Stream)
			if err != nil {
				t.Fatal(err)
			}
			info, err := stream.Info(ctx)
			if err != nil {
				t.Fatal(err)
			}
			suffix := "commit"
			if row.stall {
				suffix = "stalled"
			}
			// Each of the three effects has a pending record, a marker, a seal, the effect and a
			// committed record: the last of these fifteen writes is a committed record.
			const effects, writesPerEffect = 3, 5
			commitAck := proxy.WithholdPublishAck(Stream, info.State.LastSeq+effects*writesPerEffect)
			defer commitAck.Drop()
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			sends := sender.PublishAutomaticBatchUntil(attempt, []AutomaticDeliveryBatchItem{
				item("ses_reader", suffix+"-first"),
				item("ses_other_reader", suffix+"-other"),
				item("ses_reader", suffix+"-last"),
			}, nil)
			testwait.Receive(t, "JetStream to commit and the proxy to withhold its final reply", commitAck.Held())
			reserved := testwait.Receive(t, "the three permits bound for the committed batch", reservations)
			if len(reserved.Reservations) != effects {
				t.Fatalf("reserved %d effects, want %d", len(reserved.Reservations), effects)
			}
			for session, expected := range map[string][]string{
				"ses_reader":       {suffix + "-first", suffix + "-last"},
				"ses_other_reader": {suffix + "-other"},
			} {
				subject := contracts.LegacyAgentSubject(session)
				next := info.State.LastSeq + 1
				for _, event := range expected {
					stored, err := client.NextStoredMessage(ctx, subject, next)
					if err != nil || stored.MsgID != session+"-"+event {
						t.Fatalf("read committed copy %s at %s: %+v, %v", event, session, stored, err)
					}
					next = stored.Sequence + 1
				}
				if _, err := client.NextStoredMessage(ctx, subject, next); !errors.Is(err, nats.ErrMsgNotFound) {
					t.Fatalf("read past the committed copies at %s: %v", subject, err)
				}
			}
			unconfirmed := -1
			for i, reservation := range reserved.Reservations {
				last, err := client.LastStoredMessage(ctx, ControllerDeliveryPermits+reservation.Permit.ID)
				if err != nil || string(last.Data) != string(DeliveryPermitCommitted) {
					t.Fatalf("read permit %d's committed record: %+v, %v", i, last, err)
				}
				if last.Sequence == info.State.LastSeq+effects*writesPerEffect {
					unconfirmed = i
				}
			}
			if unconfirmed < 0 {
				t.Fatal("UNKNOWN: no permit's committed record holds the withheld acknowledgement")
			}
			pass := 1
			if row.stall {
				pass = 0
			}
			// Only the permit whose committed record went unconfirmed is read again.
			unread := proxy.WithholdAfter(storedMessageAPI, ControllerDeliveryPermits, pass)
			defer unread.Drop()
			cancel()
			if row.stall {
				testwait.Receive(t, "the recovery lookup of the first permit to be held", unread.Held())
			}
			for i, answer := range sends.Answers {
				var want error
				if row.stall && i == unconfirmed {
					want = ErrUnacknowledged
				}
				if got := testwait.Receive(t, "the stored effect's answer after the lost acknowledgement", answer); !errors.Is(got, want) {
					t.Fatalf("committed effect %d answered %v, want %v", i, got, want)
				}
			}
			wantStored := effects
			if row.stall {
				wantStored = unconfirmed
			}
			outcome := testwait.Receive(t, "the committed batch outcome", sends.Outcome)
			if outcome.Sent != 3 || outcome.Stored != wantStored {
				t.Errorf("committed batch = %+v, want three handoffs and %d confirmed prefix effects", outcome, wantStored)
			}
			finished := testwait.Receive(t, "the readable permits' committed settlement", settlements)
			want := reserved.Reservations
			if row.stall {
				want = slices.Delete(slices.Clone(want), unconfirmed, unconfirmed+1)
			}
			if len(finished.Results) != len(want) {
				t.Fatalf("finished %d permits, want %d", len(finished.Results), len(want))
			}
			for i, reservation := range want {
				got := finished.Results[i]
				if got.Permit != reservation.Permit || got.Result != DeliveryPermitCommitted {
					t.Errorf("finished permit %d as %+v, want %s committed", i, got, reservation.Permit.ID)
				}
			}
		})
	}
}
