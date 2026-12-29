package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheBarTakesOnlyAnUploadThatMadeANewDocument(t *testing.T) {
	t.Parallel()
	issue := "FERRY-1"
	ctx := context.WithValue(t.Context(), goingMutationKey{}, &goingRouteMutation{post: "dispatch_artifact", item: issue})
	target := artifactTarget{IssueKey: &issue}
	if made, err := goingMadeDocument(ctx, nil, true, "doc", target, model.Artifact{}, nil); err != nil || made == nil {
		t.Fatalf("the upload of a new document was refused: %v", err)
	}
	if _, err := goingMadeDocument(ctx, nil, false, "doc", target, model.Artifact{}, nil); !errors.Is(err, errGoingMutation) {
		t.Fatalf("an upload that wrote a new version of another document of that name was taken: %v", err)
	}
}

func TestUndoTellsAProjectsEffectByItsOwnerAlone(t *testing.T) {
	t.Parallel()
	if goingOnProject(&goingplan.Effect{Kind: "document", Item: "FERRY-1", After: map[string]json.RawMessage{"project": goingValue("FERRY")}}) {
		t.Fatal("an issue's effect that holds a value named project was taken for a project's")
	}
	if !goingOnProject(&goingplan.Effect{Kind: "document", Item: "FERRY", Owner: goingplan.OwnerProject}) {
		t.Fatal("a project's effect was taken for an issue's")
	}
}

func TestUndoDeletesOnlyTheDocumentItsEffectNames(t *testing.T) {
	t.Parallel()
	issue, gone := "FERRY-1", time.Now()
	effect := &goingplan.Effect{Kind: "document", Item: issue, Artifact: "made", Fields: []string{"document"},
		After: map[string]json.RawMessage{"name": goingValue("csv-fix-plan.md")}}
	for id, want := range map[string]error{"made": nil, "another": errGoingMutation} {
		artifact := model.Artifact{ID: id, IssueKey: &issue, Kind: "doc", Name: "csv-fix-plan.md", DeletedAt: &gone}
		reason, err := (&server{}).goingDocumentRemoval(t.Context(), nil, &goingRouteMutation{madeDocument: effect}, artifact, true, "alice")
		if !errors.Is(err, want) || want == nil && reason != goingDocumentGone {
			t.Errorf("document %s: reason %q, error %v; want error %v", id, reason, err, want)
		}
	}
}
