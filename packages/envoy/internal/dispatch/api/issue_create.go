package api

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// parseIssuePriority decodes the tri-state `priority` field of an issue write. Absent →
// (nil, false): leave it alone. JSON null → (nil, true): clear it. An integer 0..3 → its
// value. Anything else → 400 INVALID_PRIORITY.
func parseIssuePriority(raw json.RawMessage) (priority *int, provided bool, err error) {
	return decodeTriState(raw, nil, func(raw json.RawMessage) (*int, error) {
		var value int
		if err := json.Unmarshal(raw, &value); err != nil || value < 0 || value > 3 {
			return nil, errorf(apicode.InvalidPriority, "priority must be an integer from 0 to 3 or null")
		}
		return &value, nil
	})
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
	Project   string          `json:"project" required:"true"`
	Title     string          `json:"title"`
	Parent    *string         `json:"parent"`
	Needs     json.RawMessage `json:"needs"`
	BlockedBy json.RawMessage `json:"blocked_by"`
	waits     issueWaitsInput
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
	s.createIssueFrom(w, r, input, nil)
}

// outageCreate is supplied only by the authenticated server-internal outage route.
// After queues its mapping and effect with the new issue in the ledger transaction.
type outageCreate struct {
	Item    int64
	Comment string
	Before  func(context.Context, pgx.Tx) (bool, error)
	Retry   func()
	After   func(b *store.WriteBatch, key, assignee string) error
}

// createIssueFrom is the create both versions of POST issues make of the body each has read, with
// outage nil, and the create of the dedicated outage route (outageJoin), with its hook.
func (s *server) createIssueFrom(w http.ResponseWriter, r *http.Request, input createIssueInput, outage *outageCreate) {
	r = s.withDocumentWriter(r)
	// The caller's credential rides with the actor the create records, which carries none
	// (model.Actor.Recorded), for the p0 check below. The one project the credential names rides
	// with the writer too (callerProject), for the project checks, as the PATCH reads it.
	caller, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	input.Project = strings.TrimSpace(input.Project)
	if outage != nil && !caller.provesProjectDaemon(input.Project) {
		writeError(w, r, apicode.RoleHolderForbidden, "only the proven project daemon can create an outage")
		return
	}
	if err := refuseIssueCreateWithoutScope(s.deps.IssueCreateScope, caller, input.Project,
		outage != nil, outage != nil && s.outageIssueGranted(input.Project)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor := caller.actor
	waits, err := resolveIssueWaits(input.waits)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	blockers := waits.targets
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
	// The title is stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores
	// is, read so before it is trimmed, so the duplicate check and the near-copy row read the title
	// the issue stores.
	input.Title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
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
	// this point. A credential that names one project cannot create in a private project it does
	// not name, whose visibility one statement reads here (projectVisibility), and a restricted
	// member's cannot create in any project it does not name (access.Credential.Restricted, from
	// the request's one read of what its caller sees). On the create routes the sight gate refuses
	// every restricted member before the handler runs (sightOpenOnly), so that hold decides once
	// restricted members may create. A Legion outage's join creates through here too, on a route
	// whose path names the project (scopeProject), where the project check took the write by the
	// token's list (R-35): the viewer this reads is the one the gate made for the request
	// (viewerFrom), which on that write sees the project the token lists as well, and is the
	// person's own viewer on the create routes. Such a caller gets here the
	// 404 NOT_FOUND of a project that does not exist (pgx.ErrNoRows) for that project and for a
	// project that no row holds. The checks before this one read no project, so the two get one
	// answer whatever else the body holds, and the caller cannot tell them apart. It is refused
	// here, so it is never answered with that project's issue, which
	// respondWithExistingExternalIssue would also record a related-check outcome on. A key that is
	// empty or not a project key is left to its 400 below. callerProject is empty for a credential
	// that names none, which is answered as before. The dependency lock step, the parent's read
	// and writeBlockedBy below read it again, because neither a blocked_by target's project nor
	// the parent's is part of this address.
	callerProject := caller.callerProject
	if projectKeyPattern.MatchString(input.Project) {
		viewer, carried := viewerFrom(r.Context())
		if !carried {
			var err error
			if viewer, err = s.callerViewer(r); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if callerProject != "" {
			private, found, err := projectVisibility(r.Context(), s.deps.Store.Pool, input.Project)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			credential := access.Credential{Listed: []string{callerProject}, Restricted: viewer.Restricted}
			if !found || !access.CredentialCovers(credential, input.Project, private) {
				s.writeHandlerError(w, r, pgx.ErrNoRows)
				return
			}
		}
		if !viewerSeesEveryRow(viewer) && !slices.Contains(viewer.Sees, input.Project) {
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
	if (callerProject != "" || viewerHidesRows(r.Context())) && (parentKey != "" || len(blockers) > 0) {
		if _, err := foreignDependencyTargets(r.Context(), s.deps.Store.Pool, input.Project, callerProject, waits, parentKey); err != nil {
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
				linked := fmt.Sprintf("%s of project %s", existingKey, existingProject)
				if viewer, held := viewerFrom(r.Context()); held && !viewerSeesEveryRow(viewer) && !slices.Contains(viewer.Sees, existingProject) {
					linked = "an issue of another project"
				}
				writeError(w, r, apicode.ExternalProjectMismatch, fmt.Sprintf(
					"%s is already linked to %s, so it cannot be imported into project %s", input.External, linked, input.Project))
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
	if length := text.Units16(input.Title); length > contracts.IssueTitleMax {
		capExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	warnOfALoneCR(r, "labels", input.Labels...)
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
	if outage == nil {
		if _, err := refuseP0WithoutScope(r.Context(), s.deps.Store.Pool, caller, input.Project, priority, nil); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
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
	if outage == nil && input.External == "" {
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

	// A create with blockers can close a wait cycle, and a create with a parent adds a link the
	// depth cap counts (refuseParentTooDeep): both take the dependency locks before the project's
	// owner lock, the number and the rank (lockIssueDependencyWrite). A new issue with neither
	// takes none. The blockers and the parent may each be an issue of another project, whose
	// dependency lock the write takes too. Every one of those locks is held before the
	// transaction begins (beginCreate).
	// Only the transaction work is retried: authentication, normalization and the near-copy
	// decision above are made once. A busy rank attempt must unwind its entire ledger and
	// transaction before waiting. Derived assignee state belongs to that attempt too.
	rankKey := store.IssueRankKey(input.Project)
	var heldOwner *store.Owner
	for {
		rankBusy := func() bool {
			assignee := assignee
			begun, err := s.beginCreate(r.Context(), input.Project, callerProject, waits, parentKey)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			tx := begun.tx
			defer tx.Rollback(r.Context())
			parentProject, parentAssignee := begun.parentProject, begun.parentAssignee
			number, artifactID := begun.number, begun.artifactID
			if parentKey != "" {
				if rule := s.deps.ParentStatusRule; rule.On() {
					chain, err := readRuleChain(r.Context(), tx, parentKey)
					if err != nil {
						s.writeHandlerError(w, r, err)
						return false
					}
					if conflict := createParentConflict(chain, rule); conflict != nil {
						s.writeHandlerError(w, r, conflict)
						return false
					}
				}
			}
			boardParent := ""
			if outage != nil {
				retry, err := outage.Before(r.Context(), tx)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return false
				}
				if retry {
					if err := rollbackOnItsOwnContext(r.Context(), tx); err != nil {
						s.writeHandlerError(w, r, err)
						return false
					}
					outage.Retry()
					return false
				}
			}
			var p0Role string
			if outage == nil {
				p0Role, err = refuseP0WithoutScope(r.Context(), tx, caller, input.Project, priority, nil)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return false
				}
			}
			if parentKey != "" {
				// The p0 check of a new issue with no priority under a P0 parent again, under the
				// dependency lock that every write of a priority or a parent takes, so the chain above
				// the parent is the one this create commits under: this is the check that decides.
				if priority == nil {
					p0Role, err = refuseNewChildP0WithoutScope(r.Context(), tx, caller, input.Project, parentKey)
					if err != nil {
						s.writeHandlerError(w, r, err)
						return false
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
					return false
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
			key := fmt.Sprintf("%s-%d", input.Project, number)
			actorJSON, err := encodeJSON(actor)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			// The spec's row and its node are dated with one time read from the database's clock under
			// the project's owner lock this create holds (graphstore.StatementTime), as every create of a
			// document dates them. It is read here, in the read phase, so it holds no transaction id.
			specRef := graphstore.ArtifactRefKey(key, input.Project, "", "spec")
			createdAt, err := graphstore.StatementTime(r.Context(), tx, graphstore.KindArtifact, specRef)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			var markdown string
			if input.Spec != nil && strings.TrimSpace(*input.Spec) != "" {
				markdown = *input.Spec
			}
			documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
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
			spec, err := docs.WriteDocumentText(documentCtx, s.deps.Docs, artifactID, markdown, actor, nil, true, nil)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			markdown = spec.Markdown
			documentReadBack := spec.ReadBack
			specChanges, specBlocks := spec.Changes, spec.Blocks
			var parentRef *string
			if parentKey != "" {
				parentRef = &parentKey
			}
			// A new issue is in triage (the column's default), and its row - its labels and its parent -
			// is not written yet (writeAdviceBefore).
			advice := s.writeAdviceBefore(
				r.Context(), tx, routeName(r.Context()), key, actor, model.IssueStatusTriage,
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
				s.writeHandlerError(w, r, err)
				return false
			}
			if written != number {
				s.writeHandlerError(w, r, fmt.Errorf("project %s numbered issue %d under its owner lock, not the %d it read", input.Project, written, number))
				return false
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
			// The rank lock where the create takes it, tried rather than waited for inside the
			// transaction: a holder sends the whole attempt back, rolled back on a context of its
			// own, to wait for the lock outside any transaction (below) and begin again.
			rankLocked, err := tryXactKey(r.Context(), tx, rankKey)
			if err != nil {
				s.writeHandlerError(w, r, fmt.Errorf("lock project rank allocation: %w", err))
				return false
			}
			if !rankLocked {
				_ = rollbackOnItsOwnContext(r.Context(), tx)
				return true
			}

			issueRank, err := boardrank.NewIssueRank(r.Context(), tx, input.Project, boardParent)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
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
				s.writeHandlerError(w, r, err)
				return false
			}
			if err := writeBlockedBy(r.Context(), tx, key, input.Project, callerProject, waits); err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			// The new issue holds no relation, so every id it names is stated and none is retracted.
			if len(advances) > 0 {
				if err := writeIssueAdvances(r.Context(), tx, key, nil, advances, actor, s.clock().Now().UTC()); err != nil {
					s.writeHandlerError(w, r, err)
					return false
				}
			}
			if componentsProvided {
				if err := writeIssueComponents(r.Context(), tx, key, input.Project, *components); err != nil {
					s.writeHandlerError(w, r, err)
					return false
				}
			}
			if input.External != "" {
				if _, err := tx.Exec(r.Context(), `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')
		`, key, externalURL(externalRepo, externalNumber)); err != nil {
					if !isUniqueViolation(err) {
						s.writeHandlerError(w, r, err)
						return false
					}
					if err := tx.Rollback(r.Context()); err != nil {
						s.writeHandlerError(w, r, err)
						return false
					}
					existingKey, err := s.resolveIssueRef(r.Context(), input.External)
					if err != nil {
						s.writeHandlerError(w, r, err)
						return false
					}
					s.respondWithExistingExternalIssue(w, r, existingKey, input.Project, actor)
					return false
				}
			}

			if _, err := tx.Exec(r.Context(), `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4, $5)
	`, artifactID, key, input.Project, actorJSON, createdAt); err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			issue, err := s.loadIssue(r.Context(), tx, key)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			issue.LastSeq++
			// A new issue's blocked_by edges move each blocker's count, beside what its spec cites.
			blockerChanges, err := issueEdgeChanges(r.Context(), tx, unsetIssue, issue, false)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			// A new issue changed every field it holds a value in, measured from an issue with none.
			payload, err := newIssueEventPayload(r.Context(), tx, issue, refs.MergeChanges(specChanges, blockerChanges), issueChangedFields(unsetIssue, issue))
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			payload.Forced = outcome.Forced
			payload.P0Role = p0Role
			// The issue.created event and its stamp of the spec's new edges follow the spec's queued
			// writes: the stamp needs the index's edges written, and the document's pending-settlement row
			// comes before the event.
			event, err := s.queueStampedEvent(ledger, issueOwner(key).event("issue.created", actor, payload), "artifact", artifactID)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			// What the spec's block index stated, and what the issue's and the spec's node write stated,
			// wait for the issue's own event, queued right after it: that event is the cause every node
			// and tuple of both writes carries (graphstore.QueueCaused).
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				graphstore.QueueCaused(b, issueNodes, graphstore.LatestEvent)
				graphstore.QueueCaused(b, specBlocks, graphstore.LatestEvent)
				return nil
			}); err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			var outageComment *model.Event
			if outage != nil {
				// A write that names an issue holds its key's owner lock before it reads whether the
				// issue exists, so a status write or a comment naming this key while the create runs
				// holds it: it is tried here, and a holder sends the attempt back to wait for it outside
				// any transaction (below) and begin again.
				try, err := store.TryOwnerLocks(r.Context(), tx, store.IssueOwner(key))
				if err != nil {
					s.writeHandlerError(w, r, err)
					return false
				}
				if len(try.Taken) == 0 {
					held := store.IssueOwner(key)
					heldOwner = &held
					_ = rollbackOnItsOwnContext(r.Context(), tx)
					return true
				}
				outageComment, _, err = s.queueIssueComment(r.Context(), tx, ledger, key, actor, outage.Comment)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return false
				}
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
					return false
				}
			}
			if outage != nil {
				if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
					return outage.After(b, key, projectDefaultAssignee)
				}); err != nil {
					s.writeHandlerError(w, r, err)
					return false
				}
			}
			if err := ledger.Commit(r.Context()); err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			// A seeded spec never passed through a live edit, so nothing has queued the document
			// closer that indexes its ask blocks and repairs block ids; queue it now that the
			// transaction is durable.
			s.deps.Docs.ScheduleSettlement(artifactID)
			s.publish(r.Context(), *event)
			if outageComment != nil {
				s.publish(r.Context(), *outageComment)
			}
			if outage != nil {
				WriteJSON(w, http.StatusOK, legionOutageRecord{Project: input.Project, Item: outage.Item, Issue: key})
				return false
			}
			if !recordInTx {
				s.recordNearCopyCheck(r.Context(), nearCopyRecord, outcome.Check)
			}
			if advice != nil && input.Spec != nil && strings.TrimSpace(*input.Spec) != "" {
				advice.documentBlocks = documentBlocksFor(documentReadBack, markdown)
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
			return false
		}()
		if !rankBusy {
			return
		}
		// The wait for the lock the attempt found held, the rank lock or the new issue's owner,
		// outside any transaction: the hold takes it and gives it back at once, rolled back on a
		// context of its own, and the create begins its attempt again.
		wait, waited := store.HoldKeys(rankKey), "project rank allocation"
		if heldOwner != nil {
			wait, waited, heldOwner = store.HoldOwners(*heldOwner), "the new issue's owner", nil
		}
		tx, err := s.beginHolding(r.Context(), wait)
		if err == nil {
			err = rollbackOnItsOwnContext(r.Context(), tx)
		}
		if err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("lock %s: %w", waited, err))
			return
		}
	}
}

// tryXactKey tries key at transaction level in tx without waiting, spelled from key's own
// transaction-level statement (store.AdvisoryKey.Xact) so the try and the hold that waits for the
// same key outside a transaction name one lock, and answers whether tx now holds it.
func tryXactKey(ctx context.Context, tx pgx.Tx, key store.AdvisoryKey) (bool, error) {
	call, ok := strings.CutPrefix(key.Xact, "select pg_advisory_xact_lock(")
	if !ok {
		return false, fmt.Errorf("%s is not taken by pg_advisory_xact_lock, so it has no try", key.What)
	}
	var taken bool
	err := tx.QueryRow(ctx, "select pg_try_advisory_xact_lock("+call, key.Args...).Scan(&taken)
	return taken, err
}

// rollbackOnItsOwnContext rolls tx back on a context of its own, bounded by readRollbackBound, not
// the request's: a write that rolls an attempt back to wait outside its transaction must end that
// transaction even where the request's context has ended, and pgx answers a rollback on an ended
// context by destroying the connection rather than returning it to the pool. A commit or rollback
// that already ran absorbs this one (store.Pool's tracked transaction).
func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) error {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
	defer cancel()
	return tx.Rollback(rollback)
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
	if caller != "" && !access.CredentialCovers(listedCredential(ctx, caller), project, private) {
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
// (and the check is recorded as not made, reason already_exists). The issue's owner lock, the
// answer's first lock, is held before its transaction begins.
func (s *server) respondWithExistingExternalIssue(
	w http.ResponseWriter,
	r *http.Request,
	existingKey string,
	project string,
	actor model.Actor,
) {
	adviceReadTx, err := s.beginHolding(r.Context(), issueOwner(existingKey).hold())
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
	return store.ReadSQLState(err).Is(pgerrcode.UniqueViolation)
}
