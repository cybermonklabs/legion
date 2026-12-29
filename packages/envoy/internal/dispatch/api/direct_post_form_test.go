package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const directPostFormPath = "/api/v1/settings/direct-post-form"

// messageFrameKeys are the members of a direct message's payload as the release before release 1
// sends it; a reply's also holds replyFrameKeys.
var (
	messageFrameKeys = []string{
		"author", "body", "broadcast_id", "created_at", "deleted_at", "deleted_by", "deliveries", "edited_at",
		"id", "in_reply_to", "issue_key", "reply_block", "target",
	}
	replyFrameKeys = []string{"reply_body", "thread_target"}
)

func (rig *releaseOneRig) sendDirectPostsAs(t *testing.T, form string) directPostFormSettings {
	t.Helper()
	return decodeBody[directPostFormSettings](t, rig.answered(t, "the form "+form,
		rig.alice(t, http.MethodPut, directPostFormPath, map[string]any{"form": form})))
}

func (rig *releaseOneRig) newestFrameOf(t *testing.T, post string, sends int) framedPost {
	t.Helper()
	rig.sent(t, post)
	return testwait.Until(t, "the frames of "+post, func() (framedPost, bool) {
		frames := rig.framesOf(t, post)
		if len(frames) != sends {
			return framedPost{}, false
		}
		return frames[sends-1], true
	})
}

// receiptsOf is delivered_as_message of each receipt of post's attempts, oldest first.
func (rig *releaseOneRig) receiptsOf(t *testing.T, post string) []bool {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		select coalesce((payload->>'delivered_as_message')::boolean, false) from events
		where type = 'comment.delivery' and payload->>'comment_id' = $1 order by id`, post)
	if err != nil {
		t.Fatalf("read the receipts of %s: %v", post, err)
	}
	defer rows.Close()
	var marks []bool
	for rows.Next() {
		var mark bool
		if err := rows.Scan(&mark); err != nil {
			t.Fatalf("read a receipt of %s: %v", post, err)
		}
		marks = append(marks, mark)
	}
	return marks
}

func requireMessageFrame(t *testing.T, what, post string, attempt int, answered string, frame framedPost) {
	t.Helper()
	want := slices.Clone(messageFrameKeys)
	if answered != "" {
		want = append(want, replyFrameKeys...)
	}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(frame.Event.Payload)); frame.Event.Type != "message.created" || !slices.Equal(got, want) {
		t.Errorf("%s: the frame is a %s with %v, want a message.created with exactly %v", what, frame.Event.Type, got, want)
	}
	if got := slices.Sorted(maps.Keys(frame.Delivery)); !slices.Equal(got, []string{"attempt", "mode"}) || string(frame.Delivery["attempt"]) != string(rune('0'+attempt)) {
		t.Errorf("%s: the delivery line is %s, want attempt %d and its mode alone", what, frame.Delivery, attempt)
	}
	payload := frame.Event.Payload
	if frame.text(payload["id"]) != post || frame.text(payload["target"]) != "session:s-alpha" ||
		string(payload["issue_key"]) != "null" || string(payload["deliveries"]) != "[]" {
		t.Errorf("%s: the frame names %s, want message %s to s-alpha, on no issue, with an empty list of attempts", what, payload, post)
	}
	if frame.text(payload["in_reply_to"]) != answered || answered != "" &&
		(frame.text(payload["thread_target"]) != "session:s-alpha" || frame.text(payload["reply_body"]) == "") {
		t.Errorf("%s: the frame answers %s, want %q with its text", what, payload, answered)
	}
}

// Each kind of direct post goes out as a message where the setting says so, at its first send and
// at a Retry, and each receipt says that it did; once the setting is turned, the next send of each
// is a comment's frame, and once it is turned back a message's again. The deployment that nobody
// turned sends messages.
func TestADirectPostGoesOutInTheFormTheDeploymentSets(t *testing.T) {
	t.Parallel()
	rig := newReleaseOneRig(t)
	if _, err := rig.database.Pool.Exec(context.Background(), `update direct_post_form_settings set form = 'message'`); err != nil {
		t.Fatalf("put the migration's form back: %v", err)
	}
	rig.startRelay(t)
	root := rig.directPost(t, "v1", "s-alpha", nil)
	requireMessageFrame(t, "a direct post", root, 1, "", rig.newestFrameOf(t, root, 1))
	reply := rig.directPost(t, "v2", "s-alpha", &root)
	requireMessageFrame(t, "a reply", reply, 1, root, rig.newestFrameOf(t, reply, 1))
	copied := rig.broadcastTo(t, "v1")[0]
	requireMessageFrame(t, "a broadcast's copy", copied, 1, "", rig.newestFrameOf(t, copied, 1))

	retry := func(post string) {
		t.Helper()
		rig.answered(t, "a Retry", rig.alice(t, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
			map[string]any{"delivery": "steer", "target": "session:s-alpha"}))
	}
	retry(root)
	requireMessageFrame(t, "a Retry", root, 2, "", rig.newestFrameOf(t, root, 2))

	rig.sendDirectPostsAs(t, "comment")
	retry(root)
	requireDirectPostFrame(t, "a Retry after the turn", root, "s-alpha", false, 3, rig.newestFrameOf(t, root, 3))
	later := rig.directPost(t, "v1", "s-alpha", nil)
	requireDirectPostFrame(t, "a post after the turn", later, "s-alpha", false, 1, rig.newestFrameOf(t, later, 1))

	rig.sendDirectPostsAs(t, "message")
	retry(root)
	requireMessageFrame(t, "a Retry after the turn back", root, 4, "", rig.newestFrameOf(t, root, 4))

	for post, want := range map[string][]bool{
		root: {true, true, false, true}, reply: {true}, copied: {true}, later: {false},
	} {
		if got := rig.receiptsOf(t, post); !slices.Equal(got, want) {
			t.Errorf("the receipts of %s say delivered_as_message %v, want %v", post, got, want)
		}
	}
}

// requireFrameIn fails t unless frame, attempt 1 of post, a direct post that answers none, has form.
func requireFrameIn(t *testing.T, form, what, post string, frame framedPost) {
	t.Helper()
	if form == directPostAsMessage {
		requireMessageFrame(t, what, post, 1, "", frame)
		return
	}
	requireDirectPostFrame(t, what, post, "s-alpha", false, 1, frame)
}

func (rig *releaseOneRig) tryAgainNow(t *testing.T) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update delivery_intents set next_attempt_at = now() where state = 'pending'`); err != nil {
		t.Fatalf("bring the next try forward: %v", err)
	}
}

// The form can be turned while the server runs. A post that nobody tried yet goes out in the form
// that holds at its first try. One that the listener keeps for a stopped session is not sent again.
// A send without an answer is repeated in the form of the first try, under the same key, however
// often the form was turned in between.
func TestATurnOfTheFormLeavesEachAttemptItsOwn(t *testing.T) {
	t.Parallel()
	for from, to := range map[string]string{
		directPostAsMessage: directPostAsComment, directPostAsComment: directPostAsMessage,
	} {
		t.Run("from "+from+" to "+to, func(t *testing.T) {
			t.Parallel()
			rig := newReleaseOneRig(t)
			rig.sendDirectPostsAs(t, from)
			untried := rig.directPost(t, "v1", "s-alpha", nil)
			rig.sendDirectPostsAs(t, to)
			rig.startRelay(t)
			requireFrameIn(t, to, "a post that nobody had tried", untried, rig.newestFrameOf(t, untried, 1))

			rig.sendDirectPostsAs(t, from)
			rig.sends.answerWith(http.StatusOK, `{"event_id":"stored","recipient":"s-alpha","recipient_state":"gone","state":"stopped"}`)
			kept := rig.directPost(t, "v1", "s-alpha", nil)
			requireFrameIn(t, from, "a post for a stopped session", kept, rig.newestFrameOf(t, kept, 1))
			rig.sendDirectPostsAs(t, to)

			rig.sendDirectPostsAs(t, from)
			rig.sends.answerWith(http.StatusServiceUnavailable, `{"error":"service starting"}`)
			unanswered := rig.directPost(t, "v1", "s-alpha", nil)
			sent := func(count int) framedPost {
				t.Helper()
				return testwait.Until(t, "the next send of the post without an answer", func() (framedPost, bool) {
					frames := rig.framesOf(t, unanswered)
					if len(frames) < count {
						rig.tryAgainNow(t)
						return framedPost{}, false
					}
					return frames[len(frames)-1], true
				})
			}
			requireFrameIn(t, from, "the first send without an answer", unanswered, sent(1))
			for _, turned := range []string{to, from, to} {
				rig.sendDirectPostsAs(t, turned)
				count := len(rig.framesOf(t, unanswered))
				requireFrameIn(t, from, "the repeat after a turn to "+turned, unanswered, sent(count+1))
			}
			rig.sends.answerWith(0, "")
			rig.tryAgainNow(t)
			rig.sent(t, unanswered)
			if marks := rig.receiptsOf(t, unanswered); !slices.Equal(marks, []bool{from == directPostAsMessage}) {
				t.Errorf("the receipt says delivered_as_message %v, want one of the first form, %s", marks, from)
			}
			if keys := rig.keysOf(unanswered); len(keys) != 1 {
				t.Errorf("the repeats went out under the keys %v, want one", keys)
			}
			if frames := rig.framesOf(t, kept); len(frames) != 1 {
				t.Errorf("the post kept for a stopped session was sent %d times, want once", len(frames))
			}
		})
	}
}

// A relay that its turn stops right before the send, behind a post that failed, dates no first try
// and keeps no form: the post goes out in the form that holds once it is sent.
func TestARelayThatItsTurnStoppedKeepsNoForm(t *testing.T) {
	t.Parallel()
	for from, to := range map[string]string{
		directPostAsMessage: directPostAsComment, directPostAsComment: directPostAsMessage,
	} {
		t.Run("from "+from+" to "+to, func(t *testing.T) {
			t.Parallel()
			rig := newReleaseOneRig(t)
			rig.sendDirectPostsAs(t, from)
			post := rig.directPost(t, "v1", "s-alpha", nil)
			ahead := model.NewSendTurn(nil)
			turn := model.NewSendTurn(ahead)
			ahead.Release(false)
			if _, err := rig.served.background().RelayIntent(t.Context(), intentsOf(t, rig.database, post)[0], turn, model.Fence{}); !errors.Is(err, model.ErrSendTurnStopped) {
				t.Fatalf("the relay behind a stopped turn answered %v, want %v", err, model.ErrSendTurnStopped)
			}
			var tried bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select first_tried_at is not null or comment_relay_first_tried_at is not null or direct_post_form is not null
				from delivery_intents where post_id = $1`, post).Scan(&tried); err != nil {
				t.Fatalf("read what the stopped relay left: %v", err)
			}
			if tried {
				t.Error("the stopped relay left a first try or a form, want neither")
			}
			rig.sendDirectPostsAs(t, to)
			rig.startRelay(t)
			requireFrameIn(t, to, "the post once its turn came", post, rig.newestFrameOf(t, post, 1))
		})
	}
}

// keysOf is each idempotency key that post was sent under.
func (rig *releaseOneRig) keysOf(post string) []string {
	rig.sends.mu.Lock()
	defer rig.sends.mu.Unlock()
	var keys []string
	for _, send := range rig.sends.sends {
		if send.Payload != nil && strings.Contains(*send.Payload, post) && !slices.Contains(keys, send.IdempotencyKey) {
			keys = append(keys, send.IdempotencyKey)
		}
	}
	return keys
}

// A send that the release before this one made and that got no answer is repeated as the message
// that it was. An intent of that release that nobody tried takes the form that is set.
func TestTheRepeatOfAnOlderReleasesSendIsAMessage(t *testing.T) {
	t.Parallel()
	rig := newReleaseOneRig(t)
	rig.sendDirectPostsAs(t, directPostAsComment)
	tried, untried := rig.directPost(t, "v1", "s-alpha", nil), rig.directPost(t, "v1", "s-alpha", nil)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update delivery_intents
		set post_kind = 'message', first_tried_at = case when post_id = $1::uuid then now() end
		where post_id in ($1::uuid, $2::uuid)`, tried, untried); err != nil {
		t.Fatalf("make the intents an older release's: %v", err)
	}
	rig.startRelay(t)
	requireFrameIn(t, directPostAsMessage, "the repeat of an older release's send", tried, rig.newestFrameOf(t, tried, 1))
	requireFrameIn(t, directPostAsComment, "an older release's untried intent", untried, rig.newestFrameOf(t, untried, 1))
}

// While the form cannot be read, nothing goes out, and the post goes out once it can. Without a
// stored form, or without the table, a direct post is the comment that it is stored as.
func TestADirectPostWaitsForItsFormAndWithoutOneIsAComment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newReleaseOneRig(t)
	rig.sendDirectPostsAs(t, directPostAsMessage)
	rig.startRelay(t)
	lock, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock: %v", err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `lock table direct_post_form_settings in access exclusive mode`); err != nil {
		t.Fatalf("lock the setting: %v", err)
	}
	waits := rig.directPost(t, "v1", "s-alpha", nil)
	awaitLockWaiters(t, rig.database, 1)
	if frames := rig.framesOf(t, waits); len(frames) != 0 {
		t.Errorf("the post went out %d times while its form could not be read, want none", len(frames))
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("end the lock: %v", err)
	}
	rig.tryAgainNow(t)
	requireFrameIn(t, directPostAsMessage, "the post once the form is read", waits, rig.newestFrameOf(t, waits, 1))

	for _, gone := range []string{`delete from direct_post_form_settings`, `drop table direct_post_form_settings`} {
		if _, err := rig.database.Pool.Exec(ctx, gone); err != nil {
			t.Fatalf("%s: %v", gone, err)
		}
		post := rig.directPost(t, "v1", "s-alpha", nil)
		requireFrameIn(t, directPostAsComment, "a post after "+gone, post, rig.newestFrameOf(t, post, 1))
	}
}

// The setting says who turned it and when. A token that holds the settings scope alone names its
// session, and is refused without one; the form that stands changes nothing; another form is
// refused.
func TestTheDirectPostFormSaysWhoTurnedIt(t *testing.T) {
	t.Parallel()
	rig := newReleaseOneRig(t)
	if _, err := rig.database.Pool.Exec(context.Background(), `update direct_post_form_settings set form = 'message'`); err != nil {
		t.Fatalf("put the migration's form back: %v", err)
	}
	read := func() directPostFormSettings {
		t.Helper()
		return decodeBody[directPostFormSettings](t, rig.answered(t, "the read", rig.alice(t, http.MethodGet, directPostFormPath, nil)))
	}
	if set := read(); set.Form != "message" || set.UpdatedBy != nil || set.UpdatedAt != nil {
		t.Errorf("before anybody turned it the setting is %+v, want message and nobody", set)
	}
	token := personalTokenHolding(t, rig.database, model.ScopeSettings)
	session := map[string]any{"kind": "session", "id": "s-alpha"}
	put := func(form string) *directPostFormSettings {
		t.Helper()
		answer := agentRequest(t, rig.handler, http.MethodPut, directPostFormPath, map[string]any{"form": form, "actor": session}, token)
		if answer.Code != http.StatusOK {
			t.Fatalf("PUT %s: status=%d body=%s", form, answer.Code, answer.Body.String())
		}
		return new(decodeBody[directPostFormSettings](t, answer))
	}
	if unnamed := agentRequest(t, rig.handler, http.MethodPut, directPostFormPath, map[string]any{"form": "comment"}, token); unnamed.Code < 400 {
		t.Errorf("a token that names nobody turned the form: %d %s", unnamed.Code, unnamed.Body.String())
	}
	if set := read(); set.Form != "message" {
		t.Errorf("a refused turn left the form %s, want message", set.Form)
	}
	turned := put("comment")
	if turned.Form != "comment" || turned.UpdatedBy == nil || turned.UpdatedBy.Kind != "session" || turned.UpdatedBy.ID != "s-alpha" || turned.UpdatedAt == nil {
		t.Errorf("the turn answered %+v, want comment by the session that the token named", turned)
	}
	again := put("comment")
	want, _ := json.Marshal(turned)
	if got, _ := json.Marshal(again); string(got) != string(want) {
		t.Errorf("the same form again answered %s, want %s unchanged", got, want)
	}
	if got, _ := json.Marshal(read()); string(got) != string(want) {
		t.Errorf("the read answered %s, want %s", got, want)
	}
	for _, form := range []string{"", "frame"} {
		refused := agentRequest(t, rig.handler, http.MethodPut, directPostFormPath, map[string]any{"form": form, "actor": session}, token)
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_BODY" {
			t.Errorf("the form %q answered %d %s, want 400 INVALID_BODY", form, refused.Code, refused.Body.String())
		}
	}
}

// The side question of a definition goes to its session in the form that is set, as a person's
// direct post does.
func TestADefinitionsSideQuestionGoesOutInTheFormThatIsSet(t *testing.T) {
	t.Parallel()
	for form, kind := range map[string]string{directPostAsMessage: "message.created", directPostAsComment: "comment.created"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRig(t, []string{"btw", "steer"})
			if _, err := rig.database.Pool.Exec(context.Background(), `update direct_post_form_settings set form = $1`, form); err != nil {
				t.Fatalf("set the form: %v", err)
			}
			defined, _ := rig.sentSideQuestion(rig.ask(rewriteQuestion + " The store holds it."))
			frame := rig.definitionFrames(defined.ID)[0]
			comment := ""
			if form == directPostAsComment {
				comment = defined.ID
			}
			if frame.kind != kind || frame.comment != comment || frame.mode != "btw" {
				t.Errorf("the side question went out as %+v, want a %s in the mode btw that names the comment %q", frame, kind, comment)
			}
		})
	}
}
