package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

type graphStoredEndpoint struct {
	name, address string
}

type graphStoredWrite struct {
	name, path, key string
	body            any
	first           *httptest.ResponseRecorder
	endpoints       []graphStoredEndpoint
}

func TestGraphStoredAnswersDeclareEveryMountedFamily(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"/api/v1/issues/{key}/lenses":                             false,
		"/api/v2/issues/{key}/lenses":                             false,
		"/api/v1/issues/{key}/nodes/{id}/findings":                false,
		"/api/v1/issues/{key}/risks":                              false,
		"/api/v1/issues/{key}/constraints":                        false,
		"/api/v1/issues/{key}/nodes/{id}/pointers":                false,
		"/api/v1/issues/{key}/nodes/{id}/state":                   false,
		"/api/v1/issues/{key}/nodes/{id}/settle":                  false,
		"/api/v1/issues/{key}/artifacts/{slug}/premortem-convert": false,
	}
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodPost {
			continue
		}
		switch route.Shape.Response.(type) {
		case lensInvoked, lensFinding, riskWritten, constraintRead, pointerWritten, nodeStateWritten, PremortemReport:
		default:
			continue
		}
		if _, named := want[route.Pattern]; !named {
			t.Errorf("graph saved-answer family has an unaccounted mount: %s %s", route.Method, route.Pattern)
		}
		want[route.Pattern] = true
		if !keyedMethod(route) || route.AuthorizeStoredAnswer == nil {
			t.Errorf("%s %s has no keyed saved-answer admission", route.Method, route.Pattern)
		}
	}
	for path, mounted := range want {
		if !mounted {
			t.Errorf("graph saved-answer census lost POST %s", path)
		}
	}
}

func TestGraphStoredAnswersRequireEverySavedNode(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	createTestProject(t, rig.handler, "KEYHIDDEN")
	graphStoredSetPrivate(t, rig.database, true)
	trigger := rig.invoke(rig.spec, "inversion", "alice", nil)
	premortem := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
	under := "/api/v1/issues/" + rig.issue
	var writes []graphStoredWrite
	capture := func(name, path string, body any, status int) *graphStoredWrite {
		t.Helper()
		key := "graph-stored-" + name
		first := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
		requireTaken(t, "write "+name, first, status)
		if replayed(first) {
			t.Fatalf("%s replayed on its first request", name)
		}
		writes = append(writes, graphStoredWrite{name: name, path: path, key: key, body: body, first: first})
		return &writes[len(writes)-1]
	}
	for _, version := range []string{"v1", "v2"} {
		written := capture("lens-"+version, "/api/"+version+"/issues/"+rig.issue+"/lenses", map[string]any{
			"on": rig.requirement, "kind": "trade-off", "verdict": "Keep the saved verdict.",
			"findings": []string{"Keep the saved finding."}, "triggered_by": trigger.Address,
		}, http.StatusCreated)
		answer := decodeBody[lensInvoked](t, written.first)
		if answer.TriggeredBy == nil || len(answer.Findings) != 1 {
			t.Fatalf("the invocation lost its trigger or finding: %s", written.first.Body)
		}
		written.endpoints = []graphStoredEndpoint{
			{"primary", answer.Address}, {"kind", "dispatch://lens_kind/trade-off"},
			{"on", answer.On}, {"triggered-by", *answer.TriggeredBy}, {"finding", answer.Findings[0].Address},
		}
	}
	finding := capture("finding", under+nodePath(premortem.Address, "findings"), map[string]any{"text": "A saved independent finding."}, http.StatusCreated)
	found := decodeBody[lensFinding](t, finding.first)
	finding.endpoints = []graphStoredEndpoint{{"primary", found.Address}, {"lens", found.Lens}}

	risk := capture("risk", under+"/risks", map[string]any{
		"lens": premortem.Address, "heading": "The saved risk", "early_warning": "A check disappears.",
		"prevention": "Keep its protection.", "prevented_by": rig.otherIssueCheck,
	}, http.StatusCreated)
	risky := decodeBody[riskWritten](t, risk.first)
	if !slices.Equal(risky.PreventedBy, []string{rig.otherIssueCheck}) {
		t.Fatalf("risk lost its cross-issue prevention: %s", risk.first.Body)
	}
	risk.endpoints = []graphStoredEndpoint{{"primary", risky.Address}, {"lens", risky.Lens}, {"cross-issue-check", risky.PreventedBy[0]}}

	constraint := capture("constraint", under+"/constraints", map[string]any{"standard": "Saved standard", "reference": "Saved source"}, http.StatusCreated)
	constrained := decodeBody[constraintRead](t, constraint.first)
	constraint.endpoints = []graphStoredEndpoint{{"primary", constrained.Address}}

	point := capture("pointer", under+nodePath(risky.Address, "pointers"), map[string]any{
		"kind": "prevented_by", "action": "retarget", "from": rig.otherIssueCheck, "to": rig.check,
	}, http.StatusOK)
	pointed := decodeBody[pointerWritten](t, point.first)
	if pointed.From == nil {
		t.Fatalf("the pointer retarget lost its old endpoint: %s", point.first.Body)
	}
	point.endpoints = []graphStoredEndpoint{{"primary", pointed.Node.Address}, {"to", pointed.To.Address}, {"cross-issue-from", pointed.From.Address}}

	constrain := capture("constrained-pointer", under+nodePath(rig.requirement, "pointers"), map[string]any{
		"kind": "constrained_by", "action": "append", "to": constrained.Address,
	}, http.StatusOK)
	constraintPointer := decodeBody[pointerWritten](t, constrain.first)
	constrain.endpoints = []graphStoredEndpoint{{"primary", constraintPointer.Node.Address}, {"to", constraintPointer.To.Address}}

	stateLens := rig.invoke(rig.spec, "botec", "alice", nil)
	state := capture("state", under+nodePath(stateLens.Address, "state"), map[string]any{"state": "proposed"}, http.StatusOK)
	state.endpoints = []graphStoredEndpoint{{"primary", decodeBody[nodeStateWritten](t, state.first).Node.Address}}
	settle := capture("settle", under+nodePath(stateLens.Address, "settle"), map[string]any{}, http.StatusOK)
	settle.endpoints = []graphStoredEndpoint{{"primary", decodeBody[nodeStateWritten](t, settle.first).Node.Address}}

	conversionPath := under + "/artifacts/" + rig.slug + "/premortem-convert"
	dryRun := capture("conversion-dry-run", conversionPath, map[string]any{"prevented_by": rig.premortemMap(), "dry_run": true}, http.StatusOK)
	dry := decodeBody[PremortemReport](t, dryRun.first)
	if !dry.DryRun || dry.Lens.Address != nil {
		t.Fatalf("the dry run invented a written lens: %s", dryRun.first.Body)
	}
	dryRun.endpoints = []graphStoredEndpoint{{"document", dry.Document.Address}, {"kind", "dispatch://lens_kind/pre-mortem"}}
	for _, risk := range dry.Risks {
		for index, check := range risk.PreventedBy {
			dryRun.endpoints = append(dryRun.endpoints, graphStoredEndpoint{fmt.Sprintf("risk-%d-check-%d", risk.Number, index), check})
		}
	}
	conversion := capture("conversion", conversionPath, map[string]any{"prevented_by": rig.premortemMap()}, http.StatusOK)
	converted := decodeBody[PremortemReport](t, conversion.first)
	if converted.Lens.Address == nil || converted.Document.MovedTo == nil || len(converted.Risks) != 11 {
		t.Fatalf("conversion lost its written nodes: %s", conversion.first.Body)
	}
	conversion.endpoints = []graphStoredEndpoint{
		{"document", converted.Document.Address}, {"moved-to", *converted.Document.MovedTo},
		{"kind", "dispatch://lens_kind/pre-mortem"},
	}
	for _, risk := range converted.Risks {
		if risk.Address == nil {
			t.Fatalf("conversion risk %d has no address", risk.Number)
		}
		conversion.endpoints = append(conversion.endpoints, graphStoredEndpoint{fmt.Sprintf("risk-%d", risk.Number), *risk.Address})
		for index, check := range risk.PreventedBy {
			conversion.endpoints = append(conversion.endpoints, graphStoredEndpoint{fmt.Sprintf("risk-%d-check-%d", risk.Number, index), check})
		}
	}
	awaitSettledDocuments(t, rig.database)
	for _, written := range writes {
		t.Run(written.name, func(t *testing.T) {
			send := func() *httptest.ResponseRecorder {
				return keyedRequest(t, rig.handler, http.MethodPost, written.path, written.body, "alice", written.key)
			}
			kept := graphStoredKey(t, rig.database, written.key)
			mutations := graphStoredMutationCounts(t, rig.database)
			keyedReplaySameAnswer(t, written.first, send(), nil)
			for _, endpoint := range written.endpoints {
				t.Run(endpoint.name, func(t *testing.T) {
					for _, protection := range []string{"source-copy", "author"} {
						t.Run(protection, func(t *testing.T) {
							restore := graphStoredHideNode(t, rig.database, endpoint.address, protection)
							defer restore()
							requireTaken(t, "the containing issue stays readable", dispatchRequest(t, rig.handler, http.MethodGet, under, nil, "alice"), http.StatusOK)
							hidden := send()
							keyedReplayRequireWithheld(t, written.first, hidden)
							if graphStoredKey(t, rig.database, written.key) != kept || graphStoredMutationCounts(t, rig.database) != mutations {
								t.Fatal("withholding changed the saved answer, nodes, tuples or events")
							}
							restore()
							keyedReplaySameAnswer(t, written.first, send(), nil)
						})
					}
				})
			}
			for _, endpoint := range written.endpoints {
				kind, _, _ := decodeNodeAddress(endpoint.address)
				if !slices.Contains([]string{"lens", "lens_block", "risk", "constraint", "lens_kind"}, kind) {
					continue
				}
				restoreHidden := graphStoredHideNode(t, rig.database, endpoint.address, "author")
				hidden := send()
				restoreHidden()
				restoreMissing := graphStoredMissingNode(t, rig.database, endpoint.address)
				missing := send()
				restoreMissing()
				keyedReplayRequireWithheld(t, written.first, hidden)
				keyedReplayRequireWithheld(t, written.first, missing)
				if hidden.Code != missing.Code || !bytes.Equal(hidden.Body.Bytes(), missing.Body.Bytes()) {
					t.Fatalf("same-key hidden and missing %s answers differ: hidden=%s missing=%s", written.name, hidden.Body, missing.Body)
				}
				keyedReplaySameAnswer(t, written.first, send(), nil)
				break
			}
			if graphStoredKey(t, rig.database, written.key) != kept || graphStoredMutationCounts(t, rig.database) != mutations {
				t.Fatal("readable, withheld or restored replay repeated a mutation or changed the retained key")
			}
		})
	}
}

func graphStoredKey(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	var saved string
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(k)::text from request_keys k where login = 'alice' and idempotency_key = $1`, key).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func graphStoredMutationCounts(t *testing.T, database *store.Store) string {
	t.Helper()
	var counts string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
		(select count(*) from graph_nodes where kind in ('lens', 'risk', 'constraint') or (kind = 'block' and id like 'lens/%')),
		(select count(*) from graph_tuples where from_kind in ('lens', 'risk', 'constraint') or (from_kind = 'block' and from_id like 'lens/%')),
		(select count(*) from events),
		(select count(*) from artifact_retirements)
	)::text`).Scan(&counts); err != nil {
		t.Fatal(err)
	}
	return counts
}

func graphStoredSetPrivate(t *testing.T, database *store.Store, private bool) {
	t.Helper()
	visibility := "public"
	if private {
		visibility = "private"
	}
	seedExec(t, database, "who sees another project", `update projects set visibility = $1, owner = 'bob' where key = 'KEYHIDDEN'`, visibility)
}

func graphStoredHideNode(t *testing.T, database *store.Store, address, protection string) func() {
	t.Helper()
	kind, id, valid := decodeNodeAddress(address)
	if !valid {
		t.Fatalf("invalid test endpoint %q", address)
	}
	kind = refs.StoredKindOf(kind)
	var original []byte
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(n) from graph_nodes n where kind = $1 and id = $2`, kind, id).Scan(&original); err != nil {
		t.Fatalf("the saved %s endpoint has no recorded node: %v", address, err)
	}
	statement := `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = $1 and id = $2`
	if protection == "source-copy" {
		statement = `update graph_nodes set copied_project_keys = array_append(copied_project_keys, 'KEYHIDDEN'),
			target_project_keys = array_append(target_project_keys, 'KEYHIDDEN') where kind = $1 and id = $2`
	}
	graphStoredRestamp(t, database, statement, kind, id)
	restored := false
	return func() {
		t.Helper()
		if restored {
			return
		}
		graphStoredRestamp(t, database, `update graph_nodes n set
			visibility = saved.visibility, made_by = saved.made_by,
			copied_project_keys = saved.copied_project_keys, target_project_keys = saved.target_project_keys
			from jsonb_populate_record(null::graph_nodes, $3::jsonb) saved where n.kind = $1 and n.id = $2`, kind, id, original)
		restored = true
	}
}

func graphStoredMissingNode(t *testing.T, database *store.Store, address string) func() {
	t.Helper()
	kind, id, valid := decodeNodeAddress(address)
	if !valid {
		t.Fatalf("invalid test endpoint %q", address)
	}
	kind = refs.StoredKindOf(kind)
	missing := uuid.NewString()
	graphStoredRestamp(t, database, `update graph_nodes set id = $3 where kind = $1 and id = $2`, kind, id, missing)
	restored := false
	restore := func() {
		if !restored {
			graphStoredRestamp(t, database, `update graph_nodes set id = $3 where kind = $1 and id = $2`, kind, missing, id)
			restored = true
		}
	}
	t.Cleanup(restore)
	return restore
}

func graphStoredRestamp(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		tag, err := tx.Exec(t.Context(), statement, args...)
		if err == nil && tag.RowsAffected() != 1 {
			t.Fatalf("the endpoint mutation changed %d rows, want one", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGraphStoredAnswersHiddenAndMissingAreEqual(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	path := "/api/v1/issues/" + rig.issue + "/constraints"
	body := map[string]any{"standard": "A retained secret standard", "reference": "A retained secret reference"}
	const key = "graph-hidden-missing"
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	}
	first := send()
	requireTaken(t, "write the original constraint", first, http.StatusCreated)
	answer := decodeBody[constraintRead](t, first)
	createTestProject(t, rig.handler, "KEYHIDDEN")
	kept := graphStoredKey(t, rig.database, key)
	counts := graphStoredMutationCounts(t, rig.database)
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			graphStoredSetPrivate(t, rig.database, private)
			restore := graphStoredHideNode(t, rig.database, answer.Address, "author")
			hidden := send()
			restore()
			restore = graphStoredMissingNode(t, rig.database, answer.Address)
			missing := send()
			restore()
			if private {
				keyedReplayRequireWithheld(t, first, hidden)
				keyedReplayRequireWithheld(t, first, missing)
				if !bytes.Equal(hidden.Body.Bytes(), missing.Body.Bytes()) || !reflect.DeepEqual(hidden.Header(), missing.Header()) {
					t.Fatalf("same-key hidden and missing answers differ: hidden=%v %s missing=%v %s", hidden.Header(), hidden.Body, missing.Header(), missing.Body)
				}
				for _, secret := range []string{answer.ID, "retained secret"} {
					if strings.Contains(hidden.Body.String(), secret) || strings.Contains(fmt.Sprint(hidden.Header()), secret) {
						t.Errorf("withheld answer disclosed %q", secret)
					}
				}
			} else {
				keyedReplaySameAnswer(t, first, hidden, nil)
				keyedReplaySameAnswer(t, first, missing, nil)
			}
			keyedReplaySameAnswer(t, first, send(), nil)
			if graphStoredKey(t, rig.database, key) != kept || graphStoredMutationCounts(t, rig.database) != counts {
				t.Fatal("hidden/missing/restored repeats changed the saved answer or ran a second write")
			}
		})
	}
}

func TestAStoredGraphAnswerIsWithheldWhileItsProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
	path := "/api/v1/issues/" + rig.issue + "/risks"
	body := map[string]any{"lens": lens.Address, "heading": "Retained risk", "early_warning": "A source changes.", "prevention": "Protect the source.", "prevented_by": rig.otherIssueCheck}
	const key = "graph-canonical-source"
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	}
	first := send()
	requireTaken(t, "write the cross-issue risk", first, http.StatusCreated)
	saved := decodeBody[riskWritten](t, first)
	kept := graphStoredKey(t, rig.database, key)
	counts := graphStoredMutationCounts(t, rig.database)
	project, _, _ := strings.Cut(rig.issue, "-")
	seedExec(t, rig.database, "the project becomes private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, project)
	withheld := send()
	requireTaken(t, "withhold a private project's saved risk", withheld, http.StatusNotFound)
	if body := withheld.Body.String(); replayed(withheld) || strings.Contains(body, saved.ID) || strings.Contains(body, "Retained risk") {
		t.Fatalf("the withheld answer discloses the saved risk: headers=%v body=%s", withheld.Header(), body)
	}
	seedExec(t, rig.database, "the project is public again", `update projects set visibility = 'public' where key = $1`, project)
	keyedReplaySameAnswer(t, first, send(), nil)
	if graphStoredKey(t, rig.database, key) != kept || graphStoredMutationCounts(t, rig.database) != counts {
		t.Fatal("the withheld repeat changed the saved answer or repeated a graph write")
	}
}

func TestGraphStoredAnswersKeepCanonicalSourceProtection(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	createTestProject(t, rig.handler, "KEYHIDDEN")
	lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
	path := "/api/v1/issues/" + rig.issue + "/risks"
	body := map[string]any{"lens": lens.Address, "heading": "Retained risk", "early_warning": "A source changes.", "prevention": "Protect the source.", "prevented_by": rig.otherIssueCheck}
	const key = "graph-hidden-document"
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	}
	first := send()
	requireTaken(t, "write the cross-issue risk", first, http.StatusCreated)
	kept := graphStoredKey(t, rig.database, key)
	counts := graphStoredMutationCounts(t, rig.database)
	project, _, _ := strings.Cut(rig.issue, "-")
	keylesstest.DropConstraints(t, rig.database.Pool)
	graphStoredSetPrivate(t, rig.database, true)
	seedExec(t, rig.database, "the prevention document is in the private project", `update artifacts set project_key = 'KEYHIDDEN' where id = $1`, rig.otherIssueDocumentID)
	keyedReplayRequireWithheld(t, first, send())
	requireTaken(t, "the issue stays visible with a hidden prevention document", dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue, nil, "alice"), http.StatusOK)
	seedExec(t, rig.database, "the prevention document is back in its project", `update artifacts set project_key = $1 where id = $2`, project, rig.otherIssueDocumentID)
	keyedReplaySameAnswer(t, first, send(), nil)
	if graphStoredKey(t, rig.database, key) != kept || graphStoredMutationCounts(t, rig.database) != counts {
		t.Fatal("source visibility checks changed the saved answer or repeated a graph write")
	}
}

func TestGraphStoredAnswersReplayGoneAndDeletedContent(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	createTestProject(t, rig.handler, "KEYHIDDEN")
	under := "/api/v1/issues/" + rig.issue
	for _, suffix := range []string{"state", "settle"} {
		t.Run(suffix, func(t *testing.T) {
			lens := rig.invoke(rig.spec, "botec", "alice", nil)
			var body any = map[string]any{"state": "gone"}
			if suffix == "settle" {
				requireTaken(t, "propose the lens", rig.post(nodePath(lens.Address, "state"), map[string]any{"state": "proposed"}, "alice"), http.StatusOK)
				body = map[string]any{}
			}
			key, path := "graph-gone-"+suffix, under+nodePath(lens.Address, suffix)
			send := func() *httptest.ResponseRecorder {
				return keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
			}
			first := send()
			requireTaken(t, "write the keyed "+suffix, first, http.StatusOK)
			if suffix == "settle" {
				requireTaken(t, "remove the settled lens", rig.post(nodePath(lens.Address, "state"), map[string]any{"state": "gone"}, "alice"), http.StatusOK)
			}
			if storedNodeOf(t, rig.database, lens.Address).State != "gone" {
				t.Fatal("lifecycle fixture did not remove the lens")
			}
			counts, kept := graphStoredMutationCounts(t, rig.database), graphStoredKey(t, rig.database, key)
			keyedReplaySameAnswer(t, first, send(), nil)
			restore := graphStoredHideNode(t, rig.database, lens.Address, "author")
			keyedReplaySameAnswer(t, first, send(), nil)
			graphStoredSetPrivate(t, rig.database, true)
			keyedReplayRequireWithheld(t, first, send())
			restore()
			keyedReplaySameAnswer(t, first, send(), nil)
			graphStoredSetPrivate(t, rig.database, false)
			keyedReplaySameAnswer(t, first, send(), nil)
			if graphStoredMutationCounts(t, rig.database) != counts || graphStoredKey(t, rig.database, key) != kept {
				t.Fatal("gone-state replay changed the stored state, tuples or answer")
			}
		})
	}
	document := uploadDocument(t, rig.handler, under, "saved-state.md", "Retain this document's protection.\n").Artifact
	address := "dispatch://" + rig.issue + "/artifact/" + document.Slug
	path, key := under+nodePath(address, "state"), "graph-deleted-document-state"
	body := map[string]any{"state": "proposed"}
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
	}
	first := send()
	requireTaken(t, "write document state before deletion", first, http.StatusOK)
	markDeleted(t, rig.database, document.ID, 1)
	counts, kept := graphStoredMutationCounts(t, rig.database), graphStoredKey(t, rig.database, key)
	keyedReplaySameAnswer(t, first, send(), nil)
	if graphStoredMutationCounts(t, rig.database) != counts || graphStoredKey(t, rig.database, key) != kept {
		t.Fatal("a visible deleted document's state was rewritten")
	}
}

func TestGraphStoredAnswersAdmitSharedCatalogueTargets(t *testing.T) {
	t.Parallel()
	fixture := newSharedCatalogueFixture(t, false)
	const kind = "saved-answer-kind"
	source := fixture.add(t, kind)
	under := "/api/v1/issues/" + fixture.issue
	call := func(path, key string, body any, as tourCaller) *httptest.ResponseRecorder {
		return fixture.tour.send(t, apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: path}}, tourRequest{As: as, Body: body}, key)
	}
	limited := tourCaller{Cookie: fixture.cookie}
	lensBody := map[string]any{"on": "dispatch://" + fixture.issue, "kind": kind}
	limitedLens := call(under+"/lenses", "catalogue-limited-lens", lensBody, limited)
	fullLens := call(under+"/lenses", "catalogue-full-lens", lensBody, tourPerson("alice"))
	requireTaken(t, "limited member invokes the shared kind", limitedLens, http.StatusCreated)
	requireTaken(t, "full member invokes the shared kind", fullLens, http.StatusCreated)
	pointerBody := map[string]any{"kind": "constrained_by", "action": "append", "to": "dispatch://constraint/" + source}
	pointerPath := under + nodePath(fixture.requirement, "pointers")
	pointer := call(pointerPath, "catalogue-limited-pointer", pointerBody, limited)
	requireTaken(t, "limited member names the catalogue source", pointer, http.StatusOK)
	keyedReplaySameAnswer(t, limitedLens, call(under+"/lenses", "catalogue-limited-lens", lensBody, limited), nil)
	keyedReplaySameAnswer(t, pointer, call(pointerPath, "catalogue-limited-pointer", pointerBody, limited), nil)
	seedExec(t, fixture.tour.database, "retire the catalogue entry", `update graph_nodes set state = 'gone' where kind = 'lens_kind' and id = $1`, kind)
	counts := graphStoredMutationCounts(t, fixture.tour.database)
	keyedReplayRequireWithheld(t, limitedLens, call(under+"/lenses", "catalogue-limited-lens", lensBody, limited))
	keyedReplayRequireWithheld(t, pointer, call(pointerPath, "catalogue-limited-pointer", pointerBody, limited))
	keyedReplaySameAnswer(t, fullLens, call(under+"/lenses", "catalogue-full-lens", lensBody, tourPerson("alice")), nil)
	if graphStoredMutationCounts(t, fixture.tour.database) != counts {
		t.Fatal("retired-catalogue replay ran a graph mutation")
	}
	seedExec(t, fixture.tour.database, "restore catalogue admission", `update graph_nodes set state = 'live' where kind = 'lens_kind' and id = $1`, kind)
	keyedReplaySameAnswer(t, limitedLens, call(under+"/lenses", "catalogue-limited-lens", lensBody, limited), nil)
	keyedReplaySameAnswer(t, pointer, call(pointerPath, "catalogue-limited-pointer", pointerBody, limited), nil)
}

func TestGraphStoredAnswersPreserveFirstRequestValidation(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + rig.issue + "/lenses"
		body := map[string]any{"on": "dispatch://lens/" + uuid.NewString(), "kind": ""}
		key := "graph-first-order-" + version
		first := keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key)
		requireTaken(t, "validate the kind before resolving the missing node", first, http.StatusBadRequest)
		if code, _ := refusalOf(t, first); code != "LENS_KIND_REQUIRED" {
			t.Fatalf("first request changed its validation order: %s", first.Body)
		}
		counts, kept := graphStoredMutationCounts(t, rig.database), graphStoredKey(t, rig.database, key)
		keyedReplaySameAnswer(t, first, keyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", key), nil)
		if graphStoredMutationCounts(t, rig.database) != counts || graphStoredKey(t, rig.database, key) != kept {
			t.Fatal("replaying a validation refusal changed the key or graph")
		}
	}
}

func TestGraphStoredAnswersLeaveRefusalsToTheSharedLayer(t *testing.T) {
	t.Parallel()
	s := &server{}
	callbacks := []func(http.ResponseWriter, *http.Request, int, []byte) bool{
		s.authorizeStoredLensInvocation, s.authorizeStoredLensFinding, s.authorizeStoredRiskWrite,
		s.authorizeStoredConstraintWrite, s.authorizeStoredPointerWrite, s.authorizeStoredNodeStateWrite,
		s.authorizeStoredPremortemConvert,
	}
	for index, authorize := range callbacks {
		for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusGone} {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/CORE-1/lenses", nil)
			if !authorize(response, request, status, []byte("not a success body")) || response.Body.Len() != 0 || len(response.Header()) != 0 {
				t.Errorf("callback %d handled status %d instead of leaving the refusal to shared admission", index, status)
			}
		}
	}
}
