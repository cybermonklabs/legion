package api

import (
	"context"
	"encoding/json"
	"errors"

	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

const goingEditChanged = "kept; someone changed the edited text after the run"

func (s *server) prepareGoingEditUndo(ctx context.Context, reader *core.PlanBackend, effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, *core.GoingRouteMutation, error) {
	var edit struct {
		Runs []core.GoingEditRun `json:"runs"`
	}
	raw, _ := json.Marshal(effect.After)
	if effect.Artifact == "" || len(effect.Fields) != 1 || effect.Fields[0] != "document" || json.Unmarshal(raw, &edit) != nil || len(edit.Runs) == 0 {
		return goingplan.Call{}, nil, core.ErrGoingMutation
	}
	m := &core.GoingRouteMutation{Item: effect.Item, Fields: effect.Fields, Restores: effect}
	kept := func(message string) (goingplan.Call, *core.GoingRouteMutation, error) {
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: message})
		return goingplan.Call{}, m, nil
	}
	artifact, err := core.LoadArtifactRowByID(ctx, reader.Q, effect.Artifact)
	var missing *apicode.Refused
	switch {
	case errors.Is(err, pgx.ErrNoRows) || errors.As(err, &missing) && missing.Code == apicode.ArtifactNotFound:
		return kept(core.GoingDocumentGone)
	case err != nil:
		return goingplan.Call{}, nil, err
	case artifact.DeletedAt != nil:
		return kept(core.GoingDocumentGone)
	case artifact.Retired:
		return kept(core.GoingDocumentRetired)
	}
	path := "/api/v2/projects/" + url.PathEscape(artifact.Project) + "/artifacts"
	if artifact.IssueKey != nil {
		issue, err := reader.IssueForAPI(ctx, *artifact.IssueKey)
		if err != nil {
			return goingplan.Call{}, nil, err
		}
		if issue.ClosedAt != nil {
			return kept(core.GoingDocumentClosed)
		}
		path = "/api/v2/issues/" + url.PathEscape(issue.Key) + "/artifacts"
	}
	restored, token, found, err := s.restoredEdit(ctx, artifact.ID, edit.Runs)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	if !found {
		return kept(goingEditChanged)
	}
	line.Fields = append(line.Fields, undoneGoingField("document"))
	return goingplan.Call{Method: http.MethodPost, Path: path, Body: core.GoingValue(map[string]any{
		"name": artifact.Name, "content": restored, "precondition": map[string]string{"document": token},
		"summary": "Undo of an edit the command bar made.",
	})}, m, nil
}

type restoredPlace struct {
	edits int
	stood string
}

func (s *server) restoredEdit(ctx context.Context, artifactID string, runs []core.GoingEditRun) (markdown, token string, found bool, err error) {
	edits, places, named := restoredEdits(runs)
	if !named {
		return "", "", false, nil
	}
	rewrite, err := s.Deps.Docs.RewriteBlocks(ctx, artifactID, edits)
	switch {
	case docs.IsProposalRefusal(err):
		return "", "", false, nil
	case err != nil:
		return "", "", false, err
	}
	at := 0
	for _, place := range places {
		if strings.Join(rewrite.Now[at:at+place.edits], "\n\n") != place.stood {
			return "", "", false, nil
		}
		at += place.edits
	}
	if !editedRunsStand(runs, rewrite.Order) {
		return "", "", false, nil
	}
	return rewrite.Markdown, rewrite.Token, true, nil
}

func restoredEdits(runs []core.GoingEditRun) ([]docs.BlockEdit, []restoredPlace, bool) {
	var edits []docs.BlockEdit
	var places []restoredPlace
	for _, run := range runs {
		last := len(edits) - 1
		switch {
		case len(run.Blocks) != 0:
			for at, block := range run.Blocks {
				edit := docs.BlockEdit{Block: block}
				if at == 0 {
					edit.After = run.Before
				}
				edits = append(edits, edit)
			}
			places = append(places, restoredPlace{edits: len(run.Blocks), stood: run.After})
		case run.PreviousBlock != "" && last >= 0 && edits[last].Block == run.PreviousBlock:
			edits[last].After += "\n\n" + run.Before
		case run.PreviousBlock != "":
			edits = append(edits, docs.BlockEdit{Block: run.PreviousBlock, After: run.Previous + "\n\n" + run.Before})
			places = append(places, restoredPlace{edits: 1, stood: run.Previous})
		case run.NextBlock != "" && last < 0:
			edits = append(edits, docs.BlockEdit{Block: run.NextBlock, After: run.Before + "\n\n" + run.Next})
			places = append(places, restoredPlace{edits: 1, stood: run.Next})
		default:
			return nil, nil, false
		}
	}
	return edits, places, true
}

func editedRunsStand(runs []core.GoingEditRun, order []string) bool {
	at := make(map[string]int, len(order))
	for index, id := range order {
		at[id] = index
	}
	follows := func(before, after string) bool {
		index, found := at[before]
		if after == "" {
			return found && index == len(order)-1
		}
		next, named := at[after]
		return found && named && next == index+1
	}
	for _, run := range runs {
		switch {
		case len(run.Blocks) != 0:
			for index := 1; index < len(run.Blocks); index++ {
				if !follows(run.Blocks[index-1], run.Blocks[index]) {
					return false
				}
			}
		case run.PreviousBlock != "":
			if !follows(run.PreviousBlock, run.NextBlock) {
				return false
			}
		case len(order) == 0 || order[0] != run.NextBlock:
			return false
		}
	}
	return true
}
