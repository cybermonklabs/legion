package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	invitationPrivate = "PRIV"
	invitationOther   = "OTHER"
	invitationPublic  = "PUB"
	invitationSeen    = "SEEN"
	invitationAdmin   = "reader-admin@example.com"
	invitationMember  = "reader-member@example.com"
	invitationLimited = "reader-limited@example.com"
)

type invitationRequest func(t *testing.T, method, path, body, key string) httpAnswer

type invitationSubject struct {
	project, issue, title, cited string
}

func invitationBrowser(h *passkeyHarness, session *http.Cookie) invitationRequest {
	return func(t *testing.T, method, path, body, key string) httpAnswer {
		t.Helper()
		return passkeyRequest(t, h.process, passkeyOrigin, method, path, body, session, "", key)
	}
}

func invitationBearer(h *passkeyHarness, token string) invitationRequest {
	return func(t *testing.T, method, path, body, key string) httpAnswer {
		t.Helper()
		return passkeyRequest(t, h.process, passkeyOrigin, method, path, body, nil, token, key)
	}
}

func invitationBroker(t *testing.T, h *passkeyHarness, broker *ciphertokentest.StubBroker, token string, answer ciphertoken.Introspection) invitationRequest {
	t.Helper()
	caller := ciphertokentest.NewCaller(t)
	answer.Thumbprint = caller.JKT()
	broker.Says(token, answer)
	return func(t *testing.T, method, path, body, key string) httpAnswer {
		t.Helper()
		headers := openAPILiveProof(t, caller, method, passkeyOrigin+path, token)
		if key != "" {
			headers.Set("Idempotency-Key", key)
		}
		return passkeyRequestWith(t, h.process, passkeyOrigin, method, path, body, nil, headers)
	}
}

func invitationBrokerAnswer(person, project, session string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{project}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ClientID: ciphertoken.ExchangeClientID, ValidFor: new(int64(8)),
	}
}

func seedInvitationSubject(t *testing.T, h *passkeyHarness, project string) invitationSubject {
	t.Helper()
	const issuePath = "/api/v1/issues"
	issue := func(title string) string {
		t.Helper()
		created := h.write(t, http.MethodPost, issuePath, map[string]any{
			"project": project, "title": title, "force": true,
		}, http.StatusCreated)
		var row struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(created.body, &row); err != nil || !strings.HasPrefix(row.Key, project+"-") {
			t.Fatalf("issue in %s: %s (%v)", project, created, err)
		}
		return row.Key
	}
	title := "A fixture only readers of " + project + " should see"
	subject := invitationSubject{project: project, issue: issue(title), title: title, cited: issue("The fixture's reference in " + project)}
	h.write(t, http.MethodPost, issuePath+"/"+subject.issue+"/comments",
		map[string]string{"body": "This cites dispatch://" + subject.cited + " here."}, http.StatusCreated)
	return subject
}

func requireInvitationProjects(t *testing.T, read invitationRequest, want ...string) {
	t.Helper()
	type project struct {
		Key string `json:"key"`
	}
	keys := func(rows []project) []string {
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.Key)
		}
		return out
	}
	v1 := read(t, http.MethodGet, "/api/v1/projects", "", "")
	requirePasskeyStatus(t, v1, http.StatusOK, "")
	var rows []project
	if err := json.Unmarshal(v1.body, &rows); err != nil || rows == nil || !slices.Equal(keys(rows), want) {
		t.Fatalf("v1 projects: keys=%v, want %v, error=%v, answer=%s", keys(rows), want, err, v1)
	}
	for offset := 0; offset <= len(want); offset++ {
		v2 := read(t, http.MethodGet, fmt.Sprintf("/api/v2/projects?limit=1&offset=%d", offset), "", "")
		requirePasskeyStatus(t, v2, http.StatusOK, "")
		var page struct {
			Items  []project `json:"items"`
			Total  *int      `json:"total"`
			Limit  int       `json:"limit"`
			Offset int       `json:"offset"`
		}
		expected := want[offset:min(offset+1, len(want))]
		if err := json.Unmarshal(v2.body, &page); err != nil || page.Total == nil || *page.Total != len(want) ||
			page.Items == nil || page.Limit != 1 || page.Offset != offset || !slices.Equal(keys(page.Items), expected) {
			t.Fatalf("v2 projects page %d: %s, want keys %v and total %d, error=%v", offset, v2, expected, len(want), err)
		}
	}
}

func invitationReadPaths(version, issue string) [2]string {
	path := version + "/issues/" + issue
	references := path + "/references"
	if version == "/api/v2" {
		references += "?relation=links"
	}
	return [2]string{path, references}
}

func requireInvitationSubject(t *testing.T, read invitationRequest, subject invitationSubject) {
	t.Helper()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for index, path := range invitationReadPaths(version, subject.issue) {
			marker := [2]string{subject.title, subject.cited}[index]
			answer := read(t, http.MethodGet, path, "", "")
			if answer.status != http.StatusOK || !strings.Contains(string(answer.body), marker) {
				t.Errorf("GET %s: %s, want 200 and %q", path, answer, marker)
			}
		}
	}
}

func requireInvitationRefusal(t *testing.T, read invitationRequest, subject invitationSubject, status int, code string) {
	t.Helper()
	missing := subject.project + "-1999999999"
	for _, version := range []string{"/api/v1", "/api/v2"} {
		paths := invitationReadPaths(version, missing)
		for index, path := range invitationReadPaths(version, subject.issue) {
			answer := read(t, http.MethodGet, path, "", "")
			absent := read(t, http.MethodGet, paths[index], "", "")
			if answer.status != status || answer.code() != code || absent.status != status || absent.code() != code ||
				string(answer.body) != string(absent.body) {
				t.Errorf("GET %s: held %s, missing %s, want the same %d %s answer", path, answer, absent, status, code)
			} else {
				t.Logf("GET %s held and missing: %d %s", path, status, code)
			}
			for _, marker := range []string{subject.issue, subject.title, subject.cited} {
				if strings.Contains(string(answer.body), marker) {
					t.Errorf("GET %s exposed %q", path, marker)
				}
			}
		}
	}
}

func requireInvitationEventLogs(t *testing.T, read invitationRequest, visible, hidden invitationSubject) {
	t.Helper()
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
		answer := read(t, http.MethodGet, path, "", "")
		if answer.status != http.StatusOK || !strings.Contains(string(answer.body), visible.issue) {
			t.Errorf("GET %s: %s, want an event for visible issue %s", path, answer, visible.issue)
		}
		for _, marker := range []string{hidden.issue, hidden.title, hidden.cited} {
			if strings.Contains(string(answer.body), marker) {
				t.Errorf("GET %s exposed %q", path, marker)
			}
		}
	}
}

func seedReturningInvitationPasskey(t *testing.T, h *passkeyHarness, email string) *virtualAuthenticator {
	t.Helper()
	h.exec(t, `insert into people (email, member_kind) values ($1, 'restricted')`, email)
	device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
	device.handle = device.id
	h.exec(t, `insert into passkey_accounts (email, user_handle, confirmed_at) values ($1, $2, now())`, email, device.handle)
	h.exec(t, `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags)
		values ($1, $2, $3, $4, ''::bytea, 5)`, device.id, email, device.handle, device.publicKey(t))
	return device
}

func invitationResultDigest(t *testing.T, h *passkeyHarness) string {
	t.Helper()
	var digest string
	err := h.database.Pool.QueryRow(t.Context(), `select md5(jsonb_build_array(
		(select jsonb_agg(to_jsonb(p) order by key) from projects p),
		(select jsonb_agg(to_jsonb(i) order by key) from issues i),
		(select jsonb_agg(to_jsonb(e) order by id) from events e where issue_key is not null),
		(select jsonb_agg(to_jsonb(r) order by id) from spec_check_results r)
	)::text)`).Scan(&digest)
	if err != nil || digest == "" {
		t.Fatalf("read the project write digest: %q, %v", digest, err)
	}
	return digest
}

func TestPasskeyInvitationProjectReaders(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	settings := sweepEvery(passkeyRecheckOnlySweepInterval)
	settings["DISPATCH_ADMINS"] = passkeyAdmin + "," + invitationAdmin
	settings["DISPATCH_TEST_PASSKEY_LINKS_AVAILABLE"] = ""
	settings["DISPATCH_AGENT_SECRETS_URL"] = broker.Server.URL
	settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "broker-account-token", "dispatch-account-token\n")
	h := newPasskeyHarnessWith(t, settings)
	admin := invitationBrowser(h, signInWithGoogle(t, h.process, h.issuer, invitationAdmin, "example.com"))
	memberSession := signInWithGoogle(t, h.process, h.issuer, invitationMember, "example.com")
	h.exec(t, `insert into people (email, member_kind) values ($1, 'restricted')`, invitationLimited)
	for _, project := range []string{invitationPrivate, invitationOther, invitationPublic, invitationSeen} {
		h.createProject(t, project, invitationAdmin)
	}
	h.invite(t, invitationOther, invitationLimited)
	h.invite(t, invitationSeen, invitationMember)
	limitedSession := signInWithGoogle(t, h.process, h.issuer, invitationLimited, "example.com")
	h.requireMember(t, limitedSession, invitationLimited, "restricted")
	other := seedInvitationSubject(t, h, invitationOther)
	outside := seedInvitationSubject(t, h, invitationPublic)
	private := seedInvitationSubject(t, h, invitationPrivate)
	seen := seedInvitationSubject(t, h, invitationSeen)
	h.exec(t, `update projects set visibility = 'private' where key in ($1, $2)`, invitationPrivate, invitationSeen)
	storetest.TurnRowSecurityOn(t, h.database)

	const session = "ses_b1c2d3e4f5a6"
	h.exec(t, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, $2, true, array[$2::text])`, session, invitationOther)
	h.exec(t, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, $2, true, array[$2::text])`, "ses_b1c2d3e4f5a7", invitationPublic)
	personal := h.mintToken(t, memberSession, "project reader", []string{"person"}, []string{invitationOther})
	live := invitationBroker(t, h, broker, "other-project", invitationBrokerAnswer(invitationMember, invitationOther, session))
	wrongName := invitationBroker(t, h, broker, "public-without-grant", invitationBrokerAnswer(invitationLimited, invitationPublic, "ses_b1c2d3e4f5a7"))
	results := openAPIResultsToken("")
	results.Person, results.Projects = invitationMember, []string{invitationPrivate}
	ci := invitationBroker(t, h, broker, "private-results", results)
	results.Person = invitationAdmin
	ciControl := invitationBroker(t, h, broker, "visible-results", results)

	t.Run("administrator", func(t *testing.T) {
		requireInvitationProjects(t, admin, invitationOther, invitationPrivate, invitationPublic, invitationSeen)
		for _, subject := range []invitationSubject{other, private, outside, seen} {
			requireInvitationSubject(t, admin, subject)
		}
	})
	before := invitationResultDigest(t, h)
	for _, reader := range []struct {
		name    string
		read    invitationRequest
		keys    []string
		visible invitationSubject
	}{
		{"full-member", invitationBrowser(h, memberSession), []string{invitationOther, invitationPublic, invitationSeen}, seen},
		{"limited-member", invitationBrowser(h, limitedSession), []string{invitationOther}, other},
		{"personal-token", invitationBearer(h, personal.Token), []string{invitationOther, invitationPublic}, other},
		{"broker-session", live, []string{invitationOther, invitationPublic}, other},
		{"shared-agent", invitationBearer(h, dispatchTestAgentToken), []string{invitationOther, invitationPublic}, other},
	} {
		t.Run(reader.name, func(t *testing.T) {
			requireInvitationProjects(t, reader.read, reader.keys...)
			requireInvitationSubject(t, reader.read, reader.visible)
			requireInvitationRefusal(t, reader.read, private, http.StatusNotFound, "ISSUE_NOT_FOUND")
			requireInvitationEventLogs(t, reader.read, reader.visible, private)
		})
	}
	t.Run("named-project-without-a-grant", func(t *testing.T) {
		t.Run("restricted-broker-public", func(t *testing.T) {
			requirePasskeyStatus(t, wrongName(t, http.MethodGet, "/api/v1/whoami", "", ""), http.StatusOK, "")
			requireInvitationProjects(t, wrongName)
			requireInvitationRefusal(t, wrongName, outside, http.StatusNotFound, "ISSUE_NOT_FOUND")
		})
		t.Run("ci-results-private", func(t *testing.T) {
			requirePasskeyStatus(t, ci(t, http.MethodGet, "/api/v2/openapi", "", ""), http.StatusOK, "")
			requireInvitationRefusal(t, ci, private, http.StatusForbidden, "RESULTS_ONLY_TOKEN")
			path := "/api/v1/projects/" + invitationPrivate + "/results"
			requirePasskeyStatus(t, ciControl(t, http.MethodPost, path, "{}", uuid.NewString()), http.StatusBadRequest, "RESULT_INPUT")
			for _, body := range []string{"{}", "{", `{"commit":"0000000000000000000000000000000000000000","check":"fixture","verdict":"pass"}`} {
				held := ci(t, http.MethodPost, path, body, uuid.NewString())
				missing := ci(t, http.MethodPost, "/api/v1/projects/NOPE/results", body, uuid.NewString())
				if held.status != http.StatusForbidden || held.code() != "PROJECT_SCOPE" ||
					held.status != missing.status || string(held.body) != string(missing.body) {
					t.Errorf("POST %s with %q: held %s, missing %s, want the same 403 PROJECT_SCOPE answer", path, body, held, missing)
				}
			}
		})
	})
	if after := invitationResultDigest(t, h); after != before {
		t.Fatalf("the reader probes changed the project write digest from %s to %s", before, after)
	}

	for _, invitation := range []string{"direct", "group-only"} {
		t.Run(invitation, func(t *testing.T) {
			email := invitation + "@outside.example"
			device := seedReturningInvitationPasskey(t, h, email)
			if invitation == "direct" {
				h.invite(t, invitationPrivate, email)
			} else {
				h.exec(t, `insert into access_groups (name, owner) values ('crew', $1)`, passkeyAdmin)
				h.exec(t, `insert into access_group_members (group_name, person) values ('crew', $1)`, email)
				h.exec(t, `insert into project_access (project_key, principal_kind, principal, added_by)
					values ($1, 'group', 'crew', jsonb_build_object('kind', 'user', 'id', $2::text))`, invitationPrivate, passkeyAdmin)
				var direct bool
				err := h.database.Pool.QueryRow(t.Context(), `select exists (
					select 1 from project_access where principal_kind = 'person' and principal = $1
				)`, email).Scan(&direct)
				if err != nil || direct {
					t.Fatalf("group-only invite has a direct grant: %t (%v)", direct, err)
				}
			}
			without := invitationBrowser(h, nil)
			requireInvitationRefusal(t, without, private, http.StatusUnauthorized, "NO_IDENTITY")
			for _, path := range []string{"/api/v1/projects", "/api/v2/projects"} {
				requirePasskeyStatus(t, without(t, http.MethodGet, path, "", ""), http.StatusUnauthorized, "NO_IDENTITY")
			}

			cookie := h.login(t, device, passkeyOrigin)
			h.requireMember(t, cookie, email, "restricted")
			read := invitationBrowser(h, cookie)
			requireInvitationProjects(t, read, invitationPrivate)
			requireInvitationSubject(t, read, private)
			requireInvitationRefusal(t, read, other, http.StatusNotFound, "ISSUE_NOT_FOUND")
			if invitation == "direct" {
				h.uninvite(t, invitationPrivate, email)
			} else {
				h.exec(t, `delete from access_group_members where group_name = 'crew' and person = $1`, email)
			}
			requireInvitationProjects(t, read)
			requireInvitationRefusal(t, read, private, http.StatusNotFound, "ISSUE_NOT_FOUND")
			generation := h.generation(t, email)
			begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
			requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
				http.StatusForbidden, "NOT_LISTED")
			h.requireEnded(t, email, generation)
			h.requireSessionEnded(t, cookie)
			requireInvitationRefusal(t, read, private, http.StatusUnauthorized, "NO_IDENTITY")
			requireInvitationProjects(t, admin, invitationOther, invitationPrivate, invitationPublic, invitationSeen)
			requireInvitationSubject(t, admin, private)
		})
	}
}
