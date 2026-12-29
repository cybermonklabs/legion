package access

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestHiddenActorAgreesWithGoForEveryStoredProjectName(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	cases := []struct {
		name, stored string
		source       *string
		hidden       bool
	}{
		{"project hidden", `{"kind":"session","project":"OTHER"}`, new("PUB"), true},
		{"project seen", `{"kind":"session","project":"PRIV"}`, new("PUB"), false},
		{"project own", `{"kind":"session","project":"PUB"}`, new("PUB"), false},
		{"project empty", `{"kind":"session","project":""}`, new("PUB"), false},
		{"project missing", `{"kind":"session"}`, new("PUB"), false},
		{"project null", `{"kind":"session","project":null}`, new("PUB"), false},
		{"id hidden", `{"kind":"session","id":"legion-daemon:OTHER"}`, new("PUB"), true},
		{"id seen", `{"kind":"session","id":"legion-daemon:PRIV"}`, new("PUB"), false},
		{"id own", `{"kind":"session","id":"legion-daemon:PUB"}`, new("PUB"), false},
		{"id empty project", `{"kind":"session","id":"legion-daemon:"}`, new("PUB"), false},
		{"id empty", `{"kind":"session","id":""}`, new("PUB"), false},
		{"id unscoped", `{"kind":"session","id":"ordinary-session"}`, new("PUB"), false},
		{"id prefix elsewhere", `{"kind":"session","id":"other-legion-daemon:OTHER"}`, new("PUB"), false},
		{"acting hidden", `{"kind":"session","act":{"session":"legion-daemon:OTHER"}}`, new("PUB"), true},
		{"acting seen", `{"kind":"session","act":{"session":"legion-daemon:PRIV"}}`, new("PUB"), false},
		{"acting own", `{"kind":"session","act":{"session":"legion-daemon:PUB"}}`, new("PUB"), false},
		{"acting empty project", `{"kind":"session","act":{"session":"legion-daemon:"}}`, new("PUB"), false},
		{"acting empty", `{"kind":"session","act":{"session":""}}`, new("PUB"), false},
		{"acting missing", `{"kind":"session","act":{}}`, new("PUB"), false},
		{"acting null", `{"kind":"session","act":null}`, new("PUB"), false},
		{"person", `{"kind":"user","project":"OTHER","id":"legion-daemon:OTHER","act":{"session":"legion-daemon:OTHER"}}`, new("PUB"), false},
		{"system", `{"kind":"system","project":"OTHER"}`, new("PUB"), false},
		{"kind missing", `{"project":"OTHER"}`, new("PUB"), false},
		{"actor null", `null`, new("PUB"), false},
		{"source empty", `{"kind":"session","project":"OTHER"}`, new(""), true},
		{"source missing", `{"kind":"session","project":"OTHER"}`, nil, true},
		{"seen project and hidden id", `{"kind":"session","project":"PRIV","id":"legion-daemon:OTHER"}`, new("PUB"), true},
		{"own project and hidden acting session", `{"kind":"session","project":"PUB","act":{"session":"legion-daemon:OTHER"}}`, new("PUB"), true},
	}
	viewers := []struct {
		name   string
		viewer model.Viewer
	}{
		{"restricted", model.Viewer{Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}},
		{"open with private projects", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PRIV"}}},
		{"server with incomplete projects", model.Viewer{All: true}},
		{"open with no private project", model.Viewer{Open: true}},
	}
	for _, reader := range viewers {
		for _, row := range cases {
			t.Run(reader.name+"/"+row.name, func(t *testing.T) {
				var stored struct {
					Kind, ID, Project string
					Act               *struct{ Session string }
				}
				if err := json.Unmarshal([]byte(row.stored), &stored); err != nil {
					t.Fatal(err)
				}
				actor := contracts.DispatchWorkflowActor{Kind: stored.Kind, ID: stored.ID, Project: stored.Project}
				if stored.Act != nil {
					actor.ActingSession = stored.Act.Session
				}
				source := ""
				if row.source != nil {
					source = *row.source
				}
				want := row.hidden && !SeesEveryRow(reader.viewer)
				goHidden := actor.HiddenFrom(source, func(project string) bool {
					return SeesEveryRow(reader.viewer) || slices.Contains(reader.viewer.Sees, project)
				})
				var sqlHidden *bool
				if err := database.Pool.QueryRow(t.Context(), "select "+HiddenActorClause("$1::jsonb", "$2::text", "$3"), row.stored, row.source, VisibilityArgument(reader.viewer)).Scan(&sqlHidden); err != nil {
					t.Fatal(err)
				}
				if goHidden != want || sqlHidden == nil || *sqlHidden != want {
					t.Errorf("Go=%t SQL=%t null=%t, want %t", goHidden, sqlHidden != nil && *sqlHidden, sqlHidden == nil, want)
				}
			})
		}
	}
}
