package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// onePixelPNG is the picture each file of a copy uploads, base64: the ONE_PIXEL_PNG of
// packages/dispatch/e2e/one-pixel-png.ts, the bytes e2e/scale-seed.ts uploads for a copy's files.
const onePixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// writeShapeIssueEvents writes the one event an issue's create through the API appends,
// `issue.created`, for each issue of the shape but its subject issues whose documents the
// document service writes (A, the INFRA-1196-shaped issue and the copies): the event every other
// issue holds of its own. A create appends no event for the spec it writes with the issue
// (api/issue_create.go, which appends issue.created alone; textversions/rules.go: "issue.created
// starts the first [version], with version 1 of the primary document, which ... never gets an
// event of its own", and "A primary document never gets artifact.created").
//
// Each payload is the issue as its create left it (createdPayload), built as the status moves'
// are (statusMovePayloads, over model.NewIssueEventPayload): its row, in triage and open, as every
// issue is when it is created, last written at its creation, with its parent chain as ancestors,
// no reference change, and `changed` naming each field it holds a value in, in the order api's
// issueChangedFields names them. The events take the ids from 1, in the plan's order, each the
// first seq of its issue, dated at the issue, and are published. They come before every event
// the document service appends, so the events sequence is set past them before that service
// writes. Each batch encodes its own events, so no more than one batch of them is held at once.
//
// A live subject issue's create writes its spec through the document service in one transaction
// with its issue.created, as api's createIssueFrom writes a spec with the issue, so that event is
// appended there, through the server's broker, at that transaction's now(), the time the spec's
// version 1 holds, naming the spec as the issue's primary document (createLiveDocument). The step
// builds its payload here beside every other issue's and keeps it for that create (liveCreated),
// the five payloads alone, so the read of every issue's row is made once and not held past it.
//
// The issues' counters are left to the event counters step (settleShapeEventCounters), which
// runs after every writer. No writer before it reads the counter of an issue holding one of these
// events: the broker, whose appends read the owner's counter, appends only to the subject issues,
// which hold none, a live subject issue's create first, so its issue.created takes seq 1 and the
// document service's appends follow it, and the question answers, the asks and the day's events
// number their seqs from the events themselves (answerQuestion, issueSeqs). Bringing the counters
// here wrote every issue row once more for nothing the rows keep, and each row's new version
// writes every lexeme of its title and spec into issues_search again, a GIN index with no pending
// list, whose cost per row grows with the index: at a fifth of production that update took 684 ms
// of the step's 1,023 ms, against 57 ms for the read of the issues (statusMovePayloads), and the
// step's time grew faster than the issues did.
func (r *seedRun) writeShapeIssueEvents(ctx context.Context) error {
	payloads, err := r.statusMovePayloads(ctx)
	if err != nil {
		return err
	}
	created := make([]int, 0, len(r.plan.issues))
	r.liveCreated = map[string]model.IssueEventPayload{}
	for index, issue := range r.plan.issues {
		payload, ok := payloads[issue.Key]
		if !ok {
			return fmt.Errorf("issue %s has no row to build its issue.created from", issue.Key)
		}
		if isLiveSubjectIssue(index) {
			r.liveCreated[issue.Key] = createdPayload(payload, issue.CreatedAt)
			continue
		}
		created = append(created, index)
	}
	if err := r.inBatches(ctx, "issue events", len(created), 10*batchRows, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		rows := make([][]any, 0, to-from)
		for position := from; position < to; position++ {
			issue := r.plan.issues[created[position]]
			encoded, err := json.Marshal(createdPayload(payloads[issue.Key], issue.CreatedAt).WithOwnerLastSeq(1))
			if err != nil {
				return fmt.Errorf("encode the issue.created of %s: %w", issue.Key, err)
			}
			rows = append(rows, []any{
				int64(position + 1), issue.Key, nil, nil, 1, "issue.created", seedActor, string(encoded),
				false, issue.CreatedAt, issue.CreatedAt,
			})
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, eventColumns, pgx.CopyFromRows(rows))
		return err
	}); err != nil {
		return err
	}
	return r.setEventsSequencePastNewest(ctx)
}

// createdPayload is payload, an issue as its row holds it (statusMovePayloads), as the issue's
// create left it: in triage and open, as every issue is when it is created, last written at at,
// its creation, and with `changed` naming each field it holds a value in (createdFields).
func createdPayload(payload model.IssueEventPayload, at time.Time) model.IssueEventPayload {
	payload.Status = model.IssueStatusTriage
	payload.ClosedAt = nil
	payload.UpdatedAt = at
	payload.Changed = createdFields(payload.Issue)
	return payload
}

// createdFields is the `changed` list of a new issue's issue.created: each field issue holds a
// value in, measured from an issue with none, in the order api's issueChangedFields names them.
// A seeded issue holds a title, a status, a rank and a priority, a parent where it has one and the
// repository it resolves to; it holds no assignee, label, route, due date, component, priority it
// advances, blocker or external link.
func createdFields(issue model.Issue) []string {
	changed := []string{"title", "status", "rank"}
	if issue.Priority != nil {
		changed = append(changed, "priority")
	}
	if issue.Parent != nil {
		changed = append(changed, "parent")
	}
	if issue.Repo != nil || issue.ResolvedRepo != nil {
		changed = append(changed, "repo")
	}
	return changed
}

// writeShapeDocuments writes, through the document service, every document of the subject
// issues beside A's spec (shapePlan.liveDocuments): the INFRA-1196-shaped issue's spec,
// Verification document, plan and decisions.md, and every document of each copy, a document of
// no block written with empty markdown. Each is written as writeLiveSpec writes A's spec, so it
// carries its stored state in doc_updates and its blocks read back through the service, as
// production's do (`include=blocks`).
//
// The INFRA-1196-shaped spec goes first, on its own (writeLiveDocuments), since each check of its
// Verification document points at requirements of it, and a pointer is refused at a block the
// block index does not hold yet (docs' refuseBlockPointers, refs.BlockTargets); its question
// blocks become its asks in that pass. The rest follow in a second pass. Each spec among them is
// written in its issue's create, which appends the issue's issue.created (createLiveDocument), so
// once both passes have run every live subject issue holds its own, and a payload still kept
// (liveCreated) is an issue whose create no spec wrote, which is refused, naming the issue.
func (r *seedRun) writeShapeDocuments(ctx context.Context, shape *shapePlan) error {
	if err := r.writeLiveDocuments(ctx, shape.liveDocuments[:1]); err != nil {
		return err
	}
	spec := r.plan.documents[shape.largestSpec]
	if err := r.checkBlockAsks(ctx, spec.ID, r.plan.issues[spec.Issue].Key, len(shape.questions)); err != nil {
		return err
	}
	if err := r.writeLiveDocuments(ctx, shape.liveDocuments[1:]); err != nil {
		return err
	}
	if len(r.liveCreated) > 0 {
		return fmt.Errorf("issues %v hold no spec the document service wrote, so no create appended their issue.created", slices.Sorted(maps.Keys(r.liveCreated)))
	}
	return nil
}

// writeLiveDocuments writes each of the documents indexes names through the document service
// (writeLiveSpec), each in a transaction of its own; the service then settles each that owes a
// settlement, and the block index tick drains what that leaves owed, a document above the
// service's own bound of blocks (api's deferBlockIndexBlocks) whole.
func (r *seedRun) writeLiveDocuments(ctx context.Context, indexes []int) error {
	ids := make([]string, 0, len(indexes))
	blocks := 0
	started := time.Now()
	for position, index := range indexes {
		document := r.plan.documents[index]
		if err := r.writeLiveSpec(ctx, index); err != nil {
			return fmt.Errorf("document %s: %w", document.RefKey, err)
		}
		ids = append(ids, document.ID)
		blocks += document.LiveSpec.Blocks
		r.progress("documents through the document service", position+1, len(indexes), started)
	}
	fmt.Fprintf(r.out, "  documents through the document service %d, %d blocks, in %s\n",
		len(ids), blocks, time.Since(started).Round(time.Millisecond))
	bound := settleBound(blocks)
	if err := r.settleShapeDocuments(ctx, bound, ids...); err != nil {
		return err
	}
	return r.drainBlockIndex(ctx, bound)
}

// answerShapeQuestions answers each question-block ask of the INFRA-1196-shaped spec, as the
// answer route answers a block ask (answerQuestion), in the order of its question blocks, then
// has the document service settle the spec again, since each answer armed a settlement of it
// (KeepAskBlockInStep), and drains the block index again. The questions are among the issue's
// answered asks (#4259's issue-page-t-scale.ts: `ownAsks = LARGEST_SHAPE.asks -
// LARGEST_SHAPE.questions`, its questions answered), so none of them is left open.
func (r *seedRun) answerShapeQuestions(ctx context.Context, shape *shapePlan) error {
	if len(shape.questions) == 0 {
		return nil
	}
	spec := r.plan.documents[shape.largestSpec]
	key := r.plan.issues[spec.Issue].Key
	rows, err := r.database.Pool.Query(ctx, `
		select block_id, id::text from asks where block_artifact_id = $1::uuid and block_id is not null
	`, spec.ID)
	if err != nil {
		return fmt.Errorf("read the question-block asks of %s's spec: %w", key, err)
	}
	askOf := map[string]string{}
	var block, id string
	if _, err := pgx.ForEachRow(rows, []any{&block, &id}, func() error {
		askOf[block] = id
		return nil
	}); err != nil {
		return fmt.Errorf("read the question-block asks of %s's spec: %w", key, err)
	}
	for index, question := range shape.questions {
		askID, held := askOf[question]
		if !held {
			return fmt.Errorf("question block %s of %s's spec holds no ask", question, key)
		}
		at := shapeEnd.Add(-time.Duration(len(shape.questions)-index) * time.Minute)
		if err := r.answerQuestion(ctx, key, askID, at); err != nil {
			return fmt.Errorf("answer the ask of question block %s of %s: %w", question, key, err)
		}
	}
	bound := settleBound(spec.LiveSpec.Blocks)
	if err := r.settleShapeDocuments(ctx, bound, spec.ID); err != nil {
		return err
	}
	return r.drainBlockIndex(ctx, bound)
}

// shapeQuestionAnswer is the answer the seed gives a question block of the INFRA-1196-shaped spec,
// which offers no option: one line, so the line feeds the answer route writes a block ask's text
// with (pmdoc.LineFeeds) leave it as it is.
const shapeQuestionAnswer = "Settle it this way: the ledger keeps the clock."

// answerQuestion answers the open block ask askID of issue key for bob, at at, with its first
// option or, for a question that offers none, words of the seed's own (shapeQuestionAnswer), as
// the answer route answers a block ask (api's recordAnswer, answerTransition and
// closeAskTx), with the exported parts of that path, since the route itself is unexported in api,
// in a transaction joined to the document service, which SettleCopiesOf and KeepAskBlockInStep
// refuse to run outside, and in the route's order:
//
// the ask read under its owner's lock; docs.Service.SettleCopiesOf, which marks owed each other
// document of the issue showing a copy of the ask; docs.Service.KeepAskBlockInStep with the ask
// answered, which writes the answered state onto its block and arms the document's settlement;
// the one writer of an ask's answer state, Ledger.PlanSettle with asks.Answered, queued on the
// ledger, its facts on the ask's node held for the ask's event. Once the ledger's writes have
// landed, in the same transaction (Ledger.CommitReading): the ask's parts indexed again at the
// answer's time (indexAskParts, refs.AskPartsAt), since the answer is a part of the ask, its
// `ask.answered` event as write_deliveries.go's transitionAsk builds one, and the held facts
// caused by that event (graphstore.Caused, as closeAskTx queues them under its event).
//
// The event takes the next id and the issue's next seq, and the issue's counter and the events
// sequence move with it, as an append moves them, so the settlement the answer armed appends its
// own events past it.
func (r *seedRun) answerQuestion(ctx context.Context, key, askID string, at time.Time) error {
	actor, err := r.actorJSON(shapeOtherActor)
	if err != nil {
		return err
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	documentCtx, ledger := r.documents.Join(ctx, tx)
	defer ledger.Discard()
	if err := store.LockOwners(ctx, tx, store.IssueOwner(key)); err != nil {
		return fmt.Errorf("lock the issue: %w", err)
	}
	ask, err := docs.ScanAsk(tx.QueryRow(ctx, `select `+docs.AskColumns+` from asks a where a.id = $1`, askID))
	if err != nil {
		return fmt.Errorf("read the ask: %w", err)
	}
	if ask.State != asks.StateOpen || ask.BlockID == nil {
		return fmt.Errorf("ask %s is %s, and the seed answers an open block ask", askID, ask.State)
	}
	selected := []string{}
	var words *string
	if len(ask.Options) > 0 {
		selected = []string{ask.Options[0].Label}
	} else {
		given := shapeQuestionAnswer
		words = &given
	}
	answer := model.AskAnswer{User: shapeOtherLogin, Selected: selected, Text: words, At: at}
	if err := r.documents.SettleCopiesOf(documentCtx, ask); err != nil {
		return fmt.Errorf("settle the ask's copies: %w", err)
	}
	answered := ask
	answered.State, answered.Answer = asks.StateAnswered, &answer
	if err := r.documents.KeepAskBlockInStep(documentCtx, answered, shapeOtherActor); err != nil {
		return fmt.Errorf("write the answer onto the ask's block: %w", err)
	}
	var held graphstore.Uncaused
	change := asks.Answered(answer)
	change.Who, change.At, change.Held = shapeOtherActor, at, &held
	settled, err := ledger.PlanSettle(documentCtx, ask.ID, change)
	if err != nil {
		return fmt.Errorf("plan the answer: %w", err)
	}
	if err := ledger.Queue(settled.Queue); err != nil {
		return fmt.Errorf("queue the answer: %w", err)
	}
	ask.State, ask.Answer, ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
	return ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := indexAskParts(ctx, tx, ask, refs.AskPartsAt(ask)); err != nil {
			return err
		}
		opened, err := events.OpenedEventIDs(ctx, tx, []string{ask.ID})
		if err != nil {
			return fmt.Errorf("read the ask's opening event: %w", err)
		}
		if openedID, held := opened[ask.ID]; held {
			ask.OpenedEventID = &openedID
		}
		payload := model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, refs.AskScopeOf(ask, ""))}
		if payload.ThreadLogins, err = events.ThreadLogins(ctx, tx, ask.ID); err != nil {
			return err
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode the ask.answered event: %w", err)
		}
		var id int64
		var seq int
		if err := tx.QueryRow(ctx, `
			select (select coalesce(max(id), 0) + 1 from events),
			       (select coalesce(max(seq), 0) + 1 from events where issue_key = $1)
		`, key).Scan(&id, &seq); err != nil {
			return fmt.Errorf("number the ask.answered event: %w", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, eventColumns, pgx.CopyFromRows([][]any{{
			id, key, nil, nil, seq, "ask.answered", actor, string(encoded), false, at, at,
		}})); err != nil {
			return fmt.Errorf("write the ask.answered event: %w", err)
		}
		if _, err := tx.Exec(ctx, `update issues set last_seq = $2 where key = $1`, key, seq); err != nil {
			return fmt.Errorf("move the issue's counter past the ask.answered event: %w", err)
		}
		if _, err := tx.Exec(ctx, `select setval('events_id_seq', greatest($1, (select last_value from events_id_seq)), true)`, id); err != nil {
			return fmt.Errorf("move the events sequence past the ask.answered event: %w", err)
		}
		return graphstore.Caused(ctx, tx, held, id)
	})
}

// writeShapeFiles writes each copy's files, uploads of one image of one pixel, as the upload route
// stores a new image with no file store configured, which keeps a file's bytes in its version's
// row (cmd/dispatch's DISPATCH_FILE_STORE_BUCKET unset; api's queueFileVersion): the artifact's
// node, in its project, then its row of kind `image`, naming that node (node_kind and node_address)
// as the upload's row does, then its one version holding the bytes, their type, size and SHA-256
// and its uploader as its one author. The seed appends no event for an upload, as it appends none
// for a document, so what the node write states carries the sentinel. A --counts seed refuses a
// database its build's migrations have not reached, so the schema carries the marker.
func (r *seedRun) writeShapeFiles(ctx context.Context, shape *shapePlan) error {
	if len(shape.files) == 0 {
		return nil
	}
	content, err := base64.StdEncoding.DecodeString(onePixelPNG)
	if err != nil {
		return fmt.Errorf("decode the image the files upload: %w", err)
	}
	sha := files.SHA256(content)
	uploader := shapeReaderActor
	uploaderJSON, err := r.actorJSON(uploader)
	if err != nil {
		return err
	}
	authors, err := json.Marshal([]model.Actor{uploader})
	if err != nil {
		return fmt.Errorf("encode the files' author: %w", err)
	}
	return r.inBatches(ctx, "files", len(shape.files), batchDocuments, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		nodes := make([]graphstore.Node, 0, to-from)
		for _, file := range shape.files[from:to] {
			issue := r.plan.issues[file.Issue]
			project := r.plan.projects[issue.Project].Key
			nodes = append(nodes, graphstore.ArtifactNode(graphstore.ArtifactRefKey(issue.Key, project, "", file.Slug), project, "", uploader, file.CreatedAt))
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return fmt.Errorf("the files' nodes: %w", err)
		}
		for position, file := range shape.files[from:to] {
			issue := r.plan.issues[file.Issue]
			if _, err := tx.Exec(ctx, `
				insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq,
				                       node_kind, node_address)
				values ($1, $2, $3, $4, $5, 'image', false, $6::jsonb, $7, 0, $8, $9)
			`, file.ID, issue.Key, r.plan.projects[issue.Project].Key, file.Slug, file.Name, uploaderJSON, file.CreatedAt,
				nodes[position].Kind, nodes[position].ID); err != nil {
				return fmt.Errorf("file %s: %w", file.Name, err)
			}
			if _, err := tx.Exec(ctx, `
				insert into artifact_versions (id, artifact_id, number, content, mime, size, sha256, authors, named, created_at)
				values ($1, $2, 1, $3, 'image/png', $4, $5, $6::jsonb, false, $7)
			`, uuidFor("shape file version", from+position), file.ID, content, len(content), sha, string(authors), file.CreatedAt); err != nil {
				return fmt.Errorf("the version of file %s: %w", file.Name, err)
			}
		}
		return nil
	})
}

// writeShapeDayEvents writes the day's events: day_events events dated evenly over shapeEventsDay,
// the last whole UTC day of seedSpan, in the order of their times, with ids past every other
// event, written after every step that writes an event. They take the types and the payloads of
// the default data set's filler log in turn (eventTurns), and none of its dates. Each is owned by
// one of the shape's issues or by the issue of one of its asks, every other event in turn, each
// taking its owner's next seq, and its actor is a session of the roster, round-robin, which no
// other event of the shape has: so the day's events are exactly the events in shapeEventsDay whose
// actor is a roster session, and they are the day_events newest ids.
func (r *seedRun) writeShapeDayEvents(ctx context.Context, shape *shapePlan) error {
	total := shape.counts.DayEvents
	if total == 0 {
		return nil
	}
	lastID, err := r.newestEventID(ctx)
	if err != nil {
		return err
	}
	seqs, err := r.issueSeqs(ctx)
	if err != nil {
		return err
	}
	roster := r.plan.sessions
	day := (24 * time.Hour).Microseconds()
	return r.inBatches(ctx, "day's events", total, 10*batchRows, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		rows := make([][]any, 0, to-from)
		for position := from; position < to; position++ {
			issue := position / 2 % len(r.plan.issues)
			if position%2 == 1 && len(r.plan.asks) > 0 {
				issue = r.plan.asks[position/2%len(r.plan.asks)].Issue
			}
			key := r.plan.issues[issue].Key
			seqs[key]++
			at := shapeEventsDayStart.Add(time.Duration(int64(position)*day/int64(total)) * time.Microsecond)
			rows = append(rows, []any{
				lastID + int64(position) + 1, key, nil, nil, seqs[key],
				eventTurns[position%len(eventTurns)].eventType, sessionActor(roster[position%len(roster)]),
				`{"seeded":true}`, false, at, at,
			})
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, eventColumns, pgx.CopyFromRows(rows))
		return err
	})
}
