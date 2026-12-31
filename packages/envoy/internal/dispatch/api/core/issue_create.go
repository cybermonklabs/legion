package core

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
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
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
			return nil, Errorf(apicode.InvalidPriority, "priority must be an integer from 0 to 3 or null")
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
	waits     IssueWaitsInput
	// Advances is the priorities the new issue advances, a list of priority ids. A create
	// carries the whole list and no revision, and is never refused for it: the issue holds no
	// relation yet, so there is no read to be answering (refuseAdvancesRevision).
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

func (input CreateIssueInput) seededSpec() string {
	if input.Spec == nil || strings.TrimSpace(*input.Spec) == "" {
		return ""
	}
	return *input.Spec
}

// outageCreate is supplied only by the authenticated server-internal outage route.
// After queues its mapping and effect with the new issue in the ledger transaction.
type OutageCreate struct {
	Item    int64
	Comment string
	Before  func(context.Context, pgx.Tx) (bool, error)
	Retry   func()
	After   func(b *store.WriteBatch, key, assignee string) error
}

// createIssueFrom is the create both versions of POST issues make of the body each has read, with
// outage nil, and the create of the dedicated outage route (outageJoin), with its hook.
func (s *Server) CreateIssueFrom(w http.ResponseWriter, r *http.Request, input CreateIssueInput, outage *OutageCreate) {
	const (
		fixtureEntry = iota
		fixtureOpenAndRead
		fixtureWriteSpec
		fixtureQueueIssue
		fixtureCommit
		fixturePublishAndAdvise
		fixtureAnswer
		fixturePhases
	)
	var fixtureDurations [fixturePhases]time.Duration
	var fixtureClock time.Time
	_, fixture := r.Context().Value(fixtureNearCopyKey{}).(func(bool))
	if fixture {
		fixtureClock = time.Now()
	}
	measureFixture := func(phase int) {
		if fixture {
			now := time.Now()
			fixtureDurations[phase] += now.Sub(fixtureClock)
			fixtureClock = now
		}
	}
	r, ok := s.WithDocumentWriter(w, r)
	if !ok {
		return
	}
	// The caller's credential rides with the actor the create records, which carries none
	// (model.Actor.Recorded), for the p0 check below. The one project the credential names rides
	// with the writer too (callerProject), for the project checks, as the PATCH reads it.
	caller, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.Project = strings.TrimSpace(input.Project)
	if err := refuseIssueCreateWithoutScope(s.Deps.IssueCreateScope, caller, input.Project,
		outage == nil, outage != nil, outage != nil && s.outageIssueGranted(input.Project)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor := caller.Actor
	create, err := s.readIssueCreate(r.Context(), s.Database(), caller, input, outage != nil, apiform.LoneCRWarner(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if create.existing != "" {
		s.answerExistingExternalCreate(w, r, input, create.external, create.existing, actor)
		return
	}
	input.Title = create.title
	waits, blockers, advances, assignee := create.waits, create.waits.targets, create.advances, create.assignee
	parentKey, labels, priority := create.parentKey, create.labels, create.priority
	components, componentsProvided, repo, dueDate := create.components, create.componentsProvided, create.repo, create.dueDate
	callerProject, external := caller.CallerProject, create.external
	spec := ""
	if input.Spec != nil {
		spec = *input.Spec
	}
	var embedding *relatedEmbedding
	if outage == nil {
		embedding = s.startRelatedEmbedding(r.Context(), input.Title+"\n"+spec)
	}
	defer embedding.end()
	var outcome nearCopyOutcome
	var nearCopyRecord nearCopyCheckRow
	recordInTx := false
	nearCopyStep := accesslog.CreateStep{Step: accesslog.CreateStepExternal}
	relatedRefused := accesslog.CreateStep{Step: accesslog.CreateStepRefused}
	refuseNearCopy := func() bool {
		if len(outcome.Refuse) == 0 {
			return false
		}
		if s.recordNearCopyRefusal(r.Context(), nearCopyRecord, outcome.Check) {
			WriteBody(w, r, apicode.PossibleDuplicate, 0, func(name string) any {
				return IssueDuplicateError{
					Candidates: outcome.Refuse,
					Code:       name,
					Error:      PossibleDuplicateText(outcome.Refuse[0]),
				}
			})
			return true
		}
		outcome = outcome.unrecorded()
		recordInTx = true
		return false
	}
	var gate func()
	var gateSchema pmdoc.Schema
	if outage == nil && input.External == "" {
		ancestors := []string{}
		if parentKey != "" {
			chain, err := refs.IssueAncestors(r.Context(), s.Deps.Store.Pool, parentKey)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			ancestors = append([]string{parentKey}, chain...)
		}
		if plan := GoingMutation(r.Context()); plan != nil {
			ancestors = append(ancestors, plan.made...)
		}
		rowID := s.newNearCopyRowID()
		gate = func() {
			gateSchema = pmdoc.ServedSchema()
			outcome = s.runNearCopyGate(r.Context(), actor, input.Project, input.Title, spec, ancestors, input.Force)
			step := outcome.Step
			if nearCopyStep.MS != nil {
				waited := *nearCopyStep.MS + *step.MS
				step.MS = &waited
			}
			nearCopyStep = step
			accesslog.NoteCreateSteps(r.Context(), nearCopyStep, relatedRefused)
			if recordInTx && len(outcome.Refuse) > 0 {
				outcome = outcome.unrecorded()
			}
			nearCopyRecord = newNearCopyCheckRow(rowID, input.Project, actor, input.Title, spec, parentKey, outcome.Check)
		}
		gate()
		if refuseNearCopy() {
			return
		}
	}
	if outage == nil && gate == nil {
		accesslog.NoteCreateSteps(r.Context(), nearCopyStep, relatedRefused)
	}

	externalRepo, externalNumber, explicitPull := external.opening()
	opening, err := s.prepareOpeningImport(r.Context(), input.Project, parentKey, repo, externalRepo, externalNumber, explicitPull)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actorJSON, err := EncodeJSON(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	changesGraph := len(blockers) > 0 || parentKey != ""
	if changesGraph {
		MarkDependencyWrite(r.Context())
	}
	markdown := input.seededSpec()
	var tx pgx.Tx
	var trees *treelocks.Trees
	var ledger *docs.Ledger
	var documentCtx context.Context
	var specWrite docs.WrittenText
	var parentAssignee *string
	var parentProject, boardParent, p0Role, artifactID, key, specRef string
	var number int
	var createdAt time.Time
	var rankOrdersBefore rankOrders
	overtaken := false
	backOffs := 0
	measureFixture(fixtureEntry)
	for {
		tx, err = s.Begin(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		defer tx.Rollback(r.Context())
		if external.reference != "" {
			if err := lockExternalIssueCreation(r.Context(), tx, external.reference); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			referenceRepo, referenceNumber, _ := strings.Cut(external.reference, "#")
			if err := lockGitHubIssueLinks(r.Context(), tx, []string{githubIssueLockKey(referenceRepo, referenceNumber)}); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			_, err := externalIssueForImport(r.Context(), tx, input.External, input.Project, referenceRepo, referenceNumber)
			switch {
			case err == nil:
				s.answerExternalCreateRace(w, r, tx, input, external, actor)
				return
			case !errors.Is(err, pgx.ErrNoRows):
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		// The trees come before the project's owner lock and the number, which every other create of
		// the project waits for, and before the try of its rank key. A new issue with no parent and no
		// blocker needs none: nothing can name it before it commits. A pass that ends lets go of its
		// trees, so each takes its own.
		if changesGraph {
			if err := RefuseUnseenDependencies(r.Context(), tx, callerProject, waits, parentKey); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if trees, err = s.LockDependencyWrite(r.Context(), tx, createTrees(parentKey, blockers), apicode.DependencyCycle); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		parentProject, parentAssignee, boardParent = "", nil, ""
		if parentKey != "" {
			parentProject, parentAssignee, err = readCreateParent(r.Context(), tx, callerProject, parentKey)
			if err == nil {
				err = trees.Hold(r.Context(), []string{parentKey})
			}
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if err := createParentStatusConflict(r.Context(), tx, s.Deps.ParentStatusRule, parentKey); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		// Take the project owner lock before authorizing against its controller row. A
		// publication or clear takes these locks in the same order.
		rankOrdersBefore, err = s.LockRankOrders(r.Context(), tx, blockers, actor, input.Project)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		// The board rank key comes after the owner locks, in the published lock order (advisorystore)
		// and as a create of release 59.7.2 or earlier takes them, and only by a try. A board move holds
		// the key while it waits for issue owners, and a read mark or an issue write holds an issue
		// owner while it waits for its project's, so a create that waited for the key while it held the
		// project's owner could close that ring. A create that finds the key held lets go of
		// everything, waits for the key alone and starts again (boardrank.WaitKey).
		if err := boardrank.TryRankKeys(r.Context(), tx, []string{input.Project}); err != nil {
			var contended *boardrank.Contended
			if !errors.As(err, &contended) {
				s.WriteHandlerError(w, r, err)
				return
			}
			if err := tx.Rollback(r.Context()); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			err := s.backOff(r.Context(), input.Project, &backOffs)
			var pool *store.Pool
			if err == nil {
				pool, err = s.ReadyPool()
			}
			if err == nil {
				err = boardrank.WaitKey(r.Context(), pool, contended)
			}
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			continue
		}
		if err := tx.QueryRow(r.Context(), `
			select next_number, gen_random_uuid()::text from projects where key = $1
		`, input.Project).Scan(&number, &artifactID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if outage != nil {
			retry, err := outage.Before(r.Context(), tx)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if retry {
				if err := tx.Rollback(r.Context()); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				outage.Retry()
				return
			}
		}
		p0Role = ""
		if outage == nil {
			p0Role, err = refuseP0WithoutScope(r.Context(), tx, caller, input.Project, priority, nil)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if parentKey != "" {
			// The p0 check of a new issue with no priority under a P0 parent again, under the
			// tree lock that every write of a priority or a parent takes, so the chain above
			// the parent is the one this create commits under: this is the check that decides.
			if priority == nil {
				p0Role, err = refuseNewChildP0WithoutScope(r.Context(), tx, caller, input.Project, parentKey)
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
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
			if err := refuseParentTooDeep(r.Context(), tx, "", parentKey); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		// The create's read phase (INFRA-636): the spec's parse, render and encoding (SeedText), its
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
		createdAt, err = graphstore.StatementTime(r.Context(), tx, graphstore.KindArtifact, specRef)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		documentCtx, ledger = s.Deps.Docs.Join(r.Context(), tx)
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
		// (documentBlocksFor).
		seedCtx := documentCtx
		if gate != nil {
			seedCtx = docs.WithSeedSchema(documentCtx, gateSchema)
		}
		measureFixture(fixtureOpenAndRead)
		specWrite, err = docs.WriteDocumentText(seedCtx, s.Deps.Docs, artifactID, markdown, actor, nil, true, nil)
		measureFixture(fixtureWriteSpec)
		if errors.Is(err, docs.ErrSeedOvertaken) {
			ledger.Discard()
			if err := tx.Rollback(r.Context()); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if overtaken {
				s.WriteHandlerError(w, r, docs.ErrSchemaChangedDuringWrite)
				return
			}
			overtaken = true
			gate()
			if refuseNearCopy() {
				return
			}
			continue
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		break
	}
	s.noteBackOffs(r.Context(), input.Project, backOffs)
	markdown = specWrite.Markdown
	documentReadBack := specWrite.ReadBack
	specChanges, specBlocks := specWrite.Changes, specWrite.Blocks
	var parentRef *string
	if parentKey != "" {
		parentRef = &parentKey
	}
	// A new issue is in triage (the column's default), and its row - its labels and its parent -
	// is not written yet (writeAdviceBefore).
	advice := s.writeAdviceBefore(
		r.Context(), tx, RouteName(r.Context()), key, actor, model.IssueStatusTriage,
		adviceIssueRow{project: input.Project, parent: parentRef, labels: labels}, adviceAsks{},
	)

	// The write phase: the statements from here on run back to back.
	var written int
	var projectDefaultAssignee string
	if err := tx.QueryRow(r.Context(), `
		update projects
		set next_number = next_number + 1
		where key = $1
		-- default_assignee as it stands: the column names a person and refuses nothing
		-- (store/migrations/20261111210103_projects_default_assignee_not_null.up.sql), so the
		-- chain's last step always lands and this statement reads no other table for it.
		returning next_number - 1, default_assignee
	`, input.Project).Scan(&written, &projectDefaultAssignee); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if written != number {
		s.WriteHandlerError(w, r, fmt.Errorf("project %s numbered issue %d under its owner lock, not the %d it read", input.Project, written, number))
		return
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
	issueRank, err := boardrank.NewIssueRank(r.Context(), tx, input.Project, boardParent)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	// The issue's node and its spec's node go in before the two rows, in one write that takes
	// them in the store's order, each in the issue's project; what that write states waits for
	// the issue.created event below (graphstore.QueueCaused). It is one of the create's inline
	// writes, before the ledger's: the spec's version and block index run at Commit, and the
	// index's projection rows name the spec's node. The node write and the issue's row go to the
	// server as one batch (store.WriteBatch), the node write first, as createStoredMessage writes
	// a message's node and row: the node write adds no round trip while the create holds its
	// transaction id, which the xid window tests count.
	// Both nodes are ones this write creates (graphstore.Created).
	issueNodes := graphstore.PlanUncaused([]graphstore.Node{
		graphstore.Created(graphstore.IssueNode(key, input.Project, actor, createdAt)),
		graphstore.Created(graphstore.ArtifactNode(specRef, input.Project, "", actor, createdAt)),
	}, nil)
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, issueNodes)
		b.Queue("", `
			insert into issues (key, project_key, number, title, parent_key, created_by, labels, priority, rank, assignee, repo, due_date)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		`, key, input.Project, number, input.Title, parentRef, actorJSON, labels, priority, issueRank, assignee, repo, dueDate)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if trees != nil {
		trees.Created(key)
	}
	if err := writeBlockedBy(r.Context(), tx, trees, key, input.Project, callerProject, waits); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	// The new issue holds no relation, so every id it names is stated and none is retracted.
	if len(advances) > 0 {
		if err := writeIssueAdvances(r.Context(), tx, key, nil, advances, actor, s.Clock().Now().UTC()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if componentsProvided {
		if err := writeIssueComponents(r.Context(), tx, key, input.Project, *components); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if input.External != "" {
		if _, err := tx.Exec(r.Context(), `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, $3)
		`, key, external.link.URL, external.link.Kind); err != nil {
			if !IsUniqueViolation(err) {
				s.WriteHandlerError(w, r, err)
				return
			}
			s.answerExternalCreateRace(w, r, tx, input, external, actor)
			return
		}
	}

	if _, err := tx.Exec(r.Context(), `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4, $5)
	`, artifactID, key, input.Project, actorJSON, createdAt); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issue, err := s.LoadIssue(r.Context(), tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issue.LastSeq++
	// A new issue's blocked_by edges move each blocker's count, beside what its spec cites.
	blockerChanges, err := IssueEdgeChanges(r.Context(), tx, UnsetIssue, issue, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	// A new issue changed every field it holds a value in, measured from an issue with none.
	payload, err := NewIssueEventPayload(r.Context(), tx, issue, refs.MergeChanges(specChanges, blockerChanges), IssueChangedFields(UnsetIssue, issue))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
	event, err := s.QueueStampedEvent(ledger, model.IssueCreated.New(IssueOwner(key).Event(actor), actor, payload), "artifact", artifactID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	// What the spec's block index stated, and what the issue's and the spec's node write stated,
	// wait for the issue's own event, queued right after it: that event is the cause every node
	// and tuple of both writes carries (graphstore.QueueCaused).
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNodes, graphstore.LatestEvent)
		graphstore.QueueCaused(b, specBlocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var orders []*model.Event
	if err := s.QueueRankOrderChanges(r.Context(), tx, ledger, actor, rankOrdersBefore, &orders); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var outageComment *model.Event
	if outage != nil {
		if err := store.LockOwner(r.Context(), tx, store.IssueOwner(key)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		outageComment, _, err = s.QueueIssueComment(r.Context(), tx, ledger, IssueOwner(key), actor, outage.Comment)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	nearCopyRecord.issue = key
	if recordInTx {
		if err := s.WriteNearCopyCheck(r.Context(), tx, nearCopyRecord, outcome.Check); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if outage != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			return outage.After(b, key, projectDefaultAssignee)
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	measureFixture(fixtureQueueIssue)
	if err := ledger.CommitReading(r.Context(), s.GoingIssueCommit(r.Context(), "create", model.Issue{}, key, http.StatusCreated)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	committed := s.Clock().Now()
	measureFixture(fixtureCommit)
	// A seeded spec never passed through a live edit. Schedule the document closer
	// after the transaction commits if the seed still owes settlement.
	if specWrite.OwesSettlement {
		s.Deps.Docs.ScheduleSettlement(artifactID)
	}
	s.Publish(r.Context(), *event)
	s.Publish(r.Context(), AppendedEvents(orders...)...)
	if outageComment != nil {
		s.Publish(r.Context(), *outageComment)
	}
	if outage != nil {
		WriteJSON(w, http.StatusOK, LegionOutageRecord{Project: input.Project, Item: outage.Item, Issue: key})
		return
	}
	if !recordInTx {
		s.recordNearCopyCheck(r.Context(), nearCopyRecord, outcome.Check)
	}
	if advice != nil && input.seededSpec() != "" {
		advice.DocumentBlocks = documentBlocksFor(documentReadBack, markdown)
	}
	// The check runs after the write commits, for the caller's own access (relatedCheckOf). Its
	// result rides the advice even if the advice read fails. Its time runs from the commit, so the
	// access-log line's related_check_ms holds the work above since then and the check's
	// related_checks row write; its wait on its meaning half ends once the gate's time and that
	// time have together taken the write's search budget (writeMeaningDeadline).
	var gateTook time.Duration
	if nearCopyStep.MS != nil {
		gateTook = time.Duration(*nearCopyStep.MS) * time.Millisecond
	}
	suggestions, answerMS := s.RelatedCheckOf(r, RelatedInput{
		Project:   input.Project,
		Text:      input.Title + "\n" + markdown,
		Title:     input.Title,
		source:    suggestionSource{kind: "issue", issueKey: key, actor: actor},
		record:    true,
		meaningBy: s.writeMeaningDeadline(committed, gateTook),
		embedding: embedding,
	})
	answeredAt := s.Clock().Now()
	measureFixture(fixturePublishAndAdvise)
	accesslog.NoteCreateSteps(r.Context(), nearCopyStep, accesslog.CreateStep{
		Step: accesslog.CreateStepRan, MS: milliseconds(answeredAt.Sub(committed)), AnswerMS: answerMS,
		EmbedMS: embedding.took(answeredAt),
	})
	suggestions.TitleMatches = outcome.TitleMatches
	suggestions.LikelyDuplicate = outcome.LikelyDuplicate
	suggestions.NearCopyCheck = outcome.NearCopyCheck
	ProjectWrittenIssue(r.Context(), s.Deps.Store.Pool, &issue)
	WriteJSON(w, http.StatusCreated, displaymodel.WithSuggestions(issue, advice, suggestions))
	if fixture {
		measureFixture(fixtureAnswer)
		s.Log().InfoContext(r.Context(), "dispatch: tour fixture issue stages", "issue", key,
			"entry_ns", fixtureDurations[fixtureEntry].Nanoseconds(),
			"open_and_read_ns", fixtureDurations[fixtureOpenAndRead].Nanoseconds(),
			"write_spec_ns", fixtureDurations[fixtureWriteSpec].Nanoseconds(),
			"queue_issue_ns", fixtureDurations[fixtureQueueIssue].Nanoseconds(),
			"commit_ns", fixtureDurations[fixtureCommit].Nanoseconds(),
			"publish_and_advise_ns", fixtureDurations[fixturePublishAndAdvise].Nanoseconds(),
			"answer_ns", fixtureDurations[fixtureAnswer].Nanoseconds())
	}
}

// readCreateParent reads, under a create's locks, the parent that the create names: the project
// of that issue and its assignee. A parent may be an issue of any project. caller is the one
// project the request's credential names, empty for a credential that names none. A parent that
// no issue holds answers parentNotFound. A credential that names one project is asked about the
// parent again here, under the locks, as RefuseUnseenDependencies asked before them, and this read
// is the final check. A parent of a private project
// that the credential does not name answers parentNotFound too, as a parent that does not exist.
func readCreateParent(ctx context.Context, q Queryer, caller, parent string) (string, *string, error) {
	defer AuthTimeOf(ctx).Span()()
	var project string
	var assignee *string
	var private bool
	err := q.QueryRow(ctx, `
		select i.project_key, i.assignee, p.visibility = 'private'
		from issues i
		join projects p on p.key = i.project_key
		where i.key = $1
	`, parent).Scan(&project, &assignee, &private)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, parentNotFound(parent)
	}
	if err != nil {
		return "", nil, err
	}
	if caller != "" && !access.CredentialCovers(ListedCredential(ctx, caller), project, private) {
		return "", nil, parentNotFound(parent)
	}
	return project, assignee, nil
}

func createParentStatusConflict(ctx context.Context, q Queryer, rule ParentStatusRule, parentKey string) error {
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

// duplicateGateTimeout bounds the near-copy gate's whole read, on the context and as the read
// transaction's own statement_timeout. Every create waits on it before it is written: past it the
// create goes in and is told that no near-copy check was made, which is what a slow read must cost
// rather than a project nobody can write to.
//
// It is an estimate, not a measurement: 500 ms, taken from a replay of past creates on an idle
// machine (p50 135 ms, p95 228 ms, max 566 ms), cut 9 of INFRA's first 29 creates in production
// (2026-11-17). If production's reads are a uniform multiple of the replay's (about three times,
// which puts the replay's 70th percentile at 500 ms), 2 s covers the replay's slowest read. How long
// each read takes, and the step a read the bound cuts was in, is read from near_copy_checks'
// read_ms and read_stage.
const duplicateGateTimeout = 2 * time.Second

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
	// Check is the gate's answer as its near_copy_checks row records it (recordNearCopyCheck),
	// nil for a create the gate never ran for.
	Check *nearCopyCheck
	Step  accesslog.CreateStep
}

// runNearCopyGate runs the gate for a create by who, the creator, and settles every record of it at
// once. ctx carries the request's caller, whose access the gate reads in its own snapshot
// (snapshotViewerOf), so it names no issue that the caller could read only before. Only a create the
// gate covers reaches it: createIssueFrom leaves the zero outcome for an external create and for an
// outage's, whose gate never runs.
//
// The four states are the gate's own: it did not answer, it found nothing to say, it found a
// refusal the create forced past, or it found one the create is refused with. Each sets what
// that state records and leaves the rest zero, so no site downstream reads `force` or `external`
// again and no record can disagree with another.
func (s *Server) runNearCopyGate(
	ctx context.Context, who model.Actor, project, title, spec string, ancestors []string, force bool,
) nearCopyOutcome {
	if s.NearCopyGateRun != nil {
		s.NearCopyGateRun()
	}
	gate := s.duplicateGate(ctx, who, project, title, spec, ancestors)
	refusals := gate.refusals()
	check := &nearCopyCheck{force: force, candidates: gate.Candidates, readMS: gate.ReadMS, readStage: gate.ReadStage}
	step := gate.step()
	switch {
	case !gate.answered():
		check.outcome, check.reason = NearCopyNotMade, gate.NotMade
		outcome := nearCopyOutcome{NearCopyCheck: s.nearCopyNotMadeNote(gate.NotMade), Check: check, Step: step}
		if force {
			outcome.Forced = &model.ForcedCreate{Past: []string{}}
		}
		return outcome
	case len(refusals) == 0:
		check.outcome = NearCopyPassed
		if force {
			return nearCopyOutcome{Check: check, Step: step}
		}
		nudge := gate.nudge()
		if nudge != nil {
			check.outcome = NearCopyNudged
		}
		return nearCopyOutcome{LikelyDuplicate: nudge, Check: check, Step: step}
	case !force:
		check.outcome = NearCopyRefused
		return nearCopyOutcome{Refuse: refusals, Check: check, Step: step}
	}
	check.outcome = NearCopyForced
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
	check.outcome, check.reason = NearCopyNotMade, NearCopyNotMadeUnrecorded
	return nearCopyOutcome{NearCopyCheck: nearCopyCheckUnrecorded(outcome.Refuse[0]), Check: &check}
}

// externalIssueForImport finds an existing import and checks that it belongs to the destination
// project before its key can be returned to the caller.
func externalIssueForImport(ctx context.Context, q Queryer, ref, project, repo, number string) (string, error) {
	rows, err := q.Query(ctx, `
		select distinct issue_key from issue_external_links where lower(url) = any($1) order by issue_key
	`, externalURLs(repo, number))
	if err != nil {
		return "", fmt.Errorf("read the issues that hold %s: %w", ref, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("read the issues that hold %s: %w", ref, err)
	}
	key, err := oneIssueRefKey(ref, keys)
	if err != nil {
		return "", err
	}
	return key, externalProjectRefusal(ctx, q, ref, key, project)
}

func externalProjectRefusal(ctx context.Context, q Queryer, ref, key, project string) error {
	var ownerProject string
	if err := q.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&ownerProject); err != nil {
		return fmt.Errorf("read the project of %s, which holds %s: %w", key, ref, err)
	}
	if ownerProject == project {
		return nil
	}
	linked := fmt.Sprintf("%s of project %s", key, ownerProject)
	if viewer, held := ViewerFrom(ctx); held && !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, ownerProject) {
		linked = "an issue of another project"
	}
	return Errorf(apicode.ExternalProjectMismatch, "%s is already linked to %s, so it cannot be imported into project %s", ref, linked, project)
}

// respondWithExistingExternalIssue answers a create naming a GitHub issue Dispatch already holds
// with that issue. Nothing was created, so no related-item check is made, and the result says so
// (and the check is recorded as not made, reason already_exists).
func (s *Server) respondWithExistingExternalIssue(
	w http.ResponseWriter,
	r *http.Request,
	existingKey string,
	project string,
	actor model.Actor,
	opening *model.OpeningGitHubReference,
) {
	adviceReadTx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer adviceReadTx.Rollback(r.Context())
	var existingStatus string
	// The owner lock, then the read in a statement of its own (store.LockOwnerAndRead).
	if err := store.LockOwnerAndRead(r.Context(), adviceReadTx, store.IssueOwner(existingKey), `
		select status from issues where key = $1
	`, []any{existingKey}, &existingStatus); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	existing, err := s.LoadIssue(r.Context(), adviceReadTx, existingKey)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var verified model.Event
	if opening != nil && existing.ResolvedRepo != nil && strings.EqualFold(*existing.ResolvedRepo, opening.Repository) {
		current, err := workflowstore.ReadOpeningGitHubReference(r.Context(), adviceReadTx, existingKey, existing.ResolvedRepo)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if current != nil && current.Number == opening.Number && strings.EqualFold(current.Repository, opening.Repository) &&
			(current.Kind == "" || current.Kind == "pull_request" && opening.Kind == current.Kind &&
				current.RepositoryID == 0 && current.PullID == 0 && opening.RepositoryID > 0 && opening.PullID > 0) {
			payload, err := NewIssueEventPayload(r.Context(), adviceReadTx, existing, model.ReferenceChanges{}, []string{"opening_github_reference"})
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			payload.OpeningGitHubReference = opening
			verified, err = s.AppendEvent(r.Context(), adviceReadTx, model.IssueUpdated.New(IssueOwner(existingKey).Event(actor), actor, payload))
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	advice := s.WriteAdvice(
		r.Context(), adviceReadTx, RouteName(r.Context()), existingKey, actor, adviceAsks{}, existingStatus, "", false,
	)
	if err := adviceReadTx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if verified.ID != 0 {
		existing.LastSeq = verified.Seq
		s.Publish(r.Context(), verified)
	}
	suggestions := s.relatedCheckNotRun(r.Context(), RelatedInput{
		Project: project,
		source:  suggestionSource{kind: "issue", issueKey: existingKey, actor: actor},
		record:  true,
	}, RelatedReasonAlreadyExists, "Dispatch already holds this issue; nothing was created")
	ProjectWrittenIssue(r.Context(), s.Deps.Store.Pool, &existing)
	WriteJSON(w, http.StatusOK, displaymodel.WithSuggestions(existing, advice, suggestions))
}

func IsUniqueViolation(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.UniqueViolation)
}
