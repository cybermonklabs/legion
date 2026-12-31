package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestANoticeClaimKeepsItsIdentityUnlessThePublishWasRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		failure  error
		refused  bool
		retry    string
		gap      bool
		conflict bool
	}{
		{"unacknowledged", bus.ErrUnacknowledged, false, "", false, false},
		{"refused", bus.ErrPublishDenied, true, "", false, false},
		{"unsent retry after an unacknowledged publish", bus.ErrUnacknowledged, false, "unsent", false, false},
		{"unacknowledged with a gap before the claimed copy", bus.ErrUnacknowledged, false, "", true, false},
		{"unacknowledged, for a key that another message of the holder has", bus.ErrUnacknowledged, false, "", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newHourRig(t)
			addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
			var before uint64
			if row.gap {
				message, err := rig.client().JS().Publish(sweepBlockFiller, []byte("{}"))
				if err != nil {
					t.Fatalf("store a message before the kept copy: %v", err)
				}
				before = message.Sequence
			}
			const role = "notice-claim"
			item := listenerCopy(role, "ses_notice_claim", "the kept message")
			kept, err := keepRoleMessage(rig.listeners[0].cfg, role, item, bus.Keep{})
			if err != nil {
				t.Fatal(err)
			}
			stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
			if err != nil {
				t.Fatal(err)
			}
			holder, age := "", 2*time.Hour
			if row.conflict {
				holder, age = "ses_notice_holder", time.Second
				claimRoleWith(t, rig.listeners[0].harness, holder, role, liveRoleActEntry)
				other := listenerCopy(role, "ses_notice_other", "another message under the same key")
				other.DedupeKey = item.DedupeKey
				subject, handed := contracts.LegacyAgentSubject(holder), roleForward{item: other, sessionID: holder}
				if _, err := rig.client().PublishStoredAckKeptFor(t.Context(), subject, handed.forwarded(), handed.msgID(subject), bus.ForwardKeep(other.Topic, bus.Keep{})); err != nil {
					t.Fatal(err)
				}
			}
			rig.holdClock(stored.Time.Add(age))
			var first bus.NoticeIdentity
			firstPublish := rig.listeners[0].cfg.publishDeadLetter
			rig.listeners[0].cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
				record, err := rig.client().ReadKeptRoleCursor(ctx, role)
				if err != nil {
					return err
				}
				first = record.Cursor.Notice
				if first.EventID != letter.EventID || first.DedupeKey != letter.DedupeKey || "notice.kept."+first.Nonce != msgID {
					t.Errorf("notice ids are not recorded before publish: %+v %+v %s", first, letter, msgID)
				}
				if !row.refused {
					if err := firstPublish(ctx, subject, letter, msgID); err != nil {
						return err
					}
				}
				return row.failure
			}
			err = walkNoticeRoleFor(t, rig.listeners[0].cfg, role, holder, rig.now)
			if row.refused != (err == nil) {
				t.Fatalf("drain refused=%t: %v", row.refused, err)
			}
			record, err := rig.client().ReadKeptRoleCursor(t.Context(), role)
			if err != nil {
				t.Fatal(err)
			}
			if row.refused {
				if record.Cursor.Kept != kept.sequence || record.Cursor.Notice != (bus.NoticeIdentity{}) {
					t.Fatalf("refused notice did not end: %+v", record.Cursor)
				}
				return
			}
			if first.Nonce == "" || record.Cursor.Notice != first || record.Cursor.Claiming != kept.sequence {
				t.Fatalf("unacknowledged notice lost its identity: %+v", record.Cursor)
			}
			if row.gap {
				if record.Cursor.Kept >= before || before >= kept.sequence {
					t.Fatalf("need a held sequence %d between cursor %d and claim %d", before, record.Cursor.Kept, kept.sequence)
				}
				if err := rig.client().JS().DeleteMsg(bus.Stream, before); err != nil {
					t.Fatalf("remove the message before the claim: %v", err)
				}
				first, err := rig.client().FirstStoredSequence(t.Context())
				if err != nil || first != kept.sequence {
					t.Fatalf("stream starts at %d after the gap (%v), want the claimed copy at %d", first, err, kept.sequence)
				}
			}
			if keyConflict := record.Cursor.DeadLetter == string(rolenotice.KeyConflict); keyConflict != row.conflict {
				t.Fatalf("the notice is owed for %q, want key_conflict %t", record.Cursor.DeadLetter, row.conflict)
			}
			rig.holdClock(rig.now().Add(bus.KeptRoleClaimWindow + time.Second))
			if row.retry != "" {
				conn := testnats.Connect(t, rig.uri)
				conn.Close()
				disconnected := &bus.Client{Conn: conn}
				_, unsent := bus.RequestOnConnection(bus.WithLockHeld(t.Context()), disconnected, func(context.Context) (bool, error) {
					t.Error("disconnected client attempted a request")
					return false, nil
				})
				if !bus.RequestUnsent(unsent) {
					t.Fatalf("fixture returned %v, want a definitely unsent request", unsent)
				}
				rig.listeners[1].cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return unsent }
				if err := walkNoticeRoleFor(t, rig.listeners[1].cfg, role, holder, rig.now); err == nil {
					t.Fatal("unsent retry unexpectedly succeeded")
				}
				record, err := rig.client().ReadKeptRoleCursor(t.Context(), role)
				if err != nil || record.Cursor.Notice != first {
					t.Fatalf("%s retry discarded an unacknowledged notice's identity: %+v %v", row.retry, record.Cursor, err)
				}
				rig.holdClock(rig.now().Add(bus.KeptRoleClaimWindow + time.Second))
				rig.listeners[1].cfg.publishDeadLetter = rig.listeners[0].harness.config.publishDeadLetter
			}
			publish := rig.listeners[1].cfg.publishDeadLetter
			rig.listeners[1].cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
				if letter.EventID != first.EventID || letter.DedupeKey != first.DedupeKey || msgID != "notice.kept."+first.Nonce {
					t.Errorf("takeover minted ids: %+v %s", letter, msgID)
				}
				return publish(ctx, subject, letter, msgID)
			}
			if err := walkNoticeRoleFor(t, rig.listeners[1].cfg, role, holder, rig.now); err != nil {
				t.Fatal(err)
			}
			letter, err := rig.client().LastStoredMessage(t.Context(), "notifications.envoy.notice._."+item.SourceSession)
			if err != nil {
				t.Fatal(err)
			}
			requireSessionNotice(t, rig.client(), item.SourceSession, letter)
		})
	}
}

func TestARefusedLookAtTheStreamKeepsTheLetterOwed(t *testing.T) {
	t.Parallel()
	server, uri := testnats.StartConfig(t, listenerGrantConfig(), []string{"-js"}, false)
	rig := newHourRigOn(t, asListenerUser(t, uri))
	const role, sender = "notice-refused-look", "ses_notice_refused_look"
	listener, lane := rig.listeners[0], keptLane{role: role}
	kept, err := keepRoleMessage(listener.cfg, role, listenerCopy(role, sender, "the kept message"), bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
	if err != nil {
		t.Fatal(err)
	}
	rig.holdClock(stored.Time.Add(2 * time.Hour))
	head, err := readKeptLaneHead(t.Context(), rig.client(), lane)
	if err != nil {
		t.Fatal(err)
	}
	next, _, err := nextKeptCopy(t.Context(), listener.cfg, lane, head.cursor.Kept, head.searched)
	if err != nil || next.stored.Sequence != kept.sequence {
		t.Fatalf("read kept copy %d before refusing the notice lookup: got %d, %v", kept.sequence, next.stored.Sequence, err)
	}
	claim := keptCopyClaimOf(head.cursor, next.stored.Sequence)
	judged := judgeKeptRoleCopy(listener.cfg, role, "", session.SessionEntry{}, next.stored, claim, rig.now, func(bus.MsgKey, string) bool { return false })
	if judged.step != keptCopyDeadLetter {
		t.Fatalf("the expired copy called for step %v, want a dead letter", judged.step)
	}
	cursor := &roleKeepLaneCursor{cfg: listener.cfg, role: role, subject: lane.cursorSubject(), seq: head.cursorSeq, stored: head.cursor}
	if err := server.Reload(t, listenerGrantConfig("$JS.API.STREAM.INFO."+bus.Stream)); err != nil {
		t.Fatalf("leave the stream's reads out of the grant: %v", err)
	}
	_, _, err = endKeptCopyWithDeadLetter(t.Context(), cursor, next, judged)
	if !errors.Is(err, bus.ErrPublishDenied) || !strings.Contains(err.Error(), "read the stream before sending") {
		t.Fatalf("the walk ended with %v, want the refused look at the stream", err)
	}
	if err := server.Reload(t, listenerGrantConfig()); err != nil {
		t.Fatalf("give the stream's reads back: %v", err)
	}
	stillOwed, err := readKeptLaneHead(t.Context(), rig.client(), lane)
	if err != nil || stillOwed.cursorSeq != head.cursorSeq || stillOwed.cursor.Kept != head.cursor.Kept {
		t.Fatalf("the refused notice lookup changed the cursor from %d/%d to %d/%d: %v", head.cursorSeq, head.cursor.Kept, stillOwed.cursorSeq, stillOwed.cursor.Kept, err)
	}
	if err := walkNoticeRole(t, listener.cfg, role, rig.now); err != nil {
		t.Fatal(err)
	}
	letter, err := rig.client().LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(sender))
	if err != nil {
		t.Fatalf("the look that the server refused ended the letter: %v", err)
	}
	requireNoticeIdentity(t, letter)
}

func TestARefusedLookAtTheStreamLeavesOnlyWhatTheListenerKnows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		tried bool
	}{
		{"no letter was tried: the next one does not say that the message was sent", false},
		{"a letter was tried without an answer: the next one has its ids", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.StartConfig(t, listenerGrantConfig(), []string{"-js"}, false)
			rig := newHourRigOn(t, asListenerUser(t, uri))
			addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
			const role, sender, holder = "notice-look-known", "ses_notice_look_known", "ses_notice_look_holder"
			listener, lane := rig.listeners[0], keptLane{role: role}
			kept, err := keepRoleMessage(listener.cfg, role, listenerCopy(role, sender, "the kept message"), bus.Keep{})
			if err != nil {
				t.Fatal(err)
			}
			claimRoleWith(t, listener.harness, holder, role, liveRoleActEntry)
			listener.cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
				return &bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
			})
			pastTheClaim := func() { rig.holdClock(rig.now().Add(bus.KeptRoleClaimWindow + time.Second)) }
			walk := func(step string) error {
				t.Helper()
				head, err := readKeptLaneHead(t.Context(), rig.client(), lane)
				if err != nil {
					t.Fatalf("%s: read the lane: %v", step, err)
				}
				_, err = walkKeptRole(t.Context(), listener.cfg, lane, holder, liveRoleActEntry, head, rig.now, reportsInline)
				return err
			}
			cursor := func() bus.KeptRoleCursor {
				t.Helper()
				record, err := rig.client().ReadKeptRoleCursor(t.Context(), role)
				if err != nil {
					t.Fatal(err)
				}
				return record.Cursor
			}
			var tried bus.NoticeIdentity
			if row.tried {
				publish := listener.cfg.publishDeadLetter
				listener.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return bus.ErrUnacknowledged }
				if err := walk("the letter without an answer"); err == nil {
					t.Fatal("the unanswered letter ended its message")
				}
				listener.cfg.publishDeadLetter = publish
				if tried = cursor().Notice; tried.Nonce == "" {
					t.Fatal("UNKNOWN: the unanswered letter recorded no ids, so the row tests nothing")
				}
				pastTheClaim()
			}
			head, err := readKeptLaneHead(t.Context(), rig.client(), lane)
			if err != nil {
				t.Fatal(err)
			}
			// The walk reads the stream's position before it reads the copy, so the stream's reads leave
			// the grant only once the copy is read: at its forward where no letter was tried, and where one
			// was, before its letter is ended again, as TestARefusedLookAtTheStreamKeepsTheLetterOwed does.
			refuse := func() {
				t.Helper()
				if err := server.Reload(t, listenerGrantConfig("$JS.API.STREAM.INFO."+bus.Stream)); err != nil {
					t.Fatalf("leave the stream's reads out of the grant: %v", err)
				}
			}
			if row.tried {
				next, _, readErr := nextKeptCopy(t.Context(), listener.cfg, lane, head.cursor.Kept, head.searched)
				if readErr != nil || next.stored.Sequence != kept.sequence {
					t.Fatalf("read kept copy %d before refusing the look at the stream: got %d, %v", kept.sequence, next.stored.Sequence, readErr)
				}
				claim := keptCopyClaimOf(head.cursor, next.stored.Sequence)
				judged := judgeKeptRoleCopy(listener.cfg, role, holder, liveRoleActEntry, next.stored, claim, rig.now, func(bus.MsgKey, string) bool { return false })
				if judged.step != keptCopyDeadLetter {
					t.Fatalf("the claimed copy called for step %v, want its dead letter again", judged.step)
				}
				laneCursor := &roleKeepLaneCursor{cfg: listener.cfg, role: role, holder: holder, subject: lane.cursorSubject(), seq: head.cursorSeq, stored: head.cursor}
				refuse()
				_, _, err = endKeptCopyWithDeadLetter(t.Context(), laneCursor, next, judged)
			} else {
				tooLarge := listener.cfg.forwardRole
				listener.cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
					refuse()
					return &bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
				})
				_, err = walkKeptRole(t.Context(), listener.cfg, lane, holder, liveRoleActEntry, head, rig.now, reportsInline)
				listener.cfg.forwardRole = tooLarge
			}
			if !errors.Is(err, bus.ErrPublishDenied) || !strings.Contains(err.Error(), "read the stream before sending") {
				t.Fatalf("the walk ended with %v, want the refused look at the stream", err)
			}
			if err := server.Reload(t, listenerGrantConfig()); err != nil {
				t.Fatalf("give the stream's reads back: %v", err)
			}
			if after := cursor(); after.Notice != tried || row.tried != (after.Claiming == kept.sequence) || after.ForwardUnconfirmed != 0 {
				t.Errorf("after the refused look the lane's record is %+v, want the ids %+v and the claim held only where a letter was tried", after, tried)
			}
			pastTheClaim()
			if err := walk("the look answered again"); err != nil {
				t.Fatal(err)
			}
			stored, err := rig.client().LastStoredMessage(t.Context(), "notifications.envoy.notice._."+sender)
			if err != nil {
				t.Fatal(err)
			}
			letter := requireNoticeIdentity(t, stored)
			requireLetterText(t, letter, letterText{hides: []string{holder}, role: true, shorter: true})
			if row.tried && letter.EventID != tried.EventID {
				t.Errorf("the letter has the event id %s, want %s, which the unanswered one had", letter.EventID, tried.EventID)
			}
		})
	}
}

func TestARefusedNoticeRetrySettlesItsCopyAndDeliversTheNext(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const role, sender, holder = "notice-refused-retry", "ses_notice_refused_retry", "ses_notice_next_holder"
	first := rig.listeners[0]
	item := listenerCopy(role, sender, "the old message")
	kept, err := keepRoleMessage(first.cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
	if err != nil {
		t.Fatal(err)
	}
	rig.holdClock(stored.Time.Add(2 * time.Hour))
	publish := first.cfg.publishDeadLetter
	first.cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
		if err := publish(ctx, subject, letter, msgID); err != nil {
			return err
		}
		return bus.ErrUnacknowledged
	}
	if err := walkNoticeRole(t, first.cfg, role, rig.now); err == nil {
		t.Fatal("lost acknowledgement unexpectedly succeeded")
	}
	letter, err := rig.client().LastStoredMessage(t.Context(), "notifications.envoy.notice._."+sender)
	if err != nil {
		t.Fatal(err)
	}
	next := listenerCopy(role, "ses_notice_next_sender", "the next message")
	later, err := keepRoleMessage(first.cfg, role, next, bus.Keep{Since: rig.now()})
	if err != nil {
		t.Fatal(err)
	}
	rig.holdClock(rig.now().Add(bus.KeptRoleClaimWindow + time.Second))
	second := rig.listeners[1]
	attempts := 0
	second.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
		attempts++
		return bus.ErrPublishDenied
	}
	if err := walkNoticeRole(t, second.cfg, role, rig.now); err != nil {
		t.Fatal(err)
	}
	record, err := rig.client().ReadKeptRoleCursor(t.Context(), role)
	if err != nil || record.Cursor.Kept != kept.sequence || record.Cursor.Notice != (bus.NoticeIdentity{}) {
		t.Fatalf("refused retry did not settle its copy: %+v %v", record.Cursor, err)
	}
	if err := walkNoticeRole(t, second.cfg, role, rig.now); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || len(linesIn(second.harness.logs.String(), roleDeadLetterRefusedLine, map[string]any{"role": role})) != 1 {
		t.Fatalf("settled notice was tried %d times or missed its refusal line:\n%s", attempts, second.harness.logs.String())
	}
	frames := startStandIn(t, rig.uri, holder)
	claimRoleWith(t, second.harness, holder, role, liveRoleActEntry)
	lane := keptLane{role: role}
	head, err := readKeptLaneHead(t.Context(), second.cfg.client, lane)
	if err != nil {
		t.Fatal(err)
	}
	var reports []func()
	result, err := walkKeptRole(t.Context(), second.cfg, lane, holder, liveRoleActEntry, head, rig.now, func(report func()) { reports = append(reports, report) })
	for _, report := range reports {
		report()
	}
	if err != nil || result.forwarded != 1 {
		t.Fatalf("copy %d behind the settled notice was not forwarded: %+v %v", later.sequence, result, err)
	}
	if frame := testwait.Receive(t, "the next copy reaching its holder", frames); frame.EventID != next.EventID {
		t.Fatalf("holder received %s, want %s", frame.EventID, next.EventID)
	}
	requireSessionNotice(t, rig.client(), sender, letter)
}

func TestOldAndNewBuildsReadTheNoticeCursor(t *testing.T) {
	t.Parallel()
	for _, legacy := range []string{`{"kept":0,"claiming":0}`, `{"kept":0,"claiming":1,"dead_letter":"expired"}`} {
		t.Run(legacy, func(t *testing.T) {
			t.Parallel()
			rig := newHourRig(t)
			const role = "notice-old-cursor"
			item := listenerCopy(role, "ses_notice_old_cursor", "a message from an old build")
			kept, err := keepRoleMessage(rig.listeners[0].cfg, role, item, bus.Keep{})
			if err != nil {
				t.Fatal(err)
			}
			var old struct {
				Kept               uint64 `json:"kept"`
				Claiming           uint64 `json:"claiming"`
				DeadLetter         string `json:"dead_letter,omitempty"`
				ForwardUnconfirmed uint64 `json:"forward_unconfirmed,omitempty"`
				EndID              string `json:"end_id,omitempty"`
			}
			if err := json.Unmarshal([]byte(legacy), &old); err != nil {
				t.Fatal(err)
			}
			if old.Claiming != 0 {
				old.Claiming = kept.sequence
			}
			body, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.client().PublishCursorAt(t.Context(), bus.KeptRoleCursorSubject(role), body, 0); err != nil {
				t.Fatal(err)
			}
			cursor, err := rig.client().ReadKeptRoleCursor(t.Context(), role)
			if err != nil {
				t.Fatal(err)
			}
			rig.holdClock(cursor.Written.Add(2 * time.Hour))
			publish := rig.listeners[0].cfg.publishDeadLetter
			rig.listeners[0].cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
				current, err := rig.client().LastStoredMessage(ctx, bus.KeptRoleCursorSubject(role))
				if err != nil {
					return err
				}
				if err := json.Unmarshal(current.Data, &old); err != nil {
					return err
				}
				if old.Kept != 0 || old.Claiming != kept.sequence || old.DeadLetter != "expired" || old.EndID != "" || old.ForwardUnconfirmed != 0 {
					t.Errorf("old build reads wrong cursor fields: %+v", old)
				}
				return publish(ctx, subject, letter, msgID)
			}
			if err := drainKeptRole(t.Context(), rig.listeners[0].cfg, role, rig.now); err != nil {
				t.Fatal(err)
			}
			cursor, err = rig.client().ReadKeptRoleCursor(t.Context(), role)
			if err != nil || cursor.Cursor.Kept != kept.sequence || cursor.Cursor.Claiming != 0 {
				t.Fatalf("old cursor was not finished: %+v %v", cursor, err)
			}
			letter, err := rig.client().LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(item.SourceSession))
			if err != nil {
				t.Fatal(err)
			}
			if got := requireNoticeIdentity(t, letter); got.SourceEventID != item.EventID {
				t.Fatalf("letter names wrong message: %+v", got)
			}
		})
	}
}
