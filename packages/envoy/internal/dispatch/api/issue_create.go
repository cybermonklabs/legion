package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
)

// parseIssuePriority decodes the tri-state `priority` field of an issue write. Absent →
// (nil, false): leave it alone. JSON null → (nil, true): clear it. An integer 0..3 → its
// value. Anything else → 400 INVALID_PRIORITY.
func parseIssuePriority(raw json.RawMessage) (priority *int, provided bool, err error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, true, nil
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil || value < 0 || value > 3 {
		return nil, true, errorf(apicode.InvalidPriority, "priority must be an integer from 0 to 3 or null")
	}
	return &value, true, nil
}

// issueDuplicateError is the 409 POSSIBLE_DUPLICATE body POST /api/v1/issues and POST
// /api/v2/issues answer an unforced create whose title overlaps an existing issue's.
type issueDuplicateError struct {
	Candidates []model.DuplicateCandidate `json:"candidates"`
	Code       string                     `json:"code"`
	Error      string                     `json:"error"`
}

// createIssueInput is the body of POST /api/v1/issues and of POST /api/v2/issues (createIssueV2).
type createIssueInput struct {
	// Project is required of every create, an import of an external owner/repo#n included:
	// Dispatch finds no project from a repository. Title is not required of a caller: an import
	// takes the external ref as its title when the body names none, and only a create that names
	// neither a title nor an external ref is refused ("title is required").
	Project   string   `json:"project" required:"true"`
	Title     string   `json:"title"`
	Parent    *string  `json:"parent"`
	BlockedBy []string `json:"blocked_by"`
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

func (s *server) createIssue(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input createIssueInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.createIssueFrom(w, r, input)
}

// createIssueFrom is the create both versions of POST issues make of the body each has read.
func (s *server) createIssueFrom(w http.ResponseWriter, r *http.Request, input createIssueInput) {
	// The caller's credential rides with the actor the create records, which carries none
	// (model.Actor.Recorded), for the p0 check below. The one project the credential names rides
	// with the writer too (callerProject), for the project checks, as the PATCH reads it.
	caller, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	actor := caller.actor
	blockers, err := normalizeIssueBlockers(input.BlockedBy)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	advances, err := normalizeIssueAdvances(input.Advances)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var assignee *string
	if input.Unassigned {
		// Validate before an existing external reference can return its issue.
		assignee, _, err = s.parseIssueAssignee(r.Context(), input.Assignee)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if assignee != nil {
			writeError(w, r, apicode.InvalidIssue, "unassigned cannot be combined with a non-null assignee")
			return
		}
	}
	input.Project = strings.TrimSpace(input.Project)
	input.Title = strings.TrimSpace(input.Title)
	parentKey := ""
	if input.Parent != nil {
		parentKey = strings.TrimSpace(*input.Parent)
	}

	var externalRepo, externalNumber string
	if input.External != "" {
		// An import names its project in the body, as every other create does: Dispatch finds
		// no project from a repository. The refusal comes before the scope check and before the
		// ref is resolved, so a create that names no project reads nothing and writes nothing.
		if input.Project == "" {
			writeError(w, r, apicode.InvalidIssue, "project is required when external is set")
			return
		}
		var err error
		externalRepo, externalNumber, err = externalRef(input.External)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// The one write whose project its address does not name, so withinProjectScope leaves it
	// here by its class (scopeProjectInBody). It runs once the body's project is read, and so
	// before the external ref is resolved to an issue already imported. Nothing is written before
	// this point. A credential that names one project creates an issue in every project that
	// access.CredentialCovers covers. The one exception is a private project it does not name,
	// whose visibility one statement reads here (projectVisibility). Such a caller gets here the
	// 404 NOT_FOUND of a project that does not exist (pgx.ErrNoRows) for that project and for a
	// project that no row holds. The checks before this one read no project, so the two get one
	// answer whatever else the body holds, and the caller cannot tell them apart. It is refused
	// here, so it is never answered with that project's issue, which
	// respondWithExistingExternalIssue would also record a related-check outcome on. A key that is
	// empty or not a project key is left to its 400 below. callerProject is empty for a credential
	// that names none, which is answered as before. The dependency lock step, the parent's read
	// and readCreateBlockerTargets below read it again. Neither a blocked_by target's project nor
	// the parent's is part of this address.
	callerProject := caller.callerProject
	if callerProject != "" && projectKeyPattern.MatchString(input.Project) {
		private, found, err := projectVisibility(r.Context(), s.deps.Store.Pool, input.Project)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !found || !access.CredentialCovers(access.Credential{Listed: []string{callerProject}}, input.Project, private) {
			s.writeHandlerError(w, r, pgx.ErrNoRows)
			return
		}
	}
	// A scoped caller is asked here too about a parent or a blocked_by target
	// (foreignDependencyTargets), with no lock held, before the near-copy gate and every other
	// write before the transaction, so a create it may not make records no near-copy check. A
	// parent or a target that no issue holds, or of a private project that the credential does
	// not name, gets here the 400 of a parent or a target that does not exist. The lock step and
	// the reads under the locks ask again, the final check.
	if callerProject != "" && (parentKey != "" || len(blockers) > 0) {
		if _, err := foreignDependencyTargets(r.Context(), s.deps.Store.Pool, input.Project, callerProject, blockers, parentKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if input.External != "" {
		existingKey, err := s.resolveIssueRef(r.Context(), input.External)
		if err == nil {
			var existingProject string
			if err := s.deps.Store.Pool.QueryRow(r.Context(), `
				select project_key from issues where key = $1
			`, existingKey).Scan(&existingProject); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if existingProject != input.Project {
				writeError(
					w,
					r, apicode.ExternalProjectMismatch,
					fmt.Sprintf(
						"%s is already linked to %s of project %s, so it cannot be imported into project %s",
						input.External,
						existingKey,
						existingProject,
						input.Project,
					),
				)
				return
			}
			s.respondWithExistingExternalIssue(w, r, existingKey, input.Project, actor)
			return
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			s.writeHandlerError(w, r, err)
			return
		}
		if input.Title == "" {
			input.Title = input.External
		}
	}
	if !projectKeyPattern.MatchString(input.Project) {
		writeError(w, r, apicode.InvalidIssue, projectKeyProblem("project", input.Project))
		return
	}
	if input.Title == "" {
		writeError(w, r, apicode.InvalidIssue, "title is required")
		return
	}
	// Before the duplicate check, which reads the new title against every title in the project.
	if length := itemblocks.Units16(input.Title); length > contracts.IssueTitleMax {
		capExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	labels, err := normalizeIssueLabels(input.Labels)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	priority, _, err := parseIssuePriority(input.Priority)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A create that names priority 0 makes its new issue's own priority P0. It needs
	// the p0 scope or the written project's controller authority (p0_scope.go).
	// Check after answering an external ref Dispatch already imported, which makes
	// no new issue and changes no priority, and before the near-copy gate, which writes a
	// near_copy_checks row at its 409, and before everything else the create writes.
	if _, err := refuseP0WithoutScope(r.Context(), s.deps.Store.Pool, caller, input.Project, priority, nil); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A create that inherits P0 also permits the parent's architect. Ask first on the
	// pool, before the near-copy gate; only the check in the transaction grants authority.
	if parentKey != "" && priority == nil {
		if _, err := refuseNewChildP0WithoutScope(r.Context(), s.deps.Store.Pool, caller, input.Project, parentKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// A create that did not request unassignment retains the existing assignee parsing order,
	// including an already-imported external issue's early return.
	if !input.Unassigned {
		assignee, _, err = s.parseIssueAssignee(r.Context(), input.Assignee)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	components, componentsProvided, err := parseIssueComponents(input.Components)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	repo, _, err := parseIssueRepo(input.Repo, "repo", apicode.InvalidIssue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	repo = s.renamedRepo(repo)
	dueDate, _, err := parseIssueDueDate(input.DueDate)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The near-copy gate, run once for every create it covers whatever `force` says: a forced
	// create's record of what it went past must be the refusal an unforced create would have met,
	// and two reads would drift. The gate bounds and logs its own read (duplicateGate), and a read
	// that does not answer refuses nothing: the create goes in and is told that no near-copy check
	// was made, forced or not, a forced one also recording that it was forced with no issues named.
	//
	// A create naming a GitHub issue runs no gate at all: it imports an issue somebody else
	// already filed and refusing it would leave that issue unimported. It takes the zero
	// outcome, which records nothing anywhere, so the event cannot say a check was made that
	// never ran. Every record of the gate - the 409, the event's `forced`, `title_matches`,
	// `likely_duplicate` and `near_copy_check` - is settled here, in the one place that knows
	// whether the gate ran, and copied below rather than derived again from `force` and
	// `external` at each site.
	//
	// The gate's candidate set leaves out the new issue's whole ancestor chain, which is read
	// here, before the transaction. A parent that does not exist yields an empty chain and still
	// gets its own refusal inside the transaction, so no error changes order.
	var outcome nearCopyOutcome
	// nearCopyRecord is this create's near_copy_checks row, holding outcome.Check, the gate's
	// answer, at each write: at the 409, or once the create has committed (recordNearCopyCheck),
	// or in the create's transaction where recordInTx says so. A create the gate never ran for
	// (outcome.Check nil) writes nothing, and a create refused later for another reason writes
	// nothing either.
	var nearCopyRecord nearCopyCheckRow
	// recordInTx is set where the decision is made, for a near copy let in because its refusal's
	// row could not be confirmed (nearCopyOutcome.unrecorded): its row is written in the create's
	// transaction, under the id the refusal used, rather than after the commit.
	recordInTx := false
	if input.External == "" {
		ancestors := []string{}
		if parentKey != "" {
			chain, err := refs.IssueAncestors(r.Context(), s.deps.Store.Pool, parentKey)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			ancestors = append([]string{parentKey}, chain...)
		}
		spec := ""
		if input.Spec != nil {
			spec = *input.Spec
		}
		outcome = s.runNearCopyGate(r.Context(), input.Project, input.Title, spec, ancestors, input.Force)
		nearCopyRecord = newNearCopyCheckRow(s.newNearCopyRowID(), input.Project, actor, input.Title, spec, parentKey, outcome.Check)
		if len(outcome.Refuse) > 0 {
			if s.recordNearCopyRefusal(r.Context(), nearCopyRecord, outcome.Check) {
				code, status := refusalPair(r, apicode.PossibleDuplicate)
				WriteJSON(w, status, issueDuplicateError{
					Candidates: outcome.Refuse,
					Code:       code,
					Error:      fmt.Sprintf("possible duplicate of %s: %s", outcome.Refuse[0].Key, outcome.Refuse[0].Title),
				})
				return
			}
			// A refusal is answered only once its row is known to be written, so a count of the
			// gate's refusals from near_copy_checks misses none. Otherwise it is a check not made,
			// as a read past the gate's bound is: the create goes in, the filer is told what the
			// gate found, and the create's row is written in its transaction under the same id, so
			// it replaces the refused row if that insert landed unseen.
			outcome = outcome.unrecorded()
			recordInTx = true
		}
	}

	var markdown string
	hasSpec := input.Spec != nil && strings.TrimSpace(*input.Spec) != ""
	if hasSpec {
		markdown = *input.Spec
	}
	prepared, err := docs.PrepareSeed(markdown, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actorJSON, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var parentRef *string
	if parentKey != "" {
		parentRef = &parentKey
	}

	// Whether the credential is a person's, for the check of a create under a parent
	// (refuseSpecWriter), read before the transaction opens (specWriterOf). A create under no
	// parent is not checked and reads nothing for it.
	var writer specWriter
	if parentKey != "" {
		writer = s.specWriterOf(r, actor)
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	// The spec's document work joins the transaction before any lock, so what that work needs and
	// neither the new issue's key nor the project's owner lock does is read here, before the
	// locks: the transaction's now(), which dates the spec's version, its index and its asks and
	// which the ledger keeps (docs.Ledger.Now), and, for a spec that holds an ask, the fleet and an
	// id for each ask (docs.Ledger.ReadAskOpening). now() is the time the transaction started, so
	// the time read here is the one every later read of it in this transaction gives.
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if _, err := ledger.Now(documentCtx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	askOpening, err := ledger.ReadAskOpening(documentCtx, prepared)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A create with blockers can close a wait cycle, and a create with a parent adds a link the
	// depth cap counts (refuseParentTooDeep): both take the dependency locks before the project's
	// owner lock, the number and the rank (lockIssueDependencyWrite). A new issue with neither
	// takes none. The blockers and the parent may each be an issue of another project, whose
	// dependency lock the write takes too.
	if len(blockers) > 0 || parentKey != "" {
		if err := lockIssueDependencyWrite(r.Context(), tx, input.Project, callerProject, blockers, parentKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var parentProject string
	var parentAssignee *string
	boardParent := ""
	var childP0 childP0Decision
	var specWriterIfProvenRequired *specWriterRefusal
	if parentKey != "" {
		parentProject, parentAssignee, err = readCreateParent(r.Context(), tx, callerProject, parentKey)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		// Read the priority chain and the parent's architect under the dependency locks.
		// A create that still needs controller authority checks the binding after the
		// project owner lock below.
		if priority == nil {
			childP0, err = decideNewChildP0(r.Context(), tx, caller, parentKey)
			if err != nil {
				s.writeHandlerError(w, r, err)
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
			s.writeHandlerError(w, r, err)
			return
		}
		// The check of who writes the spec of an issue Legion runs, on the new row as the create
		// leaves it: its labels, and its parent's chain, whose architects pass. A parent of another
		// project ends that chain at the new row, so the check judges the new issue as a root of
		// its own project, which it does not judge. This runs before the first write.
		specWriterIfProvenRequired, err = refuseSpecWriter(r.Context(), tx, writer, specWrite{
			act: specWriteCreate, under: parentKey, labels: labels, project: input.Project,
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var inheritedP0From string
	if childP0 == childP0NeedsController {
		inheritedP0From = parentKey
	}
	needsController := makesP0WithoutScope(caller.credential, priority, nil) || inheritedP0From != ""
	advice := s.newIssueAdvice(r.Context(), tx, routeName(r.Context()), actor,
		adviceIssueRow{project: input.Project, parent: parentRef, labels: labels})
	// These targets name no new issue and the project owner lock protects neither priorities
	// nor architecture imports. Read them before that lock, but deliver their refusals at the
	// existing positions below so project, spec and blocker refusals keep their order.
	var advancesErr error
	for _, id := range advances {
		if advancesErr = requireLivePriority(r.Context(), tx, id); advancesErr != nil {
			break
		}
	}
	var componentsErr error
	if componentsProvided && components.Mode == "explicit" {
		componentsErr = checkIssueComponents(r.Context(), tx, input.Project, *components)
	}
	blockerTargets := readCreateBlockerTargets(r.Context(), tx, input.Project, callerProject, blockers)
	artifactID := uuid.NewString()
	ledger.ReadCreatedSpecReferences(documentCtx, prepared, askOpening, artifactID, parentKey, actor)
	var number int
	var provenSessions, private bool
	if err := store.LockOwnerAndRead(r.Context(), tx, store.ProjectOwner(input.Project), `
		select next_number, proven_sessions, visibility = 'private' from projects where key = $1
	`, []any{input.Project}, &number, &provenSessions, &private); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Visibility can change after the scoped caller's pooled check. Read it again under
	// the project owner lock that access.SetVisibility takes.
	if callerProject != "" && !access.CredentialCovers(access.Credential{Listed: []string{callerProject}}, input.Project, private) {
		s.writeHandlerError(w, r, pgx.ErrNoRows)
		return
	}
	// If a same-project architect needed proven_sessions to be off, honor a change
	// made before the lock was granted without reading the parent's chain again.
	if provenSessions && childP0 == childP0UnprovenArchitect && parentProject == input.Project {
		s.writeHandlerError(w, r, missingScopeError(model.ScopeP0, p0NewChildRefusal(parentKey)))
		return
	}
	var p0Role string
	if needsController {
		p0Role, err = requireCreateP0Controller(r.Context(), tx, caller, input.Project, inheritedP0From)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if provenSessions && specWriterIfProvenRequired != nil {
		s.writeHandlerError(w, r, specWriterIfProvenRequired.refuse())
		return
	}
	// The read phase holds no transaction id. Only a create that needs controller authority for
	// P0 reads the binding under the project owner lock, which orders the read against a
	// publication or clear. The queued document writes run after the artifact's insert. An issue
	// created without a spec gets an empty primary document.
	key := fmt.Sprintf("%s-%d", input.Project, number)
	// No other transaction can hold the new issue's owner lock or the room of its spec:
	// this create minted that UUID before taking the project owner lock. The lock-order
	// recorder records those newly created addresses as classes of their own.
	markCreated := func(ctx context.Context) context.Context {
		return advisorystore.CreatedRoom(advisorystore.CreatedOwner(ctx, store.IssueOwner(key).LockKey()), artifactID)
	}
	r = r.WithContext(markCreated(r.Context()))
	documentCtx = markCreated(documentCtx)
	// The spec's row and its node are dated with one time read from the database's clock under
	// the project's owner lock this create holds (graphstore.StatementTime), as every create of a
	// document dates them. It is read here, in the read phase, so it holds no transaction id.
	specRef := graphstore.ArtifactRefKey(key, input.Project, "", "spec")
	createdAt, err := graphstore.StatementTime(r.Context(), tx, graphstore.KindArtifact, specRef)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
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
	// The spec's asks open in this transaction, under the project's owner lock, from the prepared
	// seed, through settlement's own opening, so the seed stored below holds their blocks as that
	// opening writes them. A spec with no ask, requirement, check or plan task block has no pass
	// and costs no statement for it.
	specNodes := ledger.CreatedSpecNodes(artifactID, prepared)
	defer specNodes.Report("aborted")
	if specNodes != nil {
		if prepared, err = specNodes.OpenAsks(documentCtx, actor, askOpening); err != nil {
			specNodes.Report("failed")
			s.writeHandlerError(w, r, err)
			return
		}
	}
	markdown, err = s.deps.Docs.SeedText(documentCtx, artifactID, prepared, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	specVersion, err := ledger.QueueVersion(r.Context(), artifactID, markdown, []model.Actor{actor}, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The spec is a stored text, so its display tree is stored once this transaction commits
	// (docs.Ledger.storeVersionTrees); this route queues the version row itself.
	ledger.WroteVersionText(artifactID, markdown)
	// The count is queued after the version's insert, so it names that version (LEGION-542).
	if err := docs.RecordPreparedTaskProgress(documentCtx, tx, artifactID, prepared.TaskProgress()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The spec's whole index, typed nodes among them, is the index every version write makes of
	// its own (docs.Ledger.IndexCreatedSpec), which answers the targets it moved, which
	// issue.created names, and what it states, which issue.created causes. A spec past the inline
	// bound leaves its blocks to the block-index reconciliation, as a seed or upload past it
	// does, and its requirements', checks' and plan tasks' nodes are written here beside it.
	specChanges, specBlocks, err := ledger.IndexCreatedSpec(documentCtx, artifactID, specVersion, markdown, specNodes)
	if err != nil {
		specNodes.Report("failed")
		s.writeHandlerError(w, r, err)
		return
	}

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
		s.writeHandlerError(w, r, err)
		return
	}
	if written != number {
		s.writeHandlerError(w, r, fmt.Errorf("project %s numbered issue %d under its owner lock, not the %d it read", input.Project, written, number))
		return
	}
	// The project's stored default is the chain's last step, and this update already holds the
	// project row: the decision moves below it so the create takes no round trip and no lock of
	// its own for it.
	if assignee == nil && !input.Unassigned {
		assignee = defaultAssignee(actor, parentAssignee, projectDefaultAssignee)
	}
	heldRank, err := rankorder.Lock(r.Context(), tx, rankorder.Board(input.Project))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	// R24 with the rule on: a new issue is in triage, so only a done parent holds the rule
	// against it (createParentConflict). A create holds no owner lock of its parent, so the
	// parent's row is read `for share`, in the rank read's round trip, after the rank lock and
	// before the inserts. A close of the parent whose update ran first makes this read wait for
	// its commit and read done. A close whose update comes after this read waits for this create
	// to commit, and its second read sees the new child (openChildrenOfAClose). With the rule off
	// the create reads nothing here.
	var parentStatusRead func(*store.WriteBatch)
	if parentKey != "" && s.deps.ParentStatusRule.On() {
		parentStatusRead = func(b *store.WriteBatch) {
			b.Queue("", `
				select title, status from issues where key = $1 for share
			`, parentKey).QueryRow(func(row pgx.Row) error {
				var parentTitle, parentStatus string
				if err := row.Scan(&parentTitle, &parentStatus); err != nil {
					return err
				}
				if conflict := createParentConflict(parentKey, parentTitle, parentStatus); conflict != nil {
					return conflict
				}
				return nil
			})
		}
	}
	issueRank, err := s.newIssueRank(r.Context(), tx, heldRank, boardParent, parentStatusRead)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	// The issue and spec nodes precede their projection rows. The ledger writes the spec's
	// version before issue.created and gives the two nodes that event's cause. Both nodes are
	// ones this write creates (graphstore.Created).
	issueNodes := graphstore.PlanUncaused([]graphstore.Node{
		graphstore.Created(graphstore.IssueNode(key, input.Project, actor, createdAt)),
		graphstore.Created(graphstore.ArtifactNode(specRef, input.Project, "", actor, createdAt)),
	}, nil)
	batch := store.NewWriteBatch(r.Context())
	graphstore.QueueNodes(&batch, issueNodes)
	batch.Queue("", `
			insert into issues (key, project_key, number, title, parent_key, created_by, labels, priority, rank, assignee, repo, due_date)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		`, key, input.Project, number, input.Title, parentRef, actorJSON, labels, priority, issueRank, assignee, repo, dueDate)
	if len(blockers) > 0 {
		// The cycle check must see the new row: the walk follows its parent link.
		if err := batch.Send(r.Context(), tx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := blockerTargets.check(r.Context(), tx, key, blockers); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	queueBlockedBy(&batch, key, blockers)
	// The new issue holds no relation, so every id it names is stated and none is retracted.
	if len(advances) > 0 {
		if advancesErr != nil {
			if err := batch.Send(r.Context(), tx); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			s.writeHandlerError(w, r, advancesErr)
			return
		}
		if err := queueNewIssueAdvances(&batch, key, advances, actor, s.clock().Now().UTC()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if componentsProvided {
		if componentsErr != nil {
			if err := batch.Send(r.Context(), tx); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			s.writeHandlerError(w, r, componentsErr)
			return
		}
		queueIssueComponents(&batch, key, input.Project, *components)
	}
	if input.External != "" {
		// Only a unique violation from this insert switches to the existing issue's answer.
		if err := batch.Send(r.Context(), tx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		// The link is stored under the repository's new name where a rename pair renames it
		// away, as every write of a stored URL is (refs.Renames.CanonicalURL).
		if _, err := tx.Exec(r.Context(), `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')
		`, key, s.deps.Renames.CanonicalURL(externalURL(externalRepo, externalNumber))); err != nil {
			if !isUniqueViolation(err) {
				s.writeHandlerError(w, r, err)
				return
			}
			if err := tx.Rollback(r.Context()); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			existingKey, err := s.resolveIssueRef(r.Context(), input.External)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			s.respondWithExistingExternalIssue(w, r, existingKey, input.Project, actor)
			return
		}
	}

	batch.Queue("", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4, $5)
	`, artifactID, key, input.Project, actorJSON, createdAt)
	var issue model.Issue
	queueLoadIssue(r.Context(), &batch, key, &issue)
	if err := batch.Send(r.Context(), tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Reuse the stored blocker values, in the response projection's order.
	// MergeChanges below applies the ordinary deduplication and limit together
	// with the spec's changed targets.
	blockerChanges := blockerTargets.references(issue.BlockedBy)
	ancestors, err := ledger.ReferenceReads().CreatedAncestors()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	issue.LastSeq++
	// issue.created names the spec's new edges beside the blockers'.
	payload := issueEventPayload(issue, refs.MergeChanges(specChanges, blockerChanges), issueChangedFields(unsetIssue, issue), ancestors)
	payload.Forced = outcome.Forced
	payload.P0Role = p0Role
	created := issueOwner(key).event("issue.created", actor, payload)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if err := s.deps.Events.QueueAppendForNewIssue(b, created, input.Project, nil, ledger.RecordEvent); err != nil {
			return err
		}
		// The spec's new edges this transaction indexed carry issue.created's id as their stamp,
		// the stamp right after the event's insert (refs.QueueStamp).
		refs.QueueStamp(b, "artifact", artifactID)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The issue/spec nodes, what the spec's own index stated and what the pass over its
	// requirements, checks and plan tasks stated past the inline bound carry issue.created. Each
	// ask's own facts instead carry its native ask.opened queued below.
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNodes, graphstore.LatestEvent)
		graphstore.QueueCaused(b, specBlocks, graphstore.LatestEvent)
		specNodes.QueueCausedStart(b)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := specNodes.QueueAskEvents(documentCtx); err != nil {
		specNodes.Report("failed")
		s.writeHandlerError(w, r, err)
		return
	}
	nearCopyRecord.issue = key
	// A near copy let in because its refusal's row could not be confirmed (recordInTx) writes its
	// row in this transaction, under the id the refusal used: the create and the row that replaces
	// a refused row under that id commit together or not at all, so no committed create keeps a
	// refused row. It is one of the create's inline writes, after its first (the project's next
	// number, which already holds the projects row its foreign key shares) and so after the read
	// phase's owner lock, document work and advice; its result steers the route, since a row that
	// cannot land admits no create. It binds values worked out before the transaction opened
	// (newNearCopyCheckRow), so the spec's hash and the candidates' encoding run outside the
	// create's transaction id. Every other row is written after the commit.
	if recordInTx {
		if err := s.writeNearCopyCheck(r.Context(), tx, nearCopyRecord, outcome.Check); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := ledger.Commit(r.Context()); err != nil {
		specNodes.Report("failed")
		s.writeHandlerError(w, r, err)
		return
	}
	specNodes.Report("committed")
	issue.LastSeq += specNodes.EventCount()
	// The document closer still repairs block ids and settles the spec's room; it finds each ask
	// the create opened open and its block written.
	s.deps.Docs.ScheduleSettlement(artifactID)
	if !recordInTx {
		s.recordNearCopyCheck(r.Context(), nearCopyRecord, outcome.Check)
	}
	if advice != nil && hasSpec {
		advice.documentBlocks = documentBlocksFor(ledger.ReadBackOf(artifactID, markdown), markdown)
	}
	// The check runs after the write commits, for the caller's own access (relatedCheckOf). Its
	// result rides the advice even if the advice read fails.
	suggestions := s.relatedCheckOf(r, relatedInput{
		project: input.Project,
		text:    input.Title + "\n" + markdown,
		title:   input.Title,
		source:  suggestionSource{kind: "issue", issueKey: key, actor: actor},
		record:  true,
	})
	suggestions.TitleMatches = outcome.TitleMatches
	suggestions.LikelyDuplicate = outcome.LikelyDuplicate
	suggestions.NearCopyCheck = outcome.NearCopyCheck
	WriteJSON(w, http.StatusCreated, withSuggestions(issue, advice, suggestions))
}

// readCreateParent reads, under a create's locks, the parent that the create names: the project
// of that issue and its assignee. A parent may be an issue of any project. caller is the one
// project the request's credential names, empty for a credential that names none. A parent that
// no issue holds answers parentNotFound. A credential that names one project is asked about the
// parent again here, under the locks, as the lock step asked before them
// (lockIssueDependencyWrite), and this read is the final check. A parent of a private project
// that the credential does not name answers parentNotFound too, as a parent that does not exist.
func readCreateParent(ctx context.Context, tx pgx.Tx, caller, parent string) (string, *string, error) {
	var project string
	var assignee *string
	var private bool
	err := tx.QueryRow(ctx, `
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
	if caller != "" && !access.CredentialCovers(access.Credential{Listed: []string{caller}}, project, private) {
		return "", nil, parentNotFound(parent)
	}
	return project, assignee, nil
}

// duplicateGateTimeout bounds the near-copy gate's whole read, on the context and as the read
// transaction's own statement_timeout. Every create waits on it before it is written: past it the
// create goes in and is told that no near-copy check was made, which is what a slow read must cost
// rather than a project nobody can write to.
//
// 500 ms came from the replay on an idle machine (TestNearCopyRefusalReplay: p50 135 ms, p95
// 228 ms, max 566 ms), which predicted it would cut 0.17% of creates. In production it cut 9 of
// INFRA's first 29 creates in near_copy_checks (2026-11-17, build 4055c4a5, reason bound). 2 s is an
// estimate, not a measurement: the rows written before read_ms and read_stage held no read time
// past the bound. If production's reads are a uniform multiple of the replay's (about three times,
// which puts the replay's 70th percentile at 500 ms), 2 s covers the replay's slowest read. How long
// each read takes, and the step a read the bound cuts was in, is read from near_copy_checks'
// read_ms and read_stage.
const duplicateGateTimeout = 2 * time.Second

// nearCopyOutcome is everything the near-copy gate decides for one create, settled once by
// runNearCopyGate and then only copied: the 409 the create is refused with, what the
// issue.created event records, what the response tells the filer, and the near_copy_checks row.
// The zero value is the create the gate never ran for - an external create - which records
// nothing and says nothing, so no reader of the event log is told of a check that was never made.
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
}

// runNearCopyGate runs the gate for a create and settles every record of it at once. Only a
// create the gate covers reaches it: createIssue leaves the zero outcome for an external create,
// whose gate never runs.
//
// The four states are the gate's own: it did not answer, it found nothing to say, it found a
// refusal the create forced past, or it found one the create is refused with. Each sets what
// that state records and leaves the rest zero, so no site downstream reads `force` or `external`
// again and no record can disagree with another.
func (s *server) runNearCopyGate(
	ctx context.Context, project, title, spec string, ancestors []string, force bool,
) nearCopyOutcome {
	gate := s.duplicateGate(ctx, project, title, spec, ancestors)
	refusals := gate.refusals()
	check := &nearCopyCheck{force: force, candidates: gate.Candidates, readMS: gate.ReadMS, readStage: gate.ReadStage}
	switch {
	case !gate.answered():
		check.outcome, check.reason = nearCopyNotMade, gate.NotMade
		outcome := nearCopyOutcome{NearCopyCheck: s.nearCopyNotMadeNote(gate.NotMade), Check: check}
		if force {
			outcome.Forced = &model.ForcedCreate{Past: []string{}}
		}
		return outcome
	case len(refusals) == 0:
		check.outcome = nearCopyPassed
		if force {
			return nearCopyOutcome{Check: check}
		}
		nudge := gate.nudge()
		if nudge != nil {
			check.outcome = nearCopyNudged
		}
		return nearCopyOutcome{LikelyDuplicate: nudge, Check: check}
	case !force:
		check.outcome = nearCopyRefused
		return nearCopyOutcome{Refuse: refusals, Check: check}
	}
	check.outcome = nearCopyForced
	past := make([]string, 0, len(refusals))
	for _, candidate := range refusals {
		past = append(past, candidate.Key)
	}
	return nearCopyOutcome{Forced: &model.ForcedCreate{Past: past}, TitleMatches: refusals, Check: check}
}

// unrecorded is the outcome of a refusal whose near_copy_checks row could not be written: a
// check not made (reason unrecorded), which lets the create go in, as a read past the gate's
// bound does. Its row keeps the candidates the refusal read, and the note names the issue the
// refusal would have named, so the filer can still read it and fold the create into it.
func (outcome nearCopyOutcome) unrecorded() nearCopyOutcome {
	check := *outcome.Check
	check.outcome, check.reason = nearCopyNotMade, nearCopyNotMadeUnrecorded
	return nearCopyOutcome{NearCopyCheck: nearCopyCheckUnrecorded(outcome.Refuse[0]), Check: &check}
}

// respondWithExistingExternalIssue answers a create naming a GitHub issue Dispatch already holds
// with that issue. Nothing was created, so no related-item check is made, and the result says so
// (and the check is recorded as not made, reason already_exists).
func (s *server) respondWithExistingExternalIssue(
	w http.ResponseWriter,
	r *http.Request,
	existingKey string,
	project string,
	actor model.Actor,
) {
	adviceReadTx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer adviceReadTx.Rollback(r.Context())
	var existingStatus string
	// The owner lock, then the read in a statement of its own (store.LockOwnerAndRead).
	if err := store.LockOwnerAndRead(r.Context(), adviceReadTx, store.IssueOwner(existingKey), `
		select status from issues where key = $1
	`, []any{existingKey}, &existingStatus); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	existing, err := s.loadIssue(r.Context(), adviceReadTx, existingKey)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	advice := s.writeAdvice(
		r.Context(), adviceReadTx, routeName(r.Context()), existingKey, actor, adviceAsks{}, existingStatus, "", false,
	)
	if err := adviceReadTx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	suggestions := s.relatedCheckNotRun(r.Context(), relatedInput{
		project: project,
		source:  suggestionSource{kind: "issue", issueKey: existingKey, actor: actor},
		record:  true,
	}, relatedReasonAlreadyExists, "Dispatch already holds this issue; nothing was created")
	WriteJSON(w, http.StatusOK, withSuggestions(existing, advice, suggestions))
}

func isUniqueViolation(err error) bool {
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && pgError.Code == "23505"
}
