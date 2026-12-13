package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func inboxSightToken(t *testing.T, w *rlsServer) string {
	t.Helper()
	token := personalTokenOwnedBy(t, w.database, rlsOwner, model.ScopePerson)
	if _, err := w.database.Pool.Exec(t.Context(), `update agent_tokens set projects = $2 where id = $1::uuid`,
		personalTokenID(t, w.database, token), []string{rlsHush}); err != nil {
		t.Fatalf("list HUSH on the asking token: %v", err)
	}
	return token
}

func openInboxSightAsk(t *testing.T, w *rlsServer, token, target, person, session string) string {
	t.Helper()
	response := w.bearer(t, token, http.MethodPost, target, map[string]any{
		"question": "Which route should " + person + " take?", "asked_of": person,
		"actor": map[string]any{"kind": "session", "id": session},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("open %s for %s: %d %s", target, person, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response).ID
}

func requireInboxSightIDs(t *testing.T, w *rlsServer, login, target string, want []string) {
	t.Helper()
	response := w.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
	var rows []model.Ask
	if strings.HasPrefix(target, "/api/v1/") {
		rows = decodeBody[[]model.Ask](t, response)
	} else {
		answer := decodeBody[askListV2](t, response)
		if answer.Total != len(want) || answer.Count != len(want) || answer.WaitingOnHuman != len(want) || answer.WaitingOnAgent != 0 {
			t.Errorf("%s's %s: total/count/human/agent = %d/%d/%d/%d, want %d/%d/%d/0",
				login, target, answer.Total, answer.Count, answer.WaitingOnHuman, answer.WaitingOnAgent, len(want), len(want), len(want))
		}
		for _, item := range answer.Items {
			rows = append(rows, item.Ask)
		}
		if tag := response.Header().Get("ETag"); tag != "" {
			t.Errorf("current-only %s carries tag %q, want none", target, tag)
		}
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	slices.Sort(ids)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Errorf("%s's %s lists asks %v, want exactly %v: %s", login, target, ids, want, cutBody(response.Body.String()))
	}
}

func requireInboxSightCount(t *testing.T, w *rlsServer, login, target string, want int) {
	t.Helper()
	response := w.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
	if got := decodeBody[asksWaitingCount](t, response).Count; got != want {
		t.Errorf("%s's %s counts %d, want %d", login, target, got, want)
	}
}

func requireMissingProjectCount(t *testing.T, hidden, missing *httptest.ResponseRecorder) {
	t.Helper()
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing project's count: %d %s, want 404 PROJECT_NOT_FOUND", missing.Code, missing.Body.String())
	}
	if code, _ := refusalOf(t, missing); code != apicode.ProjectNotFound.V1Name() {
		t.Fatalf("missing project's count: %s, want PROJECT_NOT_FOUND", missing.Body.String())
	}
	answeredAsMissing(t, "hidden project's count", hidden, missing, rlsHush, rlsMissingProject)
}

func testCondition16InboxAndCounts(t *testing.T) {
	w := newRLSWorld(t)
	const directlyListed, groupReader, fullGroup = "carol", "dana", "inbox-full"
	if _, err := w.database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('carol', 'full'), ('dana', 'full');
		insert into access_groups (name, owner) values ('inbox-full', 'alice');
		insert into access_group_members (group_name, person) values ('inbox-full', 'dana');
	`); err != nil {
		t.Fatalf("seed the separate full-member Inbox readers: %v", err)
	}
	listOnProject(t, w.database, rlsHush, "person", rlsOwner)
	listOnProject(t, w.database, rlsHush, "person", directlyListed)
	listOnProject(t, w.database, rlsHush, "group", fullGroup)
	token := inboxSightToken(t, w.rlsServer)
	ids := map[string][]string{}
	waiting := map[string]map[string][]string{}
	for _, project := range []string{rlsOpen, rlsHush} {
		content := w.content[project]
		ids[project] = []string{content.ask}
		waiting[project] = map[string][]string{rlsMember: {content.ask}}
		documentAsk := openInboxSightAsk(t, w.rlsServer, token, "/api/v1/artifacts/"+content.guide+"/asks", rlsMember, content.session)
		ids[project] = append(ids[project], documentAsk)
		waiting[project][rlsMember] = append(waiting[project][rlsMember], documentAsk)
		for _, person := range []string{rlsOwner, directlyListed, groupReader} {
			id := openInboxSightAsk(t, w.rlsServer, token, "/api/v1/issues/"+content.issue+"/asks", person, content.session)
			ids[project] = append(ids[project], id)
			waiting[project][person] = []string{id}
		}
	}
	w.awaitWork(t)
	var cut time.Time
	if err := w.database.Pool.QueryRow(context.Background(), `select statement_timestamp()`).Scan(&cut); err != nil {
		t.Fatalf("read the Inbox's historical cut: %v", err)
	}
	for _, reader := range []struct {
		name, login string
		seesPrivate bool
	}{
		{"denied", rlsMember, false}, {"owner", rlsOwner, true},
		{"directly_listed", directlyListed, true}, {"full_member_group", groupReader, true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			if reader.login == rlsOwner {
				if _, err := w.database.Pool.Exec(t.Context(), `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`, rlsHush, rlsOwner); err != nil {
					t.Fatalf("leave ownership as alice's sole grant for the owner rows: %v", err)
				}
			}
			all := slices.Clone(ids[rlsOpen])
			mine := slices.Clone(waiting[rlsOpen][reader.login])
			private := []string{}
			if reader.seesPrivate {
				all = append(all, ids[rlsHush]...)
				mine = append(mine, waiting[rlsHush][reader.login]...)
				private = ids[rlsHush]
			}
			for _, read := range []struct {
				name, query string
				want        []string
			}{
				{"base", "", all}, {"public_project", "?project=" + rlsOpen, ids[rlsOpen]},
				{"private_project", "?project=" + rlsHush, private}, {"assignee", "?assignee=me", mine},
				{"assignee_q", "?assignee=" + rlsMember, waiting[rlsOpen][rlsMember]},
			} {
				if read.name == "assignee_q" && reader.seesPrivate {
					read.want = append(slices.Clone(read.want), waiting[rlsHush][rlsMember]...)
				}
				t.Run("v1_"+read.name, func(t *testing.T) {
					target := "/api/v1/inbox" + read.query
					requireInboxSightIDs(t, w.rlsServer, reader.login, target, read.want)
					separator := "?"
					if read.query != "" {
						separator = "&"
					}
					requireInboxSightIDs(t, w.rlsServer, reader.login, target+separator+"as_of="+url.QueryEscape(cut.UTC().Format(time.RFC3339Nano)), read.want)
				})
			}
			for _, read := range []struct {
				name, query string
				want        []string
			}{
				{"base", "", all}, {"public_project", "&project=" + rlsOpen, ids[rlsOpen]},
				{"private_project", "&project=" + rlsHush, private}, {"waiting_on", "&waiting_on=me", mine},
				{"waiting_on_q", "&waiting_on=" + rlsMember, waiting[rlsOpen][rlsMember]},
			} {
				if read.name == "waiting_on_q" && reader.seesPrivate {
					read.want = append(slices.Clone(read.want), waiting[rlsHush][rlsMember]...)
				}
				t.Run("v2_"+read.name, func(t *testing.T) {
					requireInboxSightIDs(t, w.rlsServer, reader.login, "/api/v2/asks?state=open"+read.query, read.want)
				})
			}
			for _, version := range []string{"v1", "v2"} {
				t.Run(version+"_counts_and_tallies", func(t *testing.T) {
					prefix := "/api/" + version
					requireInboxSightCount(t, w.rlsServer, reader.login, prefix+"/me/asks/waiting-count", len(mine))
					requireInboxSightCount(t, w.rlsServer, reader.login, prefix+"/projects/"+rlsOpen+"/asks/waiting-count", len(waiting[rlsOpen][reader.login]))
					if reader.seesPrivate {
						requireInboxSightCount(t, w.rlsServer, reader.login, prefix+"/projects/"+rlsHush+"/asks/waiting-count", 1)
					} else {
						requireMissingProjectCount(t,
							w.as(t, reader.login, http.MethodGet, prefix+"/projects/"+rlsHush+"/asks/waiting-count", nil),
							w.as(t, reader.login, http.MethodGet, prefix+"/projects/"+rlsMissingProject+"/asks/waiting-count", nil))
					}
					response := w.asOK(t, reader.login, http.MethodGet, prefix+"/me/asks/by-session", nil, http.StatusOK)
					answer := decodeBody[sessionAskCountsRead](t, response)
					wantSessions := 1
					if reader.seesPrivate {
						wantSessions = 2
					}
					if len(answer.Sessions) != wantSessions {
						t.Errorf("%s's %s tally has %d sessions, want %d", reader.login, version, len(answer.Sessions), wantSessions)
					}
					for _, project := range []string{rlsOpen, rlsHush} {
						content := w.content[project]
						index := slices.IndexFunc(answer.Sessions, func(row sessionAskCount) bool { return row.SessionID == content.session })
						if project == rlsHush && !reader.seesPrivate {
							if index >= 0 {
								t.Errorf("denied tally exposes hidden session %s: %+v", content.session, answer.Sessions[index])
							}
							continue
						}
						if index < 0 {
							t.Errorf("%s's %s tally misses %s", reader.login, version, content.session)
							continue
						}
						row := answer.Sessions[index]
						if row.WaitingOnYou != 1 || row.WaitingOnAgent != 0 || !slices.Equal(row.IssueKeys, []string{content.issue}) {
							t.Errorf("%s's %s tally for %s = %+v, want 1 waiting on reader, 0 on agent and [%s]", reader.login, version, project, row, content.issue)
						}
					}
				})
			}
		})
	}
}
