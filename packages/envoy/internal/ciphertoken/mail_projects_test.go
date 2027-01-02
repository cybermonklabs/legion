package ciphertoken_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestRemovingTheLastMailProjectKeepsTheVerifiedIdentity(t *testing.T) {
	t.Parallel()
	answer := ciphertoken.Introspection{
		Active: true, Session: "ses_mail", Person: "ada@example.com",
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: "verified-key",
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{},
		IssuedProjects: []string{"PRIV"}, ProjectsCheckedAt: time.Now().UnixMilli(),
	}
	caller, err := ciphertoken.SessionCaller(answer)
	if err != nil || caller.Principal() != "named:PRIV:ada@example.com" || len(caller.Projects) != 0 || !slices.Equal(caller.IssuedProjects, []string{"PRIV"}) {
		t.Fatalf("caller = %+v, %v; want the issued identity and no effective project", caller, err)
	}
	if caller.ProjectsCheckedAt != answer.ProjectsCheckedAt {
		t.Errorf("check time = %d, want %d", caller.ProjectsCheckedAt, answer.ProjectsCheckedAt)
	}
	answer.IssuedProjects = nil
	answer.Projects = []string{"PRIV"}
	legacy, err := ciphertoken.SessionCaller(answer)
	if err != nil || legacy.Principal() != "named:PRIV:ada@example.com" {
		t.Errorf("legacy answer = %+v, %v; want the existing identity", legacy, err)
	}
}

func TestMailProjectsCannotChangeTheIssuedTokenShape(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		issued, effective []string
	}{
		{"added project", []string{"INFRA"}, []string{"PRIV"}},
		{"unsorted issued", []string{"PRIV", "INFRA"}, []string{}},
		{"duplicate issued", []string{"PRIV", "PRIV"}, []string{}},
		{"malformed issued", []string{"not.a.project"}, []string{}},
		{"empty issued claim with a project", []string{}, []string{"PRIV"}},
		{"missing effective projects", []string{"PRIV"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := ciphertoken.Introspection{
				Active: true, Session: "ses_mail", Person: "ada@example.com",
				ClientID: ciphertoken.ExchangeClientID, Thumbprint: "verified-key",
				ProjectScope: ciphertoken.ProjectScopePerson, Projects: row.effective, IssuedProjects: row.issued,
			}
			if _, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Errorf("caller error = %v; want ErrNotASession", err)
			}
		})
	}
}

func TestMailProjectsAcceptsASortedIssuedAndEffectivePair(t *testing.T) {
	t.Parallel()
	answer := ciphertoken.Introspection{
		Active: true, Session: "ses_mail", Person: "ada@example.com",
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: "verified-key",
		ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"INFRA", "PRIV"}, IssuedProjects: []string{"INFRA", "PRIV"},
	}
	caller, err := ciphertoken.SessionCaller(answer)
	if err != nil || !slices.Equal(caller.Projects, []string{"INFRA", "PRIV"}) ||
		!slices.Equal(caller.IssuedProjects, []string{"INFRA", "PRIV"}) {
		t.Fatalf("sorted project pair = %+v, %v; want both projects", caller, err)
	}
}

func TestNamedMailProjectsStillAllowsOnlyOneIssuedProject(t *testing.T) {
	t.Parallel()
	answer := ciphertoken.Introspection{
		Active: true, Session: "ses_mail", Person: "ada@example.com",
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: "verified-key",
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{}, IssuedProjects: []string{"INFRA", "PRIV"},
	}
	if _, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
		t.Fatalf("named caller error = %v; want ErrNotASession", err)
	}
}

func TestLegacyMailReaderAcceptsOmittedAndExplicitEmptyProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, projects string }{
		{"omitted", ""},
		{"explicit empty", `,"projects":[]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := `{"active":true,"session":"ses_mail","person":"ada@example.com","client_id":"dispatch-token-exchange","jkt":"verified-key","project_scope":"person"` + row.projects + `}`
			var answer ciphertoken.Introspection
			if err := json.Unmarshal([]byte(raw), &answer); err != nil {
				t.Fatal(err)
			}
			caller, err := ciphertoken.SessionCaller(answer)
			if err != nil || len(caller.Projects) != 0 || caller.IssuedProjects != nil || caller.ProjectsCheckedAt != 0 {
				t.Fatalf("legacy empty projects = %+v, %v; want no projects and no mail check time", caller, err)
			}
		})
	}
}

func TestDelegatedMailChecksTheActorAgainstTheIssuedProject(t *testing.T) {
	t.Parallel()
	caller := newSigner(t)
	rig := newRig(t, serveDelegationShape)
	for _, actor := range []string{"legion-daemon:ACME", "legion-daemon:OTHER"} {
		answer := delegationShapeAnswer(caller.jkt)
		answer["projects"] = []string{}
		answer["issued_projects"] = []string{"ACME"}
		answer["act"] = map[string]any{"sub": actor}
		token := "mail-delegation-" + actor
		rig.broker.SaysRaw(token, delegationShapeJSON(t, answer))
		got, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		if actor == "legion-daemon:OTHER" {
			if !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Errorf("wrong actor error = %v; want ErrNotASession", err)
			}
		} else if err != nil || !got.Delegated || len(got.Projects) != 0 || got.Principal() != "named:ACME:ada@example.com" {
			t.Errorf("delegated caller = %+v, %v; want valid identity with no effective project", got, err)
		}
	}
}

func TestTheMailProjectRequestIsOptedInAndItsCachedTimeNeverMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		asks         bool
		legacyBroker bool
	}{
		{"old listener and new broker", false, false},
		{"new listener and new broker", true, false},
		{"new listener after broker rollback", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			signer := newSigner(t)
			checked := time.Now().Add(-time.Minute).UnixMilli()
			var mu sync.Mutex
			var forms []url.Values
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					http.Error(w, "invalid form", http.StatusBadRequest)
					return
				}
				mu.Lock()
				forms = append(forms, r.PostForm)
				mu.Unlock()
				answer := liveToken(signer.jkt, time.Hour)
				if r.PostForm.Get("envoy_projects") == "current" && !row.legacyBroker {
					answer.IssuedProjects = []string{"INFRA"}
					answer.Projects = []string{}
					answer.ProjectsCheckedAt = checked
				}
				_ = json.NewEncoder(w).Encode(answer)
			}))
			t.Cleanup(broker.Close)
			rig := newRig(t, func(o *ciphertoken.Options) {
				o.BrokerURL, o.AsksCurrentProjects = broker.URL, row.asks
			})
			const token = "mail-rollout"
			for range 2 {
				got, err := rig.verifier.Verify(t.Context(), signer.at(resourcePath, token))
				if err != nil {
					t.Fatal(err)
				}
				if row.asks && !row.legacyBroker {
					if len(got.Projects) != 0 || !slices.Equal(got.IssuedProjects, []string{"INFRA"}) || got.ProjectsCheckedAt != checked {
						t.Errorf("current caller = %+v; want no effective project and original check %d", got, checked)
					}
				} else if !slices.Equal(got.Projects, []string{"INFRA"}) || got.IssuedProjects != nil || got.ProjectsCheckedAt != 0 {
					t.Errorf("legacy caller = %+v; want issued projects with no check time", got)
				}
				rig.clock.advance(time.Second)
			}
			if _, err := rig.verifier.RecheckCurrent(t.Context(), signer.at(resourcePath, token), signer.jkt); err != nil {
				t.Fatalf("RecheckCurrent: %v", err)
			}
			form := url.Values{"token": {token}}
			if row.asks {
				form.Set("envoy_projects", "current")
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []url.Values{form, form}; !reflect.DeepEqual(forms, want) {
				t.Errorf("the broker was sent %v, want %v: one question that both requests share, and one of the check past the cache", forms, want)
			}
		})
	}
}

func TestMalformedMailProjectWireNeverRestoresIssuedAccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		raw    string
		decode bool
	}{
		{"omitted effective", `"issued_projects":["INFRA"]`, false},
		{"null effective", `"issued_projects":["INFRA"],"projects":null`, false},
		{"effective string", `"issued_projects":["INFRA"],"projects":"INFRA"`, true},
		{"issued string", `"issued_projects":"INFRA","projects":[]`, true},
		{"duplicate effective", `"issued_projects":["INFRA"],"projects":["INFRA","INFRA"]`, false},
		{"unsorted effective", `"issued_projects":["INFRA","PRIV"],"projects":["PRIV","INFRA"]`, false},
		{"expanded effective", `"issued_projects":["INFRA"],"projects":["PRIV"]`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			signer := newSigner(t)
			answer := liveToken(signer.jkt, time.Hour)
			answer.Projects = nil
			answer.ProjectScope = ciphertoken.ProjectScopePerson
			raw, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			raw = append(raw[:len(raw)-1], []byte(","+row.raw+"}")...)
			rig := newRig(t, func(o *ciphertoken.Options) { o.AsksCurrentProjects = true })
			rig.broker.SaysRaw("mail-wire", string(raw))
			_, err = rig.verifier.Verify(t.Context(), signer.at(resourcePath, "mail-wire"))
			want := ciphertoken.ErrNotASession
			if row.decode {
				want = ciphertoken.ErrBrokerUnreachable
			}
			if !errors.Is(err, want) {
				t.Fatalf("malformed mail answer error = %v, want %v", err, want)
			}
		})
	}
}
