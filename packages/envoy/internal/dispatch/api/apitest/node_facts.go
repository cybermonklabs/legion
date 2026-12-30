//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type NodeFacts struct {
	MadeBy        []string
	MadeAt        *time.Time
	ChangedBy     []string
	ChangedAt     *time.Time
	Parent        *model.NodeParent
	ParentVersion *int
}

func (f NodeFacts) String() string {
	instant := func(at *time.Time) string {
		if at == nil {
			return "null"
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	parent, version := "null", "null"
	if f.Parent != nil {
		parent = fmt.Sprintf("%+v", *f.Parent)
	}
	if f.ParentVersion != nil {
		version = strconv.Itoa(*f.ParentVersion)
	}
	return fmt.Sprintf("{made_by %v at %s, changed_by %v at %s, parent %s, parent_version %s}",
		f.MadeBy, instant(f.MadeAt), f.ChangedBy, instant(f.ChangedAt), parent, version)
}

func FactsOf(node model.GraphNode) NodeFacts {
	return NodeFacts{
		MadeBy: ActorNames(node.MadeBy), MadeAt: node.MadeAt, ChangedBy: ActorNames(node.ChangedBy), ChangedAt: node.ChangedAt,
		Parent: node.Parent, ParentVersion: node.ParentVersion,
	}
}

func ActorNames(actors []model.Actor) []string {
	names := make([]string, len(actors))
	for index, actor := range actors {
		names[index] = docs.ActorRef(actor)
	}
	return names
}

func SameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func RequireFacts(t *testing.T, what string, node model.GraphNode, want NodeFacts) {
	t.Helper()
	got := FactsOf(node)
	if !slices.Equal(got.MadeBy, want.MadeBy) || !SameInstant(got.MadeAt, want.MadeAt) ||
		!slices.Equal(got.ChangedBy, want.ChangedBy) || !SameInstant(got.ChangedAt, want.ChangedAt) ||
		!reflect.DeepEqual(got.Parent, want.Parent) || !reflect.DeepEqual(got.ParentVersion, want.ParentVersion) {
		t.Fatalf("%s facts = %s, want %s", what, got, want)
	}
}

func RequireFactKeys(t *testing.T, what string, node map[string]json.RawMessage) {
	t.Helper()
	for _, key := range []string{"made_by", "made_at", "changed_by", "changed_at", "parent", "parent_version", "state", "visibility"} {
		value, present := node[key]
		if !present {
			t.Fatalf("%s node has no %s: %v", what, key, node)
		}
		if (key == "made_by" || key == "changed_by") && !strings.HasPrefix(string(value), "[") {
			t.Fatalf("%s node's %s = %s, want an array", what, key, value)
		}
		var stored string
		switch key {
		case "state":
			if err := json.Unmarshal(value, &stored); err != nil || !slices.Contains(graphstore.NodeStates(), stored) {
				t.Fatalf("%s node's state = %s, want one of %v", what, value, graphstore.NodeStates())
			}
		case "visibility":
			if err := json.Unmarshal(value, &stored); err != nil || (stored != graphstore.VisibilityProject && stored != graphstore.VisibilityAuthor) {
				t.Fatalf("%s node's visibility = %s, want %s or %s", what, value, graphstore.VisibilityProject, graphstore.VisibilityAuthor)
			}
		}
	}
}

func ReadGraph(t *testing.T, handler http.Handler, query url.Values) model.GraphReferences {
	t.Helper()
	response := GraphRequest(t, handler, query)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?%s: status=%d body=%s", query.Encode(), response.Code, response.Body.String())
	}
	var raw struct {
		Node  map[string]json.RawMessage `json:"node"`
		Edges []struct {
			Node  map[string]json.RawMessage `json:"node"`
			Block map[string]json.RawMessage `json:"block"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	RequireFactKeys(t, query.Encode(), raw.Node)
	for _, edge := range raw.Edges {
		RequireFactKeys(t, query.Encode()+" edge", edge.Node)
		if edge.Block != nil {
			RequireFactKeys(t, query.Encode()+" edge block", edge.Block)
		}
	}
	return DecodeBody[model.GraphReferences](t, response)
}

func ReadNode(t *testing.T, handler http.Handler, ref string) model.GraphNode {
	t.Helper()
	return ReadGraph(t, handler, url.Values{"to": {ref}}).Node
}

func Created(t *testing.T, what string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return response
}

func Succeeded(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

func VersionOf(t *testing.T, database *store.Store, artifactID string, number int) model.Version {
	t.Helper()
	var version model.Version
	var authors []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select number, authors, created_at from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&version.Number, &authors, &version.CreatedAt); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	if err := json.Unmarshal(authors, &version.Authors); err != nil {
		t.Fatalf("decode the authors of version %d of %s: %v", number, artifactID, err)
	}
	return version
}

func CreateChildIssue(t *testing.T, handler http.Handler, project, parent, spec string) model.Issue {
	t.Helper()
	child := DecodeBody[model.Issue](t, Created(t, "create the child issue", CreateIssueRequest(t, handler, map[string]any{
		"project": project, "title": "Child", "spec": spec, "parent": parent,
		"force": true,
	})))
	Succeeded(t, "rename the child issue as bob", DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"title": "Renamed child"}, "bob"))
	return child
}

func StoredText(t *testing.T, database *store.Store, what, query string, args ...any) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return text
}
