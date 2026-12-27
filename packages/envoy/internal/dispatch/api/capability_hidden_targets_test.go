package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const capabilityConversationAsk = "c0ffee00-0000-4000-8000-0000000000a1"

func TestAStepOnATargetItsCallerDoesNotSeeIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	judged := func(t *testing.T, class credentialClass, command string, targets map[string]string, policy map[string]any, want matrixWant) {
		t.Helper()
		step := oneStep(t, command, rig.ask(t, class, command, targets, policy).answer)
		call := rig.makeCall(t, class, command, callArguments(targets, policy), nil)
		if step.Verdict != want.verdict || step.Reason != want.reason || step.Code != want.code {
			t.Errorf("%s of %v by %s: the step is %+v, want %s; its call answered %d %s",
				command, targets, class.name, step, want, call.status, call.body)
		}
		requireStepAsCall(t, command+" by "+class.name, step, call, want)
	}
	t.Run("an ask on a conversation's file, for a caller outside it", func(t *testing.T) {
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			if _, err := twin.database.Pool.Exec(t.Context(), `
				with file as (
					insert into artifacts (session_id, slug, name, kind, created_by)
					values ($1, 'capability-conversation-file', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
					returning id)
				insert into asks (id, artifact_id, author, question)
				select $2::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file`,
				conversationSession, capabilityConversationAsk); err != nil {
				t.Fatalf("store an ask on a conversation's file: %v", err)
			}
		}
		judged(t, rig.class(t, "person-broker"), "dispatch_follow", map[string]string{"ask": capabilityConversationAsk}, nil, wantTargetNotReadable())
	})
	t.Run("a token naming the private project, held by a person who does not read it", func(t *testing.T) {
		var ask string
		if err := rig.check.database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, capabilityPrivateIssue).Scan(&ask); err != nil {
			t.Fatalf("read the private ask: %v", err)
		}
		caller := newBrokerCaller(t)
		const token = "bob's token naming the private project"
		answer := liveNamedToken(caller.jkt)
		answer.Person, answer.Projects = "bob", []string{privateTestProject}
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			twin.broker.Says(token, answer)
		}
		naming := credentialClass{name: "a token naming the private project for bob", session: brokerTestSession,
			request: func(t *testing.T, method, path string, body any) *http.Request {
				return caller.presenting(t, method, path, token, body)
			}}
		judged(t, naming, "dispatch_resolve_ask", map[string]string{"ask": ask}, map[string]any{"kind": "resolved", "reason": "Settled unseen."},
			wantDenied("PROJECT_SCOPE"))
	})
}

const (
	capabilityPairHiddenSession  = "ses_capability_pair_hidden"
	capabilityPairMissingSession = "ses_capability_pair_missing"
	capabilityPairPrivateShot    = "private-shot"
)

type hiddenTargetPair struct {
	of         projectPath
	hidden     string
	missing    string
	hiddenRow  string
	missingRow string
}

type hiddenTargetFixtures struct {
	byPath             map[projectPath]hiddenTargetPair
	projectDocumentID  string
	privateResultCheck hiddenTargetPair
	privateScreenshot  hiddenTargetPair
	authorLens         hiddenTargetPair
	privateSpecNode    hiddenTargetPair
}

type judgedBodyTarget struct {
	name      string
	argument  string
	pair      hiddenTargetPair
	valueOf   func(string) any
	base      map[string]any
	refused   map[string]any
	direct    bool
	directKey string
}

type judgedRouteTargetDrive struct {
	tool            string
	pathArgs        map[string]any
	refused         map[string]any
	noRefusedReason string
	pathRefusedOnly bool
	directSession   bool
	bodyTargets     []judgedBodyTarget
	noTargetReason  string
}

type pairCallAnswer struct {
	status  int
	code    string
	message string
	body    string
}

type pairAdviceAnswer struct {
	raw  string
	step *capabilityStepForTest
	gap  bool
}

const lensOfItsOwnAuthor = "the author-only lens was written by the person this caller acts for, so the caller reads it and the call takes it: " +
	"only the missing lens is refused"

var pairsWhoseCallsDiffer = map[string]string{
	"person-broker: POST /api/v2/issues/{key}/lenses body/on-author-lens/valid":    lensOfItsOwnAuthor,
	"person-broker: POST /api/v2/issues/{key}/lenses body/triggered_by/valid":      lensOfItsOwnAuthor,
	"project-scoped: POST /api/v2/issues/{key}/lenses body/on-author-lens/valid":   lensOfItsOwnAuthor,
	"project-scoped: POST /api/v2/issues/{key}/lenses body/triggered_by/valid":     lensOfItsOwnAuthor,
	"writing-personal: POST /api/v2/issues/{key}/lenses body/on-author-lens/valid": lensOfItsOwnAuthor,
	"writing-personal: POST /api/v2/issues/{key}/lenses body/triggered_by/valid":   lensOfItsOwnAuthor,
}

func TestEveryJudgedRouteAgreesOnHiddenAndMissingTargets(t *testing.T) {
	t.Parallel()
	fixture := capabilityMatrixFixture(t)
	callers := []string{"browser-outsider", "person-broker", "writing-personal", "shared-agent", "project-scoped"}
	for _, className := range callers {
		t.Run(className, func(t *testing.T) {
			t.Parallel()
			rig, class := newHiddenPairRig(t, fixture, className)
			targets := readHiddenTargetFixtures(t, rig)
			requireHiddenPairFixtures(t, rig, class, targets)
			drives := judgedRouteTargetDrives(targets)

			routes := rig.check.served.capabilityRoutes
			for _, routeName := range slices.Sorted(maps.Keys(judgedRoutes)) {
				drive, declared := drives[routeName]
				if !declared {
					t.Errorf("judgedRoutes declares %s with no hidden-vs-missing target driver", routeName)
					continue
				}
				t.Run(routeName, func(t *testing.T) {
					method, pattern, ok := strings.Cut(routeName, " ")
					if !ok {
						t.Fatalf("malformed judged route key %q", routeName)
					}
					route := routeMountedAt(routes, method, pattern)
					pathKinds := routePathObjectKinds(route)
					if drive.noTargetReason != "" {
						if len(pathKinds) != 0 || route.Scope == scopeProjectInBody {
							t.Fatalf("%s claims no stored-row target (%s), but path kinds=%v scope=%s",
								routeName, drive.noTargetReason, pathKinds, route.Scope)
						}
						return
					}
					if drive.tool == "" {
						t.Fatalf("%s has no tool declared to drive its targets", routeName)
					}
					if len(pathKinds) == 0 && len(drive.bodyTargets) == 0 {
						t.Fatalf("%s declares neither path targets nor body targets", routeName)
					}
					if len(pathKinds) > 1 {
						t.Fatalf("%s names %d objects in its path, and the test drives the first alone", routeName, len(pathKinds))
					}
					if route.Scope == scopeProjectInBody && !slices.ContainsFunc(drive.bodyTargets, func(target judgedBodyTarget) bool {
						return target.argument == "project"
					}) {
						t.Fatalf("%s has scopeProjectInBody and no project body target pair", routeName)
					}
					if drive.refused == nil && !drive.pathRefusedOnly && drive.noRefusedReason == "" {
						t.Fatalf("%s declares neither a pre-read refusal policy nor a reason it has none", routeName)
					}
					if len(pathKinds) > 0 {
						pathArg, goingRoute := goingPathArgument(t, rig.check.served.goingV2, drive.tool, route)
						pair, held := targets.byPath[pathKinds[0]]
						if !held {
							t.Fatalf("%s has path target kind %d with no hidden/missing fixture", routeName, pathKinds[0])
						}
						if !drive.pathRefusedOnly {
							checkHiddenMissingPathPair(t, rig, class, route, goingRoute, drive.tool, pathArg, pair, drive.pathArgs, drive.directSession, "valid")
						}
						if drive.refused != nil {
							merged := mergeMap(drive.pathArgs, drive.refused)
							checkHiddenMissingPathPair(t, rig, class, route, goingRoute, drive.tool, pathArg, pair, merged, drive.directSession, "refused")
						}
					}
					for _, bodyTarget := range drive.bodyTargets {
						t.Run("body/"+bodyTarget.name, func(t *testing.T) {
							checkHiddenMissingBodyPair(t, rig, class, route, drive.tool, bodyTarget, bodyTarget.base, "valid")
							if bodyTarget.refused != nil {
								merged := mergeMap(bodyTarget.base, bodyTarget.refused)
								checkHiddenMissingBodyPair(t, rig, class, route, drive.tool, bodyTarget, merged, "refused")
							}
						})
					}
				})
			}
			for _, routeName := range slices.Sorted(maps.Keys(drives)) {
				if _, judged := judgedRoutes[routeName]; !judged {
					t.Errorf("hidden-vs-missing driver names %s, which is not in judgedRoutes", routeName)
				}
			}
		})
	}
}

func newHiddenPairRig(t *testing.T, fixture storetest.Filled, className string) (capabilityRig, credentialClass) {
	t.Helper()
	options := matrixRecordsServers(t, nil)
	options.envoyURL = matrixMessagesListener(t, nil).URL
	issuer := newServiceTokenIssuer(t)
	options.oidc = issuer.verifier(t)
	check, call := capabilityTwins(t, fixture, options)
	for _, twin := range []*brokerTokenRig{check, call} {
		seedMember(t, twin.database, twin.deps, unlistedPerson, "full", "")
		seedExec(t, twin.database, "mark session pairs filled",
			`insert into session_projects_filled default values on conflict do nothing`)
		seedExec(t, twin.database, "place the hidden session in the private project",
			`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`,
			capabilityPairHiddenSession, privateTestProject)
		seedExec(t, twin.database, "tie the hidden session to the private project owner",
			`insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`,
			capabilityPairHiddenSession, brokerTestPerson)
		seedExec(t, twin.database, "store a private screenshot artifact",
			`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			 values ($1, $2, $3, $4, 'image', $5::jsonb) on conflict do nothing`,
			capabilityPrivateIssue, privateTestProject, capabilityPairPrivateShot, capabilityPairPrivateShot+".png", idPrefixAuthor)
	}
	cut := asof.CutAt(databaseClock(t, check.database).Add(-time.Hour))
	rig := capabilityRig{check: check, call: call, classes: credentialClasses(t, issuer, cut, check, call)}
	if className == "browser-outsider" {
		return rig, unlistedBrowserClass(t, check, call)
	}
	return rig, rig.class(t, className)
}

func unlistedBrowserClass(t *testing.T, check, call *brokerTokenRig) credentialClass {
	t.Helper()
	checkGen, err := peoplestore.NewPgSessionStore(check.database.Pool).EnsureSession(t.Context(), unlistedPerson)
	if err != nil {
		t.Fatalf("ensure %s browser session on check twin: %v", unlistedPerson, err)
	}
	callGen, err := peoplestore.NewPgSessionStore(call.database.Pool).EnsureSession(t.Context(), unlistedPerson)
	if err != nil {
		t.Fatalf("ensure %s browser session on call twin: %v", unlistedPerson, err)
	}
	if checkGen != callGen {
		t.Fatalf("%s session generation differs across twins: check=%d call=%d", unlistedPerson, checkGen, callGen)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(unlistedPerson, checkGen, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse %s session cookie: %v", unlistedPerson, err)
	}
	return credentialClass{
		name: "browser-outsider",
		request: func(t *testing.T, method, path string, body any) *http.Request {
			request := brokerRequest(t, method, path, body, "", "")
			request.AddCookie(cookie)
			if method != http.MethodGet {
				request.Header.Set("Origin", testServerURL)
			}
			return request
		},
	}
}

func readHiddenTargetFixtures(t *testing.T, rig capabilityRig) hiddenTargetFixtures {
	t.Helper()
	queryOne := func(what, sql string) string {
		t.Helper()
		var id string
		if err := rig.check.database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return id
	}
	privateArtifact := queryOne("private artifact", matrixPrivateProjectDocument["artifact"])
	privateAsk := queryOne("private ask", matrixPrivateAskID)
	privateResult := queryOne("private check result", matrixPrivateResult)
	projectDocument := queryOne("public project document", matrixProjectDocumentID)
	return hiddenTargetFixtures{
		byPath: map[projectPath]hiddenTargetPair{
			projectPathIssue:    {of: projectPathIssue, hidden: capabilityPrivateIssue, missing: missingIssue},
			projectPathProject:  {of: projectPathProject, hidden: privateTestProject, missing: missingProject},
			projectPathArtifact: {of: projectPathArtifact, hidden: privateArtifact, missing: capabilityMissingID},
			projectPathAsk:      {of: projectPathAsk, hidden: privateAsk, missing: capabilityMissingID},
			projectPathComment:  {of: projectPathComment, hidden: capabilityPrivateComment, missing: capabilityMissingID},
			projectPathMessage:  {of: projectPathMessage, hidden: matrixMessageID(matrixPrivateMessage), missing: capabilityMissingID},
			projectPathResult:   {of: projectPathResult, hidden: privateResult, missing: capabilityMissingID},
			projectPathSession:  {of: projectPathSession, hidden: capabilityPairHiddenSession, missing: capabilityPairMissingSession},
		},
		projectDocumentID: projectDocument,
		privateResultCheck: hiddenTargetPair{
			of:         projectPathIssue,
			hidden:     matrixPrivateCarry,
			missing:    "dispatch://MXNONE-1/artifact/verification-md#b-k1@v1",
			hiddenRow:  matrixRecordsPrivate + "-1",
			missingRow: "MXNONE-1",
		},
		privateScreenshot: hiddenTargetPair{
			of:         projectPathIssue,
			hidden:     "dispatch://" + capabilityPrivateIssue + "/artifact/" + capabilityPairPrivateShot,
			missing:    "dispatch://" + missingIssue + "/artifact/" + capabilityPairPrivateShot,
			hiddenRow:  capabilityPrivateIssue,
			missingRow: missingIssue,
		},
		authorLens: hiddenTargetPair{
			hidden:  lensAddress(matrixAuthorLens),
			missing: lensAddress(matrixMissingLens),
		},
		privateSpecNode: hiddenTargetPair{
			of:         projectPathIssue,
			hidden:     "dispatch://" + capabilityPrivateIssue + "/spec",
			missing:    "dispatch://" + missingIssue + "/spec",
			hiddenRow:  capabilityPrivateIssue,
			missingRow: missingIssue,
		},
	}
}

func requireHiddenPairFixtures(t *testing.T, rig capabilityRig, class credentialClass, targets hiddenTargetFixtures) {
	t.Helper()
	owner := rig.class(t, "browser")
	withCallerTx(t, rig.check, class, func(ctx context.Context, tx pgx.Tx, caller ruleCaller) {
		for _, kind := range []projectPath{
			projectPathIssue, projectPathProject, projectPathArtifact, projectPathAsk,
			projectPathComment, projectPathMessage, projectPathResult, projectPathSession,
		} {
			pair := targets.byPath[kind]
			key := sightStatements[kind].value
			found, sees, err := readSightRow(ctx, tx, kind, stepPath{key: pair.hidden}, caller.viewer)
			if err != nil {
				t.Fatalf("read hidden target kind %d (%s) as %s: %v", kind, pair.hidden, class.name, err)
			}
			if !found || sees {
				t.Fatalf("hidden target kind %d (%s) for %s: found=%t sees=%t, want found=true sees=false",
					kind, pair.hidden, class.name, found, sees)
			}
			missingFound, missingSees, err := readSightRow(ctx, tx, kind, stepPath{key: pair.missing}, caller.viewer)
			if err != nil {
				t.Fatalf("read missing target kind %d (%s) as %s: %v", kind, pair.missing, class.name, err)
			}
			if kind == projectPathSession {
				if missingSees {
					t.Fatalf("missing session target (%s) for %s: sees=true, want false", pair.missing, class.name)
				}
			} else if missingFound || missingSees {
				t.Fatalf("missing target kind %d (%s) for %s: found=%t sees=%t, want false",
					kind, pair.missing, class.name, missingFound, missingSees)
			}
		}
	})
	withCallerTx(t, rig.check, owner, func(ctx context.Context, tx pgx.Tx, caller ruleCaller) {
		for _, kind := range []projectPath{
			projectPathIssue, projectPathProject, projectPathArtifact, projectPathAsk,
			projectPathComment, projectPathMessage, projectPathResult, projectPathSession,
		} {
			pair := targets.byPath[kind]
			key := sightStatements[kind].value
			found, sees, err := readSightRow(ctx, tx, kind, stepPath{key: pair.hidden}, caller.viewer)
			if err != nil || !found || !sees {
				t.Fatalf("owner sight check for hidden target kind %d (%s): found=%t sees=%t err=%v, want found=true sees=true",
					kind, pair.hidden, found, sees, err)
			}
		}
	})
}

func withCallerTx(t *testing.T, rig *brokerTokenRig, class credentialClass, fn func(context.Context, pgx.Tx, ruleCaller)) {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin read-only transaction for %s: %v", class.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	caller, err := rig.served.callerOf(class.request(t, http.MethodPost, capabilityChecksPath, nil))
	if err == nil {
		caller, err = caller.withViewer(ctx, tx)
	}
	if err != nil {
		t.Fatalf("resolve caller %s: %v", class.name, err)
	}
	fn(ctx, tx, caller)
}

func routePathObjectKinds(route *apiRoute) []projectPath {
	segments := strings.Split(route.Pattern, "/")
	var kinds []projectPath
	for index := 1; index < len(segments); index++ {
		of := pathObjectOf(segments[index-1], segments[index])
		if of == projectPathNone {
			continue
		}
		if of == projectPathSession && route.ProjectOf != projectPathSession && !strings.HasPrefix(route.Pattern, "/api/v2/agents/{session_id}/") {
			continue
		}
		kinds = append(kinds, of)
	}
	return kinds
}

func goingPathArgument(t *testing.T, catalogue GoingCatalogue, tool string, route *apiRoute) (string, GoingRoute) {
	t.Helper()
	entry, held := catalogue.Lookup(tool)
	if !held {
		t.Fatalf("going catalogue holds no action %q for %s %s", tool, route.Method, route.Pattern)
	}
	for _, candidate := range entry.Routes {
		if candidate.Method == route.Method && candidate.Pattern == route.Pattern {
			for _, arg := range candidate.path {
				if arg != goingtools.CallerSession {
					return arg, candidate
				}
			}
			return goingtools.CallerSession, candidate
		}
	}
	t.Fatalf("action %q has no route matching %s %s", tool, route.Method, route.Pattern)
	return "", GoingRoute{}
}

func judgedRouteTargetDrives(targets hiddenTargetFixtures) map[string]judgedRouteTargetDrive {
	otherActor := map[string]any{"actor": matrixOtherSession}
	longQuestion := strings.Repeat("x", 999) + "\U0001F600"
	longArtifactName := strings.Repeat("a", maxNewArtifactKeyBytes)
	asString := func(value string) any { return value }
	asList := func(value string) any { return []any{value} }
	issuePair := targets.byPath[projectPathIssue]
	projectPair := targets.byPath[projectPathProject]
	documentPair := targets.byPath[projectPathArtifact]
	commentPair := targets.byPath[projectPathComment]
	askPair := targets.byPath[projectPathAsk]
	messagePair := targets.byPath[projectPathMessage]

	return map[string]judgedRouteTargetDrive{
		"POST /api/v2/issues/{key}/asks": {
			tool:     "dispatch_ask",
			pathArgs: map[string]any{"question": "Which direction?"},
			refused:  map[string]any{"question": longQuestion},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "anchored-document",
					argument: "anchor",
					pair:     documentPair,
					valueOf:  func(value string) any { return map[string]any{"artifact": value, "quote": "A passage"} },
					base:     map[string]any{"issue": capabilityTitled, "question": "Does this passage hold?"},
					refused:  map[string]any{"question": longQuestion},
				},
			},
		},
		"POST /api/v2/artifacts/{id}/asks": {
			tool:     "dispatch_ask",
			pathArgs: map[string]any{"question": "Which direction?"},
			refused:  map[string]any{"question": longQuestion},
		},
		"PATCH /api/v2/asks/{id}": {
			tool:     "dispatch_edit_ask",
			pathArgs: map[string]any{"question": "Reworded question?"},
			refused:  map[string]any{"question": "   "},
		},
		"PUT /api/v2/asks/{id}/state": {
			tool:     "dispatch_resolve_ask",
			pathArgs: map[string]any{"kind": "resolved", "reason": "Settled."},
			refused:  map[string]any{"kind": "resolved", "reason": "   "},
		},
		"PUT /api/v2/asks/{id}/followers/{session_id}": {
			tool:    "dispatch_follow",
			refused: otherActor,
		},
		"DELETE /api/v2/asks/{id}/followers/{session_id}": {
			tool:    "dispatch_unfollow",
			refused: otherActor,
		},
		"POST /api/v2/issues/{key}/comments": {
			tool:     "dispatch_comment",
			pathArgs: map[string]any{"body": "A comment."},
			refused:  map[string]any{"body": theDecisionBlock},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "reply_to",
					argument: "reply_to",
					pair:     commentPair,
					valueOf:  asString,
					base:     map[string]any{"issue": capabilityTitled, "body": "A reply."},
					refused:  map[string]any{"body": theDecisionBlock},
				},
				{
					name:     "reply_to_ask",
					argument: "reply_to_ask",
					pair:     askPair,
					valueOf:  asString,
					base:     map[string]any{"issue": capabilityTitled, "body": "An ask reply."},
					refused:  map[string]any{"body": theDecisionBlock},
				},
				{
					name:     "quoted-document",
					argument: "artifact",
					pair:     documentPair,
					valueOf:  asString,
					base:     map[string]any{"issue": capabilityTitled, "body": "A comment on a passage.", "quote": "A passage"},
					refused:  map[string]any{"body": theDecisionBlock},
				},
			},
		},
		"POST /api/v2/artifacts/{id}/comments": {
			tool:     "dispatch_comment",
			pathArgs: map[string]any{"body": "A document comment."},
			refused:  map[string]any{"body": theDecisionBlock},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "reply_to",
					argument: "reply_to",
					pair:     commentPair,
					valueOf:  asString,
					base:     map[string]any{"artifact": targets.projectDocumentID, "body": "A reply."},
					refused:  map[string]any{"body": theDecisionBlock},
				},
			},
		},
		"PATCH /api/v2/comments/{id}": {
			tool:     "dispatch_edit_comment",
			pathArgs: map[string]any{"body": "An edited comment."},
			refused:  map[string]any{"body": theDecisionBlock},
		},
		"DELETE /api/v2/comments/{id}": {
			tool:    "dispatch_delete_comment",
			refused: otherActor,
		},
		"PUT /api/v2/comments/{id}/state": {
			tool:    "dispatch_resolve_comment",
			refused: otherActor,
		},
		"POST /api/v2/artifacts/{id}/edits": {
			tool:     "dispatch_doc_edit",
			pathArgs: map[string]any{"ops": matrixEditOps},
			refused:  map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha", "with": "beta", "markdown": "beta"}}},
		},
		"POST /api/v2/artifacts/{id}/approval-requests": {
			tool:     "dispatch_request_approval",
			pathArgs: map[string]any{"summary": "Approve this document."},
			refused:  map[string]any{"summary": "   "},
		},
		"POST /api/v2/artifacts/{id}/plan-reviews": {
			tool:     "dispatch_plan_approve",
			pathArgs: map[string]any{"version": 1},
			refused:  otherActor,
		},
		"POST /api/v2/artifacts/{id}/restores": {
			tool:    "dispatch_artifact_restore",
			refused: otherActor,
		},
		"DELETE /api/v2/artifacts/{id}": {
			tool:            "dispatch_artifact_delete",
			noRefusedReason: "judgeDocumentRemoval checks routeScopeRefusal (person scope, tripped by project-scoped) and actingPersonOf before reading; dispatch_artifact_delete sends no body inputs",
		},
		"PATCH /api/v2/issues/{key}": {
			tool:     "dispatch_issue_update",
			pathArgs: map[string]any{"title": "Renamed issue"},
			refused:  map[string]any{"title": "   "},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "parent",
					argument: "parent",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"issue": capabilityTitled},
					refused:  map[string]any{"title": "   "},
				},
				{
					name:     "before",
					argument: "before",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"issue": capabilityTitled},
					refused:  map[string]any{"title": "   "},
				},
				{
					name:      "blocked_by",
					argument:  "blocked_by",
					pair:      issuePair,
					valueOf:   asList,
					base:      map[string]any{},
					refused:   map[string]any{"title": "   "},
					direct:    true,
					directKey: capabilityTitled,
				},
			},
		},
		"POST /api/v2/issues": {
			tool:            "dispatch_issue",
			noRefusedReason: "each body target carries its own pre-read refusal policy",
			bodyTargets: []judgedBodyTarget{
				{
					name:     "project",
					argument: "project",
					pair:     projectPair,
					valueOf:  asString,
					base:     map[string]any{"title": "Filed in hidden project", "force": true},
					refused:  otherActor,
				},
				{
					name:     "parent",
					argument: "parent",
					pair:     issuePair,
					valueOf:  asString,
					base:     map[string]any{"project": brokerTestProject, "title": "Filed under hidden parent", "force": true},
					refused:  map[string]any{"title": "   "},
				},
				{
					name:     "blocked_by",
					argument: "blocked_by",
					pair:     issuePair,
					valueOf:  asList,
					base:     map[string]any{"project": brokerTestProject, "title": "Filed blocked by hidden issue", "force": true},
					refused:  map[string]any{"title": "   "},
				},
			},
		},
		"PUT /api/v2/issues/{key}/claim": {
			tool:    "dispatch_claim",
			refused: otherActor,
		},
		"DELETE /api/v2/issues/{key}/claim": {
			tool:     "dispatch_claim",
			pathArgs: map[string]any{"release": true},
			refused:  otherActor,
		},
		"POST /api/v2/issues/{key}/messages": {
			tool:     "dispatch_message",
			pathArgs: map[string]any{"body": "A message."},
			refused:  map[string]any{"body": "   "},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "in_reply_to",
					argument: "in_reply_to",
					pair:     messagePair,
					valueOf:  asString,
					base:     map[string]any{"issue": capabilityTitled, "body": "A reply."},
					refused:  map[string]any{"body": "   "},
				},
			},
		},
		"POST /api/v2/agents/{session_id}/messages": {
			tool:            "dispatch_send_to_agent",
			pathArgs:        map[string]any{"delivery": "btw"},
			refused:         map[string]any{"body": "   "},
			pathRefusedOnly: true,
			bodyTargets: []judgedBodyTarget{
				{
					name:     "in_reply_to",
					argument: "in_reply_to",
					pair:     messagePair,
					valueOf:  asString,
					base:     map[string]any{"session": matrixRecipient, "delivery": "btw", "body": "A reply."},
					refused:  map[string]any{"body": "   "},
				},
			},
		},
		"POST /api/v2/messages/{id}/replies": {
			tool:     "dispatch_message",
			pathArgs: map[string]any{"body": "A delivery reply."},
			refused:  map[string]any{"body": "   "},
		},
		"PATCH /api/v2/messages/{id}": {
			tool:     "dispatch_edit_message",
			pathArgs: map[string]any{"body": "Edited message."},
			refused:  map[string]any{"body": "   "},
		},
		"DELETE /api/v2/messages/{id}": {
			tool:    "dispatch_delete_message",
			refused: otherActor,
		},
		"PUT /api/v2/results/{id}/state": {
			tool:     "dispatch_result",
			pathArgs: map[string]any{"reason": "The run was stale."},
			refused:  map[string]any{"reason": "   "},
		},
		"POST /api/v2/issues/{key}/results": {
			tool:     "dispatch_result",
			pathArgs: map[string]any{"check": "k1", "verdict": "fail", "commit": headCommit},
			refused:  map[string]any{"check": "k1", "verdict": "pass", "commit": headCommit, "failed": 1, "negative_control": "Removed the guard and the test failed."},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "check",
					argument: "check",
					pair:     targets.privateResultCheck,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixPrivateCheckResults), "verdict": "fail", "commit": newHeadCommit},
					refused:  map[string]any{"verdict": "pass", "failed": 1, "negative_control": "Removed the guard and the test failed."},
				},
				{
					name:     "screenshots",
					argument: "screenshots",
					pair:     targets.privateScreenshot,
					valueOf:  asList,
					base:     map[string]any{"issue": matrixUnlinked(matrixUnlinkedChecks), "check": matrixUnlinkedCheck, "verdict": "fail", "commit": headCommit},
					refused:  map[string]any{"verdict": "pass", "failed": 1, "negative_control": "Removed the guard and the test failed."},
				},
			},
		},
		"POST /api/v2/issues/{key}/result-carries": {
			tool:     "dispatch_result",
			pathArgs: map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
			refused:  map[string]any{"reason": " "},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "check",
					argument: "check",
					pair:     targets.privateResultCheck,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixPrivateCheckResults), "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
					refused:  map[string]any{"reason": " "},
				},
				{
					name:     "screenshots",
					argument: "screenshots",
					pair:     targets.privateScreenshot,
					valueOf:  asList,
					base:     map[string]any{"issue": matrixRecord(matrixCarryResults), "check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
					refused:  map[string]any{"reason": " "},
				},
			},
		},
		"POST /api/v2/deploys": {
			noTargetReason: "external deployment repo and commit only; no existing stored row target",
		},
		"POST /api/v2/projects": {
			noTargetReason: "creates a new project key; no existing stored row target",
		},
		"POST /api/v2/projects/{key}/architecture-syncs": {
			tool:    "dispatch_architecture_sync",
			refused: map[string]any{"repo": "matrix-no-owner"},
		},
		"POST /api/v2/issues/{key}/handoffs": {
			tool:     "dispatch_handoff_write",
			pathArgs: map[string]any{"phase": "implement", "body": `{"note": "A handoff."}`},
			refused:  map[string]any{"phase": "implement", "body": "[1]"},
		},
		"POST /api/v2/issues/{key}/lenses": {
			tool:     "dispatch_lens",
			pathArgs: map[string]any{"on": matrixLensSpec, "kind": "trade-off"},
			refused:  map[string]any{"findings": []any{"   "}},
			bodyTargets: []judgedBodyTarget{
				{
					name:     "on-author-lens",
					argument: "on",
					pair:     targets.authorLens,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixLenses), "kind": "trade-off"},
					refused:  map[string]any{"findings": []any{"   "}},
				},
				{
					name:     "on-private-node",
					argument: "on",
					pair:     targets.privateSpecNode,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixLenses), "kind": "trade-off"},
					refused:  map[string]any{"findings": []any{"   "}},
				},
				{
					name:     "triggered_by",
					argument: "triggered_by",
					pair:     targets.authorLens,
					valueOf:  asString,
					base:     map[string]any{"issue": matrixRecord(matrixLenses), "on": matrixLensSpec, "kind": "trade-off"},
					refused:  map[string]any{"findings": []any{"   "}},
				},
			},
		},
		"POST /api/v2/issues/{key}/artifacts": {
			tool:     "dispatch_artifact",
			pathArgs: map[string]any{"name": "matrix-hidden.md", "content": ""},
			refused:  map[string]any{"name": longArtifactName, "content": ""},
		},
		"POST /api/v2/projects/{key}/artifacts": {
			tool:     "dispatch_artifact",
			pathArgs: map[string]any{"name": "matrix-hidden.md", "content": ""},
			refused:  map[string]any{"name": longArtifactName, "content": ""},
		},
		"POST /api/v2/agents/{session_id}/artifacts": {
			tool:          "dispatch_artifact",
			pathArgs:      map[string]any{"name": "matrix-agent-hidden.md", "content": ""},
			refused:       map[string]any{"name": longArtifactName, "content": ""},
			directSession: true,
		},
	}
}

func checkHiddenMissingPathPair(
	t *testing.T,
	rig capabilityRig,
	class credentialClass,
	route *apiRoute,
	goingRoute GoingRoute,
	tool, pathArg string,
	pair hiddenTargetPair,
	args map[string]any,
	directSession bool,
	variant string,
) {
	t.Helper()
	t.Run("path/"+variant, func(t *testing.T) {
		name := class.name + ": " + route.Method + " " + route.Pattern + " path/" + variant
		if directSession {
			if class.session == "" {
				checkSessionlessHTTPAdvicePair(t, rig, class, tool, route, args)
			}
			hiddenStep := planPairStep(t, rig.check.served, class, tool, route, args, pair.hidden)
			missingStep := planPairStep(t, rig.check.served, class, tool, route, args, pair.missing)
			hiddenAdvice := directStepAdvice(t, rig.check, class, hiddenStep)
			missingAdvice := directStepAdvice(t, rig.check, class, missingStep)
			hiddenCall := serveRawPairCall(t, rig.call, class, hiddenStep)
			missingCall := serveRawPairCall(t, rig.call, class, missingStep)
			assertHiddenMissingPair(t, name, pair, hiddenAdvice, missingAdvice, hiddenCall, missingCall)
			return
		}
		hiddenArgs := mergeMap(args, map[string]any{pathArg: pair.hidden})
		missingArgs := mergeMap(args, map[string]any{pathArg: pair.missing})
		callSession := class.session
		if callSession == "" && usesCallerSession(goingRoute) {
			callSession = capabilityActingSession
		}
		hiddenStep := planPairStep(t, rig.check.served, class, tool, route, hiddenArgs, callSession)
		missingStep := planPairStep(t, rig.check.served, class, tool, route, missingArgs, callSession)
		hiddenTargets, hiddenPolicy := splitPairInputs(goingRoute, hiddenArgs)
		missingTargets, missingPolicy := splitPairInputs(goingRoute, missingArgs)
		hiddenAdvice := httpPairAdvice(t, rig, class, tool, route, hiddenTargets, hiddenPolicy, class.session == "" && usesCallerSession(goingRoute))
		missingAdvice := httpPairAdvice(t, rig, class, tool, route, missingTargets, missingPolicy, class.session == "" && usesCallerSession(goingRoute))
		hiddenCall := serveRawPairCall(t, rig.call, class, hiddenStep)
		missingCall := serveRawPairCall(t, rig.call, class, missingStep)
		assertHiddenMissingPair(t, name, pair, hiddenAdvice, missingAdvice, hiddenCall, missingCall)
	})
}

func checkHiddenMissingBodyPair(
	t *testing.T,
	rig capabilityRig,
	class credentialClass,
	route *apiRoute,
	tool string,
	target judgedBodyTarget,
	args map[string]any,
	variant string,
) {
	t.Helper()
	t.Run(variant, func(t *testing.T) {
		name := class.name + ": " + route.Method + " " + route.Pattern + " body/" + target.name + "/" + variant
		hiddenArgs := mergeMap(args, map[string]any{target.argument: target.valueOf(target.pair.hidden)})
		missingArgs := mergeMap(args, map[string]any{target.argument: target.valueOf(target.pair.missing)})
		if target.direct {
			hiddenStep := directBodyStep(t, class, route, target.directKey, hiddenArgs)
			missingStep := directBodyStep(t, class, route, target.directKey, missingArgs)
			hiddenAdvice := directStepAdvice(t, rig.check, class, hiddenStep)
			missingAdvice := directStepAdvice(t, rig.check, class, missingStep)
			hiddenCall := serveRawPairCall(t, rig.call, class, hiddenStep)
			missingCall := serveRawPairCall(t, rig.call, class, missingStep)
			assertHiddenMissingPair(t, name, target.pair, hiddenAdvice, missingAdvice, hiddenCall, missingCall)
			return
		}
		_, goingRoute := goingPathArgument(t, rig.check.served.goingV2, tool, route)
		callSession := class.session
		if callSession == "" && usesCallerSession(goingRoute) {
			callSession = capabilityActingSession
		}
		hiddenStep := planPairStep(t, rig.check.served, class, tool, route, hiddenArgs, callSession)
		missingStep := planPairStep(t, rig.check.served, class, tool, route, missingArgs, callSession)
		hiddenTargets, hiddenPolicy := splitPairInputs(goingRoute, hiddenArgs)
		missingTargets, missingPolicy := splitPairInputs(goingRoute, missingArgs)
		hiddenAdvice := httpPairAdvice(t, rig, class, tool, route, hiddenTargets, hiddenPolicy, false)
		missingAdvice := httpPairAdvice(t, rig, class, tool, route, missingTargets, missingPolicy, false)
		hiddenCall := serveRawPairCall(t, rig.call, class, hiddenStep)
		missingCall := serveRawPairCall(t, rig.call, class, missingStep)
		assertHiddenMissingPair(t, name, target.pair, hiddenAdvice, missingAdvice, hiddenCall, missingCall)
	})
}

func checkSessionlessHTTPAdvicePair(
	t *testing.T,
	rig capabilityRig,
	class credentialClass,
	tool string,
	route *apiRoute,
	args map[string]any,
) {
	t.Helper()
	first := httpPairAdvice(t, rig, class, tool, route, nil, args, true)
	second := httpPairAdvice(t, rig, class, tool, route, nil, args, true)
	if first.raw != second.raw || !first.gap {
		t.Errorf("sessionless HTTP advice for %s %s as %s: %s vs %s, want identical at-call ROUTE_NOT_CHOSEN",
			route.Method, route.Pattern, class.name, first.raw, second.raw)
	}
}

func usesCallerSession(route GoingRoute) bool {
	for _, arg := range route.path {
		if arg == goingtools.CallerSession {
			return true
		}
	}
	return false
}

func splitPairInputs(route GoingRoute, args map[string]any) (map[string]string, map[string]any) {
	pathArgs := map[string]bool{}
	for _, arg := range route.path {
		if arg != goingtools.CallerSession {
			pathArgs[arg] = true
		}
	}
	targets := map[string]string{}
	policy := map[string]any{}
	for name, value := range args {
		if pathArgs[name] {
			if text, ok := value.(string); ok {
				targets[name] = text
				continue
			}
		}
		policy[name] = value
	}
	return targets, policy
}

func planPairStep(t *testing.T, served *server, class credentialClass, tool string, route *apiRoute, args map[string]any, session string) plannedStep {
	t.Helper()
	entry, held := served.goingV2.Lookup(tool)
	if !held {
		t.Fatalf("going catalogue holds no action %q", tool)
	}
	cleaned := maps.Clone(args)
	actor, named := cleaned["actor"]
	delete(cleaned, "actor")
	if !named {
		actor = class.actor()
	}
	steps, gaps, err := goingSteps(served.capabilityRoutes, entry, cleaned, session)
	if err != nil {
		t.Fatalf("plan %s for %s %s: %v", tool, route.Method, route.Pattern, err)
	}
	if len(gaps) != 0 || len(steps) != 1 {
		t.Fatalf("plan %s for %s %s produced %d steps and gaps %+v, want 1 step and no gaps",
			tool, route.Method, route.Pattern, len(steps), gaps)
	}
	step := steps[0]
	if step.route.Method != route.Method || step.route.Pattern != route.Pattern {
		t.Fatalf("plan %s targeted %s %s, want %s %s",
			tool, step.route.Method, step.route.Pattern, route.Method, route.Pattern)
	}
	return withPairActor(t, step, actor)
}

func withPairActor(t *testing.T, step plannedStep, actor any) plannedStep {
	t.Helper()
	if actor == nil {
		return step
	}
	body, err := withStepActor(step, actor)
	if err != nil {
		t.Fatalf("attach actor to %s %s: %v", step.route.Method, step.route.Pattern, err)
	}
	step.body = body
	return step
}

func directBodyStep(t *testing.T, class credentialClass, route *apiRoute, key string, bodyMap map[string]any) plannedStep {
	t.Helper()
	encoded, err := json.Marshal(bodyMap)
	if err != nil {
		t.Fatalf("encode direct body for %s %s: %v", route.Method, route.Pattern, err)
	}
	return withPairActor(t, plannedStep{
		route:  route,
		path:   strings.ReplaceAll(route.Pattern, "{key}", key),
		values: stepPath{"key": key},
		body:   encoded,
	}, class.actor())
}

func httpPairAdvice(
	t *testing.T,
	rig capabilityRig,
	class credentialClass,
	tool string,
	route *apiRoute,
	targets map[string]string,
	policy map[string]any,
	expectRouteGap bool,
) pairAdviceAnswer {
	t.Helper()
	answered := rig.ask(t, class, tool, targets, policy)
	if expectRouteGap {
		if answered.answer.Decision != "at-call" || len(answered.answer.Steps) != 0 ||
			len(answered.answer.Gaps) != 1 || answered.answer.Gaps[0].Reason != "ROUTE_NOT_CHOSEN" {
			t.Fatalf("%s (%s %s) as %s answered %+v, want at-call with one ROUTE_NOT_CHOSEN gap",
				tool, route.Method, route.Pattern, class.name, answered.answer)
		}
		return pairAdviceAnswer{raw: answered.response.Body.String(), gap: true}
	}
	if len(answered.answer.Gaps) != 0 {
		t.Fatalf("%s (%s %s) as %s returned unexpected gaps %+v",
			tool, route.Method, route.Pattern, class.name, answered.answer.Gaps)
	}
	step := oneStep(t, tool+" "+route.Method+" "+route.Pattern, answered.answer)
	if step.Method != route.Method || step.Route != route.Pattern {
		t.Fatalf("%s as %s planned %s %s, want %s %s",
			tool, class.name, step.Method, step.Route, route.Method, route.Pattern)
	}
	return pairAdviceAnswer{raw: answered.response.Body.String(), step: &step}
}

func directStepAdvice(t *testing.T, rig *brokerTokenRig, class credentialClass, step plannedStep) pairAdviceAnswer {
	t.Helper()
	var capability *http.Request
	withAPIVersion(apiV2, func(_ http.ResponseWriter, r *http.Request) { capability = r })(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, capabilityChecksPath, nil))
	var judged capabilityStepAnswer
	withCallerTx(t, rig, class, func(ctx context.Context, tx pgx.Tx, caller ruleCaller) {
		var err error
		judged, err = rig.served.judgeStep(ctx, tx, capability, caller, step, judgedRoutes[step.route.Method+" "+step.route.Pattern].judge)
		if err != nil {
			t.Fatalf("judgeStep %s %s as %s: %v", step.route.Method, step.route.Pattern, class.name, err)
		}
	})
	rendered := stepAnswerOf(step, judged)
	encoded, err := json.Marshal(rendered)
	if err != nil {
		t.Fatalf("encode judged step: %v", err)
	}
	var stepForTest capabilityStepForTest
	if err := json.Unmarshal(encoded, &stepForTest); err != nil {
		t.Fatalf("decode judged step: %v", err)
	}
	return pairAdviceAnswer{raw: string(encoded), step: &stepForTest}
}

func serveRawPairCall(t *testing.T, rig *brokerTokenRig, class credentialClass, step plannedStep) pairCallAnswer {
	t.Helper()
	var body any
	if step.route.Body.Kind != bodyNone && len(step.body) > 0 {
		body = json.RawMessage(step.body)
	}
	response := rig.serve(class.request(t, step.route.Method, step.path, body))
	answer := pairCallAnswer{status: response.Code, body: response.Body.String()}
	if response.Code >= http.StatusBadRequest {
		var refusal refusalAnswer
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		answer.code, answer.message = refusal.Code, refusal.Error
	}
	return answer
}

func assertHiddenMissingPair(
	t *testing.T,
	name string,
	pair hiddenTargetPair,
	hiddenAdvice, missingAdvice pairAdviceAnswer,
	hiddenCall, missingCall pairCallAnswer,
) {
	t.Helper()
	if hiddenCall.status >= http.StatusInternalServerError {
		t.Errorf("%s: hidden call answered %d %s", name, hiddenCall.status, hiddenCall.body)
	}
	if missingCall.status >= http.StatusInternalServerError {
		t.Errorf("%s: missing call answered %d %s", name, missingCall.status, missingCall.body)
	}
	requireAdviceMatchesCall(t, name+", hidden", hiddenAdvice, hiddenCall)
	requireAdviceMatchesCall(t, name+", missing", missingAdvice, missingCall)

	hiddenCallMessage := normalizePairIdentifier(hiddenCall.message, pair.hidden, pair.hiddenRow)
	missingCallMessage := normalizePairIdentifier(missingCall.message, pair.missing, pair.missingRow)
	reason, recorded := pairsWhoseCallsDiffer[name]
	if hiddenCall.status != missingCall.status || hiddenCall.code != missingCall.code || hiddenCallMessage != missingCallMessage {
		if reason == "" {
			t.Errorf("%s: the real calls differ, and pairsWhoseCallsDiffer gives no reason:\n  hidden:  %d %s\n  missing: %d %s",
				name, hiddenCall.status, hiddenCall.body, missingCall.status, missingCall.body)
		}
		return
	}
	if recorded {
		t.Errorf("%s: pairsWhoseCallsDiffer names this pair, and its real calls answered alike: %d %s %q", name, hiddenCall.status, hiddenCall.code, hiddenCallMessage)
	}
	hiddenAdviceNorm := normalizePairIdentifier(hiddenAdvice.raw, pair.hidden, pair.hiddenRow)
	missingAdviceNorm := normalizePairIdentifier(missingAdvice.raw, pair.missing, pair.missingRow)
	if hiddenAdviceNorm != missingAdviceNorm {
		t.Errorf("%s: real calls answered alike (%d %s %q), but advice differed:\n  hidden:  %s\n  missing: %s",
			name, hiddenCall.status, hiddenCall.code, hiddenCallMessage, hiddenAdvice.raw, missingAdvice.raw)
	}
}

func requireAdviceMatchesCall(t *testing.T, what string, advice pairAdviceAnswer, call pairCallAnswer) {
	t.Helper()
	if advice.gap {
		return
	}
	step := *advice.step
	switch step.Verdict {
	case "allowed":
		if call.status < http.StatusOK || call.status >= http.StatusMultipleChoices {
			t.Errorf("%s: advice is allowed, but call answered %d %s", what, call.status, call.body)
		}
	case "denied":
		if call.status < http.StatusBadRequest || call.status >= http.StatusInternalServerError ||
			call.code != step.Code || call.message != step.Message {
			t.Errorf("%s: advice is denied %s %q, but call answered %d %s %q (%s)",
				what, step.Code, step.Message, call.status, call.code, call.message, call.body)
		}
	case "at-call":
		if step.Reason == "INPUT_REFUSED" {
			if call.status < http.StatusBadRequest || call.status >= http.StatusInternalServerError ||
				call.code != step.Code || call.message != step.Message {
				t.Errorf("%s: advice is INPUT_REFUSED %s %q, but call answered %d %s %q (%s)",
					what, step.Code, step.Message, call.status, call.code, call.message, call.body)
			}
		}
	default:
		t.Errorf("%s: unexpected advice verdict %+v (call answered %d %s)", what, step, call.status, call.body)
	}
}

func normalizePairIdentifier(text string, identifiers ...string) string {
	var unique []string
	for _, id := range identifiers {
		if id != "" && !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	slices.SortFunc(unique, func(a, b string) int { return len(b) - len(a) })
	for _, id := range unique {
		text = strings.ReplaceAll(text, id, "<target>")
	}
	return text
}

func mergeMap(base, overlay map[string]any) map[string]any {
	merged := make(map[string]any, len(base)+len(overlay))
	maps.Copy(merged, base)
	maps.Copy(merged, overlay)
	return merged
}
