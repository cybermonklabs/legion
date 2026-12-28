package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestRepositoryGraphWorkflowRoutesHoldTheHiddenViewer(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
	})
	f.empty = seedEmptyProject(t, f.rig)
	f.emptyValues = relationshipDeliveryEmptyValues(f)
	relationshipSightGraphValues(t, f, f.empty, f.emptyValues)
	relationshipRequireAbsentDocument(t, f)
	relationshipExternalSetup(t, tour)
	routes := relationshipDomainRoutes(t, tour.served)
	ownerReads := relationshipDeclaredOwnerReads(t, tour.database)
	_ = relationshipSurfaceCases(t, tour.served)
	t.Run("every-graph-arm", relationshipGraphArmProofs)
	t.Run("every-mounted-consumer", relationshipGraphConsumerProofs)
	for _, route := range routes {
		name := relationshipRouteName(route)
		t.Run(name, func(t *testing.T) {
			if route.Sight == sightUntilPrivate {
				t.Errorf("domain route %s is not held to the viewer", name)
			}
			if fields := sightKnownLeaks[name]; len(fields) != 0 {
				t.Fatalf("domain route %s retains known leaking fields %v", name, fields)
			}
			if reason, exempt := sightBlindExempt[name]; exempt && !relationshipServiceOnly(route) {
				t.Errorf("domain route %s retains a blind exemption: %s", name, reason)
			}
			for _, login := range []string{sightOutsider, sightRestricted} {
				for _, call := range relationshipReadCalls(t, f, route, f.hidden) {
					response, observation, external := relationshipExternalRead(t, tour, route, call, login)
					scanned, scanCall, err := relationshipOwnMarkScan(route, call, response.Code, response.Body.Bytes(), f.hiddenSession)
					if err != nil {
						t.Errorf("%s as %s own-mark scan: %v: %d %s", call.target, login, err, response.Code, response.Body.String())
					}
					if call.target == route.Pattern+"?"+f.walkValues[relationshipRouteName(route)+" ?"] {
						if missingCall, echoes := relationshipReferenceEchoMissing(route, call); echoes {
							if scanned, err = relationshipReferenceEchoScan(route, call, missingCall, response, f.serve(route, missingCall, login)); err != nil {
								t.Errorf("%s as %s: %v", call.target, login, err)
								scanned = response.Body.String()
							}
						}
					}
					if fields := leakedFields(scanned, f.hiddenMarkers(), scanCall); len(fields) != 0 && !relationshipRuleEchoesPath(f, route, call, login, response) {
						t.Errorf("%s as %s exposes %v: %d %s", call.target, login, fields, response.Code, response.Body.String())
					}
					if login == sightRestricted && (strings.Contains(route.Pattern, "/merge-bot/") || strings.Contains(route.Pattern, "/merge-window/")) {
						assertRankRouteRefusal(t, response, http.StatusForbidden, "RESTRICTED_MEMBER")
					}
					if route.Sight == sightPath && !call.short {
						missingCall := f.missingCall(route, call)
						missing := f.serve(route, missingCall, login)
						if response.Code != missing.Code || sightNormalized(response.Body.String(), call) != sightNormalized(missing.Body.String(), missingCall) ||
							!sightSameHeaders(response.Header(), call, missing.Header(), missingCall) {
							t.Errorf("hidden/missing differ as %s: %d %s versus %d %s", login, response.Code, response.Body.String(), missing.Code, missing.Body.String())
						}
					}
					if route.Method == http.MethodGet && (strings.HasSuffix(route.Pattern, "/ci-verification") || strings.HasSuffix(route.Pattern, "/me/marks/{kind}/{id}")) {
						missingCall := call
						missingCall.sent = slices.Clone(call.sent)
						id := missingCall.sent[len(missingCall.sent)-1]
						absent := "00000000-0000-4000-8000-0000000000ff"
						if id == f.hidden.issue {
							absent = sightHidden + "-1999999999"
						}
						missingCall.target = strings.Replace(call.target, id, absent, 1)
						missingCall.sent[len(missingCall.sent)-1] = absent
						missing, missingObservation, missingExternal := relationshipExternalRead(t, tour, route, missingCall, login)
						if strings.HasSuffix(route.Pattern, "/ci-verification") && missing.Code == http.StatusNotFound {
							missingObservation.requireDeclaredForCall(t, route, ownerReads, login, true, missingExternal)
						}
						if strings.Contains(call.target, "/marks/agent/") {
							if err := relationshipOwnAgentPairError(route, call, missingCall, response, missing, f.hiddenSession); err != nil {
								t.Errorf("seeded own-agent hidden/absent read differs as %s: %v\nhidden: %d %s %v\nabsent: %d %s %v",
									login, err, response.Code, response.Body.String(), response.Result().Header,
									missing.Code, missing.Body.String(), missing.Result().Header)
							}
						} else if response.Code != http.StatusNotFound || response.Code != missing.Code ||
							sightNormalized(response.Body.String(), call) != sightNormalized(missing.Body.String(), missingCall) ||
							!sightSameHeaders(response.Header(), call, missing.Header(), missingCall) {
							t.Errorf("seeded hidden/missing read differs as %s: %d %s versus %d %s", login, response.Code, response.Body.String(), missing.Code, missing.Body.String())
						}
					}
					if response.Code < http.StatusBadRequest || route.Method == http.MethodGet && strings.HasSuffix(route.Pattern, "/ci-verification") && response.Code == http.StatusNotFound {
						observation.requireDeclaredForCall(t, route, ownerReads, login, true, external)
					}
				}
			}
			// These two refuse every person: the sight walk reads them as the run's signed worker.
			readsRunReport := name == latestReportReadRow || name == receiptReportReadRow
			if route.Method != http.MethodGet || relationshipServiceOnly(route) || readsRunReport {
				return
			}
			positive := requireKnownGlobalSightPositive(t, route)
			emptyCalls := relationshipReadCalls(t, f, route, f.empty)
			for index, call := range relationshipReadCalls(t, f, route, f.hidden) {
				response, observation, external := relationshipExternalRead(t, tour, route, call, sightControl)
				seededPositive := relationshipSightGraphPositive(t, f, route, call, response.Code, response.Body.Bytes())
				positive = seededPositive || positive
				if response.Code != http.StatusOK {
					if strings.HasSuffix(route.Pattern, "/ci-verification") || strings.HasSuffix(route.Pattern, "/me/marks/{kind}/{id}") {
						t.Errorf("seeded authorized read %s answered %d %s, want 200", call.target, response.Code, response.Body.String())
					}
					continue
				}
				observation.requireDeclaredForCall(t, route, ownerReads, sightControl, false, external)
				if external != nil {
					positive = true
				}
				if strings.HasSuffix(route.Pattern, "/ci-verification") {
					requireCIStamp(t, response, "7", "11")
					positive = true
				}
				if strings.HasSuffix(route.Pattern, "/me/marks/{kind}/{id}") {
					mark := decodeBody[markV2](t, response)
					if mark.ID != call.sent[len(call.sent)-1] {
						t.Errorf("authorized mark lost its seeded target: %s", response.Body.String())
					} else {
						marked := false
						switch mark.Kind {
						case "issue", "agent":
							marked = mark.Pinned != nil && *mark.Pinned
						case "document":
							marked = mark.ReadVersion != nil && *mark.ReadVersion == 1
						case "thread":
							marked = mark.ReadThrough != nil && *mark.ReadThrough != ""
						case "message":
							marked = mark.Dismissed != nil && *mark.Dismissed
						case "ask":
							marked = mark.SnoozedUntil != nil && *mark.SnoozedUntil != ""
						}
						if !marked {
							t.Errorf("authorized %s mark lost its seeded state: %s", mark.Kind, response.Body.String())
						}
						positive = positive || marked
					}
				}
				if len(heldMarkers(f.hiddenMarkers(), call, response.Body.String())) != 0 {
					positive = true
				}
				if index < len(emptyCalls) {
					empty := f.serve(route, emptyCalls[index], sightControl)
					if empty.Code == http.StatusOK {
						normalized := httptest.NewRecorder()
						normalized.Code = response.Code
						normalized.Body.WriteString(f.asEmpty(response.Body.String()))
						drive := readRowDrives[name]
						positive = positive || allPublicDifference(normalized, empty, drive.volatile) != ""
					}
				}
			}
			if !positive {
				t.Errorf("%s has no seeded authorized content: an empty or refused answer cannot prove hidden-row protection", name)
			}
		})
	}
}

func relationshipSeedReadControls(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	for _, login := range []string{sightControl, sightOutsider, sightRestricted} {
		seedExec(t, tour.database, "the control reader", `insert into people (email) values ($1) on conflict (email) do nothing`, login)
		seedExec(t, tour.database, "the reader's issue mark before the target becomes private", `
			insert into user_issue_state (login, issue_key, pinned, last_read_seq)
			values ($1, $2, true, 1) on conflict (login, issue_key) do update set pinned = true, last_read_seq = 1`,
			login, f.hidden.issue)
		seedExec(t, tour.database, "the reader's document mark", `
			insert into user_document_reads (login, artifact_id, version, read_at)
			values ($1, $2::uuid, 1, '2026-12-07T10:00:00Z') on conflict (login, artifact_id) do update set version = 1`,
			login, f.hidden.document)
		seedExec(t, tour.database, "the reader's comment thread mark", `
			insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
			values ($1, $2::uuid, 'comment', $3, $4, '2026-12-07T10:00:00Z')
			on conflict (login, thread_id) do update set read_through = excluded.read_through`,
			login, f.hidden.comment, sightHidden, f.hidden.issue)
		seedExec(t, tour.database, "the reader's message mark", `
			insert into user_agent_thread_dismissed (login, message_id, dismissed_at)
			values ($1, $2::uuid, '2026-12-07T10:00:00Z')
			on conflict (message_id, login) do update set dismissed_at = excluded.dismissed_at`,
			login, f.hidden.message)
		seedExec(t, tour.database, "the reader's ask mark", `
			insert into user_ask_snooze (login, ask_id, snoozed_until)
			values ($1, $2::uuid, now() + interval '1 hour')
			on conflict (login, ask_id) do update set snoozed_until = excluded.snoozed_until`,
			login, f.hidden.ask)
		for _, session := range []string{f.hiddenSession, "00000000-0000-4000-8000-0000000000ff"} {
			written := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v2/me/marks/agent/"+session,
				map[string]any{"pinned": true}, login)
			if written.Code != http.StatusOK {
				t.Fatalf("seed %s's own session pin: %d %s", login, written.Code, written.Body.String())
			}
			mark := decodeBody[markV2](t, written)
			if mark.Kind != "agent" || mark.ID != session || mark.Pinned == nil || !*mark.Pinned || mark.PinnedAt == nil {
				t.Fatalf("seed %s's own session pin: %s", login, written.Body.String())
			}
			seedExec(t, tour.database, "the reader's equally authored session pins", `
				insert into user_agent_pin (login, session_id, pinned_at)
				values ($1, $2, '2026-12-07T10:00:00Z')
				on conflict (login, session_id) do update set pinned_at = excluded.pinned_at`,
				login, session)
		}
		root := createThreadComment(t, tour.handler, f.hidden.issue, map[string]any{
			"body": "HIDDEN's relationship thread for " + login,
		}, login)
		reply := createThreadComment(t, tour.handler, f.hidden.issue, map[string]any{
			"body": "HIDDEN's unread relationship reply", "reply_to": root.ID,
		}, "alice")
		var lastReply, project string
		var unread bool
		if err := tour.database.Pool.QueryRow(t.Context(), `select last_reply_id::text, project_key, unread from user_threads where login = $1 and thread_id = $2::uuid`, login, root.ID).Scan(&lastReply, &project, &unread); err != nil || lastReply != reply.ID || project != sightHidden || !unread {
			t.Fatalf("%s's relationship thread is not its unread reply: reply=%s project=%s unread=%t error=%v", login, lastReply, project, unread, err)
		}
		f.walkValues["relationship-thread/"+login] = root.ID
		f.walkValues["relationship-reply/"+login] = reply.ID
		f.walkMarkers = append(f.walkMarkers, root.ID)
	}

	read, err := url.Parse(readRowDrives["GET /api/v2/merge-bot/groups"].target)
	if err != nil {
		t.Fatal(err)
	}
	repo := read.Query().Get("repo")
	day, err := time.Parse(time.DateOnly, read.Query().Get("day"))
	if err != nil {
		t.Fatal(err)
	}
	head := "relationship-HIDDEN-head"
	seedRelationshipHead(t, tour.database, repo, 7007, head, f.hiddenChild)
	rank := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: f.hiddenChild, Project: sightHidden}
	members := []mergebot.Member{{Number: 7007, Head: head, Rank: rank}}
	group := mergebot.Group{
		Repo: repo, ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(time.Hour),
		Judgement: storetest.Judgement(t, tour.database.Pool, day.Add(time.Hour)),
		BaseSHA:   "base", Members: members, Size: len(members), Mode: mergebot.ModePrint,
	}
	if recorded, err := mergebotstore.New(tour.database.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record the relationship control group: %t %v", recorded, err)
	}
	staging := stagingDayRow(t, tour.database, repo, day, members)
	seedExec(t, tour.database, "the relationship control journal layer", `
		insert into merge_bot_merges (repo, staging, action, main_before, intended_at, layers)
		values ($1, $2, 'merge', 'base', $3, jsonb_build_array(jsonb_build_object('number', 7007, 'head', $4::text, 'commit', '')))`,
		repo, staging, day, head)
	seedExec(t, tour.database, "the relationship control tree-check member", `
		insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, verdict, state, intended_at)
		values ($1, $2, 'merge_group', 'tree-control', 'refs/heads/queue', 'base',
			jsonb_build_array(jsonb_build_object('number', 7007, 'head', $4::text, 'position', 1)), 'runs_ci', 'ci_running', $3)`,
		repo, uuid.Must(uuid.NewV7()), day, head)
	seedExec(t, tour.database, "the relationship control merge-window decision", `
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
		values ($1, 7007, $2, 'push', 'github', $2, $3, $3, 'held', true, '[]', 'MERGEABLE')`, repo, head, day)
	seedExec(t, tour.database, "the relationship control merge-window label", `
		insert into merge_window_label_writes (repo, number, head, action, written_at, outcome)
		values ($1, 7007, $2, 'add', $3, 'written')`, repo, head, day)
	seedExec(t, tour.database, "the relationship control merge-window repository", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', $2, now() + make_interval(secs => $3))`,
		repo, []string{checknames.MergeWindowCheck}, runLeft(t).Seconds())
	seedExec(t, tour.database, "the relationship control merge-window tail", `
		insert into merge_window_queues (repo, read_at, entries)
		select repo, read_at, jsonb_build_array(jsonb_build_object('number', 7007, 'head', $2::text, 'position', 1, 'state', 'QUEUED'))
		from merge_window_repositories where repo = $1`, repo, head)
	tour.served.deps.MergeWindowRepos = append(tour.served.deps.MergeWindowRepos, repo)
	tour.served.deps.MergeWindowQueueCaps = mergewindow.QueueCaps{repo: 1}
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/installation",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"id": tourInstallation, "permissions": map[string]string{"actions": "read"}}))
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		compatibilityLegacyGitHubJSON(http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": "2099-01-01T00:00:00Z"}))
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/actions/workflows/"+mergeBotShadowWorkflow+"/runs",
		compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}}))
}

func relationshipReadCalls(t *testing.T, f *sightFixture, route apiRoute, of projectFixture) []sightCall {
	t.Helper()
	if route.Method != http.MethodGet {
		return f.calls(route, of)
	}
	switch {
	case strings.HasSuffix(route.Pattern, "/ci-verification"):
		head := ciVerificationHead()
		head.Owner, head.Repo, _ = strings.Cut(sightSnippetRepository, "/")
		return []sightCall{{target: route.Pattern + "?" + ciVerificationQueryValues(of.issue, head).Encode(), sent: []string{of.issue}}}
	case strings.HasSuffix(route.Pattern, "/me/marks/{kind}/{id}"):
		return relationshipMarkReadCalls(f, route, of)
	case strings.Contains(route.Pattern, "/merge-bot/"), strings.Contains(route.Pattern, "/merge-window/"):
		drive, held := readRowDrives[relationshipRouteName(route)]
		if !held || drive.target == "" {
			t.Fatalf("%s has no canonical aggregate request", relationshipRouteName(route))
		}
		return []sightCall{{target: drive.target}}
	}
	return f.calls(route, of)
}

// relationshipRuleEchoesPath reports whether response is the refusal of the route's caller rule, which names the project
// of the path's own key. A key of a project that does not exist then gets the same words with its own project in them.
func relationshipRuleEchoesPath(f *sightFixture, route apiRoute, call sightCall, login string, response *httptest.ResponseRecorder) bool {
	if !answersEveryBrowserItsRule(route) || !strings.Contains(call.target, "/"+sightHidden+"-") {
		return false
	}
	const absent = "ABSENT"
	absentCall := call
	absentCall.target = strings.ReplaceAll(call.target, "/"+sightHidden+"-", "/"+absent+"-")
	answer := f.serve(route, absentCall, login)
	return answer.Code == response.Code && answer.Body.String() == strings.ReplaceAll(response.Body.String(), sightHidden, absent)
}

func relationshipServiceOnly(route apiRoute) bool {
	return strings.HasSuffix(route.Pattern, "/covered-repositories") || strings.HasSuffix(route.Pattern, "/access/projects/{key}/repositories")
}

func TestRelationshipSurfaceKeepsEveryPublicCaller(t *testing.T) {
	t.Parallel()
	t.Run("comparison-controls", relationshipWriteComparisonControls)
	t.Run("every-mounted-read", func(t *testing.T) {
		world := newDriveWorld(t)
		pair := newAllPublicPairOn(t, world.rig.deps, world.raw)
		drives := maps.Clone(readRowDrives)
		maps.Copy(drives, getWriteDrives)
		var names []string
		for _, route := range relationshipDomainRoutes(t, pair.request.served) {
			if route.Method != http.MethodGet {
				continue
			}
			name := relationshipRouteName(route)
			if _, found := drives[name]; !found {
				t.Errorf("domain GET %s has no canonical read drive", name)
				continue
			}
			names = append(names, name)
		}
		writer := world.brokerSend("the relationship writing credential", world.writer)
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				drive := drives[name]
				target := world.fill(t, drive.target)
				baseline := pair.owner.serve(t, writer.request(t, target))
				pair.owner.awaitWork(t)
				request := pair.request.serve(t, writer.request(t, target))
				pair.request.awaitWork(t)
				if baseline.Code != max(http.StatusOK, drive.status) {
					t.Fatalf("owner control %s answered %d %s, want %d", name, baseline.Code, baseline.Body.String(), max(http.StatusOK, drive.status))
				}
				if difference := allPublicDifference(request, baseline, drive.volatile); difference != "" {
					t.Error(difference)
				}
			})
		}
		if len(names) == 0 {
			t.Fatal("compared no mounted relationship GET")
		}
	})
	t.Run("every-mounted-write", func(t *testing.T) {
		for _, test := range relationshipSurfaceCases(t, &server{}) {
			if test.route.Method == http.MethodGet {
				continue
			}
			name := relationshipRouteName(test.route)
			if test.step.Name != "" {
				name += ": " + test.step.Name
			}
			t.Run(name, func(t *testing.T) { relationshipCompareWrite(t, test) })
		}
	})
}

func relationshipCompareWrite(t *testing.T, test relationshipSurfaceCase) {
	t.Helper()
	source := storetest.Open(t)
	var sending tourRequest
	var seeded *routeTour
	t.Run("seed", func(t *testing.T) {
		seeded = newRouteTourOn(t, testServerOptions{store: source})
		sending = test.step.Setup(t, seeded)
		createTestProject(t, seeded.handler, "UNRELATED")
		awaitBackgroundWrites(t, seeded.served)
	})
	url := source.Pool.Config().ConnString()
	source.Pool.Close()
	completedURL := storetest.CopyOf(t, url)
	completed, err := store.Open(t.Context(), completedURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(completed.Pool.Close)
	if err := completed.FillKeys(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("fill the limited-member comparison seed: %v", err)
	}
	setKeyFillPaused(t, completed, false)
	requireKeyFillsDone(t, completed, "on the limited-member comparison seed", true)
	completed.Pool.Close()
	public := map[string]*httptest.ResponseRecorder{}
	writeKey := "relationship-write-" + uuid.NewString()
	publicRows := map[string]map[string][]string{}
	for _, unrelatedPrivate := range []bool{false, true} {
		for _, caller := range []string{"full", "limited", "body-session"} {
			t.Run(fmt.Sprintf("private=%t/%s", unrelatedPrivate, caller), func(t *testing.T) {
				seedURL := url
				if caller == "limited" {
					seedURL = completedURL
				}
				baselineURL := storetest.CopyOf(t, seedURL)
				requestURL := storetest.CopyOf(t, seedURL)
				changes := map[bool]map[string][]string{}
				serve := func(databaseURL string, asOwner bool) *httptest.ResponseRecorder {
					database, err := store.Open(t.Context(), databaseURL)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(database.Pool.Close)
					tour := newRouteTourOn(t, testServerOptions{store: database})
					relationshipBindTour(seeded, tour)
					request := relationshipCloneRequest(sending)
					if unrelatedPrivate {
						seedExec(t, database, "an unrelated private project", `update projects set owner = 'bob', visibility = 'private' where key = 'UNRELATED'`)
					}
					if caller == "limited" {
						seedExec(t, database, "a limited writer of all touched public projects", `
							insert into project_access (project_key, principal_kind, principal, added_by)
							select key, 'person', 'alice', '{"kind":"user","id":"alice"}'::jsonb
							from projects where key <> 'UNRELATED' on conflict do nothing;
							update people set member_kind = 'restricted' where email = 'alice'`)
						request.As = tourPerson("alice")
					}
					if caller == "body-session" {
						request = compatibilitySessionRequest(t, test.route, request, tourBearer("agent-token"))
						request.As = tourBearer("agent-token")
					}
					pair := newAllPublicPairOn(t, tour.served.deps, database)
					server := pair.request
					if asOwner {
						server = pair.owner
					}
					before := relationshipStoredRows(t, database)
					answer := server.serve(t, tour.request(t, test.route, request, writeKey))
					server.awaitWork(t)
					answer, changes[asOwner] = relationshipNormalizeWrite(t, before, relationshipStoredChanges(t, before, relationshipStoredRows(t, database)), answer, test, request)
					return answer
				}
				baseline := serve(baselineURL, true)
				request := serve(requestURL, false)
				if caller == "full" && baseline.Code != test.step.Status {
					t.Fatalf("authorized owner write answered %d %s, want %d", baseline.Code, baseline.Body.String(), test.step.Status)
				}
				if difference := allPublicDifference(request, baseline, nil); difference != "" {
					t.Error(difference)
				}
				relationshipSameStoredChanges(t, changes[false], changes[true])
				for role, response := range map[string]*httptest.ResponseRecorder{"owner": baseline, "request": request} {
					key := caller + "/" + role
					if !unrelatedPrivate {
						public[key] = response
						publicRows[key] = changes[role == "owner"]
					} else {
						if difference := allPublicDifference(response, public[key], nil); difference != "" {
							t.Errorf("an unrelated private project changed %s: %s", key, difference)
						}
						relationshipSameStoredChanges(t, changes[role == "owner"], publicRows[key])
					}
				}
			})
		}
	}
}

func relationshipRouteWriteGenerated(route apiRoute) []string {
	switch relationshipRouteName(route) {
	case "DELETE /api/v1/issues/{key}/claim", "DELETE /api/v2/issues/{key}/claim",
		"PATCH /api/v1/issues/{key}", "POST /api/v1/issues/{key}/status-writes", "POST /api/v2/issues/{key}/status-writes",
		"PUT /api/v1/settings/delivery", "PUT /api/v2/settings/delivery",
		"PATCH /api/v1/delivery/session-groups/{id}", "PATCH /api/v2/session-groups/{id}":
		return []string{"updated_at"}
	case "PATCH /api/v2/issues/{key}":
		return []string{"updated_at", "issue.updated_at", "changed.*.issue.updated_at"}
	case "PATCH /api/v2/me/marks/{kind}/{id}":
		return []string{"pinned_at", "read_at", "dismissed_at", "read_through"}
	case "POST /api/v1/delivery-rank", "POST /api/v2/delivery-rank",
		"POST /api/v1/projects/{key}/delivery-rank", "POST /api/v2/projects/{key}/delivery-rank":
		return []string{"read_at"}
	case "POST /api/v1/issues", "POST /api/v2/issues":
		return []string{"created_at", "updated_at", "primary_artifact_id"}
	case "POST /api/v1/issues/{key}/asks", "POST /api/v2/issues/{key}/asks":
		return []string{"id", "created_at"}
	case "POST /api/v1/issues/{key}/claim", "PUT /api/v2/issues/{key}/claim":
		return []string{"updated_at", "claim.at"}
	case "POST /api/v1/issues/{key}/results", "POST /api/v2/issues/{key}/results":
		return []string{"result.id", "result.created_at"}
	case "POST /api/v1/issues/{key}/status-change":
		return []string{"issue.updated_at", "changed.*.issue.updated_at"}
	case "POST /api/v1/priorities", "POST /api/v2/priorities":
		return []string{"made_at"}
	case "POST /api/v1/deploys":
		return []string{"deploy.id", "deploy.deployed_at", "deploy.recorded_at"}
	case "POST /api/v2/deploys":
		return []string{"id", "deployed_at", "recorded_at"}
	case "POST /api/v1/delivery/session-groups", "POST /api/v2/session-groups":
		return []string{"id", "created_at", "updated_at"}
	case "POST /api/v1/issues/{key}/constraints", "POST /api/v1/issues/{key}/risks",
		"POST /api/v1/issues/{key}/plan-reviews", "POST /api/v2/artifacts/{id}/plan-reviews":
		return []string{"id", "created_at"}
	case "POST /api/v1/issues/{key}/lenses", "POST /api/v2/issues/{key}/lenses":
		return []string{"id", "created_at", "findings.*.id"}
	case "POST /api/v1/issues/{key}/nodes/{id}/findings":
		return []string{"id", "block_id", "created_at"}
	case "POST /api/v1/issues/{key}/nodes/{id}/state", "POST /api/v1/issues/{key}/nodes/{id}/settle":
		return []string{"changed_at"}
	case "PUT /api/v1/issues/{key}/steps/{id}", "PUT /api/v2/issues/{key}/steps/{id}",
		"PUT /api/v1/issues/{key}/steps/{id}/rating", "PUT /api/v2/issues/{key}/steps/{id}/rating",
		"PUT /api/v1/issues/{key}/steps/{id}/experiment", "PUT /api/v2/issues/{key}/steps/{id}/experiment",
		"PUT /api/v1/issues/{key}/steps/{id}/commit-set", "PUT /api/v2/issues/{key}/steps/{id}/commit-set",
		"PUT /api/v1/issues/{key}/plans/{id}", "PUT /api/v2/issues/{key}/plans/{id}":
		return []string{"made_at", "changed_at"}
	case "PUT /api/v2/issues/{key}/runs/{run}/report":
		return []string{"id", "handoff_id"}
	case "PUT /api/v1/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
		"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}":
		return []string{"written_at"}
	case "PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}", "PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":
		return []string{"created_at"}
	case "POST /api/v1/projects/{key}/architecture-source/sync", "POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync":
		return []string{"last_sync_at"}
	case "POST /api/v1/projects/{key}/architecture-sources/sync":
		return []string{"*.last_sync_at"}
	case "POST /api/v2/projects/{key}/architecture-syncs":
		return []string{"items.*.last_sync_at"}
	}
	return nil
}

func relationshipWriteComparisonControls(t *testing.T) {
	const existing = "10000000-0000-4000-8000-000000000001"
	test := relationshipSurfaceCase{route: apiRoute{Method: http.MethodPost, Pattern: "/api/v2/session-groups"}}
	before := map[string]map[string]int{
		"graph_nodes": {`{"id":"` + existing + `","made_at":"2026-01-01T00:00:00Z"}`: 1},
	}
	fixture := func(id, at string) (*httptest.ResponseRecorder, map[string][]string) {
		response := httptest.NewRecorder()
		response.Code = http.StatusCreated
		response.Body.WriteString(fmt.Sprintf(`{"id":%q,"name":"Visible group","source":%q,"created_at":%q,"updated_at":%q,"write_recipients":{"known":true,"items":[{"target":"session:allowed"}],"event_ids":[41]}}`, id, existing, at, at))
		rows := map[string][]string{}
		rows["events"] = []string{fmt.Sprintf(`+{"id":41,"type":"group.created","created_at":%q,"payload":{"id":%q,"name":"Visible group"},"project_key":"OPEN","parties":["person:alice"]}`, at, id)}
		rows["graph_nodes"] = []string{fmt.Sprintf(`+{"id":%q,"kind":"group","source_event":41,"made_at":%q,"project_key":"OPEN","parties":["person:alice"]}`, id, at)}
		rows["graph_tuples"] = []string{fmt.Sprintf(`+{"seq":51,"source_event":41,"from_id":%q,"to_id":%q,"at":%q,"kind":"source","project_key":"OPEN"}`, id, existing, at)}
		rows["backlink_pending"] = []string{
			fmt.Sprintf(`+{"id":61,"kind":"graph_node","key":"group/%s#b1"}`, id),
			fmt.Sprintf(`+{"id":62,"kind":"graph_node","key":"group/%s#b2"}`, id),
		}
		return response, rows
	}
	normalize := func(response *httptest.ResponseRecorder, rows map[string][]string) (*httptest.ResponseRecorder, map[string][]string) {
		return relationshipNormalizeWrite(t, before, rows, response, test, tourRequest{Body: map[string]string{"source": existing}})
	}
	wantResponse, wantRows := fixture("20000000-0000-4000-8000-000000000001", "2026-02-01T00:00:00Z")
	wantResponse, wantRows = normalize(wantResponse, wantRows)
	gotResponse, gotRows := fixture("30000000-0000-4000-8000-000000000001", "2026-03-01T00:00:00Z")
	gotRows["backlink_pending"][0] = strings.Replace(gotRows["backlink_pending"][0], `"id":61`, `"id":62`, 1)
	gotRows["backlink_pending"][1] = strings.Replace(gotRows["backlink_pending"][1], `"id":62`, `"id":61`, 1)
	gotResponse, gotRows = normalize(gotResponse, gotRows)
	if difference := allPublicDifference(gotResponse, wantResponse, nil); difference != "" {
		t.Fatal(difference)
	}
	relationshipSameStoredChanges(t, gotRows, wantRows)
	controls := []struct {
		name, table, from, to string
	}{
		{"response-content", "", "Visible group", "Different group"},
		{"recipient", "", "session:allowed", "session:other"},
		{"event-routing", "events", `"project_key":"OPEN"`, `"project_key":"OTHER"`},
		{"event-content", "events", "Visible group", "Different group"},
		{"event-order", "events", `"id":41`, `"id":42`},
		{"stored-project-key", "graph_nodes", `"project_key":"OPEN"`, `"project_key":"OTHER"`},
		{"stored-party", "graph_nodes", "person:alice", "person:bob"},
		{"broken-generated-link", "graph_tuples", "30000000-0000-4000-8000-000000000001", "40000000-0000-4000-8000-000000000001"},
		{"existing-identity", "", existing, "50000000-0000-4000-8000-000000000001"},
		{"missing-clock", "", `"created_at":"2026-03-01T00:00:00Z"`, `"created_at":null`},
		{"different-clock-relationship", "", `"updated_at":"2026-03-01T00:00:00Z"`, `"updated_at":"2026-03-02T00:00:00Z"`},
		{"pending-identity-count", "backlink_pending", `"id":61`, `"id":63`},
	}
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			response, rows := fixture("30000000-0000-4000-8000-000000000001", "2026-03-01T00:00:00Z")
			if control.table == "" {
				response.Body = bytes.NewBufferString(strings.Replace(response.Body.String(), control.from, control.to, 1))
			} else {
				rows[control.table][0] = strings.Replace(rows[control.table][0], control.from, control.to, 1)
			}
			response, rows = normalize(response, rows)
			if allPublicDifference(response, wantResponse, nil) == "" && reflect.DeepEqual(rows, wantRows) {
				t.Fatal("meaningful change disappeared from the comparison")
			}
		})
	}
	t.Run("stored-row-count", func(t *testing.T) {
		response, rows := fixture("30000000-0000-4000-8000-000000000001", "2026-03-01T00:00:00Z")
		rows["graph_tuples"] = append(rows["graph_tuples"], rows["graph_tuples"][0])
		response, rows = normalize(response, rows)
		if allPublicDifference(response, wantResponse, nil) == "" && reflect.DeepEqual(rows, wantRows) {
			t.Fatal("extra stored row disappeared from the comparison")
		}
	})
}

func TestBacklinkCountsRespectEveryReader(t *testing.T) {
	t.Parallel()
	tour, ask, issue, besideIssue, hiddenIssue := relationshipCountFixture(t)
	ownerReads := relationshipDeclaredOwnerReads(t, tour.database)
	const limited = "count-limited@example.com"
	readers := []struct {
		login string
		want  int
	}{{"alice", 3}, {"bob", 1}, {limited, 1}}
	for _, consumer := range []struct{ name, path, pattern string }{
		{"ask", "/api/v2/asks/" + ask, "/api/v2/asks/{id}"},
		{"issue asks", "/api/v1/issues/" + issue + "/asks", "/api/v1/issues/{key}/asks"},
		{"ask list", "/api/v2/asks?project=COUNT", "/api/v2/asks"},
		{"open asks", "/api/v1/asks/open?project=COUNT", "/api/v1/asks/open"},
		{"Inbox", "/api/v1/inbox", "/api/v1/inbox"},
		{"unified Inbox", "/api/v2/me/inbox?waiting_on=anyone", "/api/v2/me/inbox"},
		{"issue", "/api/v1/issues/" + issue, "/api/v1/issues/{key}"},
		{"issue events", "/api/v1/issues/" + issue + "/events", "/api/v1/issues/{key}/events"},
	} {
		t.Run(consumer.name, func(t *testing.T) {
			var route apiRoute
			for _, mounted := range tour.served.routes() {
				if mounted.Method == http.MethodGet && mounted.Pattern == consumer.pattern {
					route = mounted
					break
				}
			}
			if route.Pattern == "" {
				t.Fatalf("no mounted route for %s", consumer.path)
			}
			for _, reader := range readers {
				observation := &relationshipSQLObservation{}
				response := tour.serve(relationshipObservedRequest(newDispatchRequest(t, http.MethodGet, consumer.path, nil, reader.login), observation))
				observation.requireDeclared(t, route, ownerReads, reader.login, false)
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s", consumer.name, reader.login, response.Code, response.Body.String())
				}
				if reader.login != "alice" && strings.Contains(response.Body.String(), hiddenIssue) {
					t.Errorf("%s names a hidden reference source: %s", consumer.name, response.Body.String())
				}
				if consumer.name == "open asks" {
					var listed struct {
						Count int `json:"count"`
						Asks  []struct {
							ID string `json:"id"`
						} `json:"asks"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
						t.Fatal(err)
					}
					if listed.Count != 1 || len(listed.Asks) != 1 || listed.Asks[0].ID != ask {
						t.Errorf("%s as %s lost the exact seeded open ask or its total: %s", consumer.name, reader.login, response.Body.String())
					}
					continue
				}
				counts := listedCounts(t, response.Body.Bytes(), []string{ask})
				if len(counts[ask]) == 0 {
					t.Fatalf("%s as %s returns no seeded ask count: %s", consumer.name, reader.login, response.Body.String())
				}
				for _, count := range counts[ask] {
					if count != reader.want {
						t.Errorf("%s as %s counts %d, want %d", consumer.name, reader.login, count, reader.want)
					}
				}
			}
		})
	}

	// The graph counts the issue's own document as a source, and whoever reads the issue sees it. The issue's /references
	// leave out what the issue links to itself.
	type place struct {
		path, member string
		document     int
	}
	listed := "/api/v2/references?to=" + url.QueryEscape("dispatch://"+issue)
	counts := []place{
		{"/api/v1/issues/" + issue, "referenced_by_count", 1},
		{"/api/v2/issues/" + issue + "?include=referenced_by_count", "referenced_by_count", 1},
	}
	every := append(slices.Clone(counts),
		place{"/api/v1/issues/" + issue + "/references?counts=only", "referenced_by_count", 0},
		place{"/api/v2/issues/" + issue + "/references?relation=linked_from", "total", 0},
		place{listed, "total", 1},
	)
	requireIssueCounts := func(when string, places []place, want map[string]int) {
		t.Run("the issue's own count "+when, func(t *testing.T) {
			for _, place := range places {
				for _, reader := range readers {
					response := dispatchRequest(t, tour.handler, http.MethodGet, place.path, nil, reader.login)
					var answer map[string]json.RawMessage
					var count *int
					if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil ||
						json.Unmarshal(answer[place.member], &count) != nil || count == nil {
						t.Fatalf("%s as %s gives no %s: %d %s", place.path, reader.login, place.member, response.Code, response.Body.String())
					}
					if want := want[reader.login] + place.document; *count != want {
						t.Errorf("%s as %s gives %s %d, want %d", place.path, reader.login, place.member, *count, want)
					}
				}
			}
		})
	}
	document, beside, hidden := "attached_to dispatch://"+issue+"/spec", "mentions dispatch://"+besideIssue, "mentions dispatch://"+hiddenIssue
	requireSources := func(when string, want map[string][]string) {
		t.Run("the issue's sources by name "+when, func(t *testing.T) {
			for _, reader := range readers {
				response := dispatchRequest(t, tour.handler, http.MethodGet, listed, nil, reader.login)
				requireTaken(t, listed+" as "+reader.login, response, http.StatusOK)
				var sources []string
				for _, edge := range decodeBody[struct {
					Items []struct {
						Kind string          `json:"kind"`
						Node model.GraphNode `json:"node"`
					} `json:"items"`
				}](t, response).Items {
					source, _, _ := strings.Cut(edge.Node.Ref, "/comment/")
					sources = append(sources, edge.Kind+" "+source)
				}
				slices.Sort(sources)
				if !slices.Equal(sources, want[reader.login]) {
					t.Errorf("%s as %s lists %q, want %q", listed, reader.login, sources, want[reader.login])
				}
			}
		})
	}
	requireIssueCounts("while a source is private", every, map[string]int{"alice": 2, "bob": 1, limited: 1})
	requireSources("while a source is private", map[string][]string{
		"alice": {document, beside, hidden}, "bob": {document, beside}, limited: {document, beside},
	})
	seedExec(t, tour.database, "public count source", `update projects set visibility = 'public' where key = 'COUNTSEC'`)
	requireIssueCounts("while every source is public", every, map[string]int{"alice": 2, "bob": 2, limited: 1})
	requireSources("while every source is public", map[string][]string{
		"alice": {document, beside, hidden}, "bob": {document, beside, hidden}, limited: {document, beside},
	})
	seedExec(t, tour.database, "private count source", `update projects set visibility = 'private' where key = 'COUNTSEC'`)
	for _, table := range []string{"refs", "comment_block_refs", "comment_blocks"} {
		seedExec(t, tour.database, "take the policies off "+table, `alter table `+table+` disable row level security`)
	}
	// The other places write the policy's rule into their own statements too, so they stay closed without it.
	requireIssueCounts("without the policies", counts, map[string]int{"alice": 2, "bob": 2, limited: 2})
}

func relationshipCountFixture(t *testing.T) (*routeTour, string, string, string, string) {
	t.Helper()
	tour := newRouteTour(t)
	createTestProject(t, tour.handler, "COUNT")
	createTestProject(t, tour.handler, "COUNTSEC")
	issue := createdIssue(t, "create visible count target", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "COUNT", "title": "Count target"}, "alice")).Key
	hidden := createdIssue(t, "create hidden count source", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "COUNTSEC", "title": "Hidden count source"}, "alice")).Key
	opened := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which source is visible?"}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the counted ask: %d %s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[writtenRecord](t, opened).ID
	beside := createdIssue(t, "create visible count source", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "COUNT", "title": "Visible count source"}, "alice")).Key
	toIssue := "dispatch://" + issue
	toAsk := toIssue + "/ask/" + ask
	for _, source := range []struct{ issue, body string }{
		{issue, "See " + toAsk}, {beside, "See " + toIssue}, {hidden, "See " + toAsk + " on " + toIssue},
	} {
		response := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+source.issue+"/comments", map[string]any{"body": source.body}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("comment on %s: %d %s", source.issue, response.Code, response.Body.String())
		}
	}
	privateComment := seedAuthorOnlyComment(t, tour.database, issue, model.Actor{Kind: "user", ID: "alice"}, "Author-only count source")
	seedExec(t, tour.database, "author-only backlink", `insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('comment', $1, 'mentions', 'ask', $2)`, privateComment, ask)
	seedMember(t, tour.database, tour.served.deps, "count-limited@example.com", "restricted", "COUNT")
	seedExec(t, tour.database, "private count source", `update projects set owner = 'alice', visibility = 'private' where key = 'COUNTSEC'`)
	worker := &refs.KeptCounts{Pool: tour.database.Pool}
	for range 500 {
		worked, err := worker.Pass(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return tour, ask, issue, beside, hidden
		}
	}
	t.Fatal("the counted references were still owed after 500 units of the kept-count worker")
	return tour, ask, issue, beside, hidden
}

func relationshipBindTour(source, target *routeTour) {
	source.github.mu.Lock()
	target.github.mu.Lock()
	target.github.answers = maps.Clone(source.github.answers)
	target.github.mu.Unlock()
	source.github.mu.Unlock()
	source.secrets.mu.Lock()
	target.secrets.mu.Lock()
	target.secrets.answers = maps.Clone(source.secrets.answers)
	target.secrets.mu.Unlock()
	source.secrets.mu.Unlock()
	source.brokerAnswersMu.Lock()
	answers := maps.Clone(source.brokerAnswers)
	source.brokerAnswersMu.Unlock()
	for token, answer := range answers {
		target.brokerSays(token, answer)
	}
}

func relationshipGraphArmProofs(t *testing.T) {
	t.Helper()
	tour := newRouteTour(t)
	arms := refstest.SeedGraphArms(t, tour.database)
	relationshipCompleteSeed(t, tour)
	createTestProject(t, tour.handler, "ARMHIDDEN")
	seedExec(t, tour.database, "the independently hidden arm endpoint project", `update projects set owner = 'alice', visibility = 'private' where key = 'ARMHIDDEN'`)
	consumers := relationshipConsumers(t, tour)
	for index, arm := range arms {
		t.Run(fmt.Sprintf("arm-%02d/%s/%s", index+1, arm.Table, arm.Kind), func(t *testing.T) {
			if arm.Table == "refs" {
				// The shared arm cites the issue that its own comment stands on, which a project hides together with the comment.
				arm.FromID = uuid.NewString()
				seedExec(t, tour.database, "a comment on another issue than the one it cites", `insert into comments (id, issue_key, author, body)
					values ($1::uuid, 'CORE-4', '{"kind":"user","id":"alice"}', 'A comment that cites another issue')`, arm.FromID)
				relationshipInsertMention(t, tour, arm, arm.ToKind, arm.ToID, false)
				relationshipNode(t, tour, arm.FromKind, arm.FromID, false)
			}
			alice := recordedReader(t, tour.database.Pool, model.Actor{Kind: "user", ID: "alice"})
			sourceNode, sourceFound, err := refs.Node(t.Context(), tour.database.Pool, alice, arm.FromKind, arm.FromID, false)
			if err != nil || !sourceFound {
				t.Fatalf("shared source endpoint is not resolvable: %+v %v", arm, err)
			}
			targetNode, targetFound, err := refs.Node(t.Context(), tour.database.Pool, alice, arm.ToKind, arm.ToID, true)
			if err != nil || !targetFound {
				t.Fatalf("shared target endpoint is not resolvable: %+v %v", arm, err)
			}
			ends := []string{"source", "target"}
			// A document's node names the document's own issue, and a project hides the two together.
			if arm.OnItsOwnItem() || arm.Table == "artifacts" {
				ends = []string{"both"}
			}
			for _, end := range ends {
				t.Run(end, func(t *testing.T) {
					if end != "target" {
						defer relationshipHideEndpoint(t, tour.database, arm.FromKind, arm.FromID)()
					}
					if end != "source" {
						defer relationshipHideEndpoint(t, tour.database, arm.ToKind, arm.ToID)()
					}
					for _, reader := range []struct {
						name       string
						open, want bool
					}{
						{"authorized-full", true, true},
						{"authorized-limited", false, true},
						{"outside-full", true, false},
						{"outside-limited", false, false},
					} {
						t.Run(reader.name, func(t *testing.T) {
							relationshipMountedArmReaders(t, tour, consumers, arm, sourceNode, targetNode, end, reader.want, reader.open)
						})
					}
				})
			}
		})
	}
}

func relationshipHideEndpoint(t *testing.T, database *store.Store, kind, id string) func() {
	t.Helper()
	if kind == "lens_block" {
		kind = "block"
	}
	if kind == "artifact" {
		if _, err := uuid.Parse(id); err == nil {
			if err := database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, id).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}
	}
	var before []byte
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select to_jsonb(n) from graph_nodes n where kind = $1 and id = $2`, kind, id).Scan(&before); err != nil {
		t.Fatalf("shared graph fixture has no %s/%s: %v", kind, id, err)
	}
	if _, err := tx.Exec(t.Context(), `update graph_nodes set subject_project = 'ARMHIDDEN', owner = null, subject_parties = null
		where kind = $1 and id = $2`, kind, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return func() {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `update graph_nodes n set subject_project = old.subject_project, owner = old.owner,
			subject_parties = old.subject_parties from jsonb_populate_record(null::graph_nodes, $1) old where n.kind = old.kind and n.id = old.id`, before); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func relationshipMountedArmReaders(t *testing.T, tour *routeTour, consumers []relationshipConsumer, arm refstest.GraphArmFixture, source, target model.GraphNode, hiddenEnd string, want, open bool) {
	t.Helper()
	login, kind := "arm-outside@example.com", "full"
	if want {
		login = "arm-authorized@example.com"
	}
	if !open {
		login = strings.Replace(login, "@", "-limited@", 1)
		kind = "restricted"
	}
	seedMember(t, tour.database, tour.served.deps, login, kind, "CORE")
	if want {
		seedMember(t, tour.database, tour.served.deps, login, kind, "ARMHIDDEN")
	}
	for _, direction := range []string{"in", "out"} {
		queried, other, parameter := target, source, "to"
		queriedHidden := hiddenEnd != "source"
		if direction == "out" {
			queried, other, parameter = source, target, "from"
			queriedHidden = hiddenEnd != "target"
		}
		if queried.Ref == "" {
			if queried.Kind != "session" {
				t.Fatalf("shared arm has no addressable endpoint: %+v", queried)
			}
			continue
		}
		for _, consumer := range consumers {
			if consumer.family != "graph" {
				continue
			}
			version := consumer.reader().Version
			path := consumer.reader().Pattern + "?" + url.Values{parameter: {queried.Ref}, "kind": {arm.Kind}}.Encode()
			response, payload := relationshipConsumerRead(t, tour, consumer, path, login)
			if !want && hiddenEnd == "target" && direction == "out" && arm.Kind == "part_of" &&
				slices.Contains([]string{"document_blocks", "comment_blocks", "message_blocks", "ask_blocks"}, arm.Table) {
				parent := target.ID
				missingParent := "00000000-0000-4000-8000-0000000000ff"
				if arm.Table == "document_blocks" {
					parent = strings.TrimPrefix(target.Ref, "dispatch://")
					missingParent = "MISSING-1999999999/spec"
				}
				if _, found, err := refs.Node(t.Context(), tour.database.Pool, recordedReader(t, tour.database.Pool, model.Actor{Kind: "user", ID: "alice"}), arm.ToKind, missingParent, true); err != nil || found {
					t.Fatalf("structural missing-parent control %s/%s exists or cannot be read: found=%t error=%v", arm.ToKind, missingParent, found, err)
				}
				missingRef := strings.Replace(queried.Ref, parent, missingParent, 1)
				if missingRef == queried.Ref {
					t.Fatalf("structural block address %q contains no parent %q", queried.Ref, parent)
				}
				missingPath := consumer.reader().Pattern + "?" + url.Values{parameter: {missingRef}, "kind": {arm.Kind}}.Encode()
				missing := relationshipConsumerGet(t, tour, consumer, missingPath, login)
				hiddenCall, missingCall := sightCall{sent: []string{parent}}, sightCall{sent: []string{missingParent}}
				if response.Code != http.StatusNotFound || missing.Code != response.Code ||
					sightNormalized(response.Body.String(), hiddenCall) != sightNormalized(missing.Body.String(), missingCall) ||
					!sightSameHeaders(response.Header(), hiddenCall, missing.Header(), missingCall) {
					t.Errorf("%s hidden-parent response %d %s differs from missing parent %d %s",
						path, response.Code, response.Body.String(), missing.Code, missing.Body.String())
				}
				continue
			}
			if !want && queriedHidden {
				if response.Code != http.StatusNotFound {
					t.Errorf("%s hidden endpoint status=%d body=%s, want 404", path, response.Code, response.Body.String())
				}
				continue
			}
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s status=%d body=%s", path, login, response.Code, response.Body.String())
			}
			var decoded map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			edges := decoded["edges"]
			if version == apiV2 {
				edges = decoded["items"]
			}
			var rows []struct {
				Kind string          `json:"kind"`
				Node model.GraphNode `json:"node"`
			}
			if err := json.Unmarshal(edges, &rows); err != nil {
				t.Fatalf("%s has no edge collection: %v %s", path, err, response.Body.String())
			}
			found, disclosed := false, false
			for _, row := range rows {
				found = found || row.Kind == arm.Kind && row.Node.ID == other.ID
				disclosed = disclosed || other.Ref != "" && row.Node.Ref == other.Ref
			}
			if found != want {
				t.Errorf("%s as %s seeded edge present=%t want=%t: %s", path, login, found, want, response.Body.String())
			}
			if !want && (disclosed || relationshipJSONNamesReference(t, payload, other.Ref, tour.served.deps.Origins)) {
				t.Errorf("%s exposes hidden endpoint address %s: %s", path, other.Ref, payload)
			}
		}
	}
	hidden := source
	if hiddenEnd == "target" {
		hidden = target
	}
	for _, endpoint := range []struct {
		node   model.GraphNode
		hidden bool
	}{{source, hiddenEnd != "target"}, {target, hiddenEnd != "source"}} {
		if endpoint.node.Ref == "" {
			continue
		}
		for _, consumer := range consumers {
			if consumer.family != "targets" {
				continue
			}
			version := consumer.reader().Version
			path := consumer.reader().Pattern + "?" + url.Values{"ref": {endpoint.node.Ref}}.Encode()
			response, payload := relationshipConsumerRead(t, tour, consumer, path, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s status=%d %s", path, response.Code, response.Body.String())
			}
			var decoded map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			members := decoded["targets"]
			if version == apiV2 {
				members = decoded["items"]
			}
			var rows []struct {
				Name string `json:"name"`
				Gone bool   `json:"gone"`
			}
			if err := json.Unmarshal(members, &rows); err != nil || len(rows) != 1 {
				t.Fatalf("%s target shape=%s error=%v", path, members, err)
			}
			if endpoint.hidden && !want {
				if !rows[0].Gone || rows[0].Name != "" {
					t.Errorf("%s disclosed hidden target: %s", path, response.Body.String())
				}
			} else if rows[0].Gone {
				t.Errorf("%s lost authorized positive target: %s", path, response.Body.String())
			}
			if !want {
				scanned := payload
				if endpoint.hidden {
					var err error
					scanned, err = relationshipTargetScan(consumer, payload, endpoint.node.Ref)
					if err != nil {
						t.Fatalf("%s has no exact hidden-target echo: %v: %s", path, err, payload)
					}
				}
				if relationshipJSONNamesReference(t, scanned, hidden.Ref, tour.served.deps.Origins) {
					t.Errorf("%s exposes hidden endpoint address %s: %s", path, hidden.Ref, payload)
				}
			}
		}
	}
}

func relationshipTargetScan(consumer relationshipConsumer, payload json.RawMessage, address string) (json.RawMessage, error) {
	var envelope map[string]any
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, err
	}
	answer := envelope
	if consumer.member != nil {
		items, ok := envelope["items"].([]any)
		if !ok || len(items) != 1 {
			return nil, fmt.Errorf("wrapped target read has no single item")
		}
		member, ok := items[0].(map[string]any)
		if !ok || member["status"] != float64(http.StatusOK) {
			return nil, fmt.Errorf("wrapped target read has no successful member")
		}
		expectedRead := consumer.reader().Pattern + "?" + url.Values{"ref": {address}}.Encode()
		if member["read"] != expectedRead {
			return nil, fmt.Errorf("wrapped target read names %v, want %s", member["read"], expectedRead)
		}
		answer, ok = member["body"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("wrapped target read has no JSON object body")
		}
	}
	collection := "targets"
	if consumer.reader().Version == apiV2 {
		collection = "items"
	}
	rows, ok := answer[collection].([]any)
	if !ok || len(rows) != 1 {
		return nil, fmt.Errorf("target read has no single %s record", collection)
	}
	row, ok := rows[0].(map[string]any)
	ref, parsed := text.ParseRef(address, text.Origins{})
	if !ok || !parsed || row["ref"] != address || row["kind"] != ref.Kind || row["gone"] != true || row["name"] != "" {
		return nil, fmt.Errorf("target read is not the exact requested hidden identity")
	}
	row["ref"] = "<requested target>"
	return json.Marshal(envelope)
}

func relationshipJSONNamesReference(t *testing.T, raw json.RawMessage, address string, origins text.Origins) bool {
	t.Helper()
	if address == "" {
		return false
	}
	wanted, ok := text.ParseRef(address, origins)
	if !ok {
		t.Fatalf("hidden endpoint has no canonical reference: %q", address)
	}
	wanted.Pin = 0
	contains := func(value string) bool {
		for _, span := range text.ReferenceSpans(value) {
			named, ok := text.ParseRef(text.SpanReference(value, span[0], span[1]), origins)
			named.Pin = 0
			if ok && named == wanted {
				return true
			}
		}
		return false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	var visit func(any) bool
	visit = func(value any) bool {
		switch value := value.(type) {
		case string:
			return contains(value)
		case []any:
			return slices.ContainsFunc(value, visit)
		case map[string]any:
			for key, inner := range value {
				if contains(key) || visit(inner) {
					return true
				}
			}
		}
		return false
	}
	return visit(value)
}

func TestRelationshipGraphScanKeepsEveryPayloadReference(t *testing.T) {
	t.Parallel()
	const child = "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111"
	for _, test := range []struct {
		name, address, body string
		want                bool
	}{
		{"whole-endpoint", "dispatch://CORE-1", `{"edges":[{"node":{"ref":"dispatch://CORE-1"}}]}`, true},
		{"child-is-not-parent", "dispatch://CORE-1", `{"edges":[{"node":{"ref":"` + child + `"}}]}`, false},
		{"parent-copy-beside-child", "dispatch://CORE-1", `{"edges":[{"node":{"ref":"` + child + `","copy":"dispatch://CORE-1"}}]}`, true},
		{"unexpected-child", child, `{"node":{"ref":"dispatch://CORE-2"},"edges":[{"node":{"ref":"` + child + `"}}]}`, true},
		{"unexpected-key", child, `{"metadata":{"` + child + `":"copied"}}`, true},
		{"copied-excerpt", child, `{"edges":[{"excerpt":{"text":"Read ` + child + ` for the decision."}}]}`, true},
		{"copied-metadata", child, `{"metadata":{"copies":[{"text":"` + child + `"}]}}`, true},
		{"queried-node-copy", child, `{"node":{"metadata":{"copy":"` + child + `"}},"edges":[]}`, true},
		{"escaped-copy", child, `{"copy":"\u0064ispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111"}`, true},
		{"pinned-copy", "dispatch://CORE-1/spec#b-b1", `{"copy":"dispatch://CORE-1/spec#b-b1@v2"}`, true},
		{"unrelated-child", child, `{"copy":"dispatch://CORE-1/comment/22222222-2222-4222-8222-222222222222"}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := relationshipJSONNamesReference(t, json.RawMessage(test.body), test.address, text.Origins{}); got != test.want {
				t.Errorf("reference disclosure=%t want=%t for %s in %s", got, test.want, test.address, test.body)
			}
		})
	}
	t.Run("target-echo-controls", func(t *testing.T) {
		v1 := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/reference-targets"}, Version: apiV1}
		v2 := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/reference-targets"}, Version: apiV2}
		for _, consumer := range []relationshipConsumer{
			{route: v1, family: "targets"}, {route: v2, family: "targets"},
			{route: apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/reference-reads"}, Version: apiV1}, family: "targets", member: &v1},
			{route: apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/reference-reads"}, Version: apiV2}, family: "targets", member: &v1},
		} {
			t.Run(consumer.name(), func(t *testing.T) {
				for _, test := range []struct {
					name, rows    string
					wantErr, leak bool
				}{
					{"exact-echo", `[{"ref":"dispatch://CORE-1","kind":"issue","name":"","gone":true}]`, false, false},
					{"copied-echo", `[{"ref":"dispatch://CORE-1","kind":"issue","name":"","gone":true,"copy":"dispatch://CORE-1"}]`, false, true},
					{"copied-key", `[{"ref":"dispatch://CORE-1","kind":"issue","name":"","gone":true,"dispatch://CORE-1":"copy"}]`, false, true},
					{"wrong-id", `[{"ref":"dispatch://CORE-2","kind":"issue","name":"","gone":true}]`, true, false},
					{"wrong-kind", `[{"ref":"dispatch://CORE-1","kind":"comment","name":"","gone":true}]`, true, false},
					{"named-target", `[{"ref":"dispatch://CORE-1","kind":"issue","name":"private","gone":true}]`, true, false},
					{"present-target", `[{"ref":"dispatch://CORE-1","kind":"issue","name":"","gone":false}]`, true, false},
					{"missing-target", `[]`, true, false},
					{"extra-target", `[{"ref":"dispatch://CORE-1","kind":"issue","name":"","gone":true},{"ref":"dispatch://CORE-2","kind":"issue","name":"","gone":true}]`, true, false},
				} {
					t.Run(test.name, func(t *testing.T) {
						collection := "targets"
						if consumer.reader().Version == apiV2 {
							collection = "items"
						}
						body := json.RawMessage(`{"` + collection + `":` + test.rows + `}`)
						payload := body
						if consumer.member != nil {
							var err error
							payload, err = json.Marshal(map[string]any{"items": []any{map[string]any{
								"read": consumer.reader().Pattern + "?" + url.Values{"ref": {"dispatch://CORE-1"}}.Encode(), "status": http.StatusOK, "body": body,
							}}})
							if err != nil {
								t.Fatal(err)
							}
						}
						scanned, err := relationshipTargetScan(consumer, payload, "dispatch://CORE-1")
						if (err != nil) != test.wantErr {
							t.Fatalf("target scan error=%v wantErr=%t", err, test.wantErr)
						}
						if err == nil && relationshipJSONNamesReference(t, scanned, "dispatch://CORE-1", text.Origins{}) != test.leak {
							t.Errorf("target copied-reference detection want=%t: %s", test.leak, scanned)
						}
					})
				}
			})
		}
	})
}

func relationshipStoredRows(t *testing.T, database *store.Store) map[string]map[string]int {
	t.Helper()
	names := append(store.RowSecurityRelations("relationships"), "events")
	out := map[string]map[string]int{}
	for _, name := range names {
		if table := store.RowSecurityClasses[name]; table.View {
			continue
		}
		rows, err := database.Pool.Query(t.Context(), `select to_jsonb(t)::text from `+pgx.Identifier{"public", name}.Sanitize()+` t`)
		if err != nil {
			t.Fatal(err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		out[name] = map[string]int{}
		for _, value := range values {
			out[name][value]++
		}
	}
	return out
}

func relationshipStoredChanges(t *testing.T, before, after map[string]map[string]int) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for table, rows := range after {
		for value, count := range rows {
			for range max(0, count-before[table][value]) {
				out[table] = append(out[table], "+"+value)
			}
		}
		for value, count := range before[table] {
			for range max(0, count-rows[value]) {
				out[table] = append(out[table], "-"+value)
			}
		}
	}
	return out
}

func relationshipGeneratedMembers(value any, path []string, collect func(string)) {
	if len(path) == 0 {
		if text, ok := value.(string); ok {
			collect(text)
		}
		return
	}
	switch node := value.(type) {
	case map[string]any:
		relationshipGeneratedMembers(node[path[0]], path[1:], collect)
	case []any:
		if path[0] == "*" {
			for _, child := range node {
				relationshipGeneratedMembers(child, path[1:], collect)
			}
		}
	}
}

func relationshipNormalizeWrite(t *testing.T, before map[string]map[string]int, changes map[string][]string, response *httptest.ResponseRecorder, test relationshipSurfaceCase, request tourRequest) (*httptest.ResponseRecorder, map[string][]string) {
	t.Helper()
	held := map[string]bool{}
	keep := func(encoded []byte) {
		for _, id := range readerUUIDPattern.FindAll(encoded, -1) {
			held[string(id)] = true
		}
		for _, clock := range readerTimePattern.FindAll(encoded, -1) {
			at, err := time.Parse(time.RFC3339Nano, string(clock))
			if err != nil {
				t.Fatal(err)
			}
			held[at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)] = true
		}
	}
	for _, rows := range before {
		for row := range rows {
			keep([]byte(row))
		}
	}
	input, err := json.Marshal([]any{request.Path, request.Query, request.Body, request.Header})
	if err != nil {
		t.Fatal(err)
	}
	keep(input)
	generated := [][]byte{}
	collect := func(value string) {
		for _, id := range readerUUIDPattern.FindAllString(value, -1) {
			if !held[id] {
				generated = append(generated, []byte(id))
			}
		}
		for _, clock := range readerTimePattern.FindAllString(value, -1) {
			at, err := time.Parse(time.RFC3339Nano, clock)
			if err != nil {
				t.Fatal(err)
			}
			clock = at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
			if !held[clock] {
				generated = append(generated, []byte(clock))
			}
		}
	}
	var body any
	bodyJSON := len(response.Body.Bytes()) != 0 && json.Unmarshal(response.Body.Bytes(), &body) == nil
	if bodyJSON {
		for _, path := range relationshipRouteWriteGenerated(test.route) {
			relationshipGeneratedMembers(body, strings.Split(path, "."), collect)
		}
	}
	type changedRow struct {
		table string
		sign  byte
		value map[string]any
		order string
	}
	var changed []changedRow
	for _, table := range slices.Sorted(maps.Keys(changes)) {
		for _, encoded := range changes[table] {
			var row map[string]any
			decoder := json.NewDecoder(strings.NewReader(encoded[1:]))
			decoder.UseNumber()
			if err := decoder.Decode(&row); err != nil {
				t.Fatal(err)
			}
			order := encoded[1:]
			if table == "events" {
				order = fmt.Sprintf("%020s", row["id"])
			} else if table == "graph_nodes" {
				order = fmt.Sprintf("%020s/%s/%s", row["source_event"], row["kind"], readerUUIDPattern.ReplaceAllString(order, "<uuid>"))
			}
			changed = append(changed, changedRow{table, encoded[0], row, order})
		}
	}
	slices.SortStableFunc(changed, func(a, b changedRow) int {
		if order := strings.Compare(a.table, b.table); order != 0 {
			return order
		}
		return strings.Compare(a.order, b.order)
	})
	for _, row := range changed {
		if row.sign != '+' {
			continue
		}
		for _, path := range relationshipStoredGenerated(test, row.table, row.value) {
			relationshipGeneratedMembers(row.value, strings.Split(path, "."), collect)
		}
	}
	normalizer := newReaderNormalizer(t, generated)
	normalize := func(encoded []byte) []byte {
		encoded = readerUUIDPattern.ReplaceAllFunc(encoded, func(id []byte) []byte {
			if replacement, ok := normalizer.ids[string(id)]; ok {
				return []byte(replacement)
			}
			return id
		})
		return readerTimePattern.ReplaceAllFunc(encoded, func(clock []byte) []byte {
			at, err := time.Parse(time.RFC3339Nano, string(clock))
			if err != nil {
				t.Fatal(err)
			}
			if replacement, ok := normalizer.times[at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)]; ok {
				return []byte(replacement)
			}
			return clock
		})
	}
	answer := httptest.NewRecorder()
	answer.Code = response.Code
	maps.Copy(answer.Header(), response.Header())
	answer.Body = bytes.NewBuffer(normalize(response.Body.Bytes()))
	out := map[string][]string{}
	for _, row := range changed {
		if row.table == "backlink_pending" && row.sign == '+' {
			identity, err := json.Marshal(row.value["id"])
			if err != nil {
				t.Fatal(err)
			}
			out["backlink_pending identities"] = append(out["backlink_pending identities"], string(row.sign)+string(identity))
			row.value["id"] = "<generated pending identity>"
		}
		encoded, err := json.Marshal(row.value)
		if err != nil {
			t.Fatal(err)
		}
		out[row.table] = append(out[row.table], string(row.sign)+string(normalize(encoded)))
	}
	for _, rows := range out {
		slices.Sort(rows)
	}
	return answer, out
}

func relationshipStoredGenerated(test relationshipSurfaceCase, table string, row map[string]any) []string {
	switch table {
	case "events":
		paths := []string{"created_at"}
		switch row["type"] {
		case "ask.opened":
			paths = append(paths, "payload.id", "payload.created_at")
		case "comment.created":
			paths = append(paths, "payload.id", "payload.created_at")
		case "issue.created":
			paths = append(paths, "payload.created_at", "payload.updated_at", "payload.primary_artifact_id")
		case "issue.updated":
			paths = append(paths, "payload.updated_at")
		case "issue.claimed":
			paths = append(paths, "payload.claim.at")
		case "result.recorded":
			paths = append(paths, "payload.result_id")
		case "handoff.recorded":
			paths = append(paths, "payload.handoff_id")
		case report.Event:
			paths = append(paths, "payload.receipt")
		case "settings.architecture_source.updated":
			paths = append(paths, "payload.source.created_at")
		}
		return paths
	case "graph_nodes":
		return []string{"id", "made_at"}
	case "workflow_nodes", "priority_nodes":
		return []string{"made_at"}
	case "graph_tuples", "workflow_tuples", "priority_tuples":
		return []string{"at"}
	case "workflow_run_reports":
		return []string{"id", "handoff_id"}
	case "comment_block_refs", "refs":
		return []string{"created_at"}
	case "delivery_changes":
		return []string{"at"}
	case "ci_check_map_heads":
		return []string{"updated_at"}
	case "ci_check_maps":
		return []string{"imported_at"}
	case "deploys":
		if strings.Contains(test.route.Pattern, "/deploys") {
			return []string{"recorded_at", "deployed_at"}
		}
	case "delivery_session_groups":
		if strings.Contains(test.route.Pattern, "/session-groups") {
			return []string{"created_at", "updated_at"}
		}
	case "delivery_settings":
		if strings.HasSuffix(test.route.Pattern, "/settings/delivery") {
			return []string{"updated_at"}
		}
	}
	return nil
}

func relationshipSameStoredChanges(t *testing.T, got, want map[string][]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(want)) {
		if !slices.Equal(got[table], want[table]) {
			t.Errorf("request/owner meaningful stored rows differ in %s:\nrequest: %v\nowner: %v", table, got[table], want[table])
		}
	}
	for table := range got {
		if _, held := want[table]; !held && len(got[table]) != 0 {
			t.Errorf("request alone changed %s: %v", table, got[table])
		}
	}
}
