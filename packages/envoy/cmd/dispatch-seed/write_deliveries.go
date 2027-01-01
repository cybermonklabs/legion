package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/answerswindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var deliveryTypes = []string{"ask.answered", "message.created", "message.answered", "comment.created", "ask.resolved"}

const messageReplyPreviewRunes = 160

const oldDeliverySpan = 60 * 24 * time.Hour

var recipientColumns = []string{"event_id", "addressee_kind", "addressee", "reason", "place", "person_words", "at_commit", "event_at"}

type eventOwner struct {
	issue    int
	document int
}

type delivery struct {
	eventType string
	item      int
	at        time.Time
	owner     eventOwner
	sessions  []string
	words     string
	id        int64
	seq       int
}

type deliverySpan struct {
	from, to time.Time
}

func (s deliverySpan) holds(at time.Time) bool {
	return !at.Before(s.from) && !at.After(s.to)
}

func (s deliverySpan) draw(random *rand.Rand) time.Time {
	return s.from.Add(time.Duration(random.Int64N(int64(s.to.Sub(s.from)/time.Second)+1)) * time.Second)
}

type deliveryPools map[string]*[]int

func (p deliveryPools) draw(turn int) (string, int, bool) {
	for step := range deliveryTypes {
		eventType := deliveryTypes[(turn+step)%len(deliveryTypes)]
		pool := p[eventType]
		if held := len(*pool); held > 0 {
			item := (*pool)[held-1]
			*pool = (*pool)[:held-1]
			return eventType, item, true
		}
	}
	return "", 0, false
}

func (p *seedPlan) deliverableComment(index int) bool {
	comment := p.comments[index]
	if comment.Edited || comment.RepliesTo >= 0 || comment.AskPart {
		return false
	}
	return comment.Ask < 0 || p.asks[comment.Ask].State != "open"
}

func (r *seedRun) planDeliveries() []delivery {
	plan := r.plan
	random := rand.New(rand.NewPCG(randomSeed+4, randomSeed^0x94d049bb133111eb))
	end := baseTime.Add(seedSpan)
	window := deliverySpan{from: end.Add(-answerswindow.Length), to: end}
	before := deliverySpan{to: window.from.Add(-answerswindow.Length - 24*time.Hour)}
	before.from = before.to.Add(-oldDeliverySpan)

	order := random.Perm(len(plan.sessions))
	oldSession := plan.sessions[order[0]]
	others := make([]string, 0, min(r.sizes.WindowSessions, len(order)-1))
	for _, index := range order[1:min(len(order), 1+r.sizes.WindowSessions)] {
		others = append(others, plan.sessions[index])
	}
	reach := func(withOld bool) []string {
		count := 1 + random.IntN(3)
		reached := make([]string, 0, count)
		if withOld || len(others) == 0 {
			reached = append(reached, oldSession)
		}
		for want := min(count, len(reached)+len(others)); len(reached) < want; {
			if session := others[random.IntN(len(others))]; !slices.Contains(reached, session) {
				reached = append(reached, session)
			}
		}
		return reached
	}

	var askPool []int
	for index, ask := range plan.asks {
		if ask.State == "open" && ask.BlockDoc < 0 && ask.CreatedAt.Before(before.from) &&
			!slices.Contains(plan.hotAskThreads, index) && !plan.reader.holdsAsk(index) {
			askPool = append(askPool, index)
		}
	}
	shuffle(random, askPool)

	deliveries := make([]delivery, 0, r.sizes.OldDeliveries+r.sizes.WindowDeliveries)
	spans := []struct {
		span    deliverySpan
		count   int
		withOld func(turn int) bool
	}{
		{before, r.sizes.OldDeliveries, func(int) bool { return true }},
		{window, r.sizes.WindowDeliveries, func(turn int) bool { return turn < r.sizes.OldSessionWindowDeliveries }},
	}
	for _, set := range spans {
		pools := r.deliveryPools(random, set.span, &askPool)
		for turn := range set.count {
			eventType, item, ok := pools.draw(turn)
			if !ok {
				break
			}
			planned := delivery{eventType: eventType, item: item}
			switch eventType {
			case "comment.created":
				comment := plan.comments[item]
				planned.at, planned.owner = comment.CreatedAt, eventOwner{comment.Issue, comment.Document}
			case "message.created", "message.answered":
				message := plan.messages[item]
				planned.at, planned.owner = message.CreatedAt, eventOwner{message.Issue, -1}
			default:
				ask := plan.asks[item]
				planned.at, planned.owner = set.span.draw(random), eventOwner{ask.Issue, ask.Document}
				planned.words = plan.vocabulary.phrase(random, 6)
			}
			planned.sessions = reach(set.withOld(turn))
			deliveries = append(deliveries, planned)
		}
	}
	slices.SortStableFunc(deliveries, func(a, b delivery) int { return a.at.Compare(b.at) })
	return deliveries
}

func (r *seedRun) deliveryPools(random *rand.Rand, span deliverySpan, askPool *[]int) deliveryPools {
	var comments, roots, replies []int
	for index, comment := range r.plan.comments {
		if span.holds(comment.CreatedAt) && r.plan.deliverableComment(index) && !r.plan.reader.holdsComment(index) {
			comments = append(comments, index)
		}
	}
	for index, message := range r.plan.messages {
		if !span.holds(message.CreatedAt) || message.RepliesTo >= 0 {
			continue
		}
		if message.InReplyTo < 0 {
			roots = append(roots, index)
		} else {
			replies = append(replies, index)
		}
	}
	for _, pool := range [][]int{comments, roots, replies} {
		shuffle(random, pool)
	}
	return deliveryPools{
		"ask.answered": askPool, "ask.resolved": askPool,
		"comment.created": &comments, "message.created": &roots, "message.answered": &replies,
	}
}

func shuffle(random *rand.Rand, values []int) {
	random.Shuffle(len(values), func(a, b int) { values[a], values[b] = values[b], values[a] })
}

func (r *seedRun) writeDeliveries(ctx context.Context) error {
	deliveries := r.expertPressDeliveries
	r.expertPressDeliveries = nil
	if !r.sizes.expertPress {
		deliveries = r.planDeliveries()
	}
	if len(deliveries) == 0 {
		return nil
	}
	lastSeqs, err := r.ownerLastSeqs(ctx, deliveries)
	if err != nil {
		return err
	}
	next := r.askEventIDEnd()
	for index := range deliveries {
		next++
		deliveries[index].id = next
		lastSeqs[deliveries[index].owner]++
		deliveries[index].seq = lastSeqs[deliveries[index].owner]
	}
	hasAnswers, err := r.hasColumn(ctx, "comments", "answers")
	if err != nil {
		return err
	}
	// The agents' answers read lists a session's items from event_recipients, so each delivery's
	// event gets the rows the catch-up pass writes for an event an older build published
	// (store.CatchUpRecipients); a schema from before event_recipients holds none.
	hasRecipients, err := schemaCarriesTable(ctx, r.database, "event_recipients")
	if err != nil {
		return err
	}
	columns := append(slices.Clone(eventColumns), "published_destinations")
	if err := r.inBatches(ctx, "deliveries", len(deliveries), batchItems,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			var owners []store.Owner
			for _, planned := range deliveries[from:to] {
				switch planned.eventType {
				case "ask.answered", "ask.resolved":
					if owner := r.askOwner(r.plan.asks[planned.item]); owner != nil {
						owners = append(owners, *owner)
					}
				}
			}
			if err := store.LockOwners(ctx, tx, owners...); err != nil {
				return fmt.Errorf("the answered and declined asks' owners: %w", err)
			}
			rows := make([][]any, 0, to-from)
			var recipients [][]any
			for _, planned := range deliveries[from:to] {
				payload, err := r.deliveryPayload(ctx, tx, planned, hasAnswers)
				if err != nil {
					return err
				}
				destinations := make([]string, 0, 1+len(planned.sessions))
				destinations = append(destinations, r.ownerTopic(planned.owner, planned.eventType))
				for place, session := range planned.sessions {
					destinations = append(destinations, contracts.LegacyAgentSubject(session))
					if hasRecipients {
						recipients = append(recipients, []any{
							planned.id, model.RecipientKindSession, session, model.RecipientReasonPublished, place + 1,
							true, false, planned.at,
						})
					}
				}
				owner := r.ownerColumns(planned.owner)
				rows = append(rows, []any{
					planned.id, owner.issueKey, owner.artifactID, nil, planned.seq, planned.eventType, seedActor,
					string(payload), true, planned.at, planned.at, destinations,
				})
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, columns, pgx.CopyFromRows(rows)); err != nil {
				return err
			}
			if len(recipients) == 0 {
				return nil
			}
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"event_recipients"}, recipientColumns, pgx.CopyFromRows(recipients))
			return err
		}); err != nil {
		return err
	}
	if _, err := r.database.Pool.Exec(ctx, `select setval('events_id_seq', $1, true)`, next); err != nil {
		return fmt.Errorf("set the events sequence past the deliveries: %w", err)
	}
	return nil
}

type eventOwnerColumns struct {
	issueKey, artifactID *string
}

func (r *seedRun) ownerColumns(owner eventOwner) eventOwnerColumns {
	if owner.document >= 0 {
		return eventOwnerColumns{artifactID: &r.plan.documents[owner.document].ID}
	}
	return eventOwnerColumns{issueKey: &r.plan.issues[owner.issue].Key}
}

func (r *seedRun) ownerTopic(owner eventOwner, eventType string) string {
	if owner.document >= 0 {
		document := r.plan.documents[owner.document]
		return contracts.DispatchDocumentSubject(r.plan.projects[document.Project].Key, document.Slug, eventType)
	}
	return contracts.LegacyDispatchIssueSubject(r.plan.issues[owner.issue].Key, eventType)
}

func (r *seedRun) ownerLastSeqs(ctx context.Context, deliveries []delivery) (map[eventOwner]int, error) {
	byIssue, byArtifact := map[string]eventOwner{}, map[string]eventOwner{}
	for _, planned := range deliveries {
		if planned.owner.document >= 0 {
			byArtifact[r.plan.documents[planned.owner.document].ID] = planned.owner
		} else {
			byIssue[r.plan.issues[planned.owner.issue].Key] = planned.owner
		}
	}
	issueKeys, artifactIDs := slices.Collect(maps.Keys(byIssue)), slices.Collect(maps.Keys(byArtifact))
	rows, err := r.database.Pool.Query(ctx, `
		select issue_key, artifact_id::text, max(seq) from events
		where issue_key = any($1) or artifact_id = any($2::uuid[])
		group by issue_key, artifact_id
	`, issueKeys, artifactIDs)
	if err != nil {
		return nil, fmt.Errorf("read the last seq of the deliveries' owners: %w", err)
	}
	defer rows.Close()
	lastSeqs := make(map[eventOwner]int, len(byIssue)+len(byArtifact))
	for rows.Next() {
		var issueKey, artifactID *string
		var seq int
		if err := rows.Scan(&issueKey, &artifactID, &seq); err != nil {
			return nil, fmt.Errorf("read the last seq of the deliveries' owners: %w", err)
		}
		if issueKey != nil {
			lastSeqs[byIssue[*issueKey]] = seq
		} else if artifactID != nil {
			lastSeqs[byArtifact[*artifactID]] = seq
		}
	}
	return lastSeqs, rows.Err()
}

type eventPayload json.RawMessage

func (d *delivery) payloadResult(encoded []byte, err error) (eventPayload, error) {
	if err != nil {
		return nil, fmt.Errorf("encode the %s event of delivery %d: %w", d.eventType, d.id, err)
	}
	return eventPayload(encoded), nil
}

func (r *seedRun) deliveryPayload(ctx context.Context, tx pgx.Tx, planned delivery, hasAnswers bool) (eventPayload, error) {
	switch planned.eventType {
	case "comment.created":
		payload, err := commentCreatedPayload(ctx, tx, r.plan.comments[planned.item].ID, hasAnswers)
		if err != nil {
			return nil, err
		}
		return planned.payloadResult(json.Marshal(&payload))
	case "message.created", "message.answered":
		payload, err := messagePayload(ctx, tx, r.plan.messages[planned.item].ID)
		if err != nil {
			return nil, err
		}
		return planned.payloadResult(json.Marshal(&payload))
	default:
		return transitionAsk(ctx, tx, r.plan.asks[planned.item].ID, planned)
	}
}

func commentCreatedPayload(ctx context.Context, tx pgx.Tx, id string, hasAnswers bool) (model.CommentEventPayload, error) {
	answers := "null::text"
	if hasAnswers {
		answers = "answers::text"
	}
	var comment model.Comment
	var author, anchor []byte
	if err := tx.QueryRow(ctx, `
		select id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text,
		       turn, created_at, `+answers+`
		from comments where id = $1
	`, id).Scan(&comment.ID, &comment.IssueKey, &comment.ArtifactID, &author, &comment.Body, &anchor,
		&comment.ReplyTo, &comment.AskID, &comment.Turn, &comment.CreatedAt, &comment.Answers); err != nil {
		return model.CommentEventPayload{}, fmt.Errorf("read comment %s: %w", id, err)
	}
	if err := json.Unmarshal(author, &comment.Author); err != nil {
		return model.CommentEventPayload{}, fmt.Errorf("decode the author of comment %s: %w", id, err)
	}
	if len(anchor) > 0 {
		comment.Anchor = &model.Anchor{}
		if err := model.DecodeAnchor(anchor, comment.Anchor); err != nil {
			return model.CommentEventPayload{}, fmt.Errorf("decode the anchor of comment %s: %w", id, err)
		}
	}
	comment.Mentions, comment.Deliveries = []model.Mention{}, []model.CommentDelivery{}
	payload := model.CommentEventPayload{Comment: comment}
	payload.Body, payload.BodyTruncated = model.EventBody(comment.Body)
	if comment.Anchor != nil {
		if err := tx.QueryRow(ctx, `select name from artifacts where id = $1`, comment.Anchor.ArtifactID).
			Scan(&payload.ArtifactName); err != nil {
			return model.CommentEventPayload{}, fmt.Errorf("read the document comment %s is anchored in: %w", id, err)
		}
	}
	if comment.ArtifactID != nil {
		if err := tx.QueryRow(ctx, `select coalesce(project_key, ''), slug from artifacts where id = $1`, *comment.ArtifactID).
			Scan(&payload.ProjectKey, &payload.ArtifactSlug); err != nil {
			return model.CommentEventPayload{}, fmt.Errorf("read the document comment %s is on: %w", id, err)
		}
	}
	thread := comment.ID
	switch {
	case comment.AskID != nil:
		thread = *comment.AskID
		if err := tx.QueryRow(ctx, `select question, state from asks where id = $1`, *comment.AskID).
			Scan(&payload.AskQuestion, &payload.AskState); err != nil {
			return model.CommentEventPayload{}, fmt.Errorf("read the ask comment %s replies to: %w", id, err)
		}
		followers, err := asks.FollowersUnchecked(ctx, tx, *comment.AskID)
		if err != nil {
			return model.CommentEventPayload{}, err
		}
		payload.AskSessions = make([]string, 0, len(followers))
		for _, follower := range followers {
			payload.AskSessions = append(payload.AskSessions, follower.SessionID)
		}
	case comment.ReplyTo != nil:
		thread = *comment.ReplyTo
		payload.ThreadRootID = *comment.ReplyTo
	}
	logins, err := events.ThreadLogins(ctx, tx, thread)
	if err != nil {
		return model.CommentEventPayload{}, err
	}
	payload.ThreadLogins = logins
	return payload, nil
}

func messagePayload(ctx context.Context, tx pgx.Tx, id string) (model.MessageEventPayload, error) {
	var message model.Message
	var author []byte
	if err := tx.QueryRow(ctx, `
		select id::text, issue_key, author, body, target, in_reply_to::text, broadcast_id::text, created_at
		from messages where id = $1
	`, id).Scan(&message.ID, &message.IssueKey, &author, &message.Body, &message.Target, &message.InReplyTo,
		&message.BroadcastID, &message.CreatedAt); err != nil {
		return model.MessageEventPayload{}, fmt.Errorf("read message %s: %w", id, err)
	}
	if err := json.Unmarshal(author, &message.Author); err != nil {
		return model.MessageEventPayload{}, fmt.Errorf("decode the author of message %s: %w", id, err)
	}
	message.Deliveries = []model.MessageDelivery{}
	payload := model.MessageEventPayload{Message: message}
	payload.Body, payload.BodyTruncated = model.EventBody(message.Body)
	root := message.ID
	if message.InReplyTo != nil {
		root = *message.InReplyTo
		var parentBody string
		var rootTarget *string
		if err := tx.QueryRow(ctx, `select body, target from messages where id = $1`, root).
			Scan(&parentBody, &rootTarget); err != nil {
			return model.MessageEventPayload{}, fmt.Errorf("read the message %s answers: %w", id, err)
		}
		payload.ReplyBody = text.HeadRunes(parentBody, messageReplyPreviewRunes)
		if rootTarget != nil {
			payload.ThreadTarget = *rootTarget
		}
	}
	logins, err := events.ThreadLogins(ctx, tx, root)
	if err != nil {
		return model.MessageEventPayload{}, err
	}
	payload.ThreadLogins = logins
	return payload, nil
}

func transitionAsk(ctx context.Context, tx pgx.Tx, id string, planned delivery) (eventPayload, error) {
	var project, slug, name, scope *string
	var primary *bool
	ask, err := asks.Scan(tx.QueryRow(ctx, `
		select `+asks.Columns+`, aa.project_key, aa.slug, aa.name, aa.is_primary, `+refs.AskScopeColumn("a", "sp")+`::text
		from asks a
		left join artifacts aa on aa.id = `+store.CastableUUID(`a.anchor->>'artifact_id'`)+`
		`+refs.AskScopeJoin("a", "sp")+`
		where a.id = $1
	`, id), &project, &slug, &name, &primary, &scope)
	if err != nil {
		return nil, fmt.Errorf("read ask %s: %w", id, err)
	}
	scopeArtifactID := ""
	if scope != nil {
		scopeArtifactID = *scope
	}
	if ask.State != "open" {
		return nil, fmt.Errorf("ask %s is %s, and a delivery answers or declines an open ask", id, ask.State)
	}
	if project != nil {
		ask.AnchorArtifact = &model.AskAnchorArtifact{Project: *project, Slug: *slug, Name: *name, Primary: *primary}
	}
	opened, err := events.OpenedEventIDs(ctx, tx, []string{id})
	if err != nil {
		return nil, fmt.Errorf("read the opening event of ask %s: %w", id, err)
	}
	if openedID, held := opened[id]; held {
		ask.OpenedEventID = &openedID
	}
	settle := func(change asks.Change) error {
		change.Who, change.At, change.Event = seedAuthor, planned.at, planned.id
		settled, err := asks.SettleAtOnce(ctx, tx, id, change)
		if err != nil {
			return err
		}
		ask.State, ask.Answer, ask.Resolution = settled.State, settled.Answer, settled.Resolution
		return nil
	}
	switch planned.eventType {
	case "ask.answered":
		if err := settle(asks.Answered(seedAskAnswer(ask.Options, planned.words, planned.at))); err != nil {
			return nil, fmt.Errorf("answer ask %s: %w", id, err)
		}
		if err := indexAskParts(ctx, tx, ask.Wire(), refs.AskPartsAt(ask.Wire())); err != nil {
			return nil, err
		}
		payload := model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask.Wire(), model.ReferenceChanges{}, scopeArtifactID)}
		if payload.ThreadLogins, err = events.ThreadLogins(ctx, tx, id); err != nil {
			return nil, err
		}
		return planned.payloadResult(json.Marshal(&payload))
	case "ask.resolved":
		if err := settle(asks.Resolved(asks.Resolution(model.AskResolutionDeclined, planned.words, seedAuthor, planned.at))); err != nil {
			return nil, fmt.Errorf("decline ask %s: %w", id, err)
		}
		if err := indexAskParts(ctx, tx, ask.Wire(), planned.at); err != nil {
			return nil, err
		}
		payload := model.NewAskEventPayload(ask.Wire(), model.ReferenceChanges{}, scopeArtifactID)
		if payload.ThreadLogins, err = events.ThreadLogins(ctx, tx, id); err != nil {
			return nil, err
		}
		return planned.payloadResult(json.Marshal(&payload))
	}
	return nil, fmt.Errorf("delivery %d of ask %s has type %s, which closes no ask", planned.id, id, planned.eventType)
}
