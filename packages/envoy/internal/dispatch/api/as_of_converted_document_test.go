package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAPlanConvertedAfterTheCutReadsAsTheFileItWas: an issue's plan-md stored as a file becomes
// the issue's plan when a Markdown upload under plan.md converts it (storeArtifact), and the
// decisions step can retire it after that (docs.RetireDocument). A read as of a cut before the
// conversion answers what the read at that cut answered: the artifact is a file with no role, its
// text route refuses it 400 NOT_DOCUMENT, and its version 1 serves the file's bytes, whether the
// version's row holds them or the file store does.
// So do the issue's list of documents, the read by slug and the issue read. That holds after the
// retirement too, whose event records the role plan. A read as of a cut after the conversion and
// before the retirement answers the plan document as the read at that cut did, its text included.
// A document and a file of the same issue that nothing converted read at both cuts as they read
// then, and the reads with no cut answer the rows as they stand: a document with no role, whose
// version 1 is still the file it was.
func TestAPlanConvertedAfterTheCutReadsAsTheFileItWas(t *testing.T) {
	t.Parallel()
	for _, variant := range []struct {
		name    string
		inStore bool
	}{
		{name: "the version's row holds the bytes"},
		{name: "the file store holds the bytes", inStore: true},
	} {
		t.Run(variant.name, func(t *testing.T) {
			memory := filestest.NewMemory()
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{files: memory})
			issue := createInteractionIssue(t, handler, "ASKC", "A plan stored as a file", roleDocumentSpec)
			owner := "/api/v1/issues/" + issue.Key
			const planType = "text/plain; charset=utf-8"
			planText := []byte("The plan, typed in an editor and saved as plan.txt.\n")
			plan := seedRoleFileAsAnEarlierUpload(t, database, deps.Events, memory, issue.Key, "plan.md", "file", planType, planText, variant.inStore, true)
			notes := uploadDocument(t, handler, owner, "notes.md", "# Notes\n\nNever a file.\n").Artifact
			uploaded := multipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": "data.txt"}, "data.txt", "text/plain",
				[]byte("Never a document.\n"), "alice")
			if uploaded.Code != http.StatusCreated {
				t.Fatalf("upload data.txt: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			data := decodeBody[uploadedArtifact](t, uploaded).Artifact
			planRead := "/api/v1/artifacts/" + plan
			reads := []struct{ route, target string }{
				{"GET /api/v1/artifacts/{id}", planRead},
				{"GET /api/v1/artifacts/{id}/text", planRead + "/text"},
				{"GET /api/v1/artifacts/{id}/versions/{number}", planRead + "/versions/1"},
				{"GET /api/v1/issues/{key}/artifacts/{slug}", owner + "/artifacts/plan-md"},
				{"GET /api/v1/issues/{key}/artifacts", owner + "/artifacts"},
				{"GET /api/v1/issues/{key}", owner},
				{"GET /api/v1/artifacts/{id}", "/api/v1/artifacts/" + notes.ID},
				{"GET /api/v1/artifacts/{id}", "/api/v1/artifacts/" + data.ID},
				{"GET /api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/" + data.ID + "/versions/1"},
			}
			// readAll reads each target now, each answering 200 but the text route of a plan that is
			// a file, which answers 400 NOT_DOCUMENT.
			readAll := func(t *testing.T, planIsFile bool) []asOfAnswer {
				t.Helper()
				answers := make([]asOfAnswer, len(reads))
				for index, read := range reads {
					answers[index] = documentRead(t, handler, read.target)
					want := http.StatusOK
					if planIsFile && read.target == planRead+"/text" {
						want = http.StatusBadRequest
						requireRefusedAtCut(t, "GET "+read.target+" of the plan stored as a file", answers[index], http.StatusBadRequest, "NOT_DOCUMENT")
					}
					if answers[index].status != want {
						t.Fatalf("GET %s: status=%d body=%s, want %d", read.target, answers[index].status, answers[index].body, want)
					}
				}
				return answers
			}
			// compare holds each read as of cut to then, the answers read at cut.
			compare := func(t *testing.T, stage string, cut asof.Cut, then []asOfAnswer) {
				t.Helper()
				for index, read := range reads {
					asOf := documentRead(t, handler, withAsOf(t, read.target, cut))
					comparison := asOfComparison{route: read.route, cut: cut, world: &asOfWorld{}}
					for _, problem := range comparison.problems(then[index], asOf) {
						t.Errorf("%s: GET %s as of %s: %s", stage, read.target, cut, problem)
					}
				}
			}

			settleServed(t, served)
			beforeConversion := readAll(t, true)
			requireArtifactKind(t, "the plan before the conversion", beforeConversion[0], "file", "")
			conversionCut := databaseCut(t, database)
			awaitDatabasePast(t, database, conversionCut.Time())

			convertWithMarkdown(t, handler, owner, "plan.md", "# Plan\n\nThe plan as Markdown.\n")
			settleServed(t, served)
			afterConversion := readAll(t, false)
			requireArtifactKind(t, "the plan after the conversion", afterConversion[0], "doc", model.ArtifactRolePlan)
			retirementCut := databaseCut(t, database)
			awaitDatabasePast(t, database, retirementCut.Time())

			compare(t, "after the conversion", conversionCut, beforeConversion)
			requireArtifactKind(t, "the plan as of the cut before the conversion", documentRead(t, handler, withAsOf(t, planRead, conversionCut)), "file", "")

			retireTestDocument(t, database, plan)
			settleServed(t, served)
			compare(t, "after the retirement", conversionCut, beforeConversion)
			compare(t, "after the retirement", retirementCut, afterConversion)
			requireArtifactKind(t, "the plan after the retirement as of the cut before the conversion",
				documentRead(t, handler, withAsOf(t, planRead, conversionCut)), "file", "")
			requireArtifactKind(t, "the plan after the retirement as of the cut before it",
				documentRead(t, handler, withAsOf(t, planRead, retirementCut)), "doc", model.ArtifactRolePlan)

			// The reads with no cut answer the rows as they stand.
			requireArtifactKind(t, "the plan now", documentRead(t, handler, planRead), "doc", "")
			requireEarlierFileVersion(t, handler, plan, issue.Key, "plan-md", planType, planText)
			requireArtifactKind(t, "notes.md now", documentRead(t, handler, "/api/v1/artifacts/"+notes.ID), "doc", "")
			requireArtifactKind(t, "data.txt now", documentRead(t, handler, "/api/v1/artifacts/"+data.ID), "file", "")
		})
	}
}

// TestAConvertedPlanWhoseKindNoRecordGivesLeavesItOutAtACut: where no record at a cut gives the kind
// of a plan that a Markdown upload made of a file or an image after the cut, each read of it as of
// the cut leaves the kind out and names it in Dispatch-As-Of-Absent, and gives every other member
// as the read at the cut gave it (asof.ArtifactKindsNotGivenStatement, documentsAtTheCut).
//   - A picture in the file store whose artifact.created no record holds: its version 1 stores
//     bytes, so it was no document then, and its text route refuses it 400 NOT_DOCUMENT as the
//     read at the cut did. Its bytes and their stored type do not say whether it was a file or an
//     image, so the kind alone is left out.
//   - A file whose version 2, stored before the cut, holds neither text nor bytes: that version
//     could be the upload that made it a document, so no record gives whether it was one then.
//     The reads leave out its kind, its role and its approval, which a document has and a file
//     does not, and name the token of its version 1, which stores a SHA256: a file's version
//     carries that token, and the plan, read as a document, gives none. Its text route is not
//     held to the read at the cut, which knew it a file: at the cut its newest version stores
//     nothing to read.
//
// The read with no cut answers the row as it stands: the plan document.
func TestAConvertedPlanWhoseKindNoRecordGivesLeavesItOutAtACut(t *testing.T) {
	t.Parallel()
	for _, variant := range []struct {
		name, kind, contentType string
		content                 []byte
		recorded                bool
		// emptyVersion stores, before the cut, a version 2 that holds neither text nor bytes.
		emptyVersion bool
		// absent is what GET /api/v1/artifacts/{id} names in Dispatch-As-Of-Absent at the cut.
		absent []string
	}{
		{
			name: "a picture whose artifact.created no record holds", kind: "image", contentType: "image/png",
			content: pngBytes("the plan, drawn"), absent: []string{"/kind"},
		},
		{
			name: "a file whose later version holds neither text nor bytes", kind: "file", contentType: "text/plain; charset=utf-8",
			content: []byte("The plan, typed in an editor.\n"), recorded: true, emptyVersion: true,
			absent: []string{"/approval", "/kind", "/role", "/versions/*/token"},
		},
	} {
		t.Run(variant.name, func(t *testing.T) {
			memory := filestest.NewMemory()
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{files: memory})
			issue := createInteractionIssue(t, handler, "ASKU", "A plan whose kind no record gives", roleDocumentSpec)
			owner := "/api/v1/issues/" + issue.Key
			plan := seedRoleFileAsAnEarlierUpload(t, database, deps.Events, memory, issue.Key, "plan.md", variant.kind,
				variant.contentType, variant.content, true, variant.recorded)
			planRead := "/api/v1/artifacts/" + plan
			reads := []struct{ route, target string }{
				{"GET /api/v1/artifacts/{id}", planRead},
				{"GET /api/v1/artifacts/{id}/versions/{number}", planRead + "/versions/1"},
				{"GET /api/v1/issues/{key}/artifacts/{slug}", owner + "/artifacts/plan-md"},
				{"GET /api/v1/issues/{key}/artifacts", owner + "/artifacts"},
				{"GET /api/v1/issues/{key}", owner},
			}
			if variant.emptyVersion {
				seedEmptyVersion(t, database, plan, "plan.md")
				// Its bytes are missing at the cut as they were then.
				reads = append(reads, struct{ route, target string }{"GET /api/v1/artifacts/{id}/versions/{number}", planRead + "/versions/2"})
			} else {
				reads = append(reads, struct{ route, target string }{"GET /api/v1/artifacts/{id}/text", planRead + "/text"})
			}
			settleServed(t, served)
			then := make([]asOfAnswer, len(reads))
			for index, read := range reads {
				then[index] = documentRead(t, handler, read.target)
			}
			requireArtifactKind(t, "the plan before the conversion", then[0], variant.kind, "")
			cut := databaseCut(t, database)
			awaitDatabasePast(t, database, cut.Time())

			convertWithMarkdown(t, handler, owner, "plan.md", "# Plan\n\nThe plan as Markdown.\n")
			settleServed(t, served)
			for index, read := range reads {
				asOf := documentRead(t, handler, withAsOf(t, read.target, cut))
				comparison := asOfComparison{route: read.route, cut: cut, world: &asOfWorld{}}
				for _, problem := range comparison.problems(then[index], asOf) {
					t.Errorf("GET %s as of %s: %s", read.target, cut, problem)
				}
			}

			asOf := documentRead(t, handler, withAsOf(t, planRead, cut))
			if absent := absentPointers(asOf.header.Get(contracts.DispatchAsOfAbsentHeader)); !slices.Equal(absent, variant.absent) {
				t.Errorf("GET %s as of the cut names %v absent, want %v", planRead, absent, variant.absent)
			}
			var read map[string]json.RawMessage
			if err := json.Unmarshal(asOf.body, &read); asOf.status != http.StatusOK || err != nil {
				t.Fatalf("GET %s as of the cut answers %d %s (%v), want 200", planRead, asOf.status, abbreviateAnswer(asOf.body), err)
			}
			for _, member := range []string{"kind", "role", "approval"} {
				if value, given := read[member]; given {
					t.Errorf("GET %s as of the cut gives %s %s, which no record at the cut gives", planRead, member, value)
				}
			}
			var versions []map[string]json.RawMessage
			if err := json.Unmarshal(read["versions"], &versions); err != nil || len(versions) == 0 {
				t.Fatalf("GET %s as of the cut gives the versions %s (%v), want version 1 and on", planRead, read["versions"], err)
			}
			if token, given := versions[0]["token"]; given == variant.emptyVersion {
				t.Errorf("GET %s as of the cut gives version 1 the token %s (given %t); want it given only where the kind at the cut is known to be no document",
					planRead, token, given)
			}
			requireArtifactKind(t, "the plan now", documentRead(t, handler, planRead), "doc", model.ArtifactRolePlan)
		})
	}
}

// TestAConvertedVerificationDocumentWhoseKindNoRecordGivesLeavesItsGateApprovalOutAtACut: in a
// project that gates criteria, a Markdown upload under verification.md makes a file at
// verification-md, whose version 2, stored before the cut, holds neither text nor bytes, the
// issue's Verification document after the cut. No record gives whether it was a document at the
// cut, so the issue read as of the cut leaves out its approval, and so does the criteria line of
// the issue's approval gate, which copies that approval, in the issue read and in the inbox's row of
// the issue's ask: at the cut the document may have been a file, whose line gave no approval
// (approvalGateAtTheCut). Each answer names the approval it leaves out, and the spec keeps its
// approval. The reads with no cut give both approvals.
func TestAConvertedVerificationDocumentWhoseKindNoRecordGivesLeavesItsGateApprovalOutAtACut(t *testing.T) {
	t.Parallel()
	const project = "ASKV"
	world, takeCut := newAsOfThreadWorld(t, project)
	database := world.served.deps.Store
	issue := asOfIssue(t, world.handler, map[string]any{
		"project": project, "title": "A Verification document whose kind no record gives", "spec": "# Spec\n\nApprove this.\n",
	})
	owner := "/api/v1/issues/" + issue.Key
	publishGatedSteps(t, world.handler, project, []string{model.GatedStepCriteria, model.GatedStepSpec})
	createIssueAsk(t, world.handler, issue.Key, "Do the checks hold?")
	verification := seedRoleFileAsAnEarlierUpload(t, database, world.served.deps.Events, nil, issue.Key, "verification.md", "file",
		"text/plain; charset=utf-8", []byte("The checks, typed in an editor.\n"), false, true)
	seedEmptyVersion(t, database, verification, "verification.md")
	cut := takeCut()
	awaitDatabasePast(t, database, cut.Time())

	convertWithMarkdown(t, world.handler, owner, "verification.md", "# Verification\n\nThe checks as Markdown.\n")
	world.settle(t)

	for _, read := range []struct{ target, list, prefix string }{
		{target: owner, list: "artifacts", prefix: "/artifacts/*"},
		{target: owner, list: "approval_gate", prefix: "/approval_gate/*"},
		{target: "/api/v1/inbox?project=" + project, list: "approval_gate", prefix: "/*/approval_gate/*"},
	} {
		t.Run(read.target+" "+read.list, func(t *testing.T) {
			// documents is the spec and verification.md in doc's list, by id.
			documents := func(t *testing.T, doc any) map[string]map[string]any {
				t.Helper()
				found := map[string]map[string]any{}
				for _, candidate := range approvalDocumentsInAnswer(t, doc, read.list) {
					document, _ := candidate.(map[string]any)
					if id, _ := approvalDocumentID(document, read.list).(string); id == issue.PrimaryArtifactID || id == verification {
						found[id] = document
					}
				}
				if len(found) != 2 {
					t.Fatalf("the answer's %s holds %d of the spec and verification.md, want both: %s", read.list, len(found), abbreviateValue(doc))
				}
				return found
			}
			for id, document := range documents(t, world.readNow(t, read.target)) {
				if _, given := document["approval"].(map[string]any); !given {
					t.Fatalf("the approval of %s in %s now is %s, want one: the fixture leaves no approval out", id, read.list, abbreviateValue(document["approval"]))
				}
			}
			doc, absent := world.readAt(t, read.target, cut)
			atCut := documents(t, doc)
			if value, given := atCut[verification]["approval"]; given {
				t.Errorf("the approval of verification.md in %s at the cut is %s, which no record at the cut gives: the answer leaves it out",
					read.list, abbreviateValue(value))
			}
			if _, given := atCut[issue.PrimaryArtifactID]["approval"].(map[string]any); !given {
				t.Errorf("the approval of the spec in %s at the cut is %s, want the approval the read at the cut gives",
					read.list, abbreviateValue(atCut[issue.PrimaryArtifactID]["approval"]))
			}
			if pointer := read.prefix + "/approval"; !slices.Contains(absent, pointer) {
				t.Errorf("the answer at the cut names %v absent, want %s among them", absent, pointer)
			}
		})
	}
}

// TestASearchAtACutAnswersAsThenForAFileMadeADocumentAfterTheCut: a search as of a cut answers the
// hits the same search answered at the cut, of the same kinds and in the same order, though a file
// of its project became a document after the cut. The project holds two documents the query
// matches, with a window each embedded before the cut, and plan.md, a file whose bytes are text
// the query matches, of which no search finds a hit. Its seed omits artifact.created but keeps the
// bytes: asof's kindEvidence gives 'bytes', not 'file', at the cut, so readers leave out its kind.
// After the cut a role-named Markdown upload makes that file the issue's plan, and its Markdown
// matches the query, so the present search finds it. The document legs at a cut test the row's
// present kind, a document (searchAsOfDocumentLegs), and the meaning arm's document arm tests none
// (searchAsOfMeaningBody): neither may find the plan, whose versions at the cut stored no markdown.
func TestASearchAtACutAnswersAsThenForAFileMadeADocumentAfterTheCut(t *testing.T) {
	t.Parallel()
	const word = "breakwater"
	w := newSearchAtCutWorld(t, "ASKF", "Survey the harbour", "The survey's opening notes.")
	w.embedder.vectors[word] = queryVector()
	owner := "/api/v1/issues/" + w.issue
	notes := asOfUpload(t, w.handler, owner, "notes.md", "# Notes\n\nThe breakwater shelters the moorings, and the breakwater lamp is lit.\n")
	logbook := asOfUpload(t, w.handler, owner, "log.md", "# Log\n\nThe breakwater held.\n")
	plan := seedRoleFileAsAnEarlierUpload(t, w.database, w.served.deps.Events, nil, w.issue, "plan.md", "file",
		"text/plain; charset=utf-8", []byte("The breakwater plan, typed in an editor.\n"), false, false)
	windowOwedOwners(t, w.served.deps)
	embedWindowsAs(t, w.database, w.embedder, "document_block", notes.ID, angledVector(0.9, 2))
	embedWindowsAs(t, w.database, w.embedder, "document_block", logbook.ID, angledVector(0.85, 3))
	processAllPending(t, w.database, w.embedder)
	w.settle(t)

	searches := []struct {
		name  string
		query url.Values
	}{
		{"keywords", keywords(word)},
		{"meaning", meaning(word)},
	}
	// then is each search's hits at the cut, read at the present just before the cut is taken.
	then := make([][]string, len(searches))
	for index, search := range searches {
		then[index] = searchResultsInOrder(w.searchNow(t, search.query).Results)
		if !slices.Contains(then[index], "document/"+notes.ID) || !slices.Contains(then[index], "document/"+logbook.ID) ||
			slices.Contains(then[index], "document/"+plan) {
			t.Fatalf("the %s search for %q before the cut answers %v, want notes.md and log.md, and not plan.md, a file", search.name, word, then[index])
		}
	}
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())

	convertWithMarkdown(t, w.handler, owner, "plan.md", "# Plan\n\nThe breakwater plan as Markdown.\n")
	w.settle(t)
	if now := searchResultsInOrder(w.searchNow(t, keywords(word)).Results); !slices.Contains(now, "document/"+plan) {
		t.Fatalf("the present search for %q answers %v, which misses plan.md, a document now whose Markdown holds it", word, now)
	}
	w.fill(t, cut)

	for index, search := range searches {
		t.Run(search.name, func(t *testing.T) {
			at := w.searchAt(t, search.query, cut)
			if at.Degraded != "" {
				t.Fatalf("the %s search at the cut is degraded (%s)", search.name, at.Degraded)
			}
			if got := searchResultsInOrder(at.Results); !slices.Equal(got, then[index]) {
				t.Errorf("the %s search for %q as of the cut answers %v, want %v, its hits at the cut", search.name, word, got, then[index])
			}
		})
	}
}

// requireArtifactKind fails the test unless answer, a read of one artifact, answers 200 with kind
// and role, an absent role for "".
func requireArtifactKind(t *testing.T, what string, answer asOfAnswer, kind, role string) {
	t.Helper()
	var read roleArtifactRead
	if err := json.Unmarshal(answer.body, &read); answer.status != http.StatusOK || err != nil {
		t.Fatalf("%s answers %d %s (%v), want 200", what, answer.status, abbreviateAnswer(answer.body), err)
	}
	if read.Kind != kind || read.Role != role {
		t.Errorf("%s reads kind %q and role %q, want kind %q and role %q", what, read.Kind, read.Role, kind, role)
	}
}

// seedRoleFileAsAnEarlierUpload is apitest.SeedRoleDocumentAsFile in one transaction with what the
// upload of the file wrote beside those two rows. With recorded, the transaction appends the
// artifact.created event the upload appended on the issue (docs.ArtifactCreatedEventPayload);
// without it no record holds the kind the artifact was created as. With inStore, memory, the
// server's file store, holds the bytes, and the version's content is null with its sha256 naming
// them, as queueFileVersion writes a version where a file store holds its bytes. It answers the
// artifact's id.
func seedRoleFileAsAnEarlierUpload(t *testing.T, database *store.Store, broker *events.Broker, memory *filestest.Memory,
	issueKey, name, kind, contentType string, content []byte, inStore, recorded bool,
) string {
	t.Helper()
	ctx := context.Background()
	if inStore {
		if err := memory.Put(ctx, files.SHA256(content), contentType, content); err != nil {
			t.Fatalf("put %s's bytes in the file store: %v", name, err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload of %s: %v", name, err)
	}
	defer tx.Rollback(ctx)
	id := apitest.SeedRoleDocumentAsFile(t, tx, issueKey, name, kind, contentType, content)
	if inStore {
		if _, err := tx.Exec(ctx, `update artifact_versions set content = null where artifact_id = $1 and number = 1`, id); err != nil {
			t.Fatalf("leave %s's bytes to the file store: %v", name, err)
		}
	}
	if recorded {
		artifact, err := loadArtifactRowByID(ctx, tx, id)
		if err == nil {
			err = loadArtifactDetails(ctx, tx, []*model.Artifact{&artifact})
		}
		if err != nil {
			t.Fatalf("read %s back for its artifact.created: %v", name, err)
		}
		if _, err := broker.Append(ctx, tx, model.Event{
			IssueKey: &issueKey, Type: "artifact.created", Actor: artifact.CreatedBy,
			Payload: docs.ArtifactCreatedEventPayload(artifact, model.ReferenceChanges{}),
		}); err != nil {
			t.Fatalf("append %s's artifact.created: %v", name, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the upload of %s: %v", name, err)
	}
	return id
}

// seedEmptyVersion stores, by SQL, version 2 of artifactID, the file named name that
// seedRoleFileAsAnEarlierUpload stored with its version 1: a row that holds neither text nor bytes
// nor a hash, written by the person alice.
func seedEmptyVersion(t *testing.T, database *store.Store, artifactID, name string) {
	t.Helper()
	seedExec(t, database, name+"'s version 2, which holds neither text nor bytes",
		`insert into artifact_versions (artifact_id, number, authors) values ($1, 2, '[{"kind":"user","id":"alice"}]')`, artifactID)
}

// convertWithMarkdown uploads markdown under name to owner as alice: the role-named Markdown
// upload that makes the file or image stored under name the owner's document of that role
// (storeArtifact). It fails the test unless the upload answers 201.
func convertWithMarkdown(t *testing.T, handler http.Handler, owner, name, markdown string) {
	t.Helper()
	converted := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]string{
		"name": name, "content": markdown,
	}, "alice")
	if converted.Code != http.StatusCreated {
		t.Fatalf("a Markdown upload under %s onto the file or image stored under that name: status=%d body=%s; want 201",
			name, converted.Code, converted.Body.String())
	}
}
