package conversations

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// ProbeAnswerReservation runs this process's keyed answer path on a probe grant of its own and
// answers what it did (INFRA-204, "One answer"). In tx it issues a grant of the message reply route
// to a fresh role recipient, delivery and origin, binds one fresh session and principal to it, and
// maps two tries of it (attempts 1 and 2), as a move or a retry sends one answer key twice. It then
// posts the same keyed answer once at each try, each in the order of the message reply handler's
// keyed steps: authorizeAnswer (the grant check and the replay read), reserve (the reservation of
// the key for a fresh post) and recordProtectedCallback (the receipt of the stored reply). A post
// that stored answers 201 and its post; a post that authorizeAnswer or reserve answered with a
// replay answers 200, the replayed post and AnswerReplayedValue, as replayReservedMessage writes
// it. StoredReplies is the count of keyed receipts of the probe grant once both posts ran.
//
// A path that keeps one answer per key answers 201 then 200, one post, ?1 and one stored reply. A
// path that lost the replay answers 201 twice and two stored replies, and the transfer refuses it.
// The probe returns what the path answered and judges nothing. Its caller rolls tx back, so it
// leaves no row.
func ProbeAnswerReservation(ctx context.Context, tx pgx.Tx) (answerstore.AnswerReservationProbe, error) {
	g := answerstore.Grant{
		Recipient: "role:" + uuid.NewString(),
		Delivery:  uuid.NewString(),
		Route:     listenerwire.AnswerMessageReply,
		Origin:    uuid.NewString(),
	}
	writer := answerstore.Binding{Session: uuid.NewString(), Principal: "answer-probe:" + uuid.NewString()}
	if err := answerstore.Issue(ctx, tx, g, writer); err != nil {
		return answerstore.AnswerReservationProbe{}, fmt.Errorf("issue the probe's answer grant: %w", err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := answerstore.RecordAttempt(ctx, tx, g, g.Recipient, attempt); err != nil {
			return answerstore.AnswerReservationProbe{}, fmt.Errorf("map the probe's try %d: %w", attempt, err)
		}
	}
	caller := model.Actor{
		Kind:       "session",
		ID:         writer.Session,
		Proven:     true,
		Credential: &model.Credential{Session: writer.Session, Principal: writer.Principal},
	}
	key := listenerwire.AnswerKey(g.Recipient, g.Delivery, g.Route, g.Origin)
	req := AnswerRequest{AnswerKey: &key, AnswerRecipient: g.Recipient, AnswerDelivery: g.Delivery}
	var probe answerstore.AnswerReservationProbe
	created, err := probeKeyedPost(ctx, tx, caller, req, g, 1)
	if err != nil {
		return answerstore.AnswerReservationProbe{}, fmt.Errorf("the probe's first post: %w", err)
	}
	probe.CreatedStatus, probe.CreatedPost = created.status, created.post
	replayed, err := probeKeyedPost(ctx, tx, caller, req, g, 2)
	if err != nil {
		return answerstore.AnswerReservationProbe{}, fmt.Errorf("the probe's second post: %w", err)
	}
	probe.ReplayStatus, probe.ReplayedPost, probe.ReplayHeader = replayed.status, replayed.post, replayed.header
	if err := tx.QueryRow(ctx, `select count(*) from answer_callback_receipts
		where route = $1 and origin = $2 and recipient = $3 and delivery = $4 and keyed`,
		g.Route, g.Origin, g.Recipient, g.Delivery).Scan(&probe.StoredReplies); err != nil {
		return answerstore.AnswerReservationProbe{}, fmt.Errorf("count the probe's stored replies: %w", err)
	}
	return probe, nil
}

type probedPost struct {
	status       int
	post, header string
}

// probeKeyedPost is one keyed post of the probe at one try: the message reply handler's keyed
// steps, with no message, body or delivery row of its own.
func probeKeyedPost(ctx context.Context, tx pgx.Tx, caller model.Actor, req AnswerRequest, g answerstore.Grant, attempt int) (probedPost, error) {
	answer, err := authorizeAnswer(ctx, tx, caller, req, g.Route, g.Origin, nil, attempt, true)
	if err != nil {
		return probedPost{}, err
	}
	if answer.replay != "" {
		return probedPost{status: http.StatusOK, post: answer.replay, header: AnswerReplayedValue}, nil
	}
	if answer.key == "" {
		return probedPost{}, fmt.Errorf("the grant check of try %d admitted the post with no answer key", attempt)
	}
	post := uuid.NewString()
	replay, err := answer.reserve(ctx, tx, post)
	if err != nil {
		return probedPost{}, err
	}
	if replay != "" {
		return probedPost{status: http.StatusOK, post: replay, header: AnswerReplayedValue}, nil
	}
	if err := recordProtectedCallback(ctx, tx, answer, caller,
		listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: g.Origin},
		g.Recipient, attempt, caller.ID, post); err != nil {
		return probedPost{}, err
	}
	return probedPost{status: http.StatusCreated, post: post}, nil
}
