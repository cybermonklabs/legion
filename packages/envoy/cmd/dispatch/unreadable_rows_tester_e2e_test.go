//go:build e2e

package main

// The live proof that a caller who may not read a row's project learns nothing of the row from a
// write route whose worker a /api/v2 route shares, on the real envoy-dispatch the e2e rig starts
// (served_addresses_e2e_test.go): a person signs in through dev-oidc-issuer, and the rig's stub
// broker answers the broker tokens.
//
// Three people take part. e2ePerson, the one person the issuer signs in, is the person of the four
// callers held to the rule on project unreadablePrivate: the browser sign-in, a personal token it
// mints, a broker token that names that project (its scope gate lets a row of that project
// through, since the token lists it), and the broker's delegation of that project to its Legion
// daemon's session. unreadableRestricted, a restricted member, is the person of a fifth caller, a
// broker token that names the public project unreadablePublic: a restricted member reads a public
// project only where its access list names them, and none names them. unreadableOwner owns both
// projects through broker tokens alone, and writes every row through the routes while both are
// still public. No route makes a project private, lists a person on it or sets a person's member
// kind, and no route signs in a person the issuer does not, so these rows are written in SQL: the
// owner's people row (a project's default assignee must have signed in), the restricted member's,
// the switch to private, the access list's rows naming e2ePerson, and the rows and keys an older
// build left, which no route writes (seedShort, unreadableMergeBaseForm).
//
// A token that names the project is held at the project gate, before the body decoder and the
// authority gates, so "hidden" also sends it a body the decoder refuses: the gate answers it for
// a row it may not read as for an id no row holds, whatever the body. "hidden" also sends the
// restricted member's token that names unreadableSecret to the public project's rows, and
// "agent-credentials" sends the shared agent token and a service-account token of the bare issuer
// to the private rows of the comment, message and ask routes.
//
// Each route gets rows of its own, on issues of their own, so no answer depends on what another
// route or another subtest wrote: the hidden issue's rows and the public hidden issue's rows for
// "hidden" (and, once e2ePerson reads the private project, for "hidden-reader"), the reader issue's
// for "reader", and for the later subtests rows of their own (unreadableLater, seedShort). A server
// built at a base that leaks may write a hidden row, and the readers' rows are untouched by it. A
// base run takes
// `-run '^TestUnreadableRowsLiveTester$/^(reader|index|result-readers|kept-readers|short-readers|approve-readers)$'`,
// which seeds the same rows, sends the same requests under the same keys while the projects are
// public, and sends no hidden pair at all.
//
// "reader" writes each reader's answer to the file UNREADABLE_ROWS_READER_OUT names, and
// "result-readers", "kept-readers", "short-readers" and "approve-readers" add theirs after it;
// "index" writes GET /api/v1's body to the file UNREADABLE_ROWS_INDEX_OUT names, so a run at the
// head and a run at the base are compared outside the test.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	unreadableReaderOutEnv = "UNREADABLE_ROWS_READER_OUT"
	unreadableIndexOutEnv  = "UNREADABLE_ROWS_INDEX_OUT"

	unreadablePrivate = "URPRIV"
	// unreadablePublic holds the child issue whose results are recorded against a check of a
	// private issue: a retraction is appended to the check's issue too.
	unreadablePublic        = "URPUB"
	unreadableOwner         = "unreadable-owner@example.test"
	unreadableOwnerSession  = "unreadable-rows-owner-session"
	unreadableScopedSession = "unreadable-rows-scoped-session"
	// unreadableDelegatedSession is the session the delegation is for: its subject.
	unreadableDelegatedSession = "unreadable-rows-delegated-session"
	// unreadableRestricted is a restricted member (people.member_kind) whom no access list names.
	unreadableRestricted        = "unreadable-restricted@example.test"
	unreadableRestrictedSession = "unreadable-rows-restricted-session"
	// unreadableSecret is a private project no caller of e2ePerson's ever reads, the reader's grant
	// included: the project of the result and read-order rows a browser and a personal token are
	// held to. unreadableKept is a private project whose access list names e2ePerson from before it
	// turns private, the project of the keys e2ePerson's credentials keep.
	unreadableSecret = "URSEC"
	unreadableKept   = "URKEEP"
	// The sessions of the broker tokens the later subtests add.
	unreadableSecretScopedSession = "unreadable-rows-secret-scoped-session"
	unreadableCheckScopedSession  = "unreadable-rows-check-scoped-session"
	unreadablePersonSession       = "unreadable-rows-person-session"
	unreadableApproveSession      = "unreadable-rows-approve-session"
	// unreadableElsewhereSession is the session of the restricted member's token that names
	// unreadableSecret, a project other than the public one whose rows it is sent to.
	unreadableElsewhereSession = "unreadable-rows-restricted-elsewhere-session"
	// unreadableOtherSession is the session a repeat's body names where the kept body named
	// e2eSession: the same request with a different body.
	unreadableOtherSession = "unreadable-rows-other-session"
	// The service-account token of the bare issuer: its subject and the audience the server takes.
	unreadableServiceSubject  = "system:serviceaccount:unreadable-rows:writer"
	unreadableServiceAudience = "dispatch-unreadable-rows-e2e"
	// unreadableAskBlock is a body holding an ask block, which an edit's body rules refuse 400
	// DECISION_BLOCK_IN_BODY before the row is read (blockBoundError).
	unreadableAskBlock = ":::ask{urgency=\"med\"}\nShip it?\n:::\n"
	// unreadableStaleTag is an ETag no comment body answers: a stale If-Match.
	unreadableStaleTag = `"0-unreadable-rows-stale"`
	// unreadableMissingID is a full id no row holds: every row's id is gen_random_uuid's.
	unreadableMissingID = "0195d1a0-7640-4000-8000-0000000000aa"
	// unreadableNoState is a body naming a state no /api/v2 state route declares an arm for.
	unreadableNoState = `{"state":"unreadable-rows-no-such-state"}`

	// The refusals of a token naming a project for an id no row holds: the project gate's
	// (outsideProjectScopeError, unreadableScopeRefusal), and the delegation's, by the project gate
	// on a route the delegation admits and by the limited-token gate on every other
	// (delegationRefusal).
	unreadableDelegationPrefix  = "this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; "
	unreadableDelegationOutside = unreadableDelegationPrefix + "this write does not resolve within the delegated project"
	unreadableDelegationRoute   = unreadableDelegationPrefix + "this route is not a session read or a permitted text answer operation"

	unreadableCheck        = "c-unreadable-rows"
	unreadableCommit       = "7640764076407640764076407640764076407640"
	unreadableSpec         = "The proof names amber, birch, cedar and dune.\n"
	unreadableVerification = ":::check{#" + unreadableCheck + " run=\"Send each write to a row its caller may not read.\"}\n" +
		"Each write answers as for a row that does not exist.\n:::\n"
)

// unreadableCaller is one credential the proof sends as.
type unreadableCaller struct {
	name    string
	headers func(t *testing.T, method, path string) http.Header
	// namesActor is a credential that proves no session: the personal token.
	namesActor bool
	// scoped is a broker token that names a project.
	scoped bool
	// delegated is the broker's delegation of a project, which reads that project's visibility as a
	// named token does and writes only what the delegation policy admits.
	delegated bool
	// approveOnly is a broker token whose one scope is approve, which the limited-token gate
	// holds to the routes an approve-only token may call.
	approveOnly bool
	// project is the one project a broker token names, which the project gate's refusal names.
	project string
}

// unreadableRow is a route's row on one issue, and for the body PUT the ETag of the body its
// owner read.
type unreadableRow struct{ id, etag string }

// unreadableReaderLine is one answer to a reader, as the reader file holds it. A /api/v1 refusal
// carries its body with each id and time made a placeholder (unreadableNormalBody).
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
	// owner is the owner's broker token scoped to its person, which writes every row while the
	// project is public.
	owner unreadableCaller
}

// TestUnreadableRowsLiveTester holds each write route whose worker a /api/v2 route shares, on both
// versions, to one answer for an id no row holds and for a row of a project its caller may not
// read, for a browser sign-in, a personal token, a token naming that project and the delegation of
// that project, the last two with a body the decoder refuses as well, and for the agent
// credentials of no person; then the results' rows, the rows each of whose rules reads the stored
// row, with their key headers, the kept keys and the keys in the merge base's form, short ids, and
// the credentials that read less than their person. It records each answer to a caller who may
// read the row, the repeats for an id no row holds under kept keys, GET /api/v1/messages/{id} by
// short ids, and GET /api/v1's body. A missing input fails the proof rather than skipping a subtest.
func TestUnreadableRowsLiveTester(t *testing.T) {
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, e2eDispatchBinEnv)
	t.Setenv(e2eIssuerBinEnv, openAPILiveBinary(t, e2eIssuerBinEnv))
	t.Setenv(e2eDispatchBinEnv, head)
	dispatchSlots.reserve(t, 1)
	rig := newE2ERig(t)
	// The server takes service-account tokens of the bare issuer, as the capability proof's does,
	// and lists no project repository reader (DISPATCH_PROJECT_REPOSITORY_READERS), so such a token
	// writes as any other credential of no project does.
	settings := rig.settings(rig.atCanonical)
	settings["DISPATCH_OIDC_ISSUER"] = rig.issuer
	settings["DISPATCH_OIDC_AUDIENCE"] = unreadableServiceAudience
	server := rig.start(t, head, settings)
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
		answer.Active, answer.ExpiresAt = true, expires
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
	// The owner's named token, the one of the owner's credentials that reads the project once it
	// is private: an agent credential reads a private project only where its list names it
	// (access.CredentialCovers). It proves the session the rows were written as.
	ownerReader := broker("owner-named", "unreadable-rows-owner-named", ciphertoken.Introspection{Session: unreadableOwnerSession,
		Person: unreadableOwner, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{unreadablePrivate}, Scope: "dispatch.write"})
	scoped := broker("project-scoped", "unreadable-rows-project-scoped", ciphertoken.Introspection{Session: unreadableScopedSession,
		Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{unreadablePrivate}, Scope: "dispatch.write"})
	// The broker's registered-session delegation, as capabilityLiveDelegated mints it at the head:
	// its subject is the session it proves, and its act is the Legion daemon of the one project it
	// names. Its person is e2ePerson, who may not read that project.
	delegated := broker("delegated", "unreadable-rows-delegated", ciphertoken.Introspection{Subject: unreadableDelegatedSession,
		Session: unreadableDelegatedSession, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopeDelegated,
		Projects: []string{unreadablePrivate}, Act: &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + unreadablePrivate}})
	// A restricted member's token naming the public project: the scope gate lets a row of that
	// project through, and the member reads none of it, since its access list does not name them.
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
	// The later subtests' callers. Each broker token's person is e2ePerson: a token naming the
	// secret project, one naming the public project (the check's project of a result whose own
	// issue is secret), one scoped to its person and naming no project, and an approve-only token
	// (the broker's person approve, as openAPILiveCredentials mints it). The shared agent token
	// every test process takes names its session in the body, as a personal token does.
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
	// A service-account token of the bare issuer, which names no person and no project, and names
	// its session in the body as the shared agent token does.
	service := unreadableCaller{name: "service-token", namesActor: true, headers: func(*testing.T, string, string) http.Header {
		return http.Header{"Authorization": {"Bearer " + serviceToken}}
	}}
	// The restricted member's token naming unreadableSecret, a project other than the public one
	// whose rows it is sent to: the scope gate lets a public project's row through for any named
	// token, and the member reads none of the public project.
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
	// The public project's own rows, which only the restricted member's caller is sent to. Their
	// results are recorded on a child in the same project, so the retraction's second project is
	// the public one too.
	publicIssue, public := proof.seedIssue(t, unreadablePublic, unreadablePublic, "Rows a restricted member of the proof does not read")
	// The later subtests' rows, made while every project is public, and the keys e2ePerson's
	// credentials use then: the access list of unreadableKept names e2ePerson before any of it.
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadableSecret, "name": "Rows no caller of e2ePerson's reads"})
	proof.create(t, "/api/v1/projects", map[string]any{"key": unreadableKept, "name": "Rows whose keys e2ePerson keeps"})
	server.exec(t, "the access list's row of "+unreadableKept+" naming "+e2ePerson,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
		unreadableKept, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
	extra := proof.seedLater(t, browser, personal)
	shorts := proof.seedShort(t, publicIssue, extra.direct)
	// The switch also names the project's owner, who with its list is all that reads a private
	// project (accessrule.PersonSeesProjectSQL).
	server.exec(t, "project "+unreadablePrivate+"'s switch to private",
		`update projects set visibility = 'private', owner = $2 where key = $1`, unreadablePrivate, unreadableOwner)
	server.exec(t, "projects "+unreadableSecret+" and "+unreadableKept+" switched to private",
		`update projects set visibility = 'private', owner = $2 where key = any($1)`, []string{unreadableSecret, unreadableKept}, unreadableOwner)

	t.Run("hidden", func(t *testing.T) {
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
				for _, group := range groups {
					row := group.rows[index]
					for _, caller := range group.callers {
						key := "unreadable-rows-hidden-" + route.label + "-" + caller.name
						missing := proof.write(t, route, caller, unreadableMissingID, row.etag, key+"-missing")
						unseen := proof.write(t, route, caller, row.id, row.etag, key+"-row")
						requireUnreadablePair(t, route, caller, "a valid body", missing, unseen, row.id)
						if !caller.scoped && !caller.delegated {
							continue
						}
						// The project gate answers a token naming the project before the body is read.
						missing = proof.writeBody(t, route, caller, unreadableMissingID, row.etag, key+"-refused-missing", route.refused)
						unseen = proof.writeBody(t, route, caller, row.id, row.etag, key+"-refused-row", route.refused)
						requireUnreadablePair(t, route, caller, "a body its decoder refuses", missing, unseen, row.id)
					}
				}
			})
		}
	})

	// The shared agent token and a service-account token of the bare issuer, which name no person
	// and list no project, on the comment, message and ask routes: access's read of each admits no
	// row of the private project. On a route that holds a credential with no person scope to that
	// scope before any row is read (needsPerson), the pair alone is held.
	t.Run("agent-credentials", func(t *testing.T) {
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
				row := hidden[index]
				for _, caller := range callers {
					proof.pair(t, "agent", "a row access's read of the credential does not admit", route, caller,
						row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, !route.needsPerson())
				}
			})
		}
	})

	t.Run("reader", func(t *testing.T) {
		server.exec(t, "the access list's row naming "+e2ePerson,
			`insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', $2, $3::jsonb)`,
			unreadablePrivate, e2ePerson, `{"kind":"user","id":"`+unreadableOwner+`"}`)
		// A personal token is no reader: it lists no project, and an agent credential reads a
		// private project only where its list names it.
		readers := []unreadableCaller{browser, scoped, ownerReader}
		probe := unreadableProbe(t, readable)
		for _, caller := range readers {
			proof.send(t, caller, http.MethodGet, "/api/v2/comments/"+probe+"/followers", nil, "").require(t, http.StatusOK, "")
		}
		var lines bytes.Buffer
		for index, route := range unreadableRoutes {
			row := readable[index]
			for _, caller := range readers {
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
			}
		}
		unreadableWriteOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	t.Run("index", func(t *testing.T) {
		index := readOpenAPILive(t, client, http.MethodGet, server.process.url("/api/v1"), strings.TrimPrefix(e2eCanonical, "https://"), nil, "")
		index.require(t, http.StatusOK, "")
		unreadableWriteOut(t, unreadableIndexOutEnv, index.body)
	})

	// The two retraction routes, by version, and the approval answers both versions take.
	retractions := [2]string{"v1-result-retract", "v2-result-retracted"}
	approveV1 := map[string]any{"selected": []string{"Approve"}, "expected_edited_at": nil}
	approveV2 := map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": nil}

	// The results' rows, on each version, by full ids: a result of a public issue whose check is
	// a secret issue's, one of a secret issue retracted already, and an id no result holds. The
	// grant of the reader subtest stands: e2ePerson reads unreadablePrivate, never unreadableSecret.
	// A result is seen by whoever sees both its recording issue's project and its check's, so a
	// result recorded on a secret issue against a public issue's check is hidden too, unretracted
	// or retracted already, from the browser and the personal token, which read the check's
	// project: on the mounted chain and, behind it, at the workers' own read check.
	t.Run("result-rows", func(t *testing.T) {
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
			// A token naming the check's project, whose person reads it, and not the result's own.
			proof.pair(t, "rr-own", "a result of "+unreadableSecret+" checked in "+unreadablePublic, route, checkScoped,
				extra.ownSecret[v], "", route.bodyFor(t, checkScoped), unreadableKeyAuto, true)
			// The same token on a result of its own project checked in the secret project, which it
			// does not name: the gate refuses it with the missing id's message, also for a body the
			// decoder refuses.
			proof.pair(t, "rr-own-public", "a public result checked in "+unreadableSecret, route, checkScoped,
				extra.checkSecret[v], "", route.bodyFor(t, checkScoped), unreadableKeyAuto, true)
			proof.pair(t, "rr-own-public-refused", "a public result checked in "+unreadableSecret+", with a body the decoder refuses",
				route, checkScoped, extra.checkSecret[v], "", route.refused, unreadableKeyAuto, true)
			// A token naming the result's own project, whose person, a full member, reads the public
			// check project and may not read that one, on a result of that project checked in the
			// public project, unretracted and retracted already: the project gate refuses both with
			// the missing id's message, also for a body refused before the row is read (the /api/v1
			// handler's decode, the /api/v2 decoder), which a gate that passed the row would answer 400.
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

	// The results' readers, whose answers the reader file holds beside the reader subtest's: callers
	// that see both the result's recording project and its check's. The browser, which holds the
	// person scope, and the personal token, minted with it, retract an unretracted result (201 on
	// /api/v1, 200 on /api/v2) and are refused one the owner retracted already, 409
	// RESULT_RETRACTED. The shared agent token, whose session neither recorded the result nor holds
	// its issue's claim, and which carries no person, is refused one it reads, 403
	// RETRACTION_FORBIDDEN. On /api/v2 each caller that retracted a result, sending the same
	// retraction again under a key of its own, gets the result as it did, and no retraction is
	// written.
	t.Run("result-readers", func(t *testing.T) {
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

	// The rows each of whose rules reads the stored row, all of unreadableSecret: each answers a
	// browser sign-in and a personal token that lists no project as an id no row holds does, with
	// the same key headers. First the outer sight hold's route and caller list for every caller that
	// sends a pair, from the route declarations and the gates' conditions alone, recorded before
	// any pair: only its entries take the hold's answer, which keeps no key; every other request
	// sent under a key echoes it (echoPair), but the approve-only token's, which its gate answers
	// before the keyed layer. On a route that keeps keys each request sends
	// one of its own, and on one that keeps none, none.
	t.Run("read-order", func(t *testing.T) {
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
			if c.id == "" {
				t.Errorf("%s on %s: the owner did not make the row: %s", c.what, c.label, extra.unmade[c.tag])
				continue
			}
			route := unreadableRouteNamed(t, c.label)
			if c.body != nil {
				route.body = c.body
			}
			for _, caller := range append(append([]unreadableCaller{}, callers...), c.also...) {
				proof.echoPair(t, c.tag, c.what, route, caller, c.id, "", route.bodyFor(t, caller), unreadableKeyKept, true)
			}
		}
		// The approve-only token, with an Idempotency-Key and without one. /api/v2 takes no PUT
		// without one, so that pair is held to one answer alone.
		for _, c := range []struct {
			label string
			body  map[string]any
		}{{"v1-ask-answer", approveV1}, {"v2-ask-answered", approveV2}} {
			if extra.approval == "" {
				break
			}
			route := unreadableRouteNamed(t, c.label)
			route.body = c.body
			proof.pair(t, "approve-keyed", "an approval request, with an Idempotency-Key", route, approveOnly,
				extra.approval, "", route.bodyFor(t, approveOnly), unreadableKeyAlways, true)
			proof.pair(t, "approve-unkeyed", "an approval request, with no Idempotency-Key", route, approveOnly,
				extra.approval, "", route.bodyFor(t, approveOnly), unreadableKeyNever, route.version() == "v1")
		}
		// A stale If-Match from the comment's author: e2ePerson's browser wrote it while the project
		// was public, and the personal token names no session, so it writes as that person too.
		body := unreadableRouteNamed(t, "v2-comment-body")
		for _, caller := range callers {
			proof.echoPair(t, "stale", "a stale If-Match from the comment's author", body, caller,
				extra.authored, unreadableStaleTag, unreadableJSON(t, body.body), unreadableKeyAuto, true)
		}
		t.Run("direct-message", func(t *testing.T) {
			if extra.direct == "" {
				t.Fatalf("the owner's direct message to %s was not made: %s", unreadableOwnerSession, extra.unmade["direct"])
			}
			// The pair is the proof: GET /api/v2/messages/{id} judges a thread otherwise than the
			// conversation rule the writes are held to, so no read precondition is asked here.
			for _, label := range []string{"v1-message-edit", "v2-message-edit", "v1-message-delete", "v2-message-delete"} {
				route := unreadableRouteNamed(t, label)
				for _, caller := range callers {
					proof.echoPair(t, "direct", "a direct message the conversation rule does not admit", route, caller,
						extra.direct, "", route.bodyFor(t, caller), unreadableKeyAuto, true)
					if route.version() == "v1" {
						// Under a key too: the edit keeps keys and the delete keeps none
						// (requireUnreadableKeyHeaders); where the outer sight hold answers the
						// pair, neither request reaches the keyed layer (requireUnreadableOuterRefusal).
						proof.echoPair(t, "direct-keyed", "a direct message the conversation rule does not admit, with an Idempotency-Key", route, caller,
							extra.direct, "", route.bodyFor(t, caller), unreadableKeyAlways, true)
					}
				}
			}
		})
		// Each route that keeps keys: the personal token repeats, once the project is private, the
		// request that it, or its person's browser, made under a key while the project was public,
		// and the same request for an id no row holds, made then under a key of its own. Where the
		// outer sight hold answers the personal token on the route (unreadableOuterSight), it answers
		// each repeat with the route's missing-row refusal and leaves each key as it was, whatever
		// the body. Where the route's own read check answers instead, with the body the key kept the
		// two answer alike, as the missing id's repeat; with another body, each is 422 KEY_REUSED,
		// the same but for the id and the key it names. Then the bodies the /api/v1 workers refuse
		// before they read the row, which the keys kept 400 for: where the route's own read check
		// answers, the kept 400 replayed for both. And the refusals the browser, which reads the
		// project, is given after the read check, which the personal token repeats under the
		// browser's key.
		t.Run("kept-keys", func(t *testing.T) {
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
					for _, sent := range []struct{ what, body string }{
						{"a repeat with the body the " + kept.by + " kept under its key while the project was public", same},
						{"a repeat with another body than the " + kept.by + " kept under its key while the project was public", other},
					} {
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
					}
				}
			}
			for _, refused := range unreadableRefusedBodies {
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
			}
			for _, c := range []struct {
				label, what, id string
				status          int
				code            string
			}{
				{"v1-result-retract", "a result of " + unreadableKept + " retracted already", extra.keptRetracted, http.StatusConflict, "RESULT_RETRACTED"},
				{"v1-comment-reopen", "a reopen of a reply of " + unreadableKept, extra.keptReply, http.StatusBadRequest, ""},
			} {
				route := unreadableRouteNamed(t, c.label)
				key := "ur-after-check-" + c.label
				body := route.bodyFor(t, browser)
				first := proof.writeKeyed(t, route, browser, c.id, "", key, body)
				if code := errorCodeOf(string(first.body)); first.status != c.status || (c.code != "" && code != c.code) {
					t.Errorf("%s by the browser on %s: %d %q, want %d %q after the read check: %.512s",
						route.name(), c.what, first.status, code, c.status, c.code, strings.TrimSpace(string(first.body)))
					continue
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
			}
		})
	})

	// The repeats for an id no row holds under the keys the personal token and the browser kept
	// while unreadableKept was public, with the body each key kept, with another body, and with a
	// body its /api/v1 worker refuses before it reads the row: the reader file holds each answer,
	// which a server built at the head's merge base with main gives alike when it is built the same
	// way, both on the mounted chain or both skipping the outer sight hold. It runs before
	// merge-base-keys rewrites those keys.
	t.Run("kept-readers", func(t *testing.T) {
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
				for _, sent := range []struct{ what, body string }{
					{"the body the " + kept.by + " kept", same},
					{"another body than the " + kept.by + " kept", other},
				} {
					answer := proof.writeKeyed(t, route, personal, unreadableMissingID, kept.rows[index].etag, missingKey, sent.body)
					lines.Write(unreadableLine(t, route.name()+" (a repeat for an id no row holds under its kept key, with "+sent.what+")",
						route, personal, answer, unreadableMissingID))
				}
			}
		}
		for _, refused := range unreadableRefusedBodies {
			index, route := unreadableRouteIndex(t, refused.label)
			route.body = refused.body
			answer := proof.writeKeyed(t, route, personal, unreadableMissingID, extra.keptPersonal[index].etag,
				unreadableRefusedKey(route)+"-missing", route.bodyFor(t, personal))
			lines.Write(unreadableLine(t, route.name()+" (a repeat for an id no row holds under its kept key, with a body its worker refuses)",
				route, personal, answer, unreadableMissingID))
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})

	// Keys in the form a server built at the head's merge base with main keeps them, on this
	// database (unreadableMergeBaseForm): the browser's keys whose request answered a success while
	// unreadableKept was public, which the personal token repeats with the body they kept, and the
	// keys of a body refused before the row is read, kept 400 for an id no row holds, which answers
	// that id's 404 at the head. A request the outer sight hold answers keeps no key, so where it
	// answers the missing id (unreadableOuterSight) no key is kept under the missing id's name to
	// rewrite, and the repeats leave each key as it was.
	t.Run("merge-base-keys", func(t *testing.T) {
		made := 0
		for index, route := range unreadableRoutes {
			status := extra.keptBrowserStatus[index]
			if !route.keepsKeys() || status < http.StatusOK || status >= http.StatusMultipleChoices {
				continue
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
		}
		if made == 0 {
			t.Errorf("no request of the browser's under a key answered a success while %s was public: %v", unreadableKept, extra.keptBrowserStatus)
		}
		for _, refused := range unreadableRefusedBodies {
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
		}
	})

	// Short ids, each of a row e2ePerson's callers read and a row the conversation rule does not
	// admit them to that share their first eight hex digits (seedShort): those eight name the
	// readable row alone, as its whole id does, and never the hidden one's id; the short id only
	// the hidden row carries answers as one of the same length that no row carries, the same but
	// for the short id: the route's not-found.
	t.Run("short-ids", func(t *testing.T) {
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
	})

	// GET /api/v1/messages/{id} by the two short ids of the message rows, which the reader file
	// holds, each body with its ids, short id and times made placeholders (unreadableShortBody):
	// a server built at the head's merge base with main answers alike.
	t.Run("short-readers", func(t *testing.T) {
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

	// Credentials of a person who reads a private project, each reading less than its person: a
	// personal token and a broker token, neither naming a project, on the hidden rows; then
	// e2ePerson made a restricted member, whose browser sign-in and personal token read no public
	// project that does not list them, on the public project's rows.
	t.Run("hidden-reader", func(t *testing.T) {
		unreadableGrant(t, server, unreadablePrivate)
		probe := unreadableProbe(t, hidden)
		proof.requireFollowers(t, probe, http.StatusOK, browser)
		callers := []unreadableCaller{personal, personBroker}
		proof.requireFollowers(t, probe, http.StatusNotFound, callers...)
		for index, route := range unreadableRoutes {
			row := hidden[index]
			for _, caller := range callers {
				proof.pair(t, "hr", "a row of a project the caller's person reads", route, caller,
					row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, true)
			}
		}
		t.Run("restricted", func(t *testing.T) {
			server.exec(t, e2ePerson+" made a restricted member", `update people set member_kind = 'restricted' where email = $1`, e2ePerson)
			// A defer, not t.Cleanup: exec connects under t.Context(), which is canceled before
			// the cleanups run.
			defer server.exec(t, e2ePerson+" made a full member again", `update people set member_kind = 'full' where email = $1`, e2ePerson)
			callers := []unreadableCaller{browser, personal}
			proof.requireFollowers(t, unreadableProbe(t, public), http.StatusNotFound, callers...)
			for index, route := range unreadableRoutes {
				row := public[index]
				for _, caller := range callers {
					proof.pair(t, "hr-restricted", "a row of a public project whose access list does not name the member", route, caller,
						row.id, row.etag, route.bodyFor(t, caller), unreadableKeyAuto, true)
				}
			}
		})
	})

	// An approve-only token of a person who reads the private project answers an approval request
	// of it, with an Idempotency-Key and without one, on each version: the reader file holds each
	// answer beside the reader subtest's.
	t.Run("approve-readers", func(t *testing.T) {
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
			if extra.approvals[at] == "" {
				t.Errorf("%s on %s: the owner's approval request was not made: %s", c.what, c.label, extra.approvalAnswers[at])
				continue
			}
			route := unreadableRouteNamed(t, c.label)
			route.body = c.body
			key := ""
			if c.keyed {
				key = "ur-approve-reader-" + route.label
			}
			answer := proof.writeKeyed(t, route, approveOnly, extra.approvals[at], "", key, route.bodyFor(t, approveOnly))
			lines.Write(unreadableLine(t, route.name()+" ("+c.what+")", route, approveOnly, answer, extra.approvals[at]))
		}
		unreadableAppendOut(t, unreadableReaderOutEnv, lines.Bytes())
	})
}
