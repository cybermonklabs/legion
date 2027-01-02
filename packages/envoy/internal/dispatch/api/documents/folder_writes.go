package documents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	folderNameMax  = 200
	folderDepthMax = 8
)

func (s *Server) listFoldersV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[folderListQuery](r)
	var folders []model.Folder
	err := s.StoreOf(r.Context()).Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		found, sees, err := core.ReadCallerRow(ctx, tx, routing.ProjectPathIssue, core.StepPath{"key": query.Issue}, viewer)
		if err != nil {
			return err
		}
		if !found || !sees {
			return core.IssueNotFoundV2(query.Issue)
		}
		folders, err = issueFolders(ctx, tx, query.Issue)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(folderAnswers(folders), query.PageQuery))
}

func folderAnswers(folders []model.Folder) []FolderV2 {
	answers := make([]FolderV2, len(folders))
	for index, folder := range folders {
		answers[index] = FolderV2(folder)
	}
	return answers
}

func (s *Server) createFolderV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[createFolderInput](r)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	name, err := folderName(input.Name)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	parentID, err := folderIDOf(input.ParentID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	caller, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	visible, err := core.IssuesVisibleTo(ctx, s.Deps.Store.Pool, caller, []string{input.Issue})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !visible[input.Issue] {
		s.WriteHandlerError(w, r, core.IssueNotFoundV2(input.Issue))
		return
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.RequireOpenOwner(ctx, tx, core.IssueOwner(input.Issue))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var project string
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, input.Issue).Scan(&project); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	folders, err := issueFolders(ctx, tx, input.Issue)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tree := folderTreeOf(folders)
	if parentID != nil {
		if _, held := tree.folders[*parentID]; !held {
			s.WriteHandlerError(w, r, MissingFolderV2(*parentID))
			return
		}
		if depth := tree.depth(*parentID) + 1; depth > folderDepthMax {
			s.WriteHandlerError(w, r, folderTooDeep(depth))
			return
		}
	}
	id := uuid.NewString()
	at, err := statementTime(ctx, tx, [][2]string{{graphstore.KindFolder, id}})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	node := graphstore.FolderNode(id, project, name, graphstore.StateLive, actor, at)
	tuples, err := graphstore.AttributeTuples(node)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tuples = append(tuples, graphstore.Tuple{
		FromKind: graphstore.KindFolder, FromID: id, Kind: graphstore.LinkPartOf, ToKind: graphstore.KindIssue, ToID: input.Issue,
		At: at, Who: actor, SourceEvent: graphstore.NoEvent, Asserted: true,
	})
	if parentID != nil {
		tuples = append(tuples, graphstore.FiledIn(graphstore.KindFolder, id, *parentID, true, actor, at))
	}
	folder := model.Folder{
		ID: id, IssueKey: input.Issue, Project: project, Name: name, ParentID: parentID,
		Documents: []string{}, CreatedBy: actor, CreatedAt: at,
	}
	event, ok := s.writeFolderChange(w, r, tx, graphstore.PlanUncaused([]graphstore.Node{node}, tuples),
		model.FolderCreated.New(core.IssueOwner(input.Issue).Event(actor), actor, model.FolderCreatedEventPayload{Folder: folder}))
	if !ok {
		return
	}
	if !s.commitFolderWrite(w, r, tx, event) {
		return
	}
	routing.WriteJSON(w, http.StatusCreated, FolderV2(folder))
}

type parentChange struct {
	named bool
	to    *string
}

func parentChangeOf(raw json.RawMessage) (parentChange, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return parentChange{}, nil
	}
	var id *string
	if err := json.Unmarshal(raw, &id); err != nil {
		return parentChange{}, core.Errorf(apicode.InvalidInput, "parent_id is a folder id or null")
	}
	to, err := folderIDOf(id)
	return parentChange{named: true, to: to}, err
}

func (s *Server) patchFolderV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[PatchFolderInput](r)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	var name string
	if input.Name != nil {
		var err error
		if name, err = folderName(*input.Name); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	parent, err := parentChangeOf(input.ParentID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, folder, folders, ok := s.beginFolderWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(r.Context())
	ctx := r.Context()
	renamed := input.Name != nil && name != folder.Name
	moved := parent.named && !samePlace(parent.to, folder.ParentID)
	if moved {
		tree := folderTreeOf(folders)
		if parent.to != nil {
			if _, held := tree.folders[*parent.to]; !held {
				s.WriteHandlerError(w, r, MissingFolderV2(*parent.to))
				return
			}
			if *parent.to == folder.ID || tree.isBelow(*parent.to, folder.ID) {
				s.WriteHandlerError(w, r, core.Errorf(apicode.FolderCycle,
					"folder %s cannot be filed in folder %s, which is the folder itself or a folder inside it", folder.ID, *parent.to))
				return
			}
		}
		depth := tree.height(folder.ID)
		if parent.to != nil {
			depth += tree.depth(*parent.to)
		}
		if depth > folderDepthMax {
			s.WriteHandlerError(w, r, folderTooDeep(depth))
			return
		}
	}
	if !renamed && !moved {
		routing.WriteJSON(w, http.StatusOK, FolderV2(folder))
		return
	}
	at, err := statementTime(ctx, tx, [][2]string{{graphstore.KindFolder, folder.ID}})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var written []model.Event
	if renamed {
		previous := folder.Name
		folder.Name = name
		node := graphstore.FolderNode(folder.ID, folder.Project, name, graphstore.StateLive, actor, at)
		tuples, err := graphstore.AttributeTuples(node)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		event, ok := s.writeFolderChange(w, r, tx, graphstore.PlanUncaused([]graphstore.Node{node}, tuples),
			model.FolderRenamed.New(core.IssueOwner(folder.IssueKey).Event(actor), actor,
				model.FolderRenamedEventPayload{Folder: folder, PreviousName: previous}))
		if !ok {
			return
		}
		written = append(written, event)
	}
	if moved {
		previous := folder.ParentID
		folder.ParentID = parent.to
		tuples := refiled(graphstore.KindFolder, folder.ID, previous, parent.to, actor, at)
		event, ok := s.writeFolderChange(w, r, tx, graphstore.PlanUncaused(nil, tuples),
			model.FolderMoved.New(core.IssueOwner(folder.IssueKey).Event(actor), actor,
				model.FolderMovedEventPayload{Folder: folder, PreviousParentID: previous}))
		if !ok {
			return
		}
		written = append(written, event)
	}
	if !s.commitFolderWrite(w, r, tx, written...) {
		return
	}
	routing.WriteJSON(w, http.StatusOK, FolderV2(folder))
}

func (s *Server) deleteFolderV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.RequireActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	tx, folder, folders, ok := s.beginFolderWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(r.Context())
	ctx := r.Context()
	filed, err := filedDocuments(ctx, tx, folder.IssueKey)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	movedFolders := []string{}
	for _, held := range folders {
		if held.ParentID != nil && *held.ParentID == folder.ID {
			movedFolders = append(movedFolders, held.ID)
		}
	}
	movedDocuments := []string{}
	nodes := [][2]string{{graphstore.KindFolder, folder.ID}}
	for _, id := range movedFolders {
		nodes = append(nodes, [2]string{graphstore.KindFolder, id})
	}
	for _, document := range filed[folder.ID] {
		nodes = append(nodes, [2]string{graphstore.KindArtifact, document.refKey})
		if document.shown {
			movedDocuments = append(movedDocuments, document.id)
		}
	}
	at, err := statementTime(ctx, tx, nodes)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	gone := graphstore.FolderNode(folder.ID, folder.Project, folder.Name, graphstore.StateGone, actor, at)
	tuples := []graphstore.Tuple{{
		FromKind: graphstore.KindFolder, FromID: folder.ID, Kind: graphstore.LinkPartOf, ToKind: graphstore.KindIssue, ToID: folder.IssueKey,
		At: at, Who: actor, SourceEvent: graphstore.NoEvent, Asserted: false,
	}}
	tuples = append(tuples, refiled(graphstore.KindFolder, folder.ID, folder.ParentID, nil, actor, at)...)
	for _, id := range movedFolders {
		tuples = append(tuples, refiled(graphstore.KindFolder, id, &folder.ID, folder.ParentID, actor, at)...)
	}
	for _, document := range filed[folder.ID] {
		tuples = append(tuples, refiled(graphstore.KindArtifact, document.refKey, &folder.ID, folder.ParentID, actor, at)...)
	}
	removal := model.FolderRemovedEventPayload{Folder: folder, ParentID: folder.ParentID, MovedFolders: movedFolders, MovedDocuments: movedDocuments}
	event, ok := s.writeFolderChange(w, r, tx, graphstore.PlanUncaused([]graphstore.Node{gone}, tuples),
		model.FolderRemoved.New(core.IssueOwner(folder.IssueKey).Event(actor), actor, removal))
	if !ok {
		return
	}
	if !s.commitFolderWrite(w, r, tx, event) {
		return
	}
	routing.WriteJSON(w, http.StatusOK, FolderRemovalV2{
		Folder: FolderV2(folder), ParentID: folder.ParentID, MovedFolders: movedFolders, MovedDocuments: movedDocuments,
	})
}

func (s *Server) placeArtifactV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[placeArtifactInput](r)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	to, err := folderIDOf(input.FolderID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, artifact, _, ok := s.beginArtifactWrite(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	defer tx.Rollback(ctx)
	if err := unfileable(ctx, tx, artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issue := *artifact.IssueKey
	if to != nil {
		target, found, err := readFolder(ctx, tx, *to)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !found || target.IssueKey != issue {
			s.WriteHandlerError(w, r, MissingFolderV2(*to))
			return
		}
	}
	from, err := documentFolder(ctx, tx, artifact.RefKey)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := ArtifactFolderV2{ArtifactID: artifact.ID, IssueKey: issue, FolderID: to}
	if samePlace(from, to) {
		routing.WriteJSON(w, http.StatusOK, answer)
		return
	}
	at, err := statementTime(ctx, tx, [][2]string{{graphstore.KindArtifact, artifact.RefKey}})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, ok := s.writeFolderChange(w, r, tx, graphstore.PlanUncaused(nil, refiled(graphstore.KindArtifact, artifact.RefKey, from, to, actor, at)),
		model.ArtifactPlaced.New(core.IssueOwner(issue).Event(actor), actor, model.ArtifactPlacedEventPayload{
			ArtifactID: artifact.ID, Slug: artifact.Slug, FolderID: to, PreviousFolderID: from,
		}))
	if !ok {
		return
	}
	if !s.commitFolderWrite(w, r, tx, event) {
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func unfileable(ctx context.Context, q core.Queryer, artifact model.Artifact) error {
	if artifact.IssueKey == nil {
		return core.Errorf(apicode.InvalidFolder, "%s is a document of a project and of no issue, and only an issue's documents are filed in folders", artifact.Slug)
	}
	if !graphstore.AddressFits(artifact.RefKey) {
		return core.Errorf(apicode.InvalidFolder,
			"document %s has an address of %d bytes, past the %d bytes that the graph holds, so it cannot be filed in a folder and stays at the top of the list",
			artifact.Slug, len(artifact.RefKey), graphstore.MaxAddressBytes)
	}
	var retired bool
	if err := q.QueryRow(ctx, `select exists (select from artifact_retirements where artifact_id = $1::uuid)`, artifact.ID).Scan(&retired); err != nil {
		return fmt.Errorf("read whether document %s is retired: %w", artifact.ID, err)
	}
	moved, err := graphstore.CurrentOut(ctx, q, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleMovedTo})
	if err != nil {
		return err
	}
	if retired || len(moved) > 0 {
		return core.Errorf(apicode.InvalidFolder,
			"%s was converted into the nodes of the issue and is listed as a query view of them, not as a document, so it cannot be filed in a folder", artifact.Slug)
	}
	return nil
}

func (s *Server) beginFolderWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Folder, []model.Folder, bool) {
	ctx := r.Context()
	id := r.PathValue("id")
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		s.WriteHandlerError(w, r, MissingFolderV2(id))
		return nil, model.Folder{}, nil, false
	}
	held, found, err := readFolder(ctx, s.Deps.Store.Pool, id)
	if err == nil && !found {
		err = MissingFolderV2(id)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Folder{}, nil, false
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.RequireOpenOwner(ctx, tx, core.IssueOwner(held.IssueKey))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Folder{}, nil, false
	}
	refuse := func(err error) (pgx.Tx, model.Folder, []model.Folder, bool) {
		_ = tx.Rollback(ctx)
		s.WriteHandlerError(w, r, err)
		return nil, model.Folder{}, nil, false
	}
	folders, err := issueFolders(ctx, tx, held.IssueKey)
	if err != nil {
		return refuse(err)
	}
	at := slices.IndexFunc(folders, func(folder model.Folder) bool { return folder.ID == id })
	if at < 0 {
		return refuse(MissingFolderV2(id))
	}
	return tx, folders[at], folders, true
}

func (s *Server) writeFolderChange(w http.ResponseWriter, r *http.Request, tx pgx.Tx, stated graphstore.Uncaused, event model.Event) (model.Event, bool) {
	ctx := r.Context()
	if len(stated.Nodes) > 0 {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, stated)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Event{}, false
		}
	}
	appended, err := s.AppendCausingEvent(ctx, tx, event, stated)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Event{}, false
	}
	return appended, true
}

func (s *Server) commitFolderWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, events ...model.Event) bool {
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	s.Publish(r.Context(), events...)
	return true
}

func refiled(kind, id string, from, to *string, who model.Actor, at time.Time) []graphstore.Tuple {
	var tuples []graphstore.Tuple
	if from != nil {
		tuples = append(tuples, graphstore.FiledIn(kind, id, *from, false, who, at))
	}
	if to != nil {
		tuples = append(tuples, graphstore.FiledIn(kind, id, *to, true, who, at))
	}
	return tuples
}

func statementTime(ctx context.Context, q core.Queryer, nodes [][2]string) (time.Time, error) {
	kinds, ids := make([]string, len(nodes)), make([]string, len(nodes))
	for index, node := range nodes {
		kinds[index], ids[index] = node[0], node[1]
	}
	var at time.Time
	if err := q.QueryRow(ctx, `select greatest(clock_timestamp(), (
			select max(t.at) + interval '1 microsecond'
			from unnest($1::text[], $2::text[]) as node(kind, id)
			join graph_tuples t on t.from_kind = node.kind and t.from_id = node.id))`, kinds, ids).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("read the time of a folder write: %w", err)
	}
	return at.UTC(), nil
}

func folderName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	switch {
	case name == "":
		return "", core.Errorf(apicode.InvalidFolder, "a folder's name is required and holds more than spaces")
	case utf8.RuneCountInString(name) > folderNameMax:
		return "", core.Errorf(apicode.InvalidFolder, "a folder's name holds at most %d characters, and this one holds %d", folderNameMax, utf8.RuneCountInString(name))
	case strings.ContainsFunc(name, unicode.IsControl):
		return "", core.Errorf(apicode.InvalidFolder, "a folder's name holds no line break, tab or other control character")
	}
	return name, nil
}

func folderIDOf(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	parsed, err := uuid.Parse(*raw)
	if err != nil || parsed.String() != *raw {
		return nil, MissingFolderV2(*raw)
	}
	id := parsed.String()
	return &id, nil
}

func samePlace(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func folderTooDeep(depth int) error {
	return core.Errorf(apicode.FolderTooDeep,
		"the write would put a folder %d levels below the top of the list, and a folder stands at most %d levels down (a folder at the top is level 1)",
		depth, folderDepthMax)
}

type folderTree struct {
	folders  map[string]model.Folder
	children map[string][]string
}

func folderTreeOf(folders []model.Folder) folderTree {
	tree := folderTree{folders: map[string]model.Folder{}, children: map[string][]string{}}
	for _, folder := range folders {
		tree.folders[folder.ID] = folder
		if folder.ParentID != nil {
			tree.children[*folder.ParentID] = append(tree.children[*folder.ParentID], folder.ID)
		}
	}
	return tree
}

func (t folderTree) depth(id string) int {
	depth := 0
	for seen := map[string]bool{}; id != "" && !seen[id]; depth++ {
		seen[id] = true
		folder, held := t.folders[id]
		if !held || folder.ParentID == nil {
			return depth + 1
		}
		id = *folder.ParentID
	}
	return depth
}

func (t folderTree) height(id string) int {
	height := 1
	for _, child := range t.children[id] {
		height = max(height, 1+t.height(child))
	}
	return height
}

func (t folderTree) isBelow(id, ancestor string) bool {
	for seen := map[string]bool{}; !seen[id]; {
		seen[id] = true
		folder, held := t.folders[id]
		if !held || folder.ParentID == nil {
			return false
		}
		if *folder.ParentID == ancestor {
			return true
		}
		id = *folder.ParentID
	}
	return false
}
