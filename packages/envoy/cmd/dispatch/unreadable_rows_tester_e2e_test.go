//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	liveHeadBinEnv = "DISPATCH_TEST_HEAD_BIN"

	unreadableReaderOutEnv = "UNREADABLE_ROWS_READER_OUT"
	unreadableIndexOutEnv  = "UNREADABLE_ROWS_INDEX_OUT"

	unreadablePrivate             = "URPRIV"
	unreadablePublic              = "URPUB"
	unreadableOwner               = "unreadable-owner@example.test"
	unreadableOwnerSession        = "unreadable-rows-owner-session"
	unreadableScopedSession       = "unreadable-rows-scoped-session"
	unreadableDelegatedSession    = "unreadable-rows-delegated-session"
	unreadableRestricted          = "unreadable-restricted@example.test"
	unreadableRestrictedSession   = "unreadable-rows-restricted-session"
	unreadableSecret              = "URSEC"
	unreadableKept                = "URKEEP"
	unreadableSecretScopedSession = "unreadable-rows-secret-scoped-session"
	unreadableCheckScopedSession  = "unreadable-rows-check-scoped-session"
	unreadablePersonSession       = "unreadable-rows-person-session"
	unreadableApproveSession      = "unreadable-rows-approve-session"
	unreadableElsewhereSession    = "unreadable-rows-restricted-elsewhere-session"
	unreadableOtherSession        = "unreadable-rows-other-session"
	unreadableServiceSubject      = "system:serviceaccount:unreadable-rows:writer"
	unreadableServiceAudience     = "dispatch-unreadable-rows-e2e"
	unreadableAskBlock            = ":::ask{urgency=\"med\"}\nShip it?\n:::\n"
	unreadableStaleTag            = `"0-unreadable-rows-stale"`
	unreadableMissingID           = "0195d1a0-7640-4000-8000-0000000000aa"
	unreadableNoState             = `{"state":"unreadable-rows-no-such-state"}`

	unreadableDelegationPrefix  = "this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; "
	unreadableDelegationOutside = unreadableDelegationPrefix + "this write does not resolve within the delegated project"
	unreadableDelegationRoute   = unreadableDelegationPrefix + "this route is not a session read or a permitted text answer operation"

	unreadableCheck        = "c-unreadable-rows"
	unreadableCommit       = "7640764076407640764076407640764076407640"
	unreadableSpec         = "The proof names amber, birch, cedar and dune.\n"
	unreadableVerification = ":::check{#" + unreadableCheck + " run=\"Send each write to a row its caller may not read.\"}\n" +
		"Each write answers as for a row that does not exist.\n:::\n"
)

type unreadableCaller struct {
	name        string
	headers     func(t *testing.T, method, path string) http.Header
	namesActor  bool
	scoped      bool
	delegated   bool
	approveOnly bool
	project     string
}

type unreadableRow struct{ id, etag string }

type unreadableReaderLine struct {
	Route   string `json:"route"`
	Version string `json:"version"`
	Caller  string `json:"caller"`
	Status  int    `json:"status"`
	Code    string `json:"code,omitempty"`
	Body    string `json:"body,omitempty"`
}

type unreadableProof struct {
	client *http.Client
	server *e2eServer
	owner  unreadableCaller
}

func unreadableStart(t *testing.T, rig *e2eRig, binary, databaseURL string, settings map[string]string, hooks bool) *e2eServer {
	t.Helper()
	without := []string{"DISPATCH_IDENTITY_HEADER_TRUSTED", "DISPATCH_TEST_POOL_BUDGET", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY"}
	if !hooks {
		without = append(without, "DISPATCH_TEST_HOOKS")
	}
	earlier := false
	if os.Getenv(liveBaseBinEnv) != "" {
		earlier = binary == openAPILiveBinary(t, liveBaseBinEnv) && binary != openAPILiveBinary(t, liveHeadBinEnv)
	}
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, EarlierBuild: earlier, Env: settings, Without: without})
	process.waitHealthy(t)
	server := &e2eServer{rig: rig, process: process, issues: map[string]string{}}
	backend, err := url.Parse(process.url(""))
	if err != nil {
		t.Fatal(err)
	}
	server.frontDoor = rig.serveFrontDoor(t, backend)
	server.caller = rig.client(t, server.frontDoor, e2eCallerSeven, nil)
	server.local = rig.client(t, "", "127.0.0.1", nil)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of %s:\n%s", binary, process.Output.String())
		}
	})
	return server
}

func (p *unreadableProof) requireReaderSetup(t *testing.T, route unreadableRoute, caller, reader unreadableCaller, row unreadableRow, answer serviceDescReply) {
	t.Helper()
	status, code := http.StatusOK, ""
	switch route.label {
	case "v1-comment-edit", "v2-comment-edit", "v2-comment-body", "v1-comment-delete", "v2-comment-delete",
		"v1-message-edit", "v2-message-edit", "v1-message-delete", "v2-message-delete":
		status, code = http.StatusForbidden, "NOT_AUTHOR"
	case "v1-comment-accept", "v2-comment-accepted", "v1-comment-reject", "v2-comment-rejected":
		if caller.scoped {
			status, code = http.StatusConflict, "ALREADY_ACTIONED"
		}
	case "v1-result-retract", "v2-result-retracted", "v1-result-retract-private-check", "v2-result-retracted-private-check":
		if caller.scoped {
			status, code = http.StatusForbidden, "RETRACTION_FORBIDDEN"
		} else if route.version() == "v1" {
			status = http.StatusCreated
		}
	case "v1-ask-edit", "v2-ask-edit":
		if caller.scoped {
			status, code = http.StatusForbidden, "NOT_AUTHOR"
		}
	case "v1-ask-asked-of", "v2-ask-asked-of", "v1-ask-answer", "v2-ask-answered", "v1-ask-decline", "v2-ask-declined":
		if caller.scoped {
			status, code = http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"
		}
	case "v1-ask-resolve", "v1-ask-retract", "v2-ask-resolved", "v2-ask-retracted":
		if caller.scoped {
			status, code = http.StatusConflict, "ASK_RESOLVED"
		}
	case "v1-comment-resolve", "v2-comment-resolved", "v1-comment-reopen", "v2-comment-open":
	default:
		t.Fatalf("reader setup has no asserted outcome for %s", route.label)
	}
	answer.require(t, status, code)

	switch route.seed {
	case unreadableComment, unreadableSuggestion, unreadableResolved:
		read := p.send(t, reader, http.MethodGet, "/api/v2/comments/"+row.id, nil, "")
		read.require(t, http.StatusOK, "")
		stored := openAPILiveJSON[model.Comment](t, read)
		matches := stored.ID == row.id && stored.DeletedAt == nil
		switch route.label {
		case "v1-comment-edit", "v2-comment-edit", "v2-comment-body", "v1-comment-delete", "v2-comment-delete":
			matches = matches && stored.Body == "The comment of the "+route.label+" row." && stored.EditedAt == nil &&
				!stored.Resolved && stored.Author.Kind == "session" && stored.Author.ID == unreadableOwnerSession
		case "v1-comment-resolve", "v2-comment-resolved":
			kind, id := "user", e2ePerson
			if caller.scoped {
				kind, id = "session", unreadableScopedSession
			}
			matches = matches && stored.Resolved && stored.ResolvedBy != nil &&
				stored.ResolvedBy.Kind == kind && stored.ResolvedBy.ID == id && stored.ResolvedAt != nil
		case "v1-comment-accept", "v2-comment-accepted", "v1-comment-reject", "v2-comment-rejected":
			accepted := route.label == "v1-comment-accept" || route.label == "v2-comment-accepted"
			matches = matches && stored.Resolved && stored.Suggestion != nil && stored.Suggestion.Accepted != nil &&
				*stored.Suggestion.Accepted == accepted && stored.ResolvedBy != nil &&
				stored.ResolvedBy.Kind == "user" && stored.ResolvedBy.ID == e2ePerson && stored.ResolvedAt != nil
		case "v1-comment-reopen", "v2-comment-open":
			matches = matches && !stored.Resolved && stored.ResolvedBy == nil && stored.ResolvedAt == nil
		}
		if !matches {
			t.Fatalf("reader setup %s as %s left unexpected comment %s: %.1024s", route.label, caller.name, row.id, read.body)
		}
	case unreadableMessage:
		read := p.send(t, reader, http.MethodGet, "/api/v2/messages/"+row.id, nil, "")
		read.require(t, http.StatusOK, "")
		stored := openAPILiveJSON[model.Message](t, read)
		if stored.ID != row.id || stored.Body != "The message of the "+route.label+" row." || stored.EditedAt != nil ||
			stored.DeletedAt != nil || stored.Author.Kind != "session" || stored.Author.ID != unreadableOwnerSession {
			t.Fatalf("reader setup %s as %s changed message %s: %.1024s", route.label, caller.name, row.id, read.body)
		}
	case unreadableResult, unreadablePrivateCheck:
		raw := unreadableRetractions(t, p.server, row.id)
		var stored model.CheckResultRetraction
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			t.Fatalf("reader setup %s as %s did not leave one retraction of %s: %v: %.1024s",
				route.label, caller.name, row.id, err, raw)
		}
		if stored.ResultID != row.id || stored.Reason != "The proof retracts the result." ||
			stored.Actor.Kind != "user" || stored.Actor.ID != e2ePerson {
			t.Fatalf("reader setup %s as %s left unexpected retraction of %s: %.1024s", route.label, caller.name, row.id, raw)
		}
	case unreadableAsk:
		read := p.send(t, reader, http.MethodGet, "/api/v1/asks/"+row.id, nil, "")
		read.require(t, http.StatusOK, "")
		stored := openAPILiveJSON[struct {
			Ask model.Ask `json:"ask"`
		}](t, read).Ask
		matches := stored.ID == row.id
		switch route.label {
		case "v1-ask-edit", "v2-ask-edit":
			matches = matches && stored.State == "open" && stored.Question == "Does the proof's reworded ask stay hidden?" &&
				stored.EditedAt != nil
		case "v1-ask-asked-of", "v2-ask-asked-of":
			matches = matches && stored.State == "open" && stored.WaitingOnPerson == e2ePerson &&
				stored.AskedOfBy != nil && *stored.AskedOfBy == e2ePerson && stored.AskedOfAt != nil
		case "v1-ask-answer", "v2-ask-answered":
			matches = matches && stored.State == "answered" && stored.Answer != nil && stored.Answer.User == e2ePerson &&
				len(stored.Answer.Selected) == 1 && stored.Answer.Selected[0] == "Yes" && stored.Answer.Text == nil
		case "v1-ask-resolve", "v2-ask-resolved", "v1-ask-retract", "v2-ask-retracted", "v1-ask-decline", "v2-ask-declined":
			kind, reason := "resolved", "The proof settles the ask."
			switch route.label {
			case "v1-ask-retract", "v2-ask-retracted":
				kind, reason = "retracted", "The proof withdraws the ask."
			case "v1-ask-decline", "v2-ask-declined":
				kind, reason = "declined", "The proof declines the ask."
			}
			matches = matches && stored.State == "resolved" && stored.Resolution != nil &&
				stored.Resolution.Kind == kind && stored.Resolution.Reason == reason &&
				stored.Resolution.Actor.Kind == "user" && stored.Resolution.Actor.ID == e2ePerson
		}
		if !matches {
			t.Fatalf("reader setup %s as %s left unexpected ask %s: %.1024s", route.label, caller.name, row.id, read.body)
		}
	default:
		t.Fatalf("reader setup has no stored-state assertion for %s", route.label)
	}
}

func TestUnreadableRowsLiveTester(t *testing.T) {
	unreadableTesterInventory(t)
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, liveHeadBinEnv)
	dispatchSlots.reserve(t, 1)
	rig := newE2ERig(t)
	settings := rig.settings(rig.atCanonical)
	settings["DISPATCH_OIDC_ISSUER"] = rig.issuer
	settings["DISPATCH_OIDC_AUDIENCE"] = unreadableServiceAudience
	server := unreadableStart(t, rig, head, storetest.Open(t).Pool.Config().ConnString(), settings, false)
	client := openAPILiveClient(t, "127.0.0.1")
	signIn := server.signIn(t, strings.TrimPrefix(e2eCanonical, "https://"))
	if signIn.cookie == nil {
		t.Fatalf("issuer sign-in did not set a session cookie: %s; %s; %s", signIn.started, signIn.authorized, signIn.called)
	}
	testwait.Until(t, "Dispatch to discover the service token issuer", func() (healthBody, bool) {
		answer := readOpenAPILive(t, client, http.MethodGet, server.process.url("/healthz"), "", nil, "")
		health := openAPILiveJSON[healthBody](t, answer)
		return health, answer.status == http.StatusOK && health.ServiceTokens != nil && *health.ServiceTokens
	})
	issued := readOpenAPILive(t, client, http.MethodPost, rig.issuer+"/_dev/mint", "", nil,
		`{"subject":"`+unreadableServiceSubject+`","audience":"`+unreadableServiceAudience+`"}`)
	issued.require(t, http.StatusOK, "")
	serviceToken := openAPILiveJSON[struct{ Token string }](t, issued).Token
	if serviceToken == "" {
		t.Fatal("the issuer minted no service token")
	}

	expires := time.Now().Add(time.Hour).Unix()
	broker := func(name, token string, answer ciphertoken.Introspection) unreadableCaller {
		answer.Active, answer.ExpiresAt, answer.ValidFor = true, expires, new(int64(8))
		answer.ClientID, answer.Thumbprint = ciphertoken.ExchangeClientID, rig.agent.JKT()
		rig.broker.Says(token, answer)
		return unreadableCaller{name: name, scoped: answer.ProjectScope == ciphertoken.ProjectScopeNamed,
			delegated: answer.ProjectScope == ciphertoken.ProjectScopeDelegated, approveOnly: answer.Scope == ciphertoken.ScopeApprove,
			project: strings.Join(answer.Projects, ","),
			headers: func(t *testing.T, method, path string) http.Header {
				return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
			}}
	}
	proof := &unreadableProof{client: client, server: server, owner: broker("owner", "unreadable-rows-owner",
		ciphertoken.Introspection{Session: unreadableOwnerSession, Person: unreadableOwner, ProjectScope: ciphertoken.ProjectScopePerson,
			Scope: "dispatch.write"})}
	ownerReader := broker("owner-named", "unreadable-rows-owner-named", ciphertoken.Introspection{Session: unreadableOwnerSession,
		Person: unreadableOwner, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{unreadablePrivate}, Scope: "dispatch.write"})
	scoped := broker("project-scoped", "unreadable-rows-project-scoped", ciphertoken.Introspection{Session: unreadableScopedSession,
		Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{unreadablePrivate}, Scope: "dispatch.write"})
	delegated := broker("delegated", "unreadable-rows-delegated", ciphertoken.Introspection{Subject: unreadableDelegatedSession,
		Session: unreadableDelegatedSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeDelegated,
		Projects: []string{unreadablePrivate}, Act: &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + unreadablePrivate}})
	restricted := broker("restricted-scoped", "unreadable-rows-restricted-scoped", ciphertoken.Introspection{
		Session: unreadableRestrictedSession, Person: unreadableRestricted, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{unreadablePublic}, Scope: "dispatch.write"})
	browser := unreadableCaller{name: "browser", headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Cookie": {openAPILiveCookie(signIn.cookie)}}
	}}
	minted := proof.send(t, browser, http.MethodPost, "/api/v1/me/agent-tokens", nil, `{"name":"Unreadable rows proof","scopes":["person"]}`)
	minted.require(t, http.StatusCreated, "")
	personalToken := openAPILiveJSON[struct{ Token string }](t, minted).Token
	if personalToken == "" {
		t.Fatal("the personal token mint returned no token")
	}
	personal := unreadableCaller{name: "personal", namesActor: true, headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + personalToken}}
	}}
	secretScoped := broker("secret-scoped", "unreadable-rows-secret-scoped", ciphertoken.Introspection{
		Session: unreadableSecretScopedSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{unreadableSecret}, Scope: "dispatch.write"})
	checkScoped := broker("check-scoped", "unreadable-rows-check-scoped", ciphertoken.Introspection{
		Session: unreadableCheckScopedSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{unreadablePublic}, Scope: "dispatch.write"})
	personBroker := broker("person-broker", "unreadable-rows-person-broker", ciphertoken.Introspection{
		Session: unreadablePersonSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopePerson, Scope: "dispatch.write"})
	approveOnly := broker("approve-only", "unreadable-rows-approve-only", ciphertoken.Introspection{
		Session: unreadableApproveSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopePerson, Scope: ciphertoken.ScopeApprove})
	agent := unreadableCaller{name: "shared-agent", namesActor: true, headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	}}
	service := unreadableCaller{name: "service-token", namesActor: true, headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + serviceToken}}
	}}
	restrictedElsewhere := broker("restricted-elsewhere", "unreadable-rows-restricted-elsewhere", ciphertoken.Introspection{
		Session: unreadableElsewhereSession, Person: unreadableRestricted, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{unreadableSecret}, Scope: "dispatch.write"})

	server.exec(t, "the owner's people row", `insert into people (email) values ($1) on conflict (email) do nothing`, unreadableOwner)
	server.exec(t, "the restricted member's people row",
		`insert into people (email, member_kind) values ($1, 'restricted') on conflict (email) do update set member_kind = 'restricted'`,
		unreadableRestricted)
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadablePrivate, "name": "Rows a reader may not see"})
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadablePublic, "name": "Rows checked in a private project"})
	hiddenIssue, hidden := proof.seedIssue(t, unreadablePrivate, unreadablePublic, "Rows no caller of the proof reads")
	_, readable := proof.seedIssue(t, unreadablePrivate, unreadablePublic, "Rows a reader of the proof is given")
	publicIssue, public := proof.seedIssue(t, unreadablePublic, unreadablePublic, "Rows a restricted member of the proof does not read")
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadableSecret, "name": "Rows no caller of e2ePerson's reads"})
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadableKept, "name": "Rows whose keys e2ePerson keeps"})
	server.exec(t, "the access list's row of "+unreadableKept+" naming "+e2ePerson,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
		unreadableKept, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
	extra := proof.seedLater(t, browser, personal)
	shorts := proof.seedShort(t, publicIssue, extra.direct)
	server.exec(t, "project "+unreadablePrivate+"'s switch to private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, unreadablePrivate, unreadableOwner)
	server.exec(t, "projects "+unreadableSecret+" and "+unreadableKept+" switched to private",
		`update projects set visibility = 'private', owner = $2 where key = any($1)`, []string{unreadableSecret, unreadableKept}, unreadableOwner)

	groupsRun := 0
	t.Cleanup(func() {
		if groupsRun == 0 {
			t.Error("no selected unreadable-row group executed")
		}
	})
	runGroup := func(name string, check func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			groupsRun++
			check(t)
		})
	}

	runGroup("hidden", func(t *testing.T) {
		selected := 0
		t.Cleanup(func() {
			if selected == 0 {
				t.Error("hidden: no selected route executed")
			}
		})
		groups := []struct {
			person, project, issue string
			rows                   []unreadableRow
			callers                []unreadableCaller
		}{
			{e2ePerson, unreadablePrivate, hiddenIssue, hidden, []unreadableCaller{browser, personal, scoped, delegated}},
			{unreadableRestricted, unreadablePublic, publicIssue, public, []unreadableCaller{restricted, restrictedElsewhere}},
		}
		for _, group := range groups {
			probe := unreadableProbe(t, group.rows)
			for _, caller := range group.callers {
				read := proof.send(t, caller, http.MethodGet, "/api/v2/comments/"+probe+"/followers", nil, "")
				if read.status != http.StatusNotFound {
					t.Fatalf("the %s reads comment %s of issue %s of project %s, which %s may not read: %s answered %d: %.512s",
						caller.name, probe, group.issue, group.project, group.person, read.request, read.status, strings.TrimSpace(string(read.body)))
				}
			}
		}
		for index, route := range unreadableRoutes {
			t.Run(route.label, func(t *testing.T) {
				selected++
				for _, group := range groups {
					row := group.rows[index]
					for _, caller := range group.callers {
						key := "unreadable-rows-hidden-" + route.label + "-" + caller.name
						missing := proof.write(t, route, caller, unreadableMissingID, row.etag, key+"-missing")
						unseen := proof.write(t, route, caller, row.id, row.etag, key+"-row")
						requireUnreadablePair(t, route, caller, "a valid body", missing, unseen, row.id)
						if !caller.scoped && !caller.delegated || route.label == "v1-ask-retract" {
							continue
						}
						missing = proof.writeBody(t, route, caller, unreadableMissingID, row.etag, key+"-refused-missing", route.refused)
						unseen = proof.writeBody(t, route, caller, row.id, row.etag, key+"-refused-row", route.refused)
						requireUnreadablePair(t, route, caller, "a body its decoder refuses", missing, unseen, row.id)
					}
				}
			})
		}
	})

	runGroup("agent-credentials", func(t *testing.T) {
		selected := 0
		t.Cleanup(func() {
			if selected == 0 {
				t.Error("agent-credentials: no selected route executed")
			}
		})
		callers := []unreadableCaller{agent, service}
		probe := unreadableProbe(t, hidden)
		for _, caller := range callers {
			if read := proof.send(t, caller, http.MethodGet, "/api/v2/comments/"+probe+"/followers", nil, ""); read.status == http.StatusOK {
				t.Fatalf("the %s reads comment %s of project %s: %s answered %d: %.512s",
					caller.name, probe, unreadablePrivate, read.request, read.status, strings.TrimSpace(string(read.body)))
			}
		}
		for index, route := range unreadableRoutes {
			if route.seed == unreadableResult || route.seed == unreadablePrivateCheck {
				continue
			}
			t.Run(route.label, func(t *testing.T) {
				selected++
				row := hidden[index]
				for _, caller := range callers {
					missing, unseen, _, _, _ := proof.pairAnswers(t, "agent", "a row access's read of the credential does not admit", route, caller,
						row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, !route.needsPerson())
					if route.needsPerson() {
						missing.require(t, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
						unseen.require(t, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
					}
				}
			})
		}
	})

	runGroup("reader", func(t *testing.T) {
		selected := 0
		t.Cleanup(func() {
			if selected == 0 {
				t.Error("reader: no selected comparison executed")
			}
		})
		server.exec(t, "the access list's row naming "+e2ePerson,
			`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
			unreadablePrivate, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
		readers := []unreadableCaller{browser, scoped, ownerReader}
		probe := unreadableProbe(t, readable)
		for _, caller := range readers {
			proof.send(t, caller, http.MethodGet, "/api/v2/comments/"+probe+"/followers", nil, "").require(t, http.StatusOK, "")
		}
		var lines bytes.Buffer
		for index, route := range unreadableRoutes {
			row := readable[index]
			written := 0
			for at, caller := range readers {
				t.Run(route.label+"/"+caller.name, func(t *testing.T) {
					selected++
					if written < at {
						for _, before := range readers[written:at] {
							setup := proof.write(t, route, before, row.id, row.etag, "unreadable-rows-reader-"+route.label+"-"+before.name)
							t.Logf("reader setup %s as %s: %d %s", route.label, before.name, setup.status, errorCodeOf(string(setup.body)))
							proof.requireReaderSetup(t, route, before, browser, row, setup)
						}
					}
					written = at + 1
					answer := proof.write(t, route, caller, row.id, row.etag, "unreadable-rows-reader-"+route.label+"-"+caller.name)
					line := unreadableReaderLine{Route: route.name(), Version: route.version(), Caller: caller.name, Status: answer.status}
					if answer.status >= http.StatusBadRequest {
						line.Code = errorCodeOf(string(answer.body))
						if route.version() == "v1" {
							line.Body = unreadableNormalBody(answer.body, row.id)
						}
					}
					if answer.status >= http.StatusInternalServerError {
						t.Errorf("%s as the %s answered %d: %.512s", answer.request, caller.name, answer.status, answer.body)
					}
					t.Logf("%s, %s: %d %s", line.Route, caller.name, line.Status, line.Code)
					lines.Write(unreadableEncode(t, line))
					lines.WriteByte('\n')
				})
			}
		}
		unreadableWriteOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	runGroup("index", func(t *testing.T) {
		index := readOpenAPILive(t, client, http.MethodGet, server.process.url("/api/v1"), strings.TrimPrefix(e2eCanonical, "https://"), nil, "")
		index.require(t, http.StatusOK, "")
		unreadableWriteOut(t, unreadableIndexOutEnv, index.body)
	})

	retractions := [2]string{"v1-result-retract", "v2-result-retracted"}
	approveV1 := map[string]any{"selected": []string{"Approve"}, "expected_edited_at": nil}
	approveV2 := map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": nil}

	runGroup("result-rows", func(t *testing.T) {
		proof.requireFollowers(t, extra.open, http.StatusNotFound, browser, personal)
		for v, label := range retractions {
			route := unreadableRouteNamed(t, label)
			for _, caller := range []unreadableCaller{browser, personal, secretScoped, agent} {
				proof.pair(t, "rr-check", "a public result checked in "+unreadableSecret, route, caller,
					extra.checkSecret[v], "", route.bodyFor(t, caller), unreadableKeyAuto, true)
				proof.pair(t, "rr-retracted", "a result of "+unreadableSecret+" retracted already", route, caller,
					extra.retractedSecret[v], "", route.bodyFor(t, caller), unreadableKeyAuto, true)
			}
			for _, own := range []struct {
				caller unreadableCaller
				id     string
			}{{browser, extra.ownSecretBrowser[v]}, {personal, extra.ownSecretPersonal[v]}} {
				proof.pair(t, "rr-recorded", "a result of "+unreadableSecret+" checked in "+unreadablePublic, route, own.caller,
					own.id, "", route.bodyFor(t, own.caller), unreadableKeyAuto, true)
				proof.pair(t, "rr-recorded-retracted", "a result of "+unreadableSecret+" checked in "+unreadablePublic+" and retracted already",
					route, own.caller, extra.ownSecretRetracted[v], "", route.bodyFor(t, own.caller), unreadableKeyAuto, true)
			}
			proof.pair(t, "rr-own", "a result of "+unreadableSecret+" checked in "+unreadablePublic, route, checkScoped,
				extra.ownSecret[v], "", route.bodyFor(t, checkScoped), unreadableKeyAuto, true)
			proof.pair(t, "rr-own-public", "a public result checked in "+unreadableSecret, route, checkScoped,
				extra.checkSecret[v], "", route.bodyFor(t, checkScoped), unreadableKeyAuto, true)
			proof.pair(t, "rr-own-public-refused", "a public result checked in "+unreadableSecret+", with a body the decoder refuses",
				route, checkScoped, extra.checkSecret[v], "", route.refused, unreadableKeyAuto, true)
			for _, sent := range []struct{ tag, what, body string }{
				{"rr-scoped-recorded", "", route.bodyFor(t, secretScoped)},
				{"rr-scoped-recorded-refused", ", with a body the decoder refuses", route.refused},
			} {
				proof.pair(t, sent.tag, "a result of "+unreadableSecret+" checked in "+unreadablePublic+sent.what, route, secretScoped,
					extra.ownSecret[v], "", sent.body, unreadableKeyAuto, true)
				proof.pair(t, sent.tag+"-retracted", "a result of "+unreadableSecret+" checked in "+unreadablePublic+" and retracted already"+sent.what,
					route, secretScoped, extra.ownSecretRetracted[v], "", sent.body, unreadableKeyAuto, true)
			}
		}
	})

	runGroup("result-readers", func(t *testing.T) {
		unreadableGrant(t, server, unreadablePrivate)
		var lines bytes.Buffer
		retracted := [2]int{http.StatusCreated, http.StatusOK}
		type retraction struct {
			caller unreadableCaller
			id     string
			answer serviceDescReply
		}
		var made []retraction
		for at, row := range []struct {
			caller unreadableCaller
			what   string
			ids    [2]string
			status [2]int
			code   string
		}{
			{browser, "a public result checked in " + unreadablePrivate, extra.checkPrivate, retracted, ""},
			{personal, "a public result checked in " + unreadablePublic, extra.ownPublic, retracted, ""},
			{browser, "a public result checked in " + unreadablePublic + " the owner retracted already", extra.ownerRetracted,
				[2]int{http.StatusConflict, http.StatusConflict}, "RESULT_RETRACTED"},
			{personal, "a public result checked in " + unreadablePublic + " the owner retracted already", extra.ownerRetracted,
				[2]int{http.StatusConflict, http.StatusConflict}, "RESULT_RETRACTED"},
			{agent, "a public result checked in " + unreadablePublic + " another session recorded", extra.otherSession,
				[2]int{http.StatusForbidden, http.StatusForbidden}, "RETRACTION_FORBIDDEN"},
		} {
			for v, label := range retractions {
				route := unreadableRouteNamed(t, label)
				key := ""
				if route.version() == "v2" {
					key = "ur-result-reader-" + strconv.Itoa(at) + "-" + route.label + "-" + row.caller.name
				}
				answer := proof.writeKeyed(t, route, row.caller, row.ids[v], "", key, route.bodyFor(t, row.caller))
				if code := errorCodeOf(string(answer.body)); answer.status != row.status[v] || code != row.code {
					t.Errorf("%s as the %s on %s: %d %q, want %d %q: %.512s", route.name(), row.caller.name, row.what,
						answer.status, code, row.status[v], row.code, strings.TrimSpace(string(answer.body)))
				}
				if route.version() == "v2" && row.code == "" {
					made = append(made, retraction{row.caller, row.ids[v], answer})
				}
				lines.Write(unreadableLine(t, route.name()+" ("+row.what+")", route, row.caller, answer, row.ids[v]))
			}
		}
		route := unreadableRouteNamed(t, retractions[1])
		type retractedAnswer struct {
			ID        string          `json:"id"`
			Retracted json.RawMessage `json:"retracted"`
		}
		for _, first := range made {
			before := unreadableRetractions(t, server, first.id)
			again := proof.writeKeyed(t, route, first.caller, first.id, "", "ur-result-reader-again-"+first.caller.name,
				route.bodyFor(t, first.caller))
			if again.status != http.StatusOK {
				t.Errorf("%s as the %s, the same retraction of %s again: %d %.512s, want 200 and the result",
					route.name(), first.caller.name, first.id, again.status, strings.TrimSpace(string(again.body)))
				continue
			}
			was, is := openAPILiveJSON[retractedAnswer](t, first.answer), openAPILiveJSON[retractedAnswer](t, again)
			if is.ID != first.id || len(is.Retracted) == 0 || !bytes.Equal(is.Retracted, was.Retracted) {
				t.Errorf("%s as the %s, the same retraction of %s again answered result %s retracted %s, want the result with the retraction it answered first, %s",
					route.name(), first.caller.name, first.id, is.ID, is.Retracted, was.Retracted)
			}
			if after := unreadableRetractions(t, server, first.id); after != before {
				t.Errorf("%s as the %s, the same retraction of %s again wrote a retraction:\nbefore %s\nafter %s",
					route.name(), first.caller.name, first.id, before, after)
			}
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	runGroup("read-order", func(t *testing.T) {
		selected := 0
		t.Cleanup(func() {
			if selected == 0 {
				t.Error("read-order: no selected comparison executed")
			}
		})
		callers := []unreadableCaller{browser, personal}
		outerSight := unreadableOuterSightList(t, unreadableRoutes, browser, personal, agent, service, personBroker, approveOnly,
			scoped, delegated, restricted, restrictedElsewhere, secretScoped, checkScoped, ownerReader)
		t.Logf("the outer sight hold's route and caller list:\n%s", outerSight)
		unreadableWriteOut(t, unreadableOuterSightOutEnv, []byte(outerSight))
		proof.requireFollowers(t, extra.open, http.StatusNotFound, callers...)
		for _, c := range []struct {
			tag, what, label, id string
			body                 map[string]any
			also                 []unreadableCaller
		}{
			{"reply", "a reopen of a reply", "v1-comment-reopen", extra.reply, nil, nil},
			{"reply", "a reopen of a reply", "v2-comment-open", extra.reply, nil, nil},
			{"noop", "a comment state that changes nothing", "v2-comment-open", extra.open, nil, nil},
			{"accepted", "a suggestion accepted already", "v1-comment-accept", extra.accepted, nil, nil},
			{"accepted", "a suggestion accepted already", "v2-comment-accepted", extra.accepted, nil, nil},
			{"answered", "an ask answered", "v1-ask-answer", extra.answered, nil, nil},
			{"answered", "an ask answered", "v2-ask-answered", extra.answered, nil, nil},
			{"resolved", "an ask resolved", "v1-ask-resolve", extra.resolved, nil, nil},
			{"resolved", "an ask resolved", "v2-ask-resolved", extra.resolved, nil, nil},
			{"notopen", "an ask not open", "v1-ask-edit", extra.notOpen, nil, nil},
			{"notopen", "an ask not open", "v2-ask-edit", extra.notOpen, nil, nil},
			{"notopen", "an ask not open", "v1-ask-asked-of", extra.notOpen, nil, nil},
			{"notopen", "an ask not open", "v2-ask-asked-of", extra.notOpen, nil, nil},
			{"closed", "an ask on a closed issue", "v1-ask-answer", extra.closedAsk, nil, nil},
			{"closed", "an ask on a closed issue", "v2-ask-answered", extra.closedAsk, nil, nil},
			{"closed", "an ask on a closed issue", "v1-ask-decline", extra.closedAsk, nil, nil},
			{"closed", "an ask on a closed issue", "v2-ask-declined", extra.closedAsk, nil, nil},
			{"approval", "an approval request", "v1-ask-answer", extra.approval, approveV1, nil},
			{"approval", "an approval request", "v2-ask-answered", extra.approval, approveV2, nil},
			{"approval", "an approval request", "v1-ask-decline", extra.approval, nil, nil},
			{"approval", "an approval request", "v2-ask-declined", extra.approval, nil, nil},
			{"result", "a public result checked in " + unreadableSecret + " and retracted already", "v1-result-retract",
				extra.retractedPublic, nil, []unreadableCaller{agent}},
			{"result", "a public result checked in " + unreadableSecret + " and retracted already", "v2-result-retracted",
				extra.retractedPublic, nil, []unreadableCaller{agent}},
		} {
			t.Run("scenarios/"+c.tag+"/"+c.label, func(t *testing.T) {
				selected++
				if c.id == "" {
					t.Errorf("%s on %s: the owner did not make the row: %s", c.what, c.label, extra.unmade[c.tag])
					return
				}
				route := unreadableRouteNamed(t, c.label)
				if c.body != nil {
					route.body = c.body
				}
				for _, caller := range append(append([]unreadableCaller{}, callers...), c.also...) {
					proof.echoPair(t, c.tag, c.what, route, caller, c.id, "", route.bodyFor(t, caller), unreadableKeyKept, true)
				}
			})
		}
		t.Run("approve", func(t *testing.T) {
			selected++
			unreadableGrant(t, server, unreadablePrivate)
			for _, c := range []struct {
				label string
				body  map[string]any
			}{{"v1-ask-answer", approveV1}, {"v2-ask-answered", approveV2}} {
				if extra.privateApproval == "" {
					t.Errorf("the owner's private approval request was not made: %s", extra.unmade["private-approval"])
					break
				}
				route := unreadableRouteNamed(t, c.label)
				route.body = c.body
				proof.pair(t, "approve-keyed", "a private approval request its person reads, with an Idempotency-Key", route, approveOnly,
					extra.privateApproval, "", route.bodyFor(t, approveOnly), unreadableKeyAlways, true)
				proof.pair(t, "approve-unkeyed", "a private approval request its person reads, with no Idempotency-Key", route, approveOnly,
					extra.privateApproval, "", route.bodyFor(t, approveOnly), unreadableKeyNever, route.version() == "v1")
			}
		})
		t.Run("stale-body", func(t *testing.T) {
			selected++
			body := unreadableRouteNamed(t, "v2-comment-body")
			for _, caller := range callers {
				proof.echoPair(t, "stale", "a stale If-Match from the comment's author", body, caller,
					extra.authored, unreadableStaleTag, unreadableJSON(t, body.body), unreadableKeyAuto, true)
			}
		})
		t.Run("direct-message", func(t *testing.T) {
			selected++
			if extra.direct == "" {
				t.Fatalf("the owner's direct message to %s was not made: %s", unreadableOwnerSession, extra.unmade["direct"])
			}
			for _, label := range []string{"v1-message-edit", "v2-message-edit", "v1-message-delete", "v2-message-delete"} {
				route := unreadableRouteNamed(t, label)
				for _, caller := range callers {
					proof.echoPair(t, "direct", "a direct message the conversation rule does not admit", route, caller,
						extra.direct, "", route.bodyFor(t, caller), unreadableKeyAuto, true)
					if route.version() == "v1" {
						proof.echoPair(t, "direct-keyed", "a direct message the conversation rule does not admit, with an Idempotency-Key", route, caller,
							extra.direct, "", route.bodyFor(t, caller), unreadableKeyAlways, true)
					}
				}
			}
		})
		t.Run("kept-keys", func(t *testing.T) {
			keptSelected := 0
			t.Cleanup(func() {
				if keptSelected == 0 {
					t.Error("kept-keys: no selected comparison executed")
				}
			})
			probe := unreadableProbe(t, extra.keptPersonal)
			proof.requireFollowers(t, probe, http.StatusOK, browser)
			proof.requireFollowers(t, probe, http.StatusNotFound, personal)
			for index, route := range unreadableRoutes {
				if !route.keepsKeys() {
					continue
				}
				outer := unreadableOuterSight(t, route, personal)
				for _, kept := range []struct {
					by     string
					caller unreadableCaller
					rows   []unreadableRow
				}{{"personal", personal, extra.keptPersonal}, {"browser", browser, extra.keptBrowser}} {
					row, key := kept.rows[index], unreadableKeptKey(route, kept.by)
					missingKey := key + "-missing"
					same, other := unreadableKeptBodies(t, route, kept.caller, personal)
					for _, sent := range []struct{ name, what, body string }{
						{"same-body", "a repeat with the body the " + kept.by + " kept under its key while the project was public", same},
						{"other-body", "a repeat with another body than the " + kept.by + " kept under its key while the project was public", other},
					} {
						t.Run(route.label+"/"+kept.by+"/"+sent.name, func(t *testing.T) {
							selected++
							keptSelected++
							before := proof.unreadableKeyRows(t, missingKey, key)
							missing := proof.writeKeyed(t, route, personal, unreadableMissingID, row.etag, missingKey, sent.body)
							repeat := proof.writeKeyed(t, route, personal, row.id, row.etag, key, sent.body)
							switch {
							case outer:
								requireUnreadablePair(t, route, personal, sent.what, missing, repeat, row.id)
								proof.requireUnreadableOuterRefusal(t, route, personal, sent.what, missing, repeat, before, missingKey, key)
							case sent.body == same:
								requireUnreadablePair(t, route, personal, sent.what, missing, repeat, row.id)
							default:
								requireUnreadableReused(t, route, personal, sent.what, missing, repeat, row.id, missingKey, key)
							}
							requireUnreadableKeyHeaders(t, route, personal, sent.what, missing, repeat, missingKey, key)
							if !outer {
								requireUnreadableEchoes(t, route, personal, sent.what, missing, missingKey)
								requireUnreadableEchoes(t, route, personal, sent.what, repeat, key)
							}
						})
					}
				}
			}
			for _, refused := range unreadableRefusedBodies {
				t.Run("refused-body/"+refused.label, func(t *testing.T) {
					selected++
					keptSelected++
					index, route := unreadableRouteIndex(t, refused.label)
					route.body = refused.body
					row, key := extra.keptPersonal[index], unreadableRefusedKey(route)
					body := route.bodyFor(t, personal)
					what := "a repeat of a body its worker refuses before it reads the row, kept while the project was public"
					outer := unreadableOuterSight(t, route, personal)
					before := proof.unreadableKeyRows(t, key+"-missing", key)
					missing := proof.writeKeyed(t, route, personal, unreadableMissingID, row.etag, key+"-missing", body)
					repeat := proof.writeKeyed(t, route, personal, row.id, row.etag, key, body)
					if outer {
						requireUnreadableMissing(t, route, personal, what, missing)
						proof.requireUnreadableOuterRefusal(t, route, personal, what, missing, repeat, before, key+"-missing", key)
					} else {
						for _, answer := range []serviceDescReply{missing, repeat} {
							if answer.status != http.StatusBadRequest || answer.header.Get("Idempotency-Replayed") == "" {
								t.Errorf("%s with %s: %s answered %d, Idempotency-Replayed %q, want the kept 400 replayed: %.512s",
									route.name(), what, answer.request, answer.status, answer.header.Get("Idempotency-Replayed"), strings.TrimSpace(string(answer.body)))
							}
						}
					}
					requireUnreadableSame(t, route, personal, what, missing, repeat, row.id)
					requireUnreadableKeyHeaders(t, route, personal, what, missing, repeat, key+"-missing", key)
				})
			}
			for _, c := range []struct {
				label, what, id string
				status          int
				code            string
			}{
				{"v1-result-retract", "a result of " + unreadableKept + " retracted already", extra.keptRetracted, http.StatusConflict, "RESULT_RETRACTED"},
				{"v1-comment-reopen", "a reopen of a reply of " + unreadableKept, extra.keptReply, http.StatusBadRequest, ""},
			} {
				t.Run("after-check/"+c.label, func(t *testing.T) {
					selected++
					keptSelected++
					route := unreadableRouteNamed(t, c.label)
					key := "ur-after-check-" + c.label
					body := route.bodyFor(t, browser)
					first := proof.writeKeyed(t, route, browser, c.id, "", key, body)
					if code := errorCodeOf(string(first.body)); first.status != c.status || (c.code != "" && code != c.code) {
						t.Errorf("%s by the browser on %s: %d %q, want %d %q after the read check: %.512s",
							route.name(), c.what, first.status, code, c.status, c.code, strings.TrimSpace(string(first.body)))
						return
					}
					proof.writeKeyed(t, route, browser, unreadableMissingID, "", key+"-missing", body)
					what := "a repeat under the browser's key of " + c.what + ", which it was refused after the read check"
					before := proof.unreadableKeyRows(t, key+"-missing", key)
					missing := proof.writeKeyed(t, route, personal, unreadableMissingID, "", key+"-missing", body)
					repeat := proof.writeKeyed(t, route, personal, c.id, "", key, body)
					requireUnreadablePair(t, route, personal, what, missing, repeat, c.id)
					requireUnreadableKeyHeaders(t, route, personal, what, missing, repeat, key+"-missing", key)
					if unreadableOuterSight(t, route, personal) {
						proof.requireUnreadableOuterRefusal(t, route, personal, what, missing, repeat, before, key+"-missing", key)
					} else {
						requireUnreadableEchoes(t, route, personal, what, missing, key+"-missing")
						requireUnreadableEchoes(t, route, personal, what, repeat, key)
					}
				})
			}
		})
	})

	runGroup("read-order-every-route", func(t *testing.T) {
		callers := []unreadableCaller{browser, personal}
		proof.requireFollowers(t, extra.open, http.StatusNotFound, callers...)
		var askRoutes, commentRoutes []unreadableRoute
		for _, route := range unreadableRoutes {
			switch route.seed {
			case unreadableAsk:
				askRoutes = append(askRoutes, route)
			case unreadableComment, unreadableSuggestion, unreadableResolved:
				commentRoutes = append(commentRoutes, route)
			}
		}
		approve := map[string]map[string]any{"v1-ask-answer": approveV1, "v2-ask-answered": approveV2}
		pairs, held := 0, 0
		t.Cleanup(func() {
			if pairs == 0 {
				t.Error("read-order-every-route: no selected comparison executed")
			}
		})
		for _, row := range []struct {
			tag, what, id string
			routes        []unreadableRoute
		}{
			{"answered", "an ask answered", extra.answered, askRoutes},
			{"resolved", "an ask resolved", extra.resolved, askRoutes},
			{"notopen", "an ask not open", extra.notOpen, askRoutes},
			{"closed", "an ask on a closed issue", extra.closedAsk, askRoutes},
			{"approval", "an approval request", extra.approval, askRoutes},
			{"reply", "a reply", extra.reply, commentRoutes},
			{"open", "an open comment", extra.open, commentRoutes},
			{"accepted", "a suggestion accepted already", extra.accepted, commentRoutes},
			{"settled", "a comment resolved already", extra.settled, commentRoutes},
		} {
			if row.id == "" {
				t.Errorf("every-route: the owner did not make %s: %s", row.what, extra.unmade[row.tag])
				continue
			}
			for _, route := range row.routes {
				if body, approves := approve[route.label]; approves && row.tag == "approval" {
					route.body = body
				}
				etag := ""
				if route.ifMatch {
					etag = unreadableStaleTag
				}
				for _, caller := range callers {
					t.Run(row.tag+"-"+route.label+"-"+caller.name, func(t *testing.T) {
						missing, unseen, outer := proof.echoPair(t, "every-"+row.tag, row.what, route, caller, row.id, etag,
							route.bodyFor(t, caller), unreadableKeyKept, true)
						pairs++
						if outer {
							held++
						}
						t.Logf("every-route: %s, %s, %s: missing id %d %s; unreadable row %d %s; on the outer sight list: %t",
							route.name(), row.what, caller.name, missing.status, errorCodeOf(string(missing.body)),
							unseen.status, errorCodeOf(string(unseen.body)), outer)
					})
				}
			}
		}
		t.Logf("every-route: %d pairs sent, %d of them on the outer sight list", pairs, held)
	})

	runGroup("kept-readers", func(t *testing.T) {
		selected := 0
		t.Cleanup(func() {
			if selected == 0 {
				t.Error("kept-readers: no selected comparison executed")
			}
		})
		var lines bytes.Buffer
		for index, route := range unreadableRoutes {
			if !route.keepsKeys() {
				continue
			}
			for _, kept := range []struct {
				by     string
				caller unreadableCaller
				rows   []unreadableRow
			}{{"personal", personal, extra.keptPersonal}, {"browser", browser, extra.keptBrowser}} {
				missingKey := unreadableKeptKey(route, kept.by) + "-missing"
				same, other := unreadableKeptBodies(t, route, kept.caller, personal)
				for _, sent := range []struct{ name, what, body string }{
					{"same-body", "the body the " + kept.by + " kept", same},
					{"other-body", "another body than the " + kept.by + " kept", other},
				} {
					t.Run(route.label+"/"+kept.by+"/"+sent.name, func(t *testing.T) {
						selected++
						answer := proof.writeKeyed(t, route, personal, unreadableMissingID, kept.rows[index].etag, missingKey, sent.body)
						lines.Write(unreadableLine(t, route.name()+" (a repeat for an id no row holds under its kept key, with "+sent.what+")",
							route, personal, answer, unreadableMissingID))
					})
				}
			}
		}
		for _, refused := range unreadableRefusedBodies {
			t.Run("refused-body/"+refused.label, func(t *testing.T) {
				selected++
				index, route := unreadableRouteIndex(t, refused.label)
				route.body = refused.body
				answer := proof.writeKeyed(t, route, personal, unreadableMissingID, extra.keptPersonal[index].etag,
					unreadableRefusedKey(route)+"-missing", route.bodyFor(t, personal))
				lines.Write(unreadableLine(t, route.name()+" (a repeat for an id no row holds under its kept key, with a body its worker refuses)",
					route, personal, answer, unreadableMissingID))
			})
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	runGroup("merge-base-keys", func(t *testing.T) {
		selected, routesSelected, made := 0, 0, 0
		t.Cleanup(func() {
			if selected == 0 {
				t.Error("merge-base-keys: no selected case executed")
			}
		})
		for index, route := range unreadableRoutes {
			if !route.keepsKeys() {
				continue
			}
			t.Run(route.label+"/browser/same-body", func(t *testing.T) {
				selected++
				routesSelected++
				status := extra.keptBrowserStatus[index]
				if route.label == "v1-ask-retract" && status != http.StatusOK {
					t.Errorf("%s: the browser's initial keyed write answered %d, want 200: seedIssue creates an ordinary open ask while %s is public, which a nonauthor may retract",
						route.label, status, unreadableKept)
				}
				if status < http.StatusOK || status >= http.StatusMultipleChoices {
					t.Logf("%s: no old-form success repeat executed: seedLater recorded HTTP %d for the browser's initial keyed write while %s was public; this case requires an initial 2xx reply",
						route.label, status, unreadableKept)
					return
				}
				made++
				row, key := extra.keptBrowser[index], unreadableKeptKey(route, "browser")
				outer := unreadableOuterSight(t, route, personal)
				if outer {
					unreadableMergeBaseForm(t, server, key)
				} else {
					unreadableMergeBaseForm(t, server, key, key+"-missing")
				}
				body := route.bodyFor(t, browser)
				what := "a repeat under the browser's key, kept " + strconv.Itoa(status) + " in the merge base's form"
				before := proof.unreadableKeyRows(t, key+"-missing", key)
				missing := proof.writeKeyed(t, route, personal, unreadableMissingID, row.etag, key+"-missing", body)
				repeat := proof.writeKeyed(t, route, personal, row.id, row.etag, key, body)
				requireUnreadablePair(t, route, personal, what, missing, repeat, row.id)
				requireUnreadableKeyHeaders(t, route, personal, what, missing, repeat, key+"-missing", key)
				if outer {
					proof.requireUnreadableOuterRefusal(t, route, personal, what, missing, repeat, before, key+"-missing", key)
				} else {
					requireUnreadableEchoes(t, route, personal, what, missing, key+"-missing")
					requireUnreadableEchoes(t, route, personal, what, repeat, key)
				}
			})
		}
		if routesSelected > 0 && made == 0 {
			t.Errorf("no request of the browser's under a key answered a success while %s was public: %v", unreadableKept, extra.keptBrowserStatus)
		}
		for _, refused := range unreadableRefusedBodies {
			t.Run("refused-body/"+refused.label, func(t *testing.T) {
				selected++
				index, route := unreadableRouteIndex(t, refused.label)
				route.body = refused.body
				key := unreadableRefusedKey(route) + "-missing"
				what := "a repeat for an id no row holds under a key kept 400 for a body its worker refuses, in the merge base's form"
				outer := unreadableOuterSight(t, route, personal)
				if !outer {
					unreadableMergeBaseForm(t, server, key)
				}
				before := proof.unreadableKeyRows(t, key)
				answer := proof.writeKeyed(t, route, personal, unreadableMissingID, extra.keptPersonal[index].etag, key, route.bodyFor(t, personal))
				requireUnreadableMissing(t, route, personal, what, answer)
				if outer {
					proof.requireUnreadableOuterRefusal(t, route, personal, what, answer, answer, before, key)
				}
			})
		}
	})

	runGroup("short-ids", func(t *testing.T) {
		for _, kind := range shorts {
			if kind.unmade != "" {
				t.Errorf("the %s rows of the short ids were not made: %s", kind.kind, kind.unmade)
				continue
			}
			both, hiddenOnly, none := unreadableShortIDs(t, kind.hidden, kind.readable)
			for _, label := range kind.labels {
				route := unreadableRouteNamed(t, label)
				for _, caller := range []unreadableCaller{browser, personal} {
					body := route.bodyFor(t, caller)
					send := func(id, which string) serviceDescReply {
						key := ""
						if route.version() == "v2" {
							key = "ur-short-" + kind.kind + "-" + route.label + "-" + caller.name + "-" + which
						}
						return proof.writeKeyed(t, route, caller, id, "", key, body)
					}
					whole, short := send(kind.readable, "whole"), send(both, "both")
					onlyHidden, nowhere := send(hiddenOnly, "hidden"), send(none, "none")
					status, code := route.missingAnswer(caller)
					trimmed := func(answer serviceDescReply) string { return strings.TrimSpace(string(answer.body)) }
					if short.status != whole.status || trimmed(short) != trimmed(whole) {
						t.Errorf("%s as the %s, by the short id %s that the readable %s %s and the hidden %s share: %d %.512s; by the readable %s's whole id: %d %.512s; want one answer",
							route.name(), caller.name, both, kind.kind, kind.readable, kind.hidden, short.status, trimmed(short), kind.kind, whole.status, trimmed(whole))
					}
					if short.status == status && errorCodeOf(string(short.body)) == code {
						t.Errorf("%s as the %s, by the short id %s that the readable %s %s carries: %d %s, the answer for an id no row holds",
							route.name(), caller.name, both, kind.kind, kind.readable, short.status, code)
					}
					if got := errorCodeOf(string(nowhere.body)); nowhere.status != status || got != code {
						t.Errorf("%s as the %s, by the short id %s that no row carries: %d %q, want %d %q: %.512s",
							route.name(), caller.name, none, nowhere.status, got, status, code, trimmed(nowhere))
					}
					if want := strings.ReplaceAll(trimmed(nowhere), none, hiddenOnly); onlyHidden.status != nowhere.status || trimmed(onlyHidden) != want {
						t.Errorf("%s as the %s, by the short id %s that only the hidden %s %s carries: %d %.512s; by the short id %s that no row carries: %d %.512s; want one answer",
							route.name(), caller.name, hiddenOnly, kind.kind, kind.hidden, onlyHidden.status, trimmed(onlyHidden), none, nowhere.status, trimmed(nowhere))
					}
					for _, answer := range []serviceDescReply{short, onlyHidden} {
						if strings.Contains(strings.ToLower(string(answer.body)), strings.ToLower(kind.hidden)) {
							t.Errorf("%s as the %s: %s names the hidden %s's id %s: %.512s", route.name(), caller.name, answer.request, kind.kind, kind.hidden, trimmed(answer))
						}
					}
				}
			}
		}
		t.Run("approve-only", func(t *testing.T) {
			unreadableGrant(t, server, unreadablePrivate)
			if unmade := extra.unmade["short-approval"]; unmade != "" {
				t.Fatalf("the approval requests whose ids share their first eight hex digits were not made: %s", unmade)
			}
			public, private := extra.shortPublicApproval, extra.shortPrivateApproval
			both, privateOnly, none := unreadableShortIDs(t, private, public)
			trimmed := func(answer serviceDescReply) string { return strings.TrimSpace(string(answer.body)) }
			if read := proof.send(t, browser, http.MethodGet, "/api/v1/asks/"+both, nil, ""); read.status != http.StatusConflict || errorCodeOf(string(read.body)) != "ID_AMBIGUOUS" {
				t.Fatalf("the browser, whose person reads the private approval request %s and the public %s, by the short id %s they share: %s answered %d %.512s, want 409 ID_AMBIGUOUS",
					private, public, both, read.request, read.status, trimmed(read))
			}
			route := unreadableRouteNamed(t, "v1-ask-answer")
			route.body = approveV1
			body := route.bodyFor(t, approveOnly)
			onlyPrivate := proof.writeKeyed(t, route, approveOnly, privateOnly, "", "", body)
			nowhere := proof.writeKeyed(t, route, approveOnly, none, "", "", body)
			if want := strings.ReplaceAll(trimmed(nowhere), none, privateOnly); onlyPrivate.status != nowhere.status || trimmed(onlyPrivate) != want {
				t.Errorf("%s as the %s, by the short id %s that only the private approval request %s carries: %d %.512s; by the short id %s that no row carries: %d %.512s; want one answer",
					route.name(), approveOnly.name, privateOnly, private, onlyPrivate.status, trimmed(onlyPrivate), none, nowhere.status, trimmed(nowhere))
			}
			if strings.Contains(strings.ToLower(trimmed(onlyPrivate)), private) {
				t.Errorf("%s as the %s: %s names the private approval request's id %s: %.512s", route.name(), approveOnly.name, onlyPrivate.request, private, trimmed(onlyPrivate))
			}
			short := proof.writeKeyed(t, route, approveOnly, both, "", "", body)
			var answered struct {
				ID string `json:"id"`
			}
			if short.status != http.StatusOK || json.Unmarshal(short.body, &answered) != nil || answered.ID != public {
				t.Errorf("%s as the %s, by the short id %s that the private approval request %s and the public %s share: %s answered %d %.512s, want 200 answering %s",
					route.name(), approveOnly.name, both, private, public, short.request, short.status, trimmed(short), public)
			}
		})
	})

	runGroup("short-readers", func(t *testing.T) {
		var lines bytes.Buffer
		for _, kind := range shorts {
			if kind.kind != "message" {
				continue
			}
			if kind.unmade != "" {
				t.Fatalf("the message rows of the short ids were not made: %s", kind.unmade)
			}
			both, hiddenOnly, _ := unreadableShortIDs(t, kind.hidden, kind.readable)
			for _, short := range []struct{ id, what string }{
				{both, "a short id the owner's direct message shares with a public issue's message"},
				{hiddenOnly, "a short id only the owner's direct message carries"},
			} {
				for _, caller := range []unreadableCaller{browser, personal} {
					answer := proof.send(t, caller, http.MethodGet, "/api/v1/messages/"+short.id, nil, "")
					line := unreadableReaderLine{Route: "GET /api/v1/messages/{id} (" + short.what + ")", Version: "v1", Caller: caller.name,
						Status: answer.status, Code: errorCodeOf(string(answer.body)), Body: unreadableShortBody(answer.body, short.id)}
					if answer.status < http.StatusBadRequest {
						line.Code = ""
					}
					t.Logf("%s, %s: %d %s", line.Route, caller.name, line.Status, line.Code)
					lines.Write(append(unreadableEncode(t, line), '\n'))
				}
			}
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	runGroup("hidden-reader", func(t *testing.T) {
		selected := 0
		t.Cleanup(func() {
			if selected == 0 {
				t.Error("hidden-reader: no selected comparison executed")
			}
		})
		unreadableGrant(t, server, unreadablePrivate)
		probe := unreadableProbe(t, hidden)
		proof.requireFollowers(t, probe, http.StatusOK, browser)
		callers := []unreadableCaller{personal, personBroker}
		proof.requireFollowers(t, probe, http.StatusNotFound, callers...)
		for index, route := range unreadableRoutes {
			for _, caller := range callers {
				t.Run(route.label+"/"+caller.name, func(t *testing.T) {
					selected++
					row := hidden[index]
					proof.pair(t, "hr", "a row of a project the caller's person reads", route, caller,
						row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, true)
				})
			}
		}
		t.Run("restricted", func(t *testing.T) {
			server.exec(t, e2ePerson+" made a restricted member", `update people set member_kind = 'restricted' where email = $1`, e2ePerson)
			defer server.exec(t, e2ePerson+" made a full member again", `update people set member_kind = 'full' where email = $1`, e2ePerson)
			callers := []unreadableCaller{browser, personal}
			proof.requireFollowers(t, unreadableProbe(t, public), http.StatusNotFound, callers...)
			for index, route := range unreadableRoutes {
				for _, caller := range callers {
					t.Run(route.label+"/"+caller.name, func(t *testing.T) {
						selected++
						row := public[index]
						proof.pair(t, "hr-restricted", "a row of a public project whose access list does not name the member", route, caller,
							row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, true)
					})
				}
			}
		})
	})

	runGroup("approve-readers", func(t *testing.T) {
		unreadableGrant(t, server, unreadablePrivate)
		var lines bytes.Buffer
		for at, c := range []struct {
			label, what string
			body        map[string]any
			keyed       bool
		}{
			{"v1-ask-answer", "an approval request, with an Idempotency-Key", approveV1, true},
			{"v1-ask-answer", "an approval request, with no Idempotency-Key", approveV1, false},
			{"v2-ask-answered", "an approval request, with an Idempotency-Key", approveV2, true},
			{"v2-ask-answered", "an approval request, with no Idempotency-Key", approveV2, false},
		} {
			id := extra.approvals[at]
			if id == "" {
				t.Errorf("%s on %s: the owner's approval request was not made: %s", c.what, c.label, extra.approvalAnswers[at])
				continue
			}
			proof.send(t, browser, http.MethodGet, "/api/v1/asks/"+id, nil, "").require(t, http.StatusOK, "")
			route := unreadableRouteNamed(t, c.label)
			route.body = c.body
			key := func(which string) string {
				if !c.keyed {
					return ""
				}
				return "ur-approve-reader-" + route.label + "-" + which
			}
			body := route.bodyFor(t, approveOnly)
			missing := proof.writeKeyed(t, route, approveOnly, unreadableMissingID, "", key("missing"), body)
			unseen := proof.writeKeyed(t, route, approveOnly, id, "", key("row"), body)
			requireUnreadableSame(t, route, approveOnly, c.what, missing, unseen, id)
			requireUnreadableMissing(t, route, approveOnly, c.what, missing)
			requireUnreadableKeyHeaders(t, route, approveOnly, c.what, missing, unseen, key("missing"), key("row"))
			lines.Write(unreadableLine(t, route.name()+" ("+c.what+")", route, approveOnly, unseen, id))
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})
}
