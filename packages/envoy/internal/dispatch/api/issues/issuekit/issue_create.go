package issuekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// parseIssuePriority decodes the tri-state `priority` field of an issue write. Absent →
// (nil, false): leave it alone. JSON null → (nil, true): clear it. An integer 0..3 → its
// value. Anything else → 400 INVALID_PRIORITY.
func parseIssuePriority(raw json.RawMessage) (priority *int, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*int, error) {
		var value int
		if err := json.Unmarshal(raw, &value); err != nil || value < 0 || value > 3 {
			return nil, core.Errorf(apicode.InvalidPriority, "priority must be an integer from 0 to 3 or null")
		}
		return &value, nil
	})
}

// issueDuplicateError is the 409 POSSIBLE_DUPLICATE body POST /api/v1/issues and POST
// /api/v2/issues answer an unforced create whose title overlaps an existing issue's.
type IssueDuplicateError struct {
	Candidates []model.DuplicateCandidate `json:"candidates"`
	Code       string                     `json:"code"`
	Error      string                     `json:"error"`
}

// createIssueInput is the body of POST /api/v1/issues and of POST /api/v2/issues (createIssueV2).
type CreateIssueInput struct {
	// Project is required of every create, an import of an external owner/repo#n included:
	// Dispatch finds no project from a repository. Title is not required of a caller: an import
	// takes the external ref as its title when the body names none, and only a create that names
	// neither a title nor an external ref is refused ("title is required").
	Project   string          `json:"project" required:"true"`
	Title     string          `json:"title"`
	Parent    *string         `json:"parent"`
	Needs     json.RawMessage `json:"needs"`
	BlockedBy json.RawMessage `json:"blocked_by"`
	waits     core.IssueWaitsInput
	// Advances is the priorities the new issue advances, a list of priority ids. A create
	// carries the whole list and no revision, and is never refused for it: the issue holds no
	// relation yet, so there is no read to be answering (RefuseAdvancesRevision).
	Advances   []string        `json:"advances"`
	External   string          `json:"external"`
	Force      bool            `json:"force"`
	Spec       *string         `json:"spec"`
	Labels     []string        `json:"labels"`
	Priority   json.RawMessage `json:"priority"`
	Assignee   json.RawMessage `json:"assignee"`
	Unassigned bool            `json:"unassigned" description:"Create the issue without an assignee; cannot be combined with a non-null assignee."`
	Components json.RawMessage `json:"components"`
	Repo       json.RawMessage `json:"repo"`
	DueDate    json.RawMessage `json:"due_date"`
	Actor      *model.Actor    `json:"actor"`
}

func (input CreateIssueInput) SeededSpec() string {
	if input.Spec == nil || strings.TrimSpace(*input.Spec) == "" {
		return ""
	}
	return *input.Spec
}

// outageCreate is supplied only by the authenticated server-internal outage route.
// After queues its mapping and effect with the new issue in the ledger transaction.
type OutageCreate struct {
	Comment string
	Before  func(context.Context, pgx.Tx) (held bool, err error)
	After   func(b *store.WriteBatch, key, assignee string) error
}

// CreatedIssue is what a create answers: the issue it made, or with Existing the one that Dispatch
// already holds for the external reference. An outage's create gives its issue no advice.
type CreatedIssue struct {
	Issue       model.Issue               `json:"-" dispatch:"private"`
	Existing    bool                      `json:"-" dispatch:"private"`
	Advice      *displaymodel.WriteAdvice `json:"-" dispatch:"private"`
	Suggestions *displaymodel.Suggestions `json:"-" dispatch:"private"`
}

func (created CreatedIssue) answer() (status int, body any) {
	status = http.StatusCreated
	if created.Existing {
		status = http.StatusOK
	}
	return status, displaymodel.WithSuggestions(created.Issue, created.Advice, created.Suggestions)
}

// HandCreated is the last step of the transaction of a create. It hands over (core.HandOver) the answer that its route gives
// for created, with the events that the transaction stored. later names the parts that CreateIssue fills after the commit.
type HandCreated func(tx pgx.Tx, created CreatedIssue, stored []model.Event, later ...string) error

// ErrOutageIssueExists is CreateIssue's error where OutageCreate.Before finds the outage's issue:
// the create is rolled back, and the outage route joins that issue instead.
var ErrOutageIssueExists = errors.New("another join made the issue of this outage")

// DuplicateRefusal refuses a create whose text is a near copy of an issue that Dispatch holds.
type DuplicateRefusal struct {
	Candidates []model.DuplicateCandidate `json:"-" dispatch:"private"`
}

func (refusal *DuplicateRefusal) Error() string {
	return core.PossibleDuplicateText(refusal.Candidates[0])
}

// WriteDuplicateRefusal answers err where it is a DuplicateRefusal, and reports whether it was.
func WriteDuplicateRefusal(w http.ResponseWriter, r *http.Request, err error) bool {
	refusal, ok := errors.AsType[*DuplicateRefusal](err)
	if !ok {
		return false
	}
	core.WriteBody(w, r, apicode.PossibleDuplicate, 0, func(name string) any {
		return IssueDuplicateError{Candidates: refusal.Candidates, Code: name, Error: refusal.Error()}
	})
	return true
}

// AnswerIssueCreate answers r with CreateIssue of input, the body its route has read: 201 with a
// new issue, 200 with the one an import found.
func (s *Server) AnswerIssueCreate(w http.ResponseWriter, r *http.Request, input CreateIssueInput) {
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	created, err := s.CreateIssue(r.Context(), writer, input, nil, func(tx pgx.Tx, created CreatedIssue, stored []model.Event, later ...string) error {
		status, body := created.answer()
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: status, Body: body, Events: stored, Later: later})
	})
	switch {
	case err == nil:
	case WriteDuplicateRefusal(w, r, err):
		return
	default:
		s.WriteHandlerError(w, r, err)
		return
	}
	status, body := created.answer()
	routing.WriteJSON(w, status, body)
}

// CreateIssue is the create both versions of POST issues make of the body each has read, with
// outage nil, and the create of the dedicated outage route (outageJoin), with its hook. It writes
// no answer: a near copy is a DuplicateRefusal, and an import of a reference that an issue already
// holds is that issue.
//
// writer is the request's, read with the actor that input names. It carries the caller's
// credential beside the actor the create records, which carries none (model.Actor.Recorded), for
// the p0 check, and the one project the credential names (CallerProject), for the project checks,
// as the PATCH reads it.
func (s *Server) CreateIssue(
	ctx context.Context, writer core.IssueWriter, input CreateIssueInput, outage *OutageCreate, handOver HandCreated,
) (CreatedIssue, error) {
	ctx = documentkit.Of(s.Server).WithWriterOfDocuments(ctx, writer.Caller)
	input.Project = strings.TrimSpace(input.Project)
	if err := core.RefuseIssueCreateWithoutScope(s.Deps.IssueCreateScope, writer, input.Project,
		outage == nil, outage != nil, outage != nil && s.outageIssueGranted(input.Project)); err != nil {
		return CreatedIssue{}, err
	}
	actor := writer.Actor
	create, err := s.ReadIssueCreate(ctx, s.Database(), writer, input, outage != nil, apiform.LoneCRWarner(ctx))
	if err != nil {
		return CreatedIssue{}, err
	}
	if create.Existing != "" {
		return s.existingExternalIssue(ctx, input, create.external, create.Existing, actor, handOver)
	}
	input.Title = create.title
	waits, advances, assignee := create.Waits, create.Advances, create.assignee
	parentKey, labels, priority := create.ParentKey, create.labels, create.Priority
	components, componentsProvided, repo, dueDate := create.Components, create.ComponentsProvided, create.repo, create.dueDate
	callerProject, external := writer.CallerProject, create.external
	spec := ""
	if input.Spec != nil {
		spec = *input.Spec
	}
	var embedding *searchkit.RelatedEmbedding
	if outage == nil {
		embedding = searchkit.Of(s.Server).StartRelatedEmbedding(ctx, input.Title+"\n"+spec)
	}
	defer embedding.End()
	var outcome nearCopyOutcome
	var nearCopyRecord graphkit.NearCopyCheckRow
	recordInTx := false
	nearCopyStep := accesslog.CreateStep{Step: accesslog.CreateStepExternal}
	relatedRefused := accesslog.CreateStep{Step: accesslog.CreateStepRefused}
	refuseNearCopy := func() error {
		if len(outcome.Refuse) == 0 {
			return nil
		}
		if graphkit.Of(s.Server).RecordNearCopyRefusal(ctx, nearCopyRecord, outcome.Check) {
			return &DuplicateRefusal{Candidates: outcome.Refuse}
		}
		outcome = outcome.unrecorded()
		recordInTx = true
		return nil
	}
	var gate func()
	var gateSchema pmdoc.Schema
	if outage == nil && input.External == "" {
		ancestors := []string{}
		if parentKey != "" {
			chain, err := refs.IssueAncestors(ctx, s.Deps.Store.Pool, parentKey)
			if err != nil {
				return CreatedIssue{}, err
			}
			ancestors = append([]string{parentKey}, chain...)
		}
		if plan := core.GoingMutation(ctx); plan != nil {
			ancestors = append(ancestors, plan.Made...)
		}
		rowID := graphkit.Of(s.Server).NewNearCopyRowID()
		gate = func() {
			gateSchema = pmdoc.ServedSchema()
			outcome = s.runNearCopyGate(ctx, actor, input.Project, input.Title, spec, ancestors, input.Force)
			step := outcome.Step
			if nearCopyStep.MS != nil {
				waited := *nearCopyStep.MS + *step.MS
				step.MS = &waited
			}
			nearCopyStep = step
			accesslog.NoteCreateSteps(ctx, nearCopyStep, relatedRefused)
			if recordInTx && len(outcome.Refuse) > 0 {
				outcome = outcome.unrecorded()
			}
			nearCopyRecord = graphkit.NewNearCopyCheckRow(rowID, input.Project, actor, input.Title, spec, parentKey, outcome.Check)
		}
		gate()
		if err := refuseNearCopy(); err != nil {
			return CreatedIssue{}, err
		}
	}
	if outage == nil && gate == nil {
		accesslog.NoteCreateSteps(ctx, nearCopyStep, relatedRefused)
	}

	externalRepo, externalNumber, explicitPull := external.opening()
	opening, err := legionkit.Of(s.Server).PrepareOpeningImport(ctx, input.Project, parentKey, repo, externalRepo, externalNumber, explicitPull)
	if err != nil {
		return CreatedIssue{}, err
	}
	actorJSON, err := core.EncodeJSON(actor)
	if err != nil {
		return CreatedIssue{}, err
	}
	markdown := input.SeededSpec()
	var tx pgx.Tx
	var trees *treelocks.Trees
	var ledger *docs.Ledger
	var documentCtx context.Context
	var specWrite docs.WrittenText
	var parentAssignee *string
	var parentProject, boardParent, p0Role, artifactID, key, specRef string
	var number int
	var createdAt time.Time
	var movedOrders []string
	for {
		var opened issueCreateOpening
		tx, err = s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
			opened, err = s.openIssueCreate(ctx, tx, input, create, callerProject)
			return err
		})
		if errors.Is(err, errExternalIssueExists) {
			return s.externalIssueOfRace(ctx, input, external, actor, handOver)
		}
		if err != nil {
			return CreatedIssue{}, err
		}
		defer tx.Rollback(ctx)
		trees, number, artifactID = opened.trees, opened.number, opened.artifactID
		parentProject, parentAssignee, boardParent = opened.parentProject, opened.parentAssignee, ""
		movedOrders = opened.movedOrders
		if outage != nil {
			held, err := outage.Before(ctx, tx)
			if err != nil {
				return CreatedIssue{}, err
			}
			if held {
				if err := tx.Rollback(ctx); err != nil {
					return CreatedIssue{}, err
				}
				return CreatedIssue{}, ErrOutageIssueExists
			}
		}
		p0Role = ""
		if outage == nil {
			p0Role, err = RefuseP0WithoutScope(ctx, tx, writer, input.Project, priority, nil)
			if err != nil {
				return CreatedIssue{}, err
			}
		}
		if parentKey != "" {
			// The p0 check of a new issue with no priority under a P0 parent again, under the
			// tree lock that every write of a priority or a parent takes, so the chain above
			// the parent is the one this create commits under: this is the check that decides.
			if priority == nil {
				p0Role, err = RefuseNewChildP0WithoutScope(ctx, tx, writer, input.Project, parentKey)
				if err != nil {
					return CreatedIssue{}, err
				}
			}
			// A parent of another project passes on no assignee, as it passes on no repository,
			// components or legion label: the chain's parent step (defaultAssignee) reads only a
			// parent of the new issue's own project, so such an issue falls to its own project's
			// default.
			if parentProject != input.Project {
				parentAssignee = nil
			} else {
				boardParent = parentKey
			}
			if err := RefuseParentTooDeep(ctx, tx, "", parentKey); err != nil {
				return CreatedIssue{}, err
			}
		}
		// The create's read phase: the spec's parse, render and encoding (SeedText), its
		// task count, its reference index and the advice all run here, before the update of the
		// project's next_number - the create's first write, which every later statement follows - so
		// none of that work holds the transaction's id. The read above took the next number
		// under the project owner lock and the spec's id before either row is written.
		// The spec's writes are queued here with its version, its task count and its index,
		// and run in the write phase after the artifact's insert. An issue created without
		// a spec gets an empty primary document.
		key = fmt.Sprintf("%s-%d", input.Project, number)
		// The spec's row and its node are dated with one time read from the database's clock under
		// the project's owner lock this create holds (graphstore.StatementTime), as every create of a
		// document dates them. It is read here, in the read phase, so it holds no transaction id.
		specRef = graphstore.ArtifactRefKey(key, input.Project, "", "spec")
		createdAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, specRef)
		if err != nil {
			return CreatedIssue{}, err
		}
		documentCtx, ledger = s.Deps.Docs.Join(ctx, tx)
		defer ledger.Discard()
		// The issue's row and its spec's artifacts row are both written below, after the document
		// work, so what they will hold is recorded for the reads of this transaction that need it.
		// The address is the key the spec's insert names - the issue's key and the 'spec' slug -
		// the issue itself, whose own row this transaction writes in the same phase, which is why
		// the parent goes with it, and the spec's own dispatch:// address
		// (refs.DocumentAddress). A block pointer of the seeded spec is held to that address
		// (docs.addressOfDocument), and a spec citing the issue it opens, by key or at that
		// address, resolves to the two rows (refs.Pending). parentKey is "" for a root issue, the
		// null parent_key the insert below writes.
		ledger.RegisterPendingIssue(key)
		ledger.RegisterPendingArtifact(artifactID, refs.DocumentAddress{
			RefKey:        key + "/spec",
			IssueKey:      key,
			Ref:           refs.ArtifactRef(&key, input.Project, nil, "spec", "doc", true),
			PendingParent: parentKey,
			Project:       input.Project,
		})
		// The spec is written as every whole-text write of a document is (docs.WriteDocumentText): its
		// seed, its version, its task count off the tree the seed stored,
		// and its references. documentReadBack is the rendering the seed stored, read back by its own
		// parse, which the advice's blocks read in place of parsing the same markdown again
		// (DocumentBlocksFor).
		seedCtx := documentCtx
		if gate != nil {
			seedCtx = docs.WithSeedSchema(documentCtx, gateSchema)
		}
		specWrite, err = docs.WriteDocumentText(seedCtx, s.Deps.Docs, artifactID, markdown, actor, nil, true, nil)
		if errors.Is(err, docs.ErrSeedOvertaken) {
			ledger.Discard()
			if err := ctx.Err(); err != nil {
				return CreatedIssue{}, err
			}
			if err := tx.Rollback(ctx); err != nil {
				return CreatedIssue{}, err
			}
			gate()
			if err := refuseNearCopy(); err != nil {
				return CreatedIssue{}, err
			}
			continue
		}
		if err != nil {
			return CreatedIssue{}, err
		}
		break
	}
	markdown = specWrite.Markdown
	documentReadBack := specWrite.ReadBack
	specChanges, specBlocks := specWrite.Changes, specWrite.Blocks
	var parentRef *string
	if parentKey != "" {
		parentRef = &parentKey
	}
	// A new issue is in triage (the column's default), and its row - its labels and its parent -
	// is not written yet (WriteAdviceBefore).
	advice := documentkit.Of(s.Server).WriteAdviceBefore(
		ctx, tx, core.RouteName(ctx), key, actor, model.IssueStatusTriage,
		documentkit.AdviceIssueRow{Project: input.Project, Parent: parentRef, Labels: labels}, documentkit.AdviceAsks{},
	)

	// The write phase: the statements from here on run back to back.
	var written int
	var projectDefaultAssignee string
	if err := tx.QueryRow(ctx, `
		update projects
		set next_number = next_number + 1
		where key = $1
		-- default_assignee as it stands: the column names a person and refuses nothing, so the
		-- chain's last step always lands and this statement reads no other table for it.
		returning next_number - 1, default_assignee
	`, input.Project).Scan(&written, &projectDefaultAssignee); err != nil {
		return CreatedIssue{}, err
	}
	if written != number {
		return CreatedIssue{}, fmt.Errorf("project %s numbered issue %d under its owner lock, not the %d it read", input.Project, written, number)
	}
	// The project's stored default is the chain's last step, and this update already holds the
	// project row: the decision moves below it so the create takes no round trip and no lock of
	// its own for it.
	switch {
	case outage != nil:
		// The outage issue goes to the project's default as this transaction read it, under the
		// project lock; the column is not null and never empty (20261111210103).
		assignee = &projectDefaultAssignee
	case assignee == nil && !input.Unassigned:
		assignee = defaultAssignee(actor, parentAssignee, projectDefaultAssignee)
	}
	issueRank, err := boardrank.NewIssueRank(ctx, tx, input.Project, boardParent)
	if err != nil {
		return CreatedIssue{}, err
	}
	// The issue's node and its spec's node go in before the two rows, in one write that takes
	// them in the store's order, each in the issue's project; what that write states waits for
	// the issue.created event below (graphstore.QueueCaused). It is one of the create's inline
	// writes, before the ledger's: the spec's version and block index run at Commit, and the
	// index's projection rows name the spec's node. The node write and the issue's row go to the
	// server as one batch (store.WriteBatch), the node write first: the node write adds no round
	// trip while the create holds its transaction id, which the xid window tests count.
	// Both nodes are ones this write creates (graphstore.Created).
	issueNodes := graphstore.PlanUncaused([]graphstore.Node{
		graphstore.Created(graphstore.IssueNode(key, input.Project, actor, createdAt)),
		graphstore.Created(graphstore.ArtifactNode(specRef, input.Project, "", actor, createdAt)),
	}, nil)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, issueNodes)
		b.Queue("", store.LimitSaveLocks)
		b.Queue("", `
			insert into issues (key, project_key, number, title, parent_key, created_by, labels, priority, rank, assignee, repo, due_date)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		`, key, input.Project, number, input.Title, parentRef, actorJSON, labels, priority, issueRank, assignee, repo, dueDate)
		return nil
	}); err != nil {
		return CreatedIssue{}, valueLockRefusal(err)
	}
	if trees != nil {
		trees.Created(key)
	}
	if err := writeBlockedBy(ctx, tx, trees, key, input.Project, callerProject, waits, waits.Targets, nil); err != nil {
		return CreatedIssue{}, err
	}
	// The new issue holds no relation, so every id it names is stated and none is retracted.
	if len(advances) > 0 {
		if err := writeIssueAdvances(ctx, tx, key, nil, advances, actor, s.Clock().Now().UTC()); err != nil {
			return CreatedIssue{}, err
		}
	}
	if componentsProvided {
		if err := writeIssueComponents(ctx, tx, key, input.Project, *components); err != nil {
			return CreatedIssue{}, err
		}
	}
	if input.External != "" {
		if _, err := tx.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, $3)
		`, key, external.link.URL, external.link.Kind); err != nil {
			if !IsUniqueViolation(err) {
				return CreatedIssue{}, valueLockRefusal(err)
			}
			if err := tx.Rollback(ctx); err != nil {
				return CreatedIssue{}, err
			}
			return s.externalIssueOfRace(ctx, input, external, actor, handOver)
		}
	}

	if _, err := tx.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4, $5)
	`, artifactID, key, input.Project, actorJSON, createdAt); err != nil {
		return CreatedIssue{}, err
	}
	issue, err := s.LoadIssue(ctx, tx, key)
	if err != nil {
		return CreatedIssue{}, err
	}
	issue.LastSeq++
	// A new issue's blocked_by edges move each blocker's count, beside what its spec cites.
	blockerChanges, err := IssueEdgeChanges(ctx, tx, UnsetIssue, issue, false)
	if err != nil {
		return CreatedIssue{}, err
	}
	// A new issue changed every field it holds a value in, measured from an issue with none.
	payload, err := NewIssueEventPayload(ctx, tx, issue, refs.MergeChanges(specChanges, blockerChanges), IssueChangedFields(UnsetIssue, issue))
	if err != nil {
		return CreatedIssue{}, err
	}
	payload.Forced = outcome.Forced
	payload.P0Role = p0Role
	if opening != nil && (issue.ResolvedRepo == nil || !strings.EqualFold(*issue.ResolvedRepo, opening.Repository)) {
		opening.Kind = ""
	}
	payload.OpeningGitHubReference = opening
	// The issue.created event and its stamp of the spec's new edges follow the spec's queued
	// writes: the stamp needs the index's edges written, and the document's pending-settlement row
	// comes before the event.
	event, err := s.QueueStampedEvent(ledger, model.IssueCreated.New(core.IssueOwner(key).Event(actor), actor, payload), "artifact", artifactID)
	if err != nil {
		return CreatedIssue{}, err
	}
	// What the spec's block index stated, and what the issue's and the spec's node write stated,
	// wait for the issue's own event, queued right after it: that event is the cause every node
	// and tuple of both writes carries (graphstore.QueueCaused).
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNodes, graphstore.LatestEvent)
		graphstore.QueueCaused(b, specBlocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return CreatedIssue{}, err
	}
	if err := s.QueueRankOrderChanges(ledger, movedOrders); err != nil {
		return CreatedIssue{}, err
	}
	var outageComment *model.Event
	if outage != nil {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
			return CreatedIssue{}, err
		}
		outageComment, _, err = conversationkit.Of(s.Server).QueueIssueComment(ctx, tx, ledger, core.IssueOwner(key), actor, outage.Comment)
		if err != nil {
			return CreatedIssue{}, err
		}
	}
	nearCopyRecord.Issue = key
	if recordInTx {
		if err := graphkit.Of(s.Server).WriteNearCopyCheck(ctx, tx, nearCopyRecord, outcome.Check); err != nil {
			return CreatedIssue{}, err
		}
	}
	if outage != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			return outage.After(b, key, projectDefaultAssignee)
		}); err != nil {
			return CreatedIssue{}, err
		}
	}
	if advice != nil && input.SeededSpec() != "" {
		advice.DocumentBlocks = documentkit.DocumentBlocksFor(documentReadBack, markdown)
	}
	answered := func(suggestions *displaymodel.Suggestions) CreatedIssue {
		suggestions.TitleMatches = outcome.TitleMatches
		suggestions.LikelyDuplicate = outcome.LikelyDuplicate
		suggestions.NearCopyCheck = outcome.NearCopyCheck
		return CreatedIssue{Issue: issue, Advice: advice, Suggestions: suggestions}
	}
	published := func() []model.Event {
		appended := []*model.Event{event}
		if outageComment != nil {
			appended = append(appended, outageComment)
		}
		return core.AppendedEvents(appended...)
	}
	going := s.GoingIssueCommit(ctx, "create", model.Issue{}, key, http.StatusCreated)
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx, ofDocuments []model.Event) error {
		if outage == nil {
			ProjectWrittenIssue(ctx, tx, &issue)
		}
		if going != nil {
			if err := going(ctx, tx); err != nil {
				return err
			}
		}
		stored := slices.Concat(ofDocuments, published())
		if outage != nil {
			return handOver(tx, CreatedIssue{Issue: issue}, stored)
		}
		return handOver(tx, answered(searchkit.ReplayedSuggestions()), stored, "advice.suggestions")
	}); err != nil {
		return CreatedIssue{}, err
	}
	committed := s.Clock().Now()
	// A seeded spec never passed through a live edit, so nothing has queued the document
	// closer that indexes its ask blocks and repairs block ids; queue it now that the
	// transaction is durable.
	s.Deps.Docs.ScheduleSettlement(artifactID)
	s.PublishAt(ctx, ledger.CommittedAt(), published()...)
	if outage != nil {
		return CreatedIssue{Issue: issue}, nil
	}
	if !recordInTx {
		graphkit.Of(s.Server).RecordNearCopyCheck(ctx, nearCopyRecord, outcome.Check)
	}
	// The check runs after the write commits, for the caller's own access (relatedCheckOf). Its
	// result rides the advice even if the advice read fails. Its time runs from the commit, so the
	// access-log line's related_check_ms holds the work above since then and the check's
	// related_checks row write; its wait on its meaning half ends once the gate's time and that
	// time have together taken the write's search budget (WriteMeaningDeadline).
	var gateTook time.Duration
	if nearCopyStep.MS != nil {
		gateTook = time.Duration(*nearCopyStep.MS) * time.Millisecond
	}
	suggestions, answerMS := searchkit.Of(s.Server).RelatedCheckFor(ctx, writer.Caller, searchkit.RelatedInput{
		Project:   input.Project,
		Text:      input.Title + "\n" + markdown,
		Title:     input.Title,
		Source:    searchkit.SuggestionSource{Kind: "issue", IssueKey: key, Actor: actor},
		Record:    true,
		MeaningBy: searchkit.Of(s.Server).WriteMeaningDeadline(committed, gateTook),
		Embedding: embedding,
	})
	answeredAt := s.Clock().Now()
	accesslog.NoteCreateSteps(ctx, nearCopyStep, accesslog.CreateStep{
		Step: accesslog.CreateStepRan, MS: searchkit.Milliseconds(answeredAt.Sub(committed)), AnswerMS: answerMS,
		EmbedMS: embedding.Took(answeredAt),
	})
	return answered(suggestions), nil
}

var errExternalIssueExists = errors.New("another create made the issue of this external reference")

type issueCreateOpening struct {
	parentProject  string
	parentAssignee *string
	trees          *treelocks.Trees
	movedOrders    []string
	number         int
	artifactID     string
}

func (s *Server) openIssueCreate(
	ctx context.Context, tx pgx.Tx, input CreateIssueInput, create IssueCreate, callerProject core.ProjectTie,
) (opened issueCreateOpening, err error) {
	if reference := create.external.reference; reference != "" {
		if err := lockExternalIssueCreation(ctx, tx, reference); err != nil {
			return opened, err
		}
		repo, number, _ := strings.Cut(reference, "#")
		if err := lockGitHubIssueLinks(ctx, tx, []string{githubIssueLockKey(repo, number)}); err != nil {
			return opened, err
		}
		_, err := externalIssueForImport(ctx, tx, input.External, input.Project, repo, number)
		if err == nil {
			return opened, errExternalIssueExists
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return opened, err
		}
	}
	blockers, parentKey := create.Waits.Targets, create.ParentKey
	if len(blockers) > 0 || parentKey != "" {
		if err := RefuseUnseenDependencies(ctx, tx, callerProject, create.Waits, parentKey); err != nil {
			return opened, err
		}
		if opened.trees, err = s.LockDependencyWrite(ctx, tx, createTrees(parentKey, blockers), apicode.DependencyCycle); err != nil {
			return opened, err
		}
	}
	if parentKey != "" {
		if opened.parentProject, opened.parentAssignee, err = ReadCreateParent(ctx, tx, callerProject, parentKey); err != nil {
			return opened, err
		}
		if err := opened.trees.Hold(ctx, []string{parentKey}); err != nil {
			return opened, err
		}
		if err := CreateParentStatusConflict(ctx, tx, s.Deps.ParentStatusRule, parentKey); err != nil {
			return opened, err
		}
	}
	seeds := make([]deliveryrank.Seed, len(blockers))
	for index, blocker := range blockers {
		seeds[index] = deliveryrank.Seed{Issue: blocker, Moves: true}
	}
	ranks, err := s.LockRankProjects(ctx, tx, seeds)
	if err != nil {
		return opened, err
	}
	opened.movedOrders = ranks.Moved
	if err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(input.Project), `
		select next_number, gen_random_uuid()::text from projects where key = $1
	`, []any{input.Project}, &opened.number, &opened.artifactID); err != nil {
		return opened, err
	}
	store.ClaimNewOwner(tx, store.IssueOwner(fmt.Sprintf("%s-%d", input.Project, opened.number)))
	return opened, boardrank.Lock(ctx, tx, input.Project)
}

// readCreateParent reads, under a create's locks, the parent that the create names: the project
// of that issue and its assignee. A parent may be an issue of any project. caller is the
// project that the request's credential is bound to. A parent that
// no issue holds answers parentNotFound. A credential that names one project is asked about the
// parent again here, under the locks, as RefuseUnseenDependencies asked before them, and this read
// is the final check. A parent of a private project
// that the credential does not name answers parentNotFound too, as a parent that does not exist.
func ReadCreateParent(ctx context.Context, q core.Queryer, caller core.ProjectTie, parent string) (string, *string, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var project string
	var assignee *string
	var private bool
	err := q.QueryRow(ctx, access.IssueProjectQuery, parent).Scan(&project, &private, &assignee)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, parentNotFound(parent)
	}
	if err != nil {
		return "", nil, err
	}
	if caller.Tied() && !access.CredentialCovers(core.ListedCredential(ctx, caller), project, private) {
		return "", nil, parentNotFound(parent)
	}
	return project, assignee, nil
}

func CreateParentStatusConflict(ctx context.Context, q core.Queryer, rule core.ParentStatusRule, parentKey string) error {
	if !rule.On() {
		return nil
	}
	chain, err := readRuleChain(ctx, q, parentKey)
	if err != nil {
		return err
	}
	if conflict := createParentConflict(chain, rule); conflict != nil {
		return conflict
	}
	return nil
}

// nearCopyOutcome is everything the near-copy gate decides for one create, settled once by
// runNearCopyGate and then only copied: the 409 the create is refused with, what the
// issue.created event records, what the response tells the filer, and the near_copy_checks row.
// The zero value is the create the gate never ran for - an external create or an outage's - which
// records nothing and says nothing, so no reader of the event log is told of a check that was never
// made.
type nearCopyOutcome struct {
	// Refuse is what a 409 POSSIBLE_DUPLICATE names, and is empty on every create that goes in:
	// a create the gate refuses is never written.
	Refuse []model.DuplicateCandidate
	// Forced is what the issue.created event stores about a create that went in with `force`, in
	// the three states dispatch://INFRA-1160/spec#b-r3 names:
	//
	//	forced past a refusal       {"past": ["INFRA-724"]}
	//	the check did not answer    {"past": []}
	//	the refusal would not have stopped it, no force, or no check  nothing
	//
	// Past carries no omitempty, so the empty list survives the write and a reader can tell the
	// second state from the third. The weekly count reads it from the event.
	Forced *model.ForcedCreate
	// TitleMatches is advice.suggestions.title_matches: the issues a forced create went past,
	// which every released client prints as a near copy it forced past. An unforced create never
	// fills it, whatever the gate found - its nudge rides in LikelyDuplicate, a field of its own,
	// because Dispatch deploys before the CLI reaches agents and a nudge carried here would tell
	// every nudged filer it forced past something it did not.
	TitleMatches []model.DuplicateCandidate
	// LikelyDuplicate is advice.suggestions.likely_duplicate: the closest open issue of an
	// unforced create the gate nudged rather than refused.
	LikelyDuplicate *model.DuplicateCandidate
	// NearCopyCheck is advice.suggestions.near_copy_check: why the create went in unchecked,
	// empty when the gate answered.
	NearCopyCheck string
	// Check is the gate's answer as its near_copy_checks row records it (RecordNearCopyCheck),
	// nil for a create the gate never ran for.
	Check *graphkit.NearCopyCheck
	Step  accesslog.CreateStep
}

// runNearCopyGate runs the gate for a create by who, the creator, and settles every record of it at
// once. ctx carries the request's caller, whose access the gate reads in its own snapshot
// (snapshotViewerOf), so it names no issue that the caller could read only before. Only a create the
// gate covers reaches it: CreateIssue leaves the zero outcome for an external create and for an
// outage's, whose gate never runs.
//
// The four states are the gate's own: it did not answer, it found nothing to say, it found a
// refusal the create forced past, or it found one the create is refused with. Each sets what
// that state records and leaves the rest zero, so no site downstream reads `force` or `external`
// again and no record can disagree with another.
func (s *Server) runNearCopyGate(
	ctx context.Context, who model.Actor, project, title, spec string, ancestors []string, force bool,
) nearCopyOutcome {
	s.Hooks.BeforeNearCopyGate()
	gate := graphkit.Of(s.Server).DuplicateGate(ctx, who, project, title, spec, ancestors)
	refusals := gate.Refusals()
	check := &graphkit.NearCopyCheck{Force: force, Candidates: gate.Candidates, ReadMS: gate.ReadMS, ReadStage: gate.ReadStage}
	step := gate.Step()
	switch {
	case !gate.Answered():
		check.Outcome, check.Reason = graphkit.NearCopyNotMade, gate.NotMade
		outcome := nearCopyOutcome{NearCopyCheck: graphkit.Of(s.Server).NearCopyNotMadeNote(gate.NotMade), Check: check, Step: step}
		if force {
			outcome.Forced = &model.ForcedCreate{Past: []string{}}
		}
		return outcome
	case len(refusals) == 0:
		check.Outcome = graphkit.NearCopyPassed
		if force {
			return nearCopyOutcome{Check: check, Step: step}
		}
		nudge := gate.Nudge()
		if nudge != nil {
			check.Outcome = graphkit.NearCopyNudged
		}
		return nearCopyOutcome{LikelyDuplicate: nudge, Check: check, Step: step}
	case !force:
		check.Outcome = graphkit.NearCopyRefused
		return nearCopyOutcome{Refuse: refusals, Check: check, Step: step}
	}
	check.Outcome = graphkit.NearCopyForced
	past := make([]string, 0, len(refusals))
	for _, candidate := range refusals {
		past = append(past, candidate.Key)
	}
	return nearCopyOutcome{Forced: &model.ForcedCreate{Past: past}, TitleMatches: refusals, Check: check, Step: step}
}

// unrecorded is the outcome of a refusal whose near_copy_checks row could not be written: a
// check not made (reason unrecorded), which lets the create go in, as a read past the gate's
// bound does. Its row keeps the candidates the refusal read, and the note names the issue the
// refusal would have named, so the filer can still read it and fold the create into it.
func (outcome nearCopyOutcome) unrecorded() nearCopyOutcome {
	check := *outcome.Check
	check.Outcome, check.Reason = graphkit.NearCopyNotMade, graphkit.NearCopyNotMadeUnrecorded
	return nearCopyOutcome{NearCopyCheck: graphkit.NearCopyCheckUnrecorded(outcome.Refuse[0]), Check: &check}
}

// externalIssueForImport finds an existing import and checks that it belongs to the destination
// project before its key can be returned to the caller.
func externalIssueForImport(ctx context.Context, q core.Queryer, ref, project, repo, number string) (string, error) {
	keys, err := externalLinkHolders(ctx, q, repo, number)
	if err != nil {
		return "", fmt.Errorf("read the issues that hold %s: %w", ref, err)
	}
	key, err := importedIssueKey(ctx, ref, keys)
	if err != nil {
		return "", err
	}
	return key, ExternalProjectRefusal(ctx, q, ref, key, project)
}

func ExternalProjectRefusal(ctx context.Context, q core.Queryer, ref, key, project string) error {
	ownerProject, err := issues.ProjectOf(ctx, q, key)
	if err != nil {
		return fmt.Errorf("read the project of %s, which holds %s: %w", key, ref, err)
	}
	if ownerProject == project {
		return nil
	}
	linked := fmt.Sprintf("%s of project %s", key, ownerProject)
	if viewer, held := core.ViewerFrom(ctx); held && !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, ownerProject) {
		linked = core.HiddenLinkHolder
	}
	return core.Errorf(apicode.ExternalProjectMismatch, "%s is already linked to %s, so it cannot be imported into project %s", ref, linked, project)
}

// existingIssue is the answer of a create naming a GitHub issue Dispatch already holds: that issue.
// Nothing was created, so no related-item check is made, and the result says so (and the check is
// recorded as not made, reason already_exists).
func (s *Server) existingIssue(
	ctx context.Context,
	existingKey string,
	project string,
	actor model.Actor,
	opening *model.OpeningGitHubReference,
	handOver HandCreated,
) (CreatedIssue, error) {
	var existingStatus string
	adviceReadTx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwnerAndRead(ctx, tx, store.IssueOwner(existingKey), `
			select status from issues where key = $1
		`, []any{existingKey}, &existingStatus)
	})
	if err != nil {
		return CreatedIssue{}, err
	}
	defer adviceReadTx.Rollback(ctx)
	existing, err := s.LoadIssue(ctx, adviceReadTx, existingKey)
	if err != nil {
		return CreatedIssue{}, err
	}
	var verified model.Event
	if opening != nil && existing.ResolvedRepo != nil && strings.EqualFold(*existing.ResolvedRepo, opening.Repository) {
		current, err := workflowstore.ReadOpeningGitHubReference(ctx, adviceReadTx, existingKey, existing.ResolvedRepo)
		if err != nil {
			return CreatedIssue{}, err
		}
		if current != nil && current.Number == opening.Number && strings.EqualFold(current.Repository, opening.Repository) &&
			(current.Kind == "" || current.Kind == "pull_request" && opening.Kind == current.Kind &&
				current.RepositoryID == 0 && current.PullID == 0 && opening.RepositoryID > 0 && opening.PullID > 0) {
			payload, err := NewIssueEventPayload(ctx, adviceReadTx, existing, model.ReferenceChanges{}, []string{"opening_github_reference"})
			if err != nil {
				return CreatedIssue{}, err
			}
			payload.OpeningGitHubReference = opening
			verified, err = s.AppendEvent(ctx, adviceReadTx, model.IssueUpdated.New(core.IssueOwner(existingKey).Event(actor), actor, payload))
			if err != nil {
				return CreatedIssue{}, err
			}
		}
	}
	advice := documentkit.Of(s.Server).WriteAdvice(
		ctx, adviceReadTx, core.RouteName(ctx), existingKey, actor, documentkit.AdviceAsks{}, existingStatus, "", false,
	)
	check := searchkit.NotRunRelatedCheck(searchkit.RelatedInput{
		Project: project,
		Source:  searchkit.SuggestionSource{Kind: "issue", IssueKey: existingKey, Actor: actor},
	}, searchkit.RelatedReasonAlreadyExists, "Dispatch already holds this issue; nothing was created")
	stored := &pgx.Batch{}
	check.Queue(stored)
	if err := adviceReadTx.SendBatch(ctx, stored).Close(); err != nil {
		return CreatedIssue{}, err
	}
	var appended []model.Event
	if verified.ID != 0 {
		existing.LastSeq = verified.Seq
		appended = append(appended, verified)
	}
	ProjectWrittenIssue(ctx, adviceReadTx, &existing)
	found := CreatedIssue{Issue: existing, Existing: true, Advice: advice, Suggestions: check.Suggestions}
	if err := handOver(adviceReadTx, found, appended); err != nil {
		return CreatedIssue{}, err
	}
	if err := adviceReadTx.Commit(ctx); err != nil {
		return CreatedIssue{}, err
	}
	s.Publish(ctx, appended...)
	return found, nil
}

func IsUniqueViolation(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.UniqueViolation)
}
