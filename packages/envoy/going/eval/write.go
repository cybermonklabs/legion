package eval

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refsindex"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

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
	w := &seedWriter{tx: tx, seed: seed, sessions: map[string]string{}, seqs: map[string]int{}}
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
		{"session pairs", w.writeSessionPairs},
		{"events", w.writeEvents},
		{"event order", w.orderEvents},
		{"counters", w.settleCounters},
	}
	for _, step := range steps {
		if err := step.write(ctx); err != nil {
			return false, fmt.Errorf("eval: write the seed's %s: %w", step.name, err)
		}
	}
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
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

func ItemID(kind, id string) string {
	sum := sha256.Sum256([]byte("going-eval/" + kind + "/" + id))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	encoded := hex.EncodeToString(sum[:16])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

func artifactID(owner, slug string) string {
	return ItemID("artifact", owner+"/"+slug)
}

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

type seedWriter struct {
	tx        pgx.Tx
	seed      *Seed
	sessions  map[string]string
	seqs      map[string]int
	events    []seedEvent
	documents []seededDocument
}

type seedEvent struct {
	Issue    *string         `json:"issue_key"`
	Artifact *string         `json:"artifact_id"`
	Seq      int             `json:"seq"`
	Type     string          `json:"type"`
	Actor    json.RawMessage `json:"actor"`
	Payload  json.RawMessage `json:"payload"`
	At       time.Time       `json:"at"`
}

type seededDocument struct {
	id, markdown string
}

func (w *seedWriter) actor(name string) model.Actor {
	if _, session := w.sessions[name]; session {
		return model.Actor{Kind: "session", ID: name}
	}
	return model.Actor{Kind: "user", ID: name}
}

func (w *seedWriter) actorJSON(name string) (string, error) {
	encoded, err := json.Marshal(w.actor(name))
	return string(encoded), err
}

func (w *seedWriter) holderJSON(session string) (string, error) {
	holder := w.actor(session)
	if title := w.sessions[session]; title != "" {
		holder.Origin = &model.ActorOrigin{SessionTitle: title}
	}
	encoded, err := json.Marshal(holder)
	return string(encoded), err
}

func (w *seedWriter) creator() string {
	return w.seed.People[0].Login
}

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
	creator, err := w.actorJSON(w.creator())
	if err != nil {
		return err
	}
	for _, project := range w.seed.Projects {
		visibility := cmp.Or(project.Visibility, ProjectPublic)
		if _, err := w.tx.Exec(ctx, `
			insert into projects (key, name, default_assignee, next_number, created_at, last_seq, owner, visibility)
			values ($1, $2, $3, 1, $4, 0, $5, $6)
		`, project.Key, project.Name, w.creator(), w.earliest(), nullable(project.Owner), visibility); err != nil {
			return fmt.Errorf("project %s: %w", project.Key, err)
		}
		for _, member := range project.Members {
			if _, err := w.tx.Exec(ctx, `
				insert into project_access (project_key, principal_kind, principal, added_by, added_at)
				values ($1, 'person', $2, $3::jsonb, $4)
			`, project.Key, member, creator, w.earliest()); err != nil {
				return fmt.Errorf("the access of %s to project %s: %w", member, project.Key, err)
			}
		}
	}
	return nil
}

func (w *seedWriter) earliest() time.Time {
	first := w.seed.Now
	for _, issue := range w.seed.Issues {
		if issue.CreatedAt.Before(first) {
			first = issue.CreatedAt
		}
	}
	return first
}

// writeIssues writes the seed's issues, their role holders and their spec documents' rows, a
// parent before its children, in one statement for each table: the triggers of each row run as
// they do for a row written alone, and each statement trigger runs once for all of them.
func (w *seedWriter) writeIssues(ctx context.Context) error {
	creator, err := w.actorJSON(w.creator())
	if err != nil {
		return err
	}
	type issueRow struct {
		Key       string          `json:"key"`
		Project   string          `json:"project_key"`
		Number    int             `json:"number"`
		Title     string          `json:"title"`
		Status    string          `json:"status"`
		Labels    []string        `json:"labels"`
		Parent    *string         `json:"parent_key"`
		Route     *string         `json:"route"`
		CreatedBy json.RawMessage `json:"created_by"`
		CreatedAt time.Time       `json:"created_at"`
		UpdatedAt time.Time       `json:"updated_at"`
		ClosedAt  *time.Time      `json:"closed_at"`
		Rank      string          `json:"rank"`
		Priority  *int16          `json:"priority"`
		Assignee  *string         `json:"assignee"`
		ClaimedBy json.RawMessage `json:"claimed_by"`
		ClaimedAt *time.Time      `json:"claimed_at"`
	}
	type holderRow struct {
		Issue      string    `json:"issue_key"`
		Role       string    `json:"role"`
		Session    string    `json:"session"`
		RecordedAt time.Time `json:"recorded_at"`
	}
	type specRow struct {
		ID        string    `json:"id"`
		Issue     string    `json:"issue_key"`
		Project   string    `json:"project_key"`
		CreatedAt time.Time `json:"created_at"`
	}
	var issueRows []issueRow
	var holderRows []holderRow
	var specRows []specRow
	written := map[string]bool{}
	ranked := ""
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
			var claimedBy json.RawMessage
			var claimedAt *time.Time
			if issue.Claim != nil {
				holder, err := w.holderJSON(issue.Claim.Session)
				if err != nil {
					return err
				}
				claimedBy, claimedAt = json.RawMessage(holder), &issue.Claim.At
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
			issueRows = append(issueRows, issueRow{
				Key: issue.Key, Project: project, Number: number, Title: issue.Title, Status: issue.Status, Labels: labels,
				Parent: nullable(issue.Parent), Route: nullable(sessionRoute(issue.Route)), CreatedBy: json.RawMessage(creator),
				CreatedAt: issue.CreatedAt, UpdatedAt: updated, ClosedAt: issue.ClosedAt, Rank: ranked, Priority: priority,
				Assignee: nullable(issue.Assignee), ClaimedBy: claimedBy, ClaimedAt: claimedAt,
			})
			for _, holder := range issue.RoleHolders {
				holderRows = append(holderRows, holderRow{Issue: issue.Key, Role: holder.Role, Session: holder.Session, RecordedAt: issue.CreatedAt})
			}
			specRows = append(specRows, specRow{ID: artifactID(issue.Key, "spec"), Issue: issue.Key, Project: project, CreatedAt: issue.CreatedAt})
			written[issue.Key] = true
			progressed = true
		}
		if !progressed {
			return errors.New("the seed's parents form a cycle")
		}
	}
	if err := insertRows(ctx, w.tx, "the issues", `
		insert into issues (key, project_key, number, title, status, labels, parent_key, route, created_by,
		                    created_at, updated_at, closed_at, rank, priority, assignee, claimed_by, claimed_at)
		select key, project_key, number, title, status, labels, parent_key, route, created_by,
		       created_at, updated_at, closed_at, rank, priority, assignee, claimed_by, claimed_at
		from rows from (jsonb_to_recordset($1::jsonb) as (key text, project_key text, number integer, title text, status text,
		     labels text[], parent_key text, route text, created_by jsonb, created_at timestamptz, updated_at timestamptz,
		     closed_at timestamptz, rank text, priority smallint, assignee text, claimed_by jsonb, claimed_at timestamptz))
		     with ordinality as r(key, project_key, number, title, status, labels, parent_key, route, created_by, created_at,
		     updated_at, closed_at, rank, priority, assignee, claimed_by, claimed_at, place)
		order by place
	`, issueRows); err != nil {
		return err
	}
	if err := insertRows(ctx, w.tx, "the issues' role holders", `
		insert into issue_role_holders (issue_key, role, session, recorded_at)
		select issue_key, role, session, recorded_at
		from rows from (jsonb_to_recordset($1::jsonb) as (issue_key text, role text, session text, recorded_at timestamptz))
		     with ordinality as r(issue_key, role, session, recorded_at, place)
		order by place
	`, holderRows); err != nil {
		return err
	}
	return insertRows(ctx, w.tx, "the issues' specs", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
		select id, issue_key, project_key, 'spec', 'spec.md', 'doc', true, $2::jsonb, created_at, 0
		from rows from (jsonb_to_recordset($1::jsonb) as (id uuid, issue_key text, project_key text, created_at timestamptz))
		     with ordinality as r(id, issue_key, project_key, created_at, place)
		order by place
	`, specRows, creator)
}

// insertRows runs statement once with rows, a JSON array of objects, as its first argument and
// more as the rest: it writes nothing where rows is empty.
func insertRows[T any](ctx context.Context, tx pgx.Tx, what, statement string, rows []T, more ...any) error {
	if len(rows) == 0 {
		return nil
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if _, err := tx.Exec(ctx, statement, append([]any{string(encoded)}, more...)...); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func issueNumber(key string) (string, int, error) {
	project, number, found := strings.Cut(key, "-")
	var value int
	if _, err := fmt.Sscanf(number, "%d", &value); !found || err != nil || value <= 0 {
		return "", 0, fmt.Errorf("issue key %q is no project key and number", key)
	}
	return project, value, nil
}

func sessionRoute(session string) string {
	if session == "" {
		return ""
	}
	return "session:" + session
}

func nullable(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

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

func relatesComment(link Link) Comment {
	return Comment{ID: "relates-" + link.From + "-" + link.To, Owner: link.From, Body: fmt.Sprintf("Related to dispatch://%s.", link.To)}
}

// writeSessionPairs places each session in the projects it acted in, as a deployment's backfill of
// session_projects leaves them: the project of each issue it claims, holds a role on or is routed
// to, and of each message, comment and ask it wrote. It then marks the fill finished, where the
// migrations have not marked it already. Without the marker, while any project is private, the agent
// roster shows nobody's session but the viewer's own.
func (w *seedWriter) writeSessionPairs(ctx context.Context) error {
	first := map[[2]string]time.Time{}
	place := func(session, reference string, at time.Time) {
		if _, known := w.sessions[session]; !known || reference == "" {
			return
		}
		pair := [2]string{session, projectOfReference(reference)}
		if seen, placed := first[pair]; !placed || at.Before(seen) {
			first[pair] = at
		}
	}
	for _, issue := range w.seed.Issues {
		if issue.Claim != nil {
			place(issue.Claim.Session, issue.Key, issue.Claim.At)
		}
		for _, holder := range issue.RoleHolders {
			place(holder.Session, issue.Key, issue.CreatedAt)
		}
		place(issue.Route, issue.Key, issue.CreatedAt)
	}
	for _, message := range w.seed.Messages {
		place(message.Author, message.Issue, message.CreatedAt)
	}
	for _, comment := range w.seed.Comments {
		place(comment.Author, comment.Owner, comment.CreatedAt)
	}
	for _, ask := range w.seed.Asks {
		place(ask.AskedBy, ask.Owner, ask.CreatedAt)
	}
	pairs := slices.SortedFunc(maps.Keys(first), func(a, b [2]string) int {
		return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]))
	})
	for _, pair := range pairs {
		if _, err := w.tx.Exec(ctx, `insert into session_projects (session_id, project_key, first_at) values ($1, $2, $3)`,
			pair[0], pair[1], first[pair]); err != nil {
			return fmt.Errorf("place session %s in project %s: %w", pair[0], pair[1], err)
		}
	}
	if _, err := w.tx.Exec(ctx, `insert into session_projects_filled (filled_at) select now() where not exists (select from session_projects_filled)`); err != nil {
		return fmt.Errorf("mark the session pairs filled: %w", err)
	}
	return nil
}

// projectOfReference answers the project of an issue key, of a project's document reference
// (PROJECT/artifact/slug) or of an issue's document reference (KEY/artifact/slug).
func projectOfReference(reference string) string {
	head, _, _ := strings.Cut(reference, "/artifact/")
	if project, _, err := issueNumber(head); err == nil {
		return project
	}
	return head
}

type owner struct {
	issue    *string
	artifact *string
}

func ownerOf(reference string) owner {
	if project, slug, found := strings.Cut(reference, "/artifact/"); found {
		id := artifactID(project, slug)
		return owner{artifact: &id}
	}
	return owner{issue: &reference}
}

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
		if artifact.Kind != ArtifactDocument {
			kind = artifact.Kind
		}
		if _, err := w.tx.Exec(ctx, `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
			values ($1, $2, $3, $4, $5, $6, false, $7::jsonb, $8, 0)
		`, id, issueKey, project, artifact.Slug, artifact.Name, kind, creator, artifact.CreatedAt); err != nil {
			return fmt.Errorf("%s/%s: %w", artifact.Owner, artifact.Slug, err)
		}
		if artifact.Kind != ArtifactDocument {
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
	ids, err := versions.StoredPlanTaskIDs(rendered)
	if err != nil {
		return fmt.Errorf("read its task run starts: %w", err)
	}
	starts, err := versions.TaskRunStartsForWrite(ctx, w.tx, id, 1, ids, nil)
	if err != nil {
		return fmt.Errorf("read its task run starts: %w", err)
	}
	insert, args, err := versions.Insert(versions.InsertParams{
		Columns:       "artifact_id, number, authors, named, created_at",
		Values:        "$1, 1, '[]', false, $2",
		Args:          []any{id, at},
		Markdown:      rendered,
		SchemaVersion: pmdoc.DocumentSince(tree),
		TaskRunStarts: starts,
	})
	if err != nil {
		return fmt.Errorf("its version: %w", err)
	}
	if _, err := w.tx.Exec(ctx, insert, args...); err != nil {
		return fmt.Errorf("its version: %w", err)
	}
	located := text.ExtractAt(rendered, text.Origins{})
	_, _, blockWrite, err := refsindex.IndexBlocks(ctx, w.tx, versions.HeadForm, id, 1, at, rendered, offsets, located, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		return fmt.Errorf("index its blocks: %w", err)
	}
	if err := graphstore.Caused(ctx, w.tx, blockWrite, graphstore.NoEvent); err != nil {
		return fmt.Errorf("record what its block index stated: %w", err)
	}
	if err := refs.WriteDocumentWindows(ctx, w.tx, id, rendered, offsets); err != nil {
		return fmt.Errorf("write its windows: %w", err)
	}
	replacement, err := refs.PlanReplace(ctx, w.tx, "artifact", id, text.Refs(located), &at)
	if err != nil {
		return fmt.Errorf("index its references: %w", err)
	}
	if err := store.RunWrite(ctx, w.tx, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		refs.QueueRecordExcerpts(b, id, 1, refs.MentionExcerpts(rendered, offsets, located, text.Origins{}))
		return nil
	}); err != nil {
		return fmt.Errorf("index its references: %w", err)
	}
	if spec {
		if err := docs.RecordTaskProgress(ctx, w.tx, id, tree); err != nil {
			return fmt.Errorf("record its task progress: %w", err)
		}
	}
	return nil
}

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
		parts, err := refs.PlanAskParts(partIndex, refs.NewReader(ctx, w.tx, stored.Author, "ask", id, text.Origins{}), stored, refs.AskIndexedText(stored, false), at)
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
		var spec string
		if err := w.tx.QueryRow(ctx, `select coalesce(`+refs.IssueSpec(`$1::text`)+`, '')`, where.issue).Scan(&spec); err != nil {
			return fmt.Errorf("the question map document of ask %s: %w", ask.ID, err)
		}
		scope := refs.AskScopeOf(opening, spec)
		payload, err := json.Marshal(model.NewAskEventPayload(opening, model.ReferenceChanges{}, scope))
		if err != nil {
			return err
		}
		if err := w.writeEvent(ctx, where, "ask.opened", authorJSON, string(payload), ask.CreatedAt); err != nil {
			return fmt.Errorf("the opening event of ask %s: %w", ask.ID, err)
		}
		if answer == nil {
			continue
		}
		answered, err := json.Marshal(api.SeedAskAnsweredPayload(stored, model.ReferenceChanges{}, scope))
		if err != nil {
			return err
		}
		answerer, err := w.actorJSON(ask.Answer.By)
		if err != nil {
			return err
		}
		if err := w.writeEvent(ctx, where, "ask.answered", answerer, string(answered), answer.At); err != nil {
			return fmt.Errorf("the answer event of ask %s: %w", ask.ID, err)
		}
	}
	return nil
}

// writeEvent adds an event to those writeEvents writes, numbered after the events of the same
// issue or document before it.
func (w *seedWriter) writeEvent(_ context.Context, where owner, kind, actor, payload string, at time.Time) error {
	key := "artifact:"
	if where.issue != nil {
		key = "issue:" + *where.issue
	} else {
		key += *where.artifact
	}
	w.seqs[key]++
	w.events = append(w.events, seedEvent{
		Issue: where.issue, Artifact: where.artifact, Seq: w.seqs[key], Type: kind,
		Actor: json.RawMessage(actor), Payload: json.RawMessage(payload), At: at,
	})
	return nil
}

// writeEvents writes the events the steps before it added, in the order they were added, in one
// statement.
func (w *seedWriter) writeEvents(ctx context.Context) error {
	return insertRows(ctx, w.tx, "the events", `
		insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, published_at, created_at)
		select issue_key, artifact_id, seq, type, actor, payload, false, at, at
		from rows from (jsonb_to_recordset($1::jsonb) as (issue_key text, artifact_id uuid, seq integer, type text,
		     actor jsonb, payload jsonb, at timestamptz))
		     with ordinality as r(issue_key, artifact_id, seq, type, actor, payload, at, place)
		order by place
	`, w.events)
}

func (w *seedWriter) writeComments(ctx context.Context) error {
	for _, comment := range w.seed.Comments {
		if err := w.writeComment(ctx, comment); err != nil {
			return fmt.Errorf("comment %s: %w", comment.ID, err)
		}
	}
	return nil
}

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
	if err := w.writeEvent(ctx, where, "comment.created", author, string(payload), comment.CreatedAt); err != nil {
		return fmt.Errorf("its event: %w", err)
	}
	return nil
}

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
		if err := w.writeEvent(ctx, owner{issue: &issue}, "message.created", author, string(payload), message.CreatedAt); err != nil {
			return fmt.Errorf("message %s's event: %w", message.ID, err)
		}
	}
	return nil
}

func (w *seedWriter) writeItemEvents(ctx context.Context) error {
	creator, err := w.actorJSON(w.creator())
	if err != nil {
		return err
	}
	for _, issue := range w.seed.Issues {
		where := owner{issue: &issue.Key}
		status := issue.Status
		if issue.ClosedAt != nil {
			status = "todo"
		}
		open := func(i *model.Issue) { i.Status, i.ClosedAt = status, nil }
		created, err := issues.SeedIssueCreatedPayload(ctx, w.tx, issue.Key, func(i *model.Issue) {
			open(i)
			i.Claim, i.UpdatedAt = nil, i.CreatedAt
		})
		if err == nil {
			err = writeDeclaredEvent(ctx, w, where, model.IssueCreated, creator, created, issue.CreatedAt)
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
			claimed, err := issues.SeedIssueClaimedPayload(ctx, w.tx, issue.Key, func(i *model.Issue) {
				open(i)
				i.UpdatedAt = claim.At
			})
			if err == nil {
				err = writeDeclaredEvent(ctx, w, where, model.IssueClaimed, holder, claimed, claim.At)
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
			closed, err := issues.SeedIssueUpdatedPayload(ctx, w.tx, issue.Key, open, func(i *model.Issue) { i.UpdatedAt = closedAt })
			if err == nil {
				err = writeDeclaredEvent(ctx, w, where, model.IssueClosed, closer, closed, closedAt)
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
		created, err := apiMoveDocuments.SeedArtifactCreatedPayload(ctx, w.tx, id, model.ReferenceChanges{})
		if err == nil {
			err = writeDeclaredEvent(ctx, w, where, model.ArtifactCreated, creator, created, artifact.CreatedAt)
		}
		if err != nil {
			return fmt.Errorf("the create event of %s/%s: %w", artifact.Owner, artifact.Slug, err)
		}
	}
	return nil
}

func writeDeclaredEvent[T any](
	ctx context.Context, w *seedWriter, where owner, kind model.EventPayload[T], actor string, payload T, at time.Time,
) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return w.writeEvent(ctx, where, kind.Type(), actor, string(encoded), at)
}

func (w *seedWriter) orderEvents(ctx context.Context) error {
	for _, statement := range []string{
		`update events set seq = -seq`,
		`update events e set seq = o.number
		from (select id, row_number() over (partition by issue_key, artifact_id order by created_at, seq desc) as number from events) o
		where e.id = o.id`,
		`update events set payload = jsonb_set(payload, '{last_seq}', to_jsonb(seq))
		where issue_key is not null and type in ('issue.created', 'issue.updated', 'issue.closed')`,
	} {
		if _, err := w.tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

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
