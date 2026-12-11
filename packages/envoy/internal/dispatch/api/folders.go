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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The shared folder refusals declared on the folder route rows.
var (
	folderMissingRefusal = apicode.Refusal{Condition: apicode.FolderMissing, Code: apicode.FolderNotFound}
	folderInvalidRefusal = apicode.Refusal{Condition: apicode.FolderInvalid, Code: apicode.InvalidFolder}
)

// folderV2 is one folder of an issue as the folder routes and folder events carry it.
type folderV2 struct {
	ID        string      `json:"id"`
	IssueKey  string      `json:"issue_key"`
	Project   string      `json:"project"`
	Name      string      `json:"name"`
	ParentID  *string     `json:"parent_id"`
	CreatedBy model.Actor `json:"created_by"`
	CreatedAt time.Time   `json:"created_at"`
}

// folderEntryV2 is one entry of an issue's mixed folder-and-document collection
// (GET /issues/{key}/folder-entries): either a folder (Kind "folder") or a standing artifact
// (Kind "artifact").
type folderEntryV2 struct {
	Kind     string      `json:"kind"`
	Folder   *folderV2   `json:"folder,omitempty"`
	Artifact *artifactV2 `json:"artifact,omitempty"`
}

// artifactPlacementV2 is one artifact's current folder placement (GET and PUT
// /artifacts/{id}/folder). FolderID and Folder are null when the artifact stands at top level.
type artifactPlacementV2 struct {
	ArtifactID string    `json:"artifact_id"`
	IssueKey   *string   `json:"issue_key"`
	RefKey     string    `json:"ref_key"`
	FolderID   *string   `json:"folder_id"`
	Folder     *folderV2 `json:"folder"`
}

// folderRemovedV2 is the answer of DELETE /folders/{id}: the deleted folder, the parent its
// direct children moved to (null for top level), and the ids of the direct child folders and
// direct artifacts moved there.
type folderRemovedV2 struct {
	Folder         folderV2 `json:"folder"`
	ParentID       *string  `json:"parent_id"`
	MovedFolders   []string `json:"moved_folders"`
	MovedArtifacts []string `json:"moved_artifacts"`
}

// folderListV2Query is GET /issues/{key}/folders's query.
type folderListV2Query struct {
	pageQuery
}

// folderEntriesV2Query is GET /issues/{key}/folder-entries's query.
type folderEntriesV2Query struct {
	pageQuery
	// Folder is empty for top-level entries or a folder UUID of the issue to list that folder's
	// direct child folders and placed artifacts.
	Folder string `query:"folder"`
	// Include adds each listed document's text (text) and its blocks (blocks), rendering each
	// listed row whole and bounding the page to includedPageMax.
	Include []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

// createFolderInput is the body of POST /issues/{key}/folders.
type createFolderInput struct {
	Name     string  `json:"name" required:"true"`
	ParentID *string `json:"parent_id"`
}

// renameFolderInput is the body of PATCH /folders/{id}.
type renameFolderInput struct {
	Name string `json:"name" required:"true"`
}

// moveFolderInput is the body of PUT /folders/{id}/parent.
type moveFolderInput struct {
	ParentID *string `json:"parent_id"`
}

// placeArtifactInput is the body of PUT /artifacts/{id}/folder.
type placeArtifactInput struct {
	FolderID *string `json:"folder_id"`
}

// folderCreateRecovery is the recovery point committed in the create transaction of
// POST /issues/{key}/folders so a keyed retry can recover the created folder even when the
// stored response bytes were not kept.
type folderCreateRecovery struct {
	FolderID string `json:"folder_id"`
}

// folderOpKind identifies the five domain operations of the shared folder core.
type folderOpKind uint8

const (
	folderOpCreate folderOpKind = iota + 1
	folderOpRename
	folderOpMove
	folderOpDelete
	folderOpPlaceArtifact
)

// folderOpInput carries the path/body inputs and owning context that document-mode handlers
// pass to planFolderOp under the issue's lock.
type folderOpInput struct {
	kind     folderOpKind
	issueKey string
	project  string
	folderID string
	name     string
	parentID *string
	artifact model.Artifact
	actor    model.Actor
}

// folderOpPlan is the pure write plan returned by planFolderOp: every read and check has run and
// nothing has been written yet. queueFolderOp queues its writes on a caller's store.WriteBatch
// without issuing any read.
type folderOpPlan struct {
	noop           bool
	at             time.Time
	cureArtifactID string
	stated         graphstore.Uncaused
	event          model.Event
	recovery       *folderCreateRecovery
	folder         folderV2
	removed        folderRemovedV2
	placement      artifactPlacementV2
}

// advanceTime moves every planned node and tuple timestamp forward to at, used after
// WriteDocumentNodeOwed cures a missing, gone or replaced document node so the placement tuple
// is strictly later than the cure's own statement time.
func (p *folderOpPlan) advanceTime(at time.Time) {
	p.at = at
	for index := range p.stated.Nodes {
		p.stated.Nodes[index].MadeAt = at
	}
	for index := range p.stated.Tuples {
		p.stated.Tuples[index].Tuple.At = at
	}
}

// planFolderOp performs all reads and invariant checks for a folder domain operation under the
// caller's lock and returns the complete write plan and event. It writes nothing.
func planFolderOp(ctx context.Context, q queryer, in folderOpInput) (folderOpPlan, error) {
	switch in.kind {
	case folderOpCreate:
		return planFolderCreate(ctx, q, in)
	case folderOpRename:
		return planFolderRename(ctx, q, in)
	case folderOpMove:
		return planFolderMove(ctx, q, in)
	case folderOpDelete:
		return planFolderDelete(ctx, q, in)
	case folderOpPlaceArtifact:
		return planFolderPlaceArtifact(ctx, q, in)
	default:
		return folderOpPlan{}, fmt.Errorf("unknown folder operation %d", in.kind)
	}
}

// queueFolderOp queues a planned folder operation onto b without reading the database: optional
// folder node writes, optional create recovery point, the issue-owned event and the caused
// tuples under graphstore.LatestEvent.
func queueFolderOp(
	ctx context.Context,
	b *store.WriteBatch,
	broker *events.Broker,
	plan folderOpPlan,
	onEvent func(model.Event),
) error {
	if plan.noop {
		return nil
	}
	if len(plan.stated.Nodes) > 0 {
		graphstore.QueueNodes(b, plan.stated)
	}
	if plan.recovery != nil {
		if err := queueRequestKeyRecovery(ctx, b, *plan.recovery); err != nil {
			return err
		}
	}
	if err := broker.QueueAppend(b, plan.event, onEvent); err != nil {
		return err
	}
	graphstore.QueueCaused(b, plan.stated, graphstore.LatestEvent)
	return nil
}

// maxFolderNameBytes bounds folder names independently of artifact addresses.
const maxFolderNameBytes = 2692

func validateFolderName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errorf(apicode.InvalidFolder, "folder name is required")
	}
	if len(name) > maxFolderNameBytes {
		return "", errorf(apicode.InvalidFolder,
			"folder name is %d bytes, past the %d bytes a folder's name may hold; give it a shorter name",
			len(name), maxFolderNameBytes)
	}
	return name, nil
}

func parseTargetFolderID(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	parsed, err := uuid.Parse(strings.TrimSpace(*raw))
	if err != nil {
		return nil, errorf(apicode.InvalidFolder, "folder id %q is not a valid UUID", *raw)
	}
	canonical := parsed.String()
	return &canonical, nil
}

func planFolderCreate(ctx context.Context, q queryer, in folderOpInput) (folderOpPlan, error) {
	name, err := validateFolderName(in.name)
	if err != nil {
		return folderOpPlan{}, err
	}
	parentID, err := parseTargetFolderID(in.parentID)
	if err != nil {
		return folderOpPlan{}, err
	}
	if parentID != nil {
		parent, found, err := folderByID(ctx, q, *parentID, in.actor, true)
		if err != nil {
			return folderOpPlan{}, err
		}
		if !found {
			return folderOpPlan{}, errorf(apicode.FolderNotFound, "parent folder %s not found", *parentID)
		}
		if parent.IssueKey != in.issueKey {
			return folderOpPlan{}, errorf(apicode.InvalidFolder,
				"parent folder %s belongs to issue %s, not %s", parent.ID, parent.IssueKey, in.issueKey)
		}
	}
	folderID := in.folderID
	if folderID == "" {
		folderID = uuid.NewString()
	}
	at, err := graphstore.StatementTime(ctx, q, graphstore.KindFolder, folderID)
	if err != nil {
		return folderOpPlan{}, err
	}
	node := graphstore.FolderNode(folderID, in.project, name, in.actor, at)
	attrTuples, err := graphstore.AttributeTuples(node)
	if err != nil {
		return folderOpPlan{}, fmt.Errorf("plan folder %s attributes: %w", folderID, err)
	}
	tuples := make([]graphstore.Tuple, 0, len(attrTuples)+2)
	tuples = append(tuples, attrTuples...)
	tuples = append(tuples, graphstore.Tuple{
		FromKind: graphstore.KindFolder, FromID: folderID,
		Kind: graphstore.TupleFolderOf, ToKind: graphstore.KindIssue, ToID: in.issueKey,
		At: at, Who: in.actor, Asserted: true,
	})
	if parentID != nil {
		tuples = append(tuples, inFolderTuple(graphstore.KindFolder, folderID, *parentID, at, in.actor, true))
	}
	folder := folderV2{
		ID:        folderID,
		IssueKey:  in.issueKey,
		Project:   in.project,
		Name:      name,
		ParentID:  parentID,
		CreatedBy: in.actor,
		CreatedAt: at,
	}
	event := issueOwner(in.issueKey).event("folder.created", in.actor, map[string]any{
		"folder": folder,
	})
	return folderOpPlan{
		at:       at,
		stated:   graphstore.PlanUncaused([]graphstore.Node{node}, tuples),
		event:    event,
		recovery: &folderCreateRecovery{FolderID: folderID},
		folder:   folder,
	}, nil
}

func planFolderRename(ctx context.Context, q queryer, in folderOpInput) (folderOpPlan, error) {
	name, err := validateFolderName(in.name)
	if err != nil {
		return folderOpPlan{}, err
	}
	current, found, err := folderByID(ctx, q, in.folderID, in.actor, true)
	if err != nil {
		return folderOpPlan{}, err
	}
	if !found {
		return folderOpPlan{}, errorf(apicode.FolderNotFound, "folder not found")
	}
	if current.Name == name {
		return folderOpPlan{noop: true, folder: current}, nil
	}
	at, err := graphstore.StatementTime(ctx, q, graphstore.KindFolder, current.ID)
	if err != nil {
		return folderOpPlan{}, err
	}
	node := graphstore.FolderNode(current.ID, current.Project, name, in.actor, at)
	attrTuples, err := graphstore.AttributeTuples(node)
	if err != nil {
		return folderOpPlan{}, fmt.Errorf("plan folder %s rename attributes: %w", current.ID, err)
	}
	updated := current
	updated.Name = name
	event := issueOwner(current.IssueKey).event("folder.renamed", in.actor, map[string]any{
		"folder":        updated,
		"previous_name": current.Name,
	})
	return folderOpPlan{
		at:     at,
		stated: graphstore.PlanUncaused([]graphstore.Node{node}, attrTuples),
		event:  event,
		folder: updated,
	}, nil
}

func planFolderMove(ctx context.Context, q queryer, in folderOpInput) (folderOpPlan, error) {
	targetParentID, err := parseTargetFolderID(in.parentID)
	if err != nil {
		return folderOpPlan{}, err
	}
	current, found, err := folderByID(ctx, q, in.folderID, in.actor, true)
	if err != nil {
		return folderOpPlan{}, err
	}
	if !found {
		return folderOpPlan{}, errorf(apicode.FolderNotFound, "folder not found")
	}
	if targetParentID != nil {
		if *targetParentID == current.ID {
			return folderOpPlan{}, errorf(apicode.InvalidFolder,
				"folder %s cannot be moved into itself", current.ID)
		}
		target, targetFound, err := folderByID(ctx, q, *targetParentID, in.actor, true)
		if err != nil {
			return folderOpPlan{}, err
		}
		if !targetFound {
			return folderOpPlan{}, errorf(apicode.FolderNotFound, "parent folder %s not found", *targetParentID)
		}
		if target.IssueKey != current.IssueKey {
			return folderOpPlan{}, errorf(apicode.InvalidFolder,
				"parent folder %s belongs to issue %s, not %s", target.ID, target.IssueKey, current.IssueKey)
		}
	}
	if stringPointersEqual(current.ParentID, targetParentID) {
		return folderOpPlan{noop: true, folder: current}, nil
	}
	if targetParentID != nil {
		parents, err := loadIssueFolderParents(ctx, q, current.IssueKey, in.actor)
		if err != nil {
			return folderOpPlan{}, err
		}
		seen := map[string]bool{current.ID: true}
		for cursor := *targetParentID; cursor != ""; {
			if seen[cursor] {
				return folderOpPlan{}, errorf(apicode.InvalidFolder,
					"folder %s cannot be moved into its own descendant %s", current.ID, *targetParentID)
			}
			seen[cursor] = true
			cursor = parents[cursor]
		}
	}
	at, err := graphstore.StatementTime(ctx, q, graphstore.KindFolder, current.ID)
	if err != nil {
		return folderOpPlan{}, err
	}
	tuples := make([]graphstore.Tuple, 0, 2)
	if current.ParentID != nil {
		tuples = append(tuples, inFolderTuple(graphstore.KindFolder, current.ID, *current.ParentID, at, in.actor, false))
	}
	if targetParentID != nil {
		tuples = append(tuples, inFolderTuple(graphstore.KindFolder, current.ID, *targetParentID, at, in.actor, true))
	}
	updated := current
	updated.ParentID = targetParentID
	event := issueOwner(current.IssueKey).event("folder.moved", in.actor, map[string]any{
		"folder":             updated,
		"previous_parent_id": current.ParentID,
	})
	return folderOpPlan{
		at:     at,
		stated: graphstore.PlanUncaused(nil, tuples),
		event:  event,
		folder: updated,
	}, nil
}

type placedArtifactRef struct {
	id     string
	refKey string
}

func planFolderDelete(ctx context.Context, q queryer, in folderOpInput) (folderOpPlan, error) {
	current, found, err := folderByID(ctx, q, in.folderID, in.actor, true)
	if err != nil {
		return folderOpPlan{}, err
	}
	if !found {
		return folderOpPlan{}, errorf(apicode.FolderNotFound, "folder not found")
	}
	childFolders, err := loadDirectChildFolderIDs(ctx, q, current.IssueKey, current.ID, in.actor)
	if err != nil {
		return folderOpPlan{}, err
	}
	directArtifacts, err := loadDirectPlacedArtifacts(ctx, q, current.IssueKey, current.ID)
	if err != nil {
		return folderOpPlan{}, err
	}

	kinds := make([]string, 0, 1+len(childFolders)+len(directArtifacts))
	ids := make([]string, 0, 1+len(childFolders)+len(directArtifacts))
	kinds = append(kinds, graphstore.KindFolder)
	ids = append(ids, current.ID)
	for _, childID := range childFolders {
		kinds = append(kinds, graphstore.KindFolder)
		ids = append(ids, childID)
	}
	for _, art := range directArtifacts {
		kinds = append(kinds, graphstore.KindArtifact)
		ids = append(ids, art.refKey)
	}
	at, err := graphstore.StatementTimeMany(ctx, q, kinds, ids)
	if err != nil {
		return folderOpPlan{}, fmt.Errorf("read folder statement time: %w", err)
	}

	// Plain node write stating this folder gone alone; never WriteState, which walks part_of.
	gone := graphstore.FolderNode(current.ID, current.Project, current.Name, in.actor, at)
	gone.State = graphstore.StateGone

	tuples := make([]graphstore.Tuple, 0, 1+2*(len(childFolders)+len(directArtifacts)))
	if current.ParentID != nil {
		tuples = append(tuples, inFolderTuple(graphstore.KindFolder, current.ID, *current.ParentID, at, in.actor, false))
	}
	for _, childID := range childFolders {
		tuples = append(tuples, inFolderTuple(graphstore.KindFolder, childID, current.ID, at, in.actor, false))
		if current.ParentID != nil {
			tuples = append(tuples, inFolderTuple(graphstore.KindFolder, childID, *current.ParentID, at, in.actor, true))
		}
	}
	movedArtifacts := make([]string, 0, len(directArtifacts))
	for _, art := range directArtifacts {
		movedArtifacts = append(movedArtifacts, art.id)
		tuples = append(tuples, inFolderTuple(graphstore.KindArtifact, art.refKey, current.ID, at, in.actor, false))
		if current.ParentID != nil {
			tuples = append(tuples, inFolderTuple(graphstore.KindArtifact, art.refKey, *current.ParentID, at, in.actor, true))
		}
	}

	removed := folderRemovedV2{
		Folder:         current,
		ParentID:       current.ParentID,
		MovedFolders:   childFolders,
		MovedArtifacts: movedArtifacts,
	}
	event := issueOwner(current.IssueKey).event("folder.removed", in.actor, map[string]any{
		"folder":          current,
		"parent_id":       current.ParentID,
		"moved_folders":   childFolders,
		"moved_artifacts": movedArtifacts,
	})
	return folderOpPlan{
		at:      at,
		stated:  graphstore.PlanUncaused([]graphstore.Node{gone}, tuples),
		event:   event,
		removed: removed,
	}, nil
}

func planFolderPlaceArtifact(ctx context.Context, q queryer, in folderOpInput) (folderOpPlan, error) {
	artifact := in.artifact
	if artifact.IssueKey == nil {
		return folderOpPlan{}, errorf(apicode.InvalidFolder,
			"artifact %s (%s) does not belong to an issue and cannot be placed in a folder",
			artifact.ID, artifact.Slug)
	}
	retiredOrMoved, err := isArtifactRetiredOrConverted(ctx, q, artifact.ID, artifact.RefKey)
	if err != nil {
		return folderOpPlan{}, err
	}
	if retiredOrMoved {
		return folderOpPlan{}, errorf(apicode.InvalidFolder,
			"document %s (%s) is retired or converted and cannot be placed in a folder",
			artifact.ID, artifact.Slug)
	}
	if !graphstore.AddressFits(artifact.RefKey) {
		return folderOpPlan{}, errorf(apicode.InvalidFolder,
			"document %s (%s) has address length %d bytes, past the %d-byte store address bound and cannot be placed in a folder",
			artifact.ID, artifact.Slug, len(artifact.RefKey), graphstore.MaxAddressBytes)
	}
	targetFolderID, err := parseTargetFolderID(in.parentID)
	if err != nil {
		return folderOpPlan{}, err
	}
	var targetFolder *folderV2
	if targetFolderID != nil {
		loaded, found, err := folderByID(ctx, q, *targetFolderID, in.actor, true)
		if err != nil {
			return folderOpPlan{}, err
		}
		if !found {
			return folderOpPlan{}, errorf(apicode.FolderNotFound, "folder %s not found", *targetFolderID)
		}
		if loaded.IssueKey != *artifact.IssueKey {
			return folderOpPlan{}, errorf(apicode.InvalidFolder,
				"folder %s belongs to issue %s, not %s", loaded.ID, loaded.IssueKey, *artifact.IssueKey)
		}
		targetFolder = &loaded
	}
	currentFolderID, err := readArtifactPlacementID(ctx, q, artifact.ID)
	if err != nil {
		return folderOpPlan{}, err
	}
	placement := artifactPlacementV2{
		ArtifactID: artifact.ID,
		IssueKey:   artifact.IssueKey,
		RefKey:     artifact.RefKey,
		FolderID:   targetFolderID,
		Folder:     targetFolder,
	}
	if stringPointersEqual(currentFolderID, targetFolderID) {
		return folderOpPlan{noop: true, placement: placement}, nil
	}
	at, err := graphstore.StatementTime(ctx, q, graphstore.KindArtifact, artifact.RefKey)
	if err != nil {
		return folderOpPlan{}, err
	}
	if err := loadArtifactDetails(ctx, q, []*model.Artifact{&artifact}); err != nil {
		return folderOpPlan{}, err
	}
	tuples := make([]graphstore.Tuple, 0, 2)
	if currentFolderID != nil {
		tuples = append(tuples, inFolderTuple(graphstore.KindArtifact, artifact.RefKey, *currentFolderID, at, in.actor, false))
	}
	if targetFolderID != nil {
		tuples = append(tuples, inFolderTuple(graphstore.KindArtifact, artifact.RefKey, *targetFolderID, at, in.actor, true))
	}
	event := ownerForArtifact(artifact).event("artifact.placed", in.actor, map[string]any{
		"artifact":           artifact,
		"folder_id":          targetFolderID,
		"previous_folder_id": currentFolderID,
	})
	return folderOpPlan{
		at:             at,
		cureArtifactID: artifact.ID,
		stated:         graphstore.PlanUncaused(nil, tuples),
		event:          event,
		placement:      placement,
	}, nil
}

func inFolderTuple(fromKind, fromID, toID string, at time.Time, who model.Actor, asserted bool) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: fromKind, FromID: fromID,
		Kind: graphstore.TupleInFolder, ToKind: graphstore.KindFolder, ToID: toID,
		At: at, Who: who, Asserted: asserted,
	}
}

func isArtifactRetiredOrConverted(ctx context.Context, q queryer, artifactID, refKey string) (bool, error) {
	var retired bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from artifact_retirements r where r.artifact_id = $1::uuid)
	`, artifactID).Scan(&retired); err != nil {
		return false, fmt.Errorf("read whether artifact %s is retired or converted: %w", artifactID, err)
	}
	moved, err := graphstore.CurrentOut(ctx, q, graphstore.KindArtifact, refKey, []string{graphstore.TupleMovedTo})
	if err != nil {
		return false, fmt.Errorf("read whether artifact %s is retired or converted: %w", artifactID, err)
	}
	return retired || len(moved) > 0, nil
}

func readArtifactPlacementID(ctx context.Context, q queryer, artifactID string) (*string, error) {
	var folderID *string
	if err := q.QueryRow(ctx, `
		select (`+refs.PlacementSQL("a")+`)
		from artifacts a
		where a.id = $1::uuid
	`, artifactID).Scan(&folderID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("read folder placement of artifact %s: %w", artifactID, err)
	}
	return folderID, nil
}

func folderParentSubquery(nodeAlias string) string {
	return folderRelationSubquery(nodeAlias, graphstore.TupleInFolder, graphstore.KindFolder)
}

func folderIssueSubquery(nodeAlias string) string {
	return folderRelationSubquery(nodeAlias, graphstore.TupleFolderOf, graphstore.KindIssue)
}

func folderRelationSubquery(nodeAlias, tupleKind, toKind string) string {
	return `select newest.to_id from (
			` + graphstore.CurrentTupleRead(
		`t.to_kind, t.to_id`,
		`t.to_id, t.seq, t.asserted`,
		`t.from_kind = '`+graphstore.KindFolder+`' and t.from_id = `+nodeAlias+`.id
			and t.kind = '`+tupleKind+`' and t.to_kind = '`+toKind+`'`,
	) + `
		) newest
		where newest.asserted
		order by newest.seq desc
		limit 1`
}

func scanFolderV2(row pgx.Row) (folderV2, bool, error) {
	var (
		id, project string
		issueKey    *string
		rawAttrs    []byte
		parentID    *string
		madeByJSON  []byte
		madeAt      time.Time
	)
	err := row.Scan(&id, &issueKey, &project, &rawAttrs, &parentID, &madeByJSON, &madeAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return folderV2{}, false, nil
	}
	if err != nil {
		return folderV2{}, false, err
	}
	if issueKey == nil || *issueKey == "" {
		return folderV2{}, false, nil
	}
	var attrs graphstore.FolderAttributes
	if err := graphstore.DecodeAttributes(rawAttrs, &attrs); err != nil {
		return folderV2{}, false, fmt.Errorf("decode folder %s attributes: %w", id, err)
	}
	var actor model.Actor
	if len(madeByJSON) > 0 {
		if err := json.Unmarshal(madeByJSON, &actor); err != nil {
			return folderV2{}, false, fmt.Errorf("decode folder %s author: %w", id, err)
		}
	}
	return folderV2{
		ID:        id,
		IssueKey:  *issueKey,
		Project:   project,
		Name:      attrs.Name,
		ParentID:  parentID,
		CreatedBy: actor,
		CreatedAt: madeAt.UTC(),
	}, true, nil
}

func folderByID(ctx context.Context, q queryer, id string, who model.Actor, live bool) (folderV2, bool, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return folderV2{}, false, nil
	}
	stateClause := ""
	if live {
		stateClause = " and n.state <> '" + graphstore.StateGone + "'"
	}
	row := q.QueryRow(ctx, `
		select n.id,
		       (`+folderIssueSubquery("n")+`),
		       coalesce(n.project_key, ''),
		       n.attributes,
		       (`+folderParentSubquery("n")+`),
		       n.made_by,
		       n.made_at
		from graph_nodes n
		where n.kind = '`+graphstore.KindFolder+`' and n.id = $1`+stateClause+`
		  and `+refs.VisibleKindRow(graphstore.KindFolder, "n", "$2")+`
	`, parsed.String(), refs.VisibilityArg(who))
	return scanFolderV2(row)
}

// ownedFoldersSQL selects the live, visible folders of the issue bound at issueParam.
// Its graph node alias is n; callers add parent filters and ordering.
func ownedFoldersSQL(issueParam, visibilityParam string) string {
	return `from (
			` + graphstore.CurrentTupleRead(
		`t.from_kind, t.from_id`,
		`t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = `+issueParam+` and t.kind = '`+graphstore.TupleFolderOf+`' and t.from_kind = '`+graphstore.KindFolder+`'`,
	) + `
		) owned
		join graph_nodes n on n.kind = '` + graphstore.KindFolder + `' and n.id = owned.from_id
		where owned.asserted and n.state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleKindRow(graphstore.KindFolder, "n", visibilityParam)
}

func loadIssueFolderParents(ctx context.Context, q queryer, issueKey string, who model.Actor) (map[string]string, error) {
	rows, err := q.Query(ctx, `
		select n.id, coalesce((`+folderParentSubquery("n")+`), '')
		`+ownedFoldersSQL("$1", "$2")+`
	`, issueKey, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read folder hierarchy of %s: %w", issueKey, err)
	}
	defer rows.Close()
	parents := map[string]string{}
	for rows.Next() {
		var id, parent string
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, fmt.Errorf("scan folder parent of %s: %w", issueKey, err)
		}
		if parent != "" {
			parents[id] = parent
		}
	}
	return parents, rows.Err()
}

func loadDirectChildFolderIDs(ctx context.Context, q queryer, issueKey, parentID string, who model.Actor) ([]string, error) {
	rows, err := q.Query(ctx, `
		select n.id
		`+ownedFoldersSQL("$1", "$3")+`
		  and (`+folderParentSubquery("n")+`) = $2
		order by n.id
	`, issueKey, parentID, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read direct child folders of %s: %w", parentID, err)
	}
	defer rows.Close()
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("scan direct child folders of %s: %w", parentID, err)
	}
	return ids, nil
}

func loadDirectPlacedArtifacts(ctx context.Context, q queryer, issueKey, folderID string) ([]placedArtifactRef, error) {
	rows, err := q.Query(ctx, `
		select a.id::text, a.ref_key
		from (
			select distinct t.from_id
			from graph_tuples t
			where t.to_kind = '`+graphstore.KindFolder+`' and t.to_id = $2
			  and t.kind = '`+graphstore.TupleInFolder+`' and t.from_kind = '`+graphstore.KindArtifact+`'
		) placed
		join artifacts a on a.ref_key = placed.from_id
		where a.issue_key = $1
		  and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		  and (`+refs.PlacementSQL("a")+`) = $2
		order by a.id
	`, issueKey, folderID)
	if err != nil {
		return nil, fmt.Errorf("read artifacts placed in folder %s: %w", folderID, err)
	}
	defer rows.Close()
	var placed []placedArtifactRef
	for rows.Next() {
		var item placedArtifactRef
		if err := rows.Scan(&item.id, &item.refKey); err != nil {
			return nil, fmt.Errorf("scan artifact placed in folder %s: %w", folderID, err)
		}
		placed = append(placed, item)
	}
	return placed, rows.Err()
}

func listIssueFolders(
	ctx context.Context,
	q queryer,
	issueKey string,
	parentFilter *string,
	who model.Actor,
	limit, offset int,
) ([]folderV2, int, error) {
	visArg := refs.VisibilityArg(who)
	parentClause := ""
	countArgs := []any{issueKey, visArg}
	if parentFilter != nil {
		if *parentFilter == "" {
			parentClause = ` and (` + folderParentSubquery("n") + `) is null`
		} else {
			parentClause = ` and (` + folderParentSubquery("n") + `) = $3`
			countArgs = append(countArgs, *parentFilter)
		}
	}
	fromWhere := ownedFoldersSQL("$1", "$2") + parentClause

	var total int
	if err := q.QueryRow(ctx, `select count(*) `+fromWhere, countArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count folders of %s: %w", issueKey, err)
	}
	if limit <= 0 || offset >= total {
		return []folderV2{}, total, nil
	}
	listArgs := append(slices.Clone(countArgs), limit, offset)
	limitParam := fmt.Sprintf("$%d", len(countArgs)+1)
	offsetParam := fmt.Sprintf("$%d", len(countArgs)+2)
	rows, err := q.Query(ctx, `
		select n.id, $1::text, coalesce(n.project_key, ''), n.attributes, (`+folderParentSubquery("n")+`), n.made_by, n.made_at
		`+fromWhere+`
		order by n.made_at asc, n.id asc
		limit `+limitParam+` offset `+offsetParam, listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list folders of %s: %w", issueKey, err)
	}
	defer rows.Close()
	folders := make([]folderV2, 0, min(limit, total-offset))
	for rows.Next() {
		folder, ok, err := scanFolderV2(rows)
		if err != nil {
			return nil, 0, err
		}
		if ok {
			folders = append(folders, folder)
		}
	}
	return folders, total, rows.Err()
}

// beginFolderIssueWrite opens a transaction for creating a folder on issueKey, taking the issue's
// owner lock and refusing a missing or closed issue before any write.
func (s *server) beginFolderIssueWrite(w http.ResponseWriter, r *http.Request, issueKey string) (pgx.Tx, string, bool) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, "", false
	}
	refused := func(err error) (pgx.Tx, string, bool) {
		_ = tx.Rollback(ctx)
		s.writeHandlerError(w, r, err)
		return nil, "", false
	}
	if _, err := s.requireOpenOwnerStatus(ctx, tx, issueOwner(issueKey)); err != nil {
		return refused(err)
	}
	var project string
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, issueKey).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return refused(errorf(apicode.IssueNotFound, "issue not found"))
		}
		return refused(fmt.Errorf("read project of issue %s: %w", issueKey, err))
	}
	return tx, project, true
}

// beginFolderWrite opens a transaction for mutating an existing folder {id}: it reads the
// folder's owning issue outside the transaction, takes that issue's owner lock and refuses a
// closed issue before planFolderOp re-reads the folder under the lock.
func (s *server) beginFolderWrite(w http.ResponseWriter, r *http.Request, actor model.Actor) (pgx.Tx, string, bool) {
	ctx := r.Context()
	folderID := r.PathValue("id")
	folder, found, err := folderByID(ctx, s.deps.Store.Pool, folderID, actor, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, "", false
	}
	if !found {
		s.writeHandlerError(w, r, errorf(apicode.FolderNotFound, "folder not found"))
		return nil, "", false
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, "", false
	}
	refused := func(err error) (pgx.Tx, string, bool) {
		_ = tx.Rollback(ctx)
		s.writeHandlerError(w, r, err)
		return nil, "", false
	}
	if _, err := s.requireOpenOwnerStatus(ctx, tx, issueOwner(folder.IssueKey)); err != nil {
		return refused(err)
	}
	return tx, folder.ID, true
}

// runFolderOpInDocumentMode runs planFolderOp, cures an owed document node when placing a
// document, queues the write via queueFolderOp, commits the caller's transaction, and publishes
// the committed event.
func (s *server) runFolderOpInDocumentMode(ctx context.Context, tx pgx.Tx, in folderOpInput) (folderOpPlan, error) {
	plan, err := planFolderOp(ctx, tx, in)
	if err != nil {
		return folderOpPlan{}, err
	}
	if plan.noop {
		return plan, nil
	}
	if plan.cureArtifactID != "" {
		curedAt, cured, err := graphcensus.WriteDocumentNodeOwed(ctx, tx, plan.cureArtifactID)
		if err != nil {
			return folderOpPlan{}, err
		}
		if cured && !plan.at.After(curedAt) {
			plan.advanceTime(curedAt.Add(time.Microsecond))
		}
	}
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return queueFolderOp(ctx, b, s.deps.Events, plan, func(written model.Event) {
			appended = written
		})
	}); err != nil {
		return folderOpPlan{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return folderOpPlan{}, err
	}
	s.publish(ctx, appended)
	return plan, nil
}

// replayFolderCreate answers a keyed retry of POST /issues/{key}/folders when no stored response
// body remained, by reading the created folder back by id.
func (s *server) replayFolderCreate(w http.ResponseWriter, r *http.Request, point folderCreateRecovery, _ []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	folder, found, err := folderByID(r.Context(), s.deps.Store.Pool, point.FolderID, who, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found {
		s.writeHandlerError(w, r, errorf(apicode.FolderNotFound, "folder not found"))
		return
	}
	WriteJSON(w, http.StatusCreated, folder)
}

func (s *server) listIssueFoldersV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[folderListV2Query](r)
	folders, total, err := listIssueFolders(r.Context(), s.deps.Store.Pool, key, nil, who, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(folders, total, query.pageQuery))
}

func (s *server) listIssueFolderEntriesV2(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", contracts.DispatchAsksHeader)
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[folderEntriesV2Query](r)
	ctx, pool := r.Context(), s.deps.Store.Pool

	parentFilter := ""
	if query.Folder != "" {
		parsed, err := uuid.Parse(strings.TrimSpace(query.Folder))
		if err != nil {
			s.writeHandlerError(w, r, errorf(apicode.InvalidFolder, "folder %q is not a valid UUID", query.Folder))
			return
		}
		folder, found, err := folderByID(ctx, pool, parsed.String(), who, true)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !found || folder.IssueKey != key {
			s.writeHandlerError(w, r, errorf(apicode.FolderNotFound, "folder not found"))
			return
		}
		parentFilter = folder.ID
	}

	// Build the standing issue artifact list reusing artifactList and bySlugOrStanding("") with
	// refs.PlacementSQL as the sole placement condition.
	var list artifactList
	list.where("issue_key = " + list.argument(key))
	list.bySlugOrStanding("")
	if parentFilter == "" {
		list.where("(" + refs.PlacementSQL("artifacts") + ") is null")
	} else {
		list.where("(" + refs.PlacementSQL("artifacts") + ") = " + list.argument(parentFilter))
	}
	clause := strings.Join(list.conditions, " and ")

	var totalArtifacts int
	if err := pool.QueryRow(ctx, `select count(*) from artifacts where `+clause, list.arguments...).Scan(&totalArtifacts); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("count artifacts in folder: %w", err))
		return
	}

	folders, totalFolders, err := listIssueFolders(ctx, pool, key, &parentFilter, who, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	total := totalFolders + totalArtifacts

	items := make([]folderEntryV2, 0, min(query.Limit, max(0, total-query.Offset)))
	for index := range folders {
		items = append(items, folderEntryV2{Kind: graphstore.KindFolder, Folder: &folders[index]})
	}

	remaining := query.Limit - len(items)
	if remaining > 0 && totalArtifacts > 0 {
		artifactOffset := max(0, query.Offset-totalFolders)
		if artifactOffset < totalArtifacts {
			artifactRows, err := s.readArtifactRowsV2(ctx, r, list, remaining, artifactOffset, query.Include, "read artifacts in folder")
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			for index := range artifactRows {
				items = append(items, folderEntryV2{Kind: graphstore.KindArtifact, Artifact: &artifactRows[index]})
			}
		}
	}

	WriteJSON(w, http.StatusOK, newPage(items, total, query.pageQuery))
}

func (s *server) getArtifactFolderV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	artifact, err := loadArtifactRowByID(ctx, pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	folderID, err := readArtifactPlacementID(ctx, pool, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var folder *folderV2
	if folderID != nil {
		loaded, found, err := folderByID(ctx, pool, *folderID, who, true)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if found && (artifact.IssueKey == nil || loaded.IssueKey == *artifact.IssueKey) {
			folder = &loaded
		} else {
			folderID = nil
		}
	}
	WriteJSON(w, http.StatusOK, artifactPlacementV2{
		ArtifactID: artifact.ID,
		IssueKey:   artifact.IssueKey,
		RefKey:     artifact.RefKey,
		FolderID:   folderID,
		Folder:     folder,
	})
}

func (s *server) createFolderV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	input := v2Body[createFolderInput](r)
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	tx, project, ok := s.beginFolderIssueWrite(w, r, key)
	if !ok {
		return
	}
	defer tx.Rollback(r.Context())
	plan, err := s.runFolderOpInDocumentMode(r.Context(), tx, folderOpInput{
		kind:     folderOpCreate,
		issueKey: key,
		project:  project,
		name:     input.Name,
		parentID: input.ParentID,
		actor:    actor,
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, plan.folder)
}

func (s *server) renameFolderV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	input := v2Body[renameFolderInput](r)
	s.runFolderMutation(w, r, folderOpInput{kind: folderOpRename, name: input.Name, actor: actor})
}

func (s *server) moveFolderV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	input := v2Body[moveFolderInput](r)
	s.runFolderMutation(w, r, folderOpInput{kind: folderOpMove, parentID: input.ParentID, actor: actor})
}

func (s *server) deleteFolderV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.runFolderMutation(w, r, folderOpInput{kind: folderOpDelete, actor: actor})
}

func (s *server) runFolderMutation(w http.ResponseWriter, r *http.Request, in folderOpInput) {
	tx, folderID, ok := s.beginFolderWrite(w, r, in.actor)
	if !ok {
		return
	}
	defer tx.Rollback(r.Context())
	in.folderID = folderID
	plan, err := s.runFolderOpInDocumentMode(r.Context(), tx, in)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if in.kind == folderOpDelete {
		WriteJSON(w, http.StatusOK, plan.removed)
	} else {
		WriteJSON(w, http.StatusOK, plan.folder)
	}
}

func (s *server) placeArtifactV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	input := v2Body[placeArtifactInput](r)
	tx, artifact, _, ok := s.beginArtifactWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(r.Context())
	plan, err := s.runFolderOpInDocumentMode(r.Context(), tx, folderOpInput{
		kind:     folderOpPlaceArtifact,
		artifact: artifact,
		parentID: input.FolderID,
		actor:    actor,
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, plan.placement)
}
