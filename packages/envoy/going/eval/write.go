package eval

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// listenPurpose is the listener pool WriteSeed's document service dials its dedicated connections
// from (docs.Deps.Dedicated, store.Dedicated). Each connection is hijacked as soon as it is opened,
// so the pool holds none between dials, and one bounds only the dials in flight, as cmd/dispatch's
// listener pool argues of its own.
var listenPurpose = store.Purpose{Name: "eval seed listener", Size: 1}

// WriteSeed writes the seed into a migrated Dispatch database, in one transaction, as the rows a
// Dispatch that lived through the seed's history would hold: every time the seed fixes (an issue's
// creation and close, a claim, an ask, its answer, a comment, a message) is the row's own, which
// no route can set. The writes follow cmd/dispatch-seed's: each document, ask, comment and message
// is indexed with the server's own indexers in the same transaction, each ask has its opening
// event, and each owner's event counter and each project's next issue number are settled, so a
// server started on the database reads every item at once and rewrites none of them. Each
// document also holds its live state, the first update the create routes seed a document with
// (docs.Service.SeedText), which is what a read of the document's text reads.
//
// The ids of the seed's asks, comments and messages are uuids made from the seed's own (ItemID).
// The sessions are no rows of Dispatch: Envoy holds them, so a caller hands Seed.Sessions to the
// Envoy its server reads.
//
// It answers false and writes nothing when the database already holds the seed's projects, which
// is a database this function seeded before, since its one transaction writes all of the seed or
// none of it. A database holding any other project is refused.
func WriteSeed(ctx context.Context, database *store.Store, seed *Seed) (bool, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	seeded, err := holdsTheSeed(ctx, tx, seed)
	if err != nil || seeded {
		return false, err
	}
	w := &seedWriter{tx: tx, seed: seed, sessions: map[string]string{}}
	for _, session := range seed.Sessions {
		w.sessions[session.ID] = session.Title
	}
	steps := []struct {
		name  string
		write func(context.Context) error
	}{
		{"people and projects", w.writePeopleAndProjects},
		{"issues", w.writeIssues},
		{"links", w.writeLinks},
		{"documents and files", w.writeArtifacts},
		{"issue and document events", w.writeItemEvents},
		{"asks", w.writeEvalAsks},
		{"comments", w.writeComments},
		{"messages", w.writeMessages},
		{"events", w.writeEvents},
		{"counters", w.settleCounters},
	}
	for _, step := range steps {
		if err := step.write(ctx); err != nil {
			return false, fmt.Errorf("eval: write the seed's %s: %w", step.name, err)
		}
	}
	// The transaction is the document service's, as a create route's is (docs.Service.Join), so
	// each document's first update is written with the rows and the service credits it once the
	// ledger commits the transaction. The service dials its room sync sender from a listener pool
	// of the seed's own (listenPurpose), closed once the service has shut down.
	listen := store.NewPurposePool(database.Pool, listenPurpose)
	defer listen.Close()
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker(),
		Dedicated: func(ctx context.Context, applicationName string) (*pgx.Conn, error) {
			return store.Dedicated(ctx, database.Pool, listen, applicationName)
		}})
	defer func() { _ = service.Shutdown(context.WithoutCancel(ctx)) }()
	documentCtx, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	for _, document := range w.documents {
		if _, err := service.SeedText(documentCtx, document.id, document.markdown, w.actor(w.creator())); err != nil {
			return false, fmt.Errorf("eval: seed the text of document %s: %w", document.id, err)
		}
	}
	if err := ledger.Commit(documentCtx); err != nil {
		return false, fmt.Errorf("eval: commit the seed: %w", err)
	}
	return true, nil
}

// ItemID is the uuid Dispatch stores the seed's item of kind ("ask", "comment", "message" or
// "artifact") and seed id under: the first sixteen bytes of a sha256 of the two, stamped as a
// version 4 uuid, so a reader of the seeded store finds an item a task names by its seed id alone.
func ItemID(kind, id string) string {
	sum := sha256.Sum256([]byte("going-eval/" + kind + "/" + id))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	encoded := hex.EncodeToString(sum[:16])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

// artifactID is the uuid of the document or file of owner (an issue's or a project's key) and
// slug, and of an issue's spec under the slug "spec".
func artifactID(owner, slug string) string {
	return ItemID("artifact", owner+"/"+slug)
}

// RefuseOtherProjects refuses a database that holds any project the seed does not, before anything
// is written to it, the migration included: a --database-url that names another database by
// mistake is refused as it was found, as cmd/dispatch-seed refuses one. A database with no projects
// table yet holds no project, and one holding the seed's projects alone passes.
func RefuseOtherProjects(ctx context.Context, database *store.Store, seed *Seed) error {
	var present bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('projects') is not null`).Scan(&present); err != nil {
		return fmt.Errorf("eval: look for the projects table: %w", err)
	}
	if !present {
		return nil
	}
	_, err := holdsTheSeed(ctx, database.Pool, seed)
	return err
}

// holdsTheSeed reports whether the database already holds every project of the seed, and refuses a
// database holding any project the seed does not.
func holdsTheSeed(ctx context.Context, q store.Queryer, seed *Seed) (bool, error) {
	rows, err := q.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return false, fmt.Errorf("eval: read the database's projects: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("eval: read the database's projects: %w", err)
	}
	if len(held) == 0 {
		return false, nil
	}
	wanted := make([]string, len(seed.Projects))
	for i, project := range seed.Projects {
		wanted[i] = project.Key
	}
	slices.Sort(wanted)
	if !slices.Equal(held, wanted) {
		return false, fmt.Errorf("eval: the database holds the projects %s, not the seed's %s: seed an empty database",
			strings.Join(held, ", "), strings.Join(wanted, ", "))
	}
	return true, nil
}

// seedWriter is one run of WriteSeed: its transaction, the seed, which of the seed's names are
// sessions, each with its title, each event the writers queued (queueEvent), which writeEvents
// numbers and writes, and each document written, whose live state WriteSeed seeds once every row
// is written.
type seedWriter struct {
	tx        pgx.Tx
	seed      *Seed
	sessions  map[string]string
	events    []seedEvent
	documents []seededDocument
}

// seedEvent is one event a writer queued: its owner, its type, its actor and payload as JSON, and
// when it happened.
type seedEvent struct {
	where          owner
	kind           string
	actor, payload string
	at             time.Time
}

// seededDocument is a document WriteSeed wrote: its id and the seed's markdown of it.
type seededDocument struct {
	id, markdown string
}

// actor is the stored actor of one of the seed's names: a session's, or a person's.
func (w *seedWriter) actor(name string) model.Actor {
	if _, session := w.sessions[name]; session {
		return model.Actor{Kind: "session", ID: name}
	}
	return model.Actor{Kind: "user", ID: name}
}

// actorJSON is actor's JSON, as a jsonb column holds it.
func (w *seedWriter) actorJSON(name string) (string, error) {
	encoded, err := json.Marshal(w.actor(name))
	return string(encoded), err
}

// holderJSON is the JSON of session's actor as a claim it holds stores it, in the issue's row and
// in its issue.claimed event. The claim route stores the request's actor whole (claimIssue), whose
// origin carries the title the session runs under, so a read of a real claim names its holder by
// title. The seed knows no host or folder of a session, only its title on the roster, so the
// origin holds that title alone, and a session with no title stamps no origin.
func (w *seedWriter) holderJSON(session string) (string, error) {
	holder := w.actor(session)
	if title := w.sessions[session]; title != "" {
		holder.Origin = &model.ActorOrigin{SessionTitle: title}
	}
	encoded, err := json.Marshal(holder)
	return string(encoded), err
}

// creator is the person every seeded row with no author of its own is made by: the seed's first
// person, who is also each project's default assignee.
func (w *seedWriter) creator() string {
	return w.seed.People[0].Login
}

// writePeopleAndProjects writes the seed's people as people who have signed in, which every
// assignee and default assignee must be, and its projects.
func (w *seedWriter) writePeopleAndProjects(ctx context.Context) error {
	if len(w.seed.People) == 0 {
		return errors.New("the seed holds no person to make its rows")
	}
	for _, person := range w.seed.People {
		if _, err := w.tx.Exec(ctx, `insert into people (email, signed_in_at) values ($1, $2) on conflict (email) do nothing`,
			person.Login, w.seed.Now); err != nil {
			return fmt.Errorf("person %s: %w", person.Login, err)
		}
	}
	for _, project := range w.seed.Projects {
		if _, err := w.tx.Exec(ctx, `
			insert into projects (key, name, default_assignee, next_number, created_at, last_seq)
			values ($1, $2, $3, 1, $4, 0)
		`, project.Key, project.Name, w.creator(), w.earliest()); err != nil {
			return fmt.Errorf("project %s: %w", project.Key, err)
		}
	}
	return nil
}

// earliest is the time of the seed's first issue, which its projects are dated at.
func (w *seedWriter) earliest() time.Time {
	first := w.seed.Now
	for _, issue := range w.seed.Issues {
		if issue.CreatedAt.Before(first) {
			first = issue.CreatedAt
		}
	}
	return first
}

// writeIssues writes every issue with its spec document, parents before children, so each row's
// parent is there when it lands. The board ranks them in the seed's order. A spec's version is
// written with the other documents (writeArtifacts).
func (w *seedWriter) writeIssues(ctx context.Context) error {
	written := map[string]bool{}
	ranked := ""
	creator, err := w.actorJSON(w.creator())
	if err != nil {
		return err
	}
	for len(written) < len(w.seed.Issues) {
		progressed := false
		for _, issue := range w.seed.Issues {
			if written[issue.Key] || (issue.Parent != "" && !written[issue.Parent]) {
				continue
			}
			project, number, err := issueNumber(issue.Key)
			if err != nil {
				return err
			}
			ranked = rank.Between(ranked, "")
			var priority *int16
			if issue.Priority != nil {
				value := int16(*issue.Priority)
				priority = &value
			}
			var claimedBy *string
			var claimedAt *time.Time
			if issue.Claim != nil {
				holder, err := w.holderJSON(issue.Claim.Session)
				if err != nil {
					return err
				}
				claimedBy, claimedAt = &holder, &issue.Claim.At
			}
			updated := issue.CreatedAt
			if issue.ClosedAt != nil {
				updated = *issue.ClosedAt
			}
			if claimedAt != nil && claimedAt.After(updated) {
				updated = *claimedAt
			}
			labels := issue.Labels
			if labels == nil {
				labels = []string{}
			}
			if _, err := w.tx.Exec(ctx, `
				insert into issues (key, project_key, number, title, status, labels, parent_key, route, created_by,
				                    created_at, updated_at, closed_at, rank, priority, assignee, claimed_by, claimed_at)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11, $12, $13, $14, $15, $16::jsonb, $17)
			`, issue.Key, project, number, issue.Title, issue.Status, labels, nullable(issue.Parent),
				nullable(sessionRoute(issue.Route)), creator, issue.CreatedAt, updated, issue.ClosedAt, ranked,
				priority, nullable(issue.Assignee), claimedBy, claimedAt); err != nil {
				return fmt.Errorf("issue %s: %w", issue.Key, err)
			}
			for _, holder := range issue.RoleHolders {
				if _, err := w.tx.Exec(ctx, `
					insert into issue_role_holders (issue_key, role, session, recorded_at) values ($1, $2, $3, $4)
				`, issue.Key, holder.Role, holder.Session, issue.CreatedAt); err != nil {
					return fmt.Errorf("the %s of issue %s: %w", holder.Role, issue.Key, err)
				}
			}
			// Every issue holds its spec document, as the create route makes it. Its version, empty
			// where the seed gives the spec no text, is written with the other documents.
			if _, err := w.tx.Exec(ctx, `
				insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
				values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4::jsonb, $5, 0)
			`, artifactID(issue.Key, "spec"), issue.Key, project, creator, issue.CreatedAt); err != nil {
				return fmt.Errorf("the spec of issue %s: %w", issue.Key, err)
			}
			written[issue.Key] = true
			progressed = true
		}
		if !progressed {
			return errors.New("the seed's parents form a cycle")
		}
	}
	return nil
}

// issueNumber is the project and the number of an issue key.
func issueNumber(key string) (string, int, error) {
	project, number, found := strings.Cut(key, "-")
	var value int
	if _, err := fmt.Sscanf(number, "%d", &value); !found || err != nil || value <= 0 {
		return "", 0, fmt.Errorf("issue key %q is no project key and number", key)
	}
	return project, value, nil
}

// sessionRoute is the stored route to a session, "" for none.
func sessionRoute(session string) string {
	if session == "" {
		return ""
	}
	return "session:" + session
}

// nullable is value, or nil for "".
func nullable(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// writeLinks writes each link between two issues: a blocks link as the blocker in the blocked
// issue's blocked_by, and a relates link, which Dispatch has no field for, as a comment on the one
// issue by the seed's first person that links the other, which the graph holds as a mention.
func (w *seedWriter) writeLinks(ctx context.Context) error {
	for _, link := range w.seed.Links {
		from, _ := w.seed.Issue(link.From)
		to, _ := w.seed.Issue(link.To)
		at := from.CreatedAt
		if to.CreatedAt.After(at) {
			at = to.CreatedAt
		}
		switch link.Kind {
		case LinkBlocks:
			if _, err := w.tx.Exec(ctx, `
				insert into issue_links (issue_key, kind, target_key, created_at) values ($1, 'blocked_by', $2, $3)
			`, link.To, link.From, at); err != nil {
				return fmt.Errorf("%s blocking %s: %w", link.From, link.To, err)
			}
		case LinkRelates:
			comment := relatesComment(link)
			comment.Author, comment.CreatedAt = w.creator(), at
			if err := w.writeComment(ctx, comment); err != nil {
				return fmt.Errorf("%s relating to %s: %w", link.From, link.To, err)
			}
		default:
			return fmt.Errorf("a link of kind %q", link.Kind)
		}
	}
	return nil
}

// relatesComment is the comment a relates link is written as, without its author and time: on the
// one issue, linking the other.
func relatesComment(link Link) Comment {
	return Comment{ID: "relates-" + link.From + "-" + link.To, Owner: link.From, Body: fmt.Sprintf("Related to dispatch://%s.", link.To)}
}

// owner is where an item of the seed lives: its issue, or the project document a reference
// `<project>/artifact/<slug>` names.
type owner struct {
	issue    *string
	artifact *string
}

// ownerOf reads an item's owner from the seed's reference to it.
func ownerOf(reference string) owner {
	if project, slug, found := strings.Cut(reference, "/artifact/"); found {
		id := artifactID(project, slug)
		return owner{artifact: &id}
	}
	return owner{issue: &reference}
}

// writeArtifacts writes each issue's spec and each document and file of an issue or a project,
// every one at one version dated at its creation. A spec the seed gives no text is version 1 of an
// empty document, as the create route writes the spec of an issue created with none, so a route
// that reads a spec's latest version (a reopen's, docs.Service.FollowClosedIssueVersions) finds it.
func (w *seedWriter) writeArtifacts(ctx context.Context) error {
	creator, err := w.actorJSON(w.creator())
	if err != nil {
		return err
	}
	for _, issue := range w.seed.Issues {
		if err := w.writeDocumentVersion(ctx, artifactID(issue.Key, "spec"), issue.Spec, issue.CreatedAt, true); err != nil {
			return fmt.Errorf("the spec of issue %s: %w", issue.Key, err)
		}
	}
	for _, artifact := range w.seed.Artifacts {
		id := artifactID(artifact.Owner, artifact.Slug)
		var issueKey *string
		project := artifact.Owner
		if key, _, err := issueNumber(artifact.Owner); err == nil {
			issueKey, project = &artifact.Owner, key
		}
		kind := "doc"
		if artifact.Kind == ArtifactFile {
			kind = "file"
		}
		if _, err := w.tx.Exec(ctx, `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
			values ($1, $2, $3, $4, $5, $6, false, $7::jsonb, $8, 0)
		`, id, issueKey, project, artifact.Slug, artifact.Name, kind, creator, artifact.CreatedAt); err != nil {
			return fmt.Errorf("%s/%s: %w", artifact.Owner, artifact.Slug, err)
		}
		if artifact.Kind == ArtifactFile {
			sum := sha256.Sum256([]byte(artifact.Body))
			if _, err := w.tx.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named, created_at)
				values ($1, 1, $2, $3, $4, $5, '[]', false, $6)
			`, id, []byte(artifact.Body), artifact.ContentType, len(artifact.Body), hex.EncodeToString(sum[:]), artifact.CreatedAt); err != nil {
				return fmt.Errorf("the file %s/%s: %w", artifact.Owner, artifact.Slug, err)
			}
			continue
		}
		if err := w.writeDocumentVersion(ctx, id, artifact.Body, artifact.CreatedAt, false); err != nil {
			return fmt.Errorf("the document %s/%s: %w", artifact.Owner, artifact.Slug, err)
		}
	}
	return nil
}

// writeDocumentVersion writes version 1 of document id and indexes it as a version write does:
// the markdown stored is the render of the seed's, with its blocks' ids and offsets, which is what
// the block index reads, written through the accessor (versions.Insert) with its form row, which
// records the schema version that reads the tree it rendered (pmdoc.DocumentSince); then the
// blocks, their windows, the document's references and their excerpts, and for a spec its task
// progress, as cmd/dispatch-seed's writeDocument indexes one. The database is migrated, so its
// form is versions.HeadForm.
func (w *seedWriter) writeDocumentVersion(ctx context.Context, id, markdown string, at time.Time, spec bool) error {
	w.documents = append(w.documents, seededDocument{id: id, markdown: markdown})
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return fmt.Errorf("parse its markdown: %w", err)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return fmt.Errorf("render its markdown: %w", err)
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	insert, args, err := versions.Insert(versions.InsertParams{
		Columns:       "artifact_id, number, authors, named, created_at",
		Values:        "$1, 1, '[]', false, $2",
		Args:          []any{id, at},
		Markdown:      rendered,
		SchemaVersion: pmdoc.DocumentSince(tree),
	})
	if err != nil {
		return fmt.Errorf("its version: %w", err)
	}
	if _, err := w.tx.Exec(ctx, insert, args...); err != nil {
		return fmt.Errorf("its version: %w", err)
	}
	located := text.ExtractAt(rendered, text.Origins{})
	// No block pointers and no typed facts, as cmd/dispatch-seed's writeDocument passes: the seed's
	// documents hold no typed block (a decision, a reading or an ask), which is what both lists read.
	_, _, blockWrite, err := refs.IndexBlocks(ctx, w.tx, versions.HeadForm, id, 1, at, rendered, blocks, located, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		return fmt.Errorf("index its blocks: %w", err)
	}
	// The seed records no event of a document's version, so what the index stated in the node and
	// tuple store carries the sentinel, the cause of a write no event recorded, as
	// cmd/dispatch-seed's writeDocument records it.
	if err := graphstore.Caused(ctx, w.tx, blockWrite, graphstore.NoEvent); err != nil {
		return fmt.Errorf("record what its block index stated: %w", err)
	}
	if err := refs.WriteDocumentWindows(ctx, w.tx, id, rendered, blocks); err != nil {
		return fmt.Errorf("write its windows: %w", err)
	}
	replacement, err := refs.PlanReplace(ctx, w.tx, "artifact", id, text.Refs(located), &at)
	if err != nil {
		return fmt.Errorf("index its references: %w", err)
	}
	if err := store.RunWrite(ctx, w.tx, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		refs.QueueRecordExcerpts(b, id, 1, refs.MentionExcerpts(rendered, blocks, located, text.Origins{}))
		return nil
	}); err != nil {
		return fmt.Errorf("index its references: %w", err)
	}
	if spec {
		// The count reads the tree the stored markdown was rendered from, as cmd/dispatch-seed's
		// writeDocument counts it, so nothing here parses that markdown again.
		if err := docs.RecordTaskProgress(ctx, w.tx, id, tree); err != nil {
			return fmt.Errorf("record its task progress: %w", err)
		}
	}
	return nil
}

// writeEvalAsks writes each ask with its options and answer, indexes its parts as the routes that
// write an ask do, and writes its opening event, which every read of an ask resolves: the ask as
// it opened, under its owner's next sequence.
func (w *seedWriter) writeEvalAsks(ctx context.Context) error {
	for _, ask := range w.seed.Asks {
		id := ItemID("ask", ask.ID)
		where := ownerOf(ask.Owner)
		author := w.actor(ask.AskedBy)
		authorJSON, err := w.actorJSON(ask.AskedBy)
		if err != nil {
			return err
		}
		options := make([]model.AskOption, len(ask.Options))
		for index, label := range ask.Options {
			options[index] = model.AskOption{Label: label}
		}
		optionsJSON, err := json.Marshal(options)
		if err != nil {
			return err
		}
		var answer *model.AskAnswer
		var answerJSON *string
		if ask.Answer != nil {
			words := ask.Answer.Text
			answer = &model.AskAnswer{User: ask.Answer.By, Selected: ask.Answer.Selected, Text: &words, At: ask.Answer.At}
			encoded, err := json.Marshal(answer)
			if err != nil {
				return err
			}
			value := string(encoded)
			answerJSON = &value
		}
		if _, err := w.tx.Exec(ctx, `
			insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, state, answer, created_at, kind)
			values ($1, $2, $3, $4::jsonb, $5, $6::jsonb, false, 'med', $7, $8::jsonb, $9, 'question')
		`, id, where.issue, where.artifact, authorJSON, ask.Question, string(optionsJSON), ask.State, answerJSON,
			ask.CreatedAt); err != nil {
			return fmt.Errorf("ask %s: %w", ask.ID, err)
		}
		opening := model.Ask{
			ID: id, IssueKey: where.issue, ArtifactID: where.artifact, Author: author, Kind: "question",
			Question: ask.Question, Options: options, Urgency: "med", State: AskOpen, CreatedAt: ask.CreatedAt,
		}
		stored := opening
		stored.State, stored.Answer = ask.State, answer
		at := ask.CreatedAt
		if answer != nil {
			at = answer.At
		}
		partIndex, err := refs.ReadItemIndex(ctx, w.tx, refs.ItemAsk, id)
		if err != nil {
			return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
		parts, err := refs.PlanAskParts(partIndex, refs.NewReader(ctx, w.tx, stored.Author, "ask", id, text.Origins{}), stored, at)
		if err != nil {
			return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
		if err := store.RunWrite(ctx, w.tx, func(b *store.WriteBatch) error {
			parts.Queue(b)
			return nil
		}); err != nil {
			return fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
		}
		if _, err := refs.WriteItemWindows(ctx, w.tx, refs.ItemAsk, id); err != nil {
			return fmt.Errorf("write the windows of ask %s: %w", ask.ID, err)
		}
		// The ask's question map document, which every ask event a route writes names
		// (model.AskEventPayload.ScopeArtifactID): its own document, else its issue's primary one,
		// read as the create route reads it (refs.IssueSpec, refs.AskScopeOf).
		var spec string
		if err := w.tx.QueryRow(ctx, `select coalesce(`+refs.IssueSpec(`$1::text`)+`, '')`, where.issue).Scan(&spec); err != nil {
			return fmt.Errorf("the question map document of ask %s: %w", ask.ID, err)
		}
		scope := refs.AskScopeOf(opening, spec)
		payload, err := json.Marshal(model.NewAskEventPayload(opening, model.ReferenceChanges{}, scope))
		if err != nil {
			return err
		}
		w.queueEvent(where, "ask.opened", authorJSON, string(payload), ask.CreatedAt)
		if answer == nil {
			continue
		}
		// An answered ask was answered by its person, through the answer route, whose event
		// carries the ask as the answer left it.
		answered, err := json.Marshal(api.SeedAskAnsweredPayload(stored, model.ReferenceChanges{}, scope))
		if err != nil {
			return err
		}
		answerer, err := w.actorJSON(ask.Answer.By)
		if err != nil {
			return err
		}
		w.queueEvent(where, "ask.answered", answerer, string(answered), answer.At)
	}
	return nil
}

// queueEvent queues one published event under owner, which writeEvents numbers and writes once
// every writer has queued its events.
func (w *seedWriter) queueEvent(where owner, kind, actor, payload string, at time.Time) {
	w.events = append(w.events, seedEvent{where: where, kind: kind, actor: actor, payload: payload, at: at})
}

// writeComments writes each comment of the seed (writeComment).
func (w *seedWriter) writeComments(ctx context.Context) error {
	for _, comment := range w.seed.Comments {
		if err := w.writeComment(ctx, comment); err != nil {
			return fmt.Errorf("comment %s: %w", comment.ID, err)
		}
	}
	return nil
}

// writeComment writes one comment, indexes its blocks and writes the mentions its body holds, as
// the comment route leaves them, and its comment.created event under its owner's next sequence,
// which an issue's log lists: the comment as it was written, its body cut as an event carries one
// (model.EventBody), and for a project document's comment the document it is on.
//
// The comment is a node of the node and tuple store as a comment the server writes is, and as
// cmd/dispatch-seed's writeComments writes one: before its row, since the row's (node_kind,
// node_address) key is checked inside the statement that writes it, the comment's node, the
// document that owns it where one does (graphstore.CommentFacts, by the document's ref_key), in
// the project of its document or its issue, as the comment route and dispatch-seed state it, and
// who wrote it (graphstore.AuthorFacts: the author's node and the comment's authored_by tuple).
// The seed appends the comment's event after the row, so all of it takes the sentinel, the cause
// of a write no event recorded, as the seed's do. Every comment of an author writes the author's
// node again, so that node restates the author (graphstore.Node's Restates): the first comment
// makes it, and a later one keeps what the store holds.
func (w *seedWriter) writeComment(ctx context.Context, comment Comment) error {
	id := ItemID("comment", comment.ID)
	where := ownerOf(comment.Owner)
	actor := w.actor(comment.Author)
	author, err := w.actorJSON(comment.Author)
	if err != nil {
		return err
	}
	authorNodes, authored, named := graphstore.AuthorFacts(graphstore.KindComment, id, actor, comment.CreatedAt, graphstore.NoEvent)
	if !named {
		return fmt.Errorf("its author %q names nobody the store can name", comment.Author)
	}
	ownerAddress, project := "", ""
	if where.artifact != nil {
		if err := w.tx.QueryRow(ctx, `select ref_key, coalesce(project_key, '') from artifacts where id = $1`, *where.artifact).Scan(&ownerAddress, &project); err != nil {
			return fmt.Errorf("read the address of its document: %w", err)
		}
	}
	if project == "" && where.issue != nil {
		if err := w.tx.QueryRow(ctx, `select project_key from issues where key = $1`, *where.issue).Scan(&project); err != nil {
			return fmt.Errorf("read the project of its issue: %w", err)
		}
	}
	node, tuples := graphstore.CommentFacts(nil, id, actor, comment.CreatedAt, graphstore.NoEvent, "", ownerAddress, project, nil)
	for index := range authorNodes {
		authorNodes[index].Restates = true
	}
	if err := graphstore.Write(ctx, w.tx, append([]graphstore.Node{node}, authorNodes...), append(tuples, authored...)); err != nil {
		return fmt.Errorf("its node: %w", err)
	}
	if _, err := w.tx.Exec(ctx, `
		insert into comments (id, issue_key, artifact_id, author, body, created_at, node_kind, node_address)
		values ($1, $2, $3, $4::jsonb, $5, $6, $7, $8)
	`, id, where.issue, where.artifact, author, comment.Body, comment.CreatedAt, graphstore.KindComment, id); err != nil {
		return err
	}
	if err := w.indexItem(ctx, refs.ItemComment, id, comment.Body, comment.CreatedAt); err != nil {
		return err
	}
	body, truncated := model.EventBody(comment.Body)
	created := model.CommentEventPayload{
		Comment: model.Comment{
			ID: id, IssueKey: where.issue, ArtifactID: where.artifact, Author: w.actor(comment.Author),
			Body: body, CreatedAt: comment.CreatedAt,
		},
		BodyTruncated: truncated,
	}
	if project, slug, found := strings.Cut(comment.Owner, "/artifact/"); found {
		created.ProjectKey, created.ArtifactSlug = project, slug
		for _, artifact := range w.seed.Artifacts {
			if artifact.Owner == project && artifact.Slug == slug {
				created.ArtifactName = artifact.Name
			}
		}
	}
	payload, err := json.Marshal(created)
	if err != nil {
		return err
	}
	w.queueEvent(where, "comment.created", author, string(payload), comment.CreatedAt)
	return nil
}

// writeMessages writes each message of an issue's thread, to its session where it names one,
// indexes its blocks, and writes its message.created event under its issue's next sequence, as
// the message route leaves it: the message as it was written, its body cut as an event carries
// one (model.EventBody).
func (w *seedWriter) writeMessages(ctx context.Context) error {
	for _, message := range w.seed.Messages {
		id := ItemID("message", message.ID)
		author, err := w.actorJSON(message.Author)
		if err != nil {
			return err
		}
		target := nullable(sessionRoute(message.To))
		if _, err := w.tx.Exec(ctx, `
			insert into messages (id, issue_key, author, body, target, created_at) values ($1, $2, $3::jsonb, $4, $5, $6)
		`, id, message.Issue, author, message.Body, target, message.CreatedAt); err != nil {
			return fmt.Errorf("message %s: %w", message.ID, err)
		}
		if err := w.indexItem(ctx, refs.ItemMessage, id, message.Body, message.CreatedAt); err != nil {
			return fmt.Errorf("message %s: %w", message.ID, err)
		}
		body, truncated := model.EventBody(message.Body)
		issue := message.Issue
		payload, err := json.Marshal(model.MessageEventPayload{
			Message: model.Message{
				ID: id, IssueKey: &issue, Author: w.actor(message.Author), Body: body, Target: target,
				CreatedAt: message.CreatedAt,
			},
			BodyTruncated: truncated,
		})
		if err != nil {
			return err
		}
		w.queueEvent(owner{issue: &issue}, "message.created", author, string(payload), message.CreatedAt)
	}
	return nil
}

// writeItemEvents writes the events each issue's and each document's history appended, each with
// the payload its route builds (api's Seed*Payload): an issue's issue.created as it was created,
// its issue.claimed where it holds a claim, at the claim's time, and its issue.closed where it is
// done, at its close; and each document's and file's artifact.created. The seed holds only each
// issue's end state, so an issue that is done was created todo, a claim was made before the close
// (a seed with a claim made after its issue closed is refused), and the creator, who is each
// project's default assignee, created every issue and item, and closed an issue nobody is
// assigned.
func (w *seedWriter) writeItemEvents(ctx context.Context) error {
	creator, err := w.actorJSON(w.creator())
	if err != nil {
		return err
	}
	event := func(where owner, kind, actor string, payload any, at time.Time) error {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		w.queueEvent(where, kind, actor, string(encoded), at)
		return nil
	}
	for _, issue := range w.seed.Issues {
		where := owner{issue: &issue.Key}
		status := issue.Status
		if issue.ClosedAt != nil {
			status = "todo"
		}
		open := func(i *model.Issue) { i.Status, i.ClosedAt = status, nil }
		created, err := api.SeedIssueCreatedPayload(ctx, w.tx, issue.Key, func(i *model.Issue) {
			open(i)
			i.Claim, i.UpdatedAt = nil, i.CreatedAt
		})
		if err == nil {
			err = event(where, "issue.created", creator, created, issue.CreatedAt)
		}
		if err != nil {
			return fmt.Errorf("the create event of issue %s: %w", issue.Key, err)
		}
		if issue.Claim != nil {
			claim := *issue.Claim
			if issue.ClosedAt != nil && claim.At.After(*issue.ClosedAt) {
				return fmt.Errorf("issue %s is claimed at %s, after its close at %s", issue.Key, claim.At, *issue.ClosedAt)
			}
			holder, err := w.holderJSON(claim.Session)
			if err != nil {
				return err
			}
			claimed, err := api.SeedIssueClaimedPayload(ctx, w.tx, issue.Key, func(i *model.Issue) {
				open(i)
				i.UpdatedAt = claim.At
			})
			if err == nil {
				err = event(where, "issue.claimed", holder, claimed, claim.At)
			}
			if err != nil {
				return fmt.Errorf("the claim event of issue %s: %w", issue.Key, err)
			}
		}
		if issue.ClosedAt != nil {
			closedAt := *issue.ClosedAt
			closer, err := w.actorJSON(cmp.Or(issue.Assignee, w.creator()))
			if err != nil {
				return err
			}
			closed, err := api.SeedIssueUpdatedPayload(ctx, w.tx, issue.Key, open, func(i *model.Issue) { i.UpdatedAt = closedAt })
			if err == nil {
				err = event(where, "issue.closed", closer, closed, closedAt)
			}
			if err != nil {
				return fmt.Errorf("the close event of issue %s: %w", issue.Key, err)
			}
		}
	}
	for _, artifact := range w.seed.Artifacts {
		id := artifactID(artifact.Owner, artifact.Slug)
		where := owner{artifact: &id}
		if strings.Contains(artifact.Owner, "-") {
			where = owner{issue: &artifact.Owner}
		}
		created, err := api.SeedArtifactCreatedPayload(ctx, w.tx, id, model.ReferenceChanges{})
		if err == nil {
			err = event(where, "artifact.created", creator, created, artifact.CreatedAt)
		}
		if err != nil {
			return fmt.Errorf("the create event of %s/%s: %w", artifact.Owner, artifact.Slug, err)
		}
	}
	return nil
}

// writeEvents writes the queued events, each owner's numbered in the order they happened
// (eventSeqs), and inserts each with its final number, in the order it was queued, since each
// history trigger copies the number the insert writes. An issue event that carries the issue's
// state also carries the issue's last_seq as that event left it, its own number, as the server's
// append does (model.IssueEventPayload.WithOwnerLastSeq).
func (w *seedWriter) writeEvents(ctx context.Context) error {
	seqs := eventSeqs(w.events)
	for i, event := range w.events {
		if _, err := w.tx.Exec(ctx, `
			insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, published_at, created_at)
			values ($1, $2, $3, $4, $5::jsonb,
			        case when $1::text is not null and $4 in ('issue.created', 'issue.updated', 'issue.closed')
			             then jsonb_set($6::jsonb, '{last_seq}', to_jsonb($3::int)) else $6::jsonb end,
			        false, $7, $7)
		`, event.where.issue, event.where.artifact, seqs[i], event.kind, event.actor, event.payload, event.at); err != nil {
			return fmt.Errorf("the %s event at %s: %w", event.kind, event.at, err)
		}
	}
	return nil
}

// eventSeqs numbers each owner's events in the order they happened, as a server that wrote them
// one by one would have numbered them: the writers go kind by kind (issues, asks, comments,
// messages), so a comment can be queued before an earlier message. Events of one owner stored at
// the same time are numbered in the order they were queued, earliest first, as the writers queued
// them one by one. The times are compared as Postgres stores them: pgx writes a time with its
// nanoseconds below the microsecond cut off (store/microsecond_ceiling.go).
func eventSeqs(events []seedEvent) []int {
	order := make([]int, len(events))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(events[a].at.Truncate(time.Microsecond).Compare(events[b].at.Truncate(time.Microsecond)), cmp.Compare(a, b))
	})
	seqs := make([]int, len(events))
	last := map[string]int{}
	for _, i := range order {
		key := "artifact:"
		if where := events[i].where; where.issue != nil {
			key = "issue:" + *where.issue
		} else {
			key += *where.artifact
		}
		last[key]++
		seqs[i] = last[key]
	}
	return seqs
}

// indexItem indexes a comment's or a message's blocks with the server's indexer, writes their
// windows, and writes the item's mentions, as cmd/dispatch-seed's writers do.
func (w *seedWriter) indexItem(ctx context.Context, kind refs.ItemKind, id, body string, at time.Time) error {
	located := text.ExtractAt(body, text.Origins{})
	if _, err := refs.IndexItem(ctx, w.tx, kind, id, body, text.Origins{}, at, located, nil); err != nil {
		return fmt.Errorf("index its blocks: %w", err)
	}
	if _, err := refs.WriteItemWindows(ctx, w.tx, kind, id); err != nil {
		return fmt.Errorf("write its windows: %w", err)
	}
	for _, ref := range text.Refs(located) {
		target, ok := refs.TargetOf(ref)
		if !ok {
			continue
		}
		if _, err := w.tx.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, created_at) values ($1, $2, $3, $4, $5)
			on conflict (from_kind, from_id, to_kind, to_id) do nothing
		`, string(kind), id, target.Kind, target.ID, at); err != nil {
			return fmt.Errorf("its mention of %s %s: %w", target.Kind, target.ID, err)
		}
	}
	return nil
}

// settleCounters brings each event owner's last sequence to the highest it carries and each
// project's next issue number past its highest issue, so the first write a server makes to a
// seeded item or project takes the next free number.
func (w *seedWriter) settleCounters(ctx context.Context) error {
	for _, statement := range []string{
		`update issues i set last_seq = e.top
		   from (select issue_key, max(seq) as top from events where issue_key is not null group by issue_key) e
		  where e.issue_key = i.key`,
		`update artifacts a set last_seq = e.top
		   from (select artifact_id, max(seq) as top from events where artifact_id is not null group by artifact_id) e
		  where e.artifact_id = a.id`,
		`update projects p set next_number = i.top + 1
		   from (select project_key, max(number) as top from issues group by project_key) i
		  where i.project_key = p.key`,
	} {
		if _, err := w.tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
