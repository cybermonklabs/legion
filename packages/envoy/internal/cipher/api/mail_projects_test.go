package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

func TestMailIntrospectionRequiresBothTheListenerAndItsRequestOptIn(t *testing.T) {
	t.Parallel()
	const project, person = "ACME", "ada@example.com"
	const listenerAccount = "system:serviceaccount:example-ns:mail-listener"
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		project: {Visibility: "private", Owner: "bob@example.com"},
	}, map[string]string{person: projectaccess.MemberFull})
	access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	var served atomic.Int64
	ts := newTestServerWith(t, func(d *api.Deps) {
		access.Keep(d.MachineLogin.Store, nil, nil)
		withProvider(t, func(c *oauth.Config) {
			c.Exchange.Projects = access
			c.Paths.Serves = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
				served.Add(1)
				return sessionpath.Standing{Path: "legacy", Place: new(int64(0))}, nil
			}
		})(d)
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, "listener")
	})
	token, err := ts.deps.OAuth.MintGrantToken(t.Context(), oauthstore.MintedGrant{
		ID: "mail-opt-in", Session: "mail-opt-in", Principal: person, Subject: person,
		ExpiresAt: time.Now().Add(time.Hour),
		Claims:    oauthwire.Claims{Session: "mail-opt-in", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}},
	}, "mail-key")
	if err != nil {
		t.Fatal(err)
	}
	checked := time.Now().Add(2 * time.Minute)
	access.UseClock(func() time.Time { return checked })
	listener := ts.accountToken(t, listenerAccount, "", time.Hour)
	for _, batch := range []bool{false, true} {
		for _, row := range []struct {
			name, bearer, optIn string
			shortened, serves   bool
		}{
			{name: "old listener", bearer: listener},
			{name: "unknown form", bearer: listener, optIn: "future"},
			{name: "Dispatch asks", bearer: ts.uiToken, optIn: oauthwire.FormMailProjectsCurrent},
			{name: "new listener", bearer: listener, optIn: oauthwire.FormMailProjectsCurrent, shortened: true},
			{name: "new listener that serves the session", bearer: listener, optIn: oauthwire.FormMailProjectsCurrent, shortened: true, serves: true},
			{name: "listener rollback", bearer: listener},
		} {
			if batch && row.serves {
				continue
			}
			t.Run(row.name+map[bool]string{false: "/scalar", true: "/batch"}[batch], func(t *testing.T) {
				var got answered
				if batch {
					body, err := json.Marshal(oauthwire.IntrospectionBatchRequest{Tokens: []string{token, token}})
					if err != nil {
						t.Fatal(err)
					}
					query := url.Values{}
					if row.optIn != "" {
						query.Set(oauthwire.FormMailProjects, row.optIn)
					}
					got = send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+introspectionBatchPath+"?"+query.Encode(), bytes.NewReader(body),
						map[string]string{"Authorization": "Bearer " + row.bearer, "Content-Type": "application/json"}))
					for _, item := range batchResults(t, got, 2) {
						if item.Error != nil {
							t.Fatalf("batch error = %+v", item.Error)
						}
						requireMailAnswer(t, *item.Answer, row.shortened, project)
					}
				} else {
					form := url.Values{"token": {token}}
					if row.optIn != "" {
						form.Set(oauthwire.FormMailProjects, row.optIn)
					}
					if row.serves {
						form.Set(oauthwire.FormPath, oauthwire.FormPathStored)
						form.Set(oauthwire.FormServes, oauthwire.FormServesLegacy)
					}
					before := served.Load()
					got = send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/oauth/introspect", strings.NewReader(form.Encode()),
						map[string]string{"Authorization": "Bearer " + row.bearer, "Content-Type": "application/x-www-form-urlencoded"}))
					if got.status != http.StatusOK {
						t.Fatalf("introspection = %d %s", got.status, got.body)
					}
					requireMailAnswer(t, decode[oauthwire.Introspection](t, got.body), row.shortened, project)
					if told := served.Load() - before; told == 1 != row.serves || strings.Contains(string(got.body), `"envoy_stored_path":"legacy"`) != row.serves {
						t.Errorf("the store was told %d times that the session is served, and the answer is %s; want both %t", told, got.body, row.serves)
					}
					if row.shortened {
						var fields map[string]json.RawMessage
						if err := json.Unmarshal(got.body, &fields); err != nil || string(fields["projects"]) != "[]" {
							t.Errorf("wire projects = %s, %v; want []", fields["projects"], err)
						}
					}
				}
			})
		}
	}
}

func requireMailAnswer(t *testing.T, answer oauthwire.Introspection, shortened bool, project string) {
	t.Helper()
	if !answer.Active {
		t.Fatal("the token lost its active answer when its last project was removed")
	}
	if shortened {
		if answer.Projects == nil || len(answer.Projects) != 0 || !slices.Equal(answer.IssuedProjects, []string{project}) || answer.ProjectsCheckedAt == 0 {
			t.Errorf("mail answer = %+v; want explicit empty access, issued identity and a check time", answer)
		}
	} else if !slices.Equal(answer.Projects, []string{project}) || answer.IssuedProjects != nil || answer.ProjectsCheckedAt != 0 {
		t.Errorf("legacy answer = %+v; want issued projects and no mail members", answer)
	}
}
