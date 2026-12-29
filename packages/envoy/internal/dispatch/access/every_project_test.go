package access

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheResolvingReadAnswersWhetherTheCallerSeesEveryProject(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('PUB', 'person', 'bob@other.example', '{"kind":"user","id":"olga@example.com"}')`); err != nil {
		t.Fatal(err)
	}
	service := func(projects ...string) model.Actor {
		return model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: projects}}
	}
	type fact struct {
		Sees         []string `json:"sees"`
		EveryProject bool     `json:"every_project"`
	}
	type caller struct {
		name  string
		actor model.Actor
		want  bool
	}
	check := func(state string, callers ...caller) {
		t.Helper()
		for _, c := range callers {
			t.Run(state+"/"+c.name, func(t *testing.T) {
				viewer, err := Resolve(ctx, database.Pool, c.actor)
				if err != nil {
					t.Fatal(err)
				}
				credential, err := CredentialArgument(c.actor)
				if err != nil {
					t.Fatal(err)
				}
				var inline []byte
				var covers bool
				if err := database.Pool.QueryRow(ctx, `select `+ResolveArgumentSQL("$1")+`,
					not exists (select from projects p where p.key <> all($2::text[]))`, credential, viewer.Sees).Scan(&inline, &covers); err != nil {
					t.Fatal(err)
				}
				if covers != c.want {
					t.Fatalf("fixture: %v holds every project = %t, want %t", viewer.Sees, covers, c.want)
				}
				for form, argument := range map[string][]byte{"Resolve": VisibilityArgument(viewer), "ResolveArgumentSQL": inline} {
					var got fact
					if err := json.Unmarshal(argument, &got); err != nil {
						t.Fatal(err)
					}
					if got.EveryProject != c.want || !slices.Equal(got.Sees, viewer.Sees) || slices.Contains(got.Sees, "*") {
						t.Errorf("%s answers %s, want every_project %t beside the real projects %v", form, argument, c.want, viewer.Sees)
					}
				}
			})
		}
	}
	check("private",
		caller{"a limited member of every project", cookie(bob), true},
		caller{"an owner of every project", cookie(olga), true},
		caller{"a token listing each private project", service("OTHER", "PRIV"), true},
		caller{"a full member who misses one", cookie(carol), false},
		caller{"a limited member's narrower token", personalToken(bob, "OTHER", "PRIV"), false},
		caller{"a token listing the reserved key", service("*"), false},
		caller{"a limited member's token listing the reserved key", personalToken(bob, "*"), false},
		caller{"a token held to the reserved key", model.Actor{Project: new("*"), Credential: &model.Credential{Projects: []string{"*"}}}, false},
	)
	recorded := func(login string) bool {
		t.Helper()
		viewer, err := RecordedViewer(ctx, database.Pool, model.Actor{Kind: "user", ID: login})
		if err != nil {
			t.Fatal(err)
		}
		var got fact
		if err := json.Unmarshal(VisibilityArgument(viewer), &got); err != nil {
			t.Fatal(err)
		}
		return got.EveryProject
	}
	if owner, outsider := recorded(olga), recorded(carol); !owner || outsider {
		t.Errorf("recorded authors see every project: olga %t, carol %t; want true and false", owner, outsider)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatal(err)
	}
	check("public",
		caller{"a full member", cookie(alice), true},
		caller{"a credential of no person", service(), true},
		caller{"a limited member's narrower token", personalToken(bob, "OTHER"), false},
	)
}
