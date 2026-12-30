//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestAStagedElementIsCreatableOnlyAfterAReleaseThatReadsIt(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	previous := readManifest(t, build.path("pmdoc", "schema", "blocks.json"))
	current := readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json"))
	if unread := createdBeforeRead(current, previous.declared()); len(unread) > 0 {
		t.Errorf("this tree's manifest (version %d) creates %s, which it stages, and the previous release's manifest (version %d, commit %s) does not declare. "+
			"A build of that release would meet it unread. Make each creatable only in a release after one that reads it.",
			current.Version, strings.Join(unread, ", "), previous.Version, shortCommit(build.commit))
	}

	raised := current
	raised.Version++
	before := previous.declared()
	delete(before, "plan_task.parent")
	if unread := createdBeforeRead(raised, before); !slices.Contains(unread, "plan_task.parent") {
		t.Errorf("control: this tree's manifest at version %d against a release that does not read plan_task.parent creates %v unread, want plan_task.parent among them",
			raised.Version, unread)
	}
}

func createdBeforeRead(current blockManifest, previous map[string]elementVersions) []string {
	var unread []string
	for name, versions := range current.declared() {
		since, creatableSince := versions.numbers()
		staged := creatableSince > since
		creates := creatableSince <= current.Version
		if _, read := previous[name]; staged && creates && !read {
			unread = append(unread, name)
		}
	}
	slices.Sort(unread)
	return unread
}

func TestScratchANewFormPlanAcrossTheRollAndTheWayBack(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	sides := builds.documentSides(t)
	project := uniqueProjectKey(t, "NEWF")
	current.createProject(t, project, "A new-form plan across two builds")
	issue, spec := createDocument(t, current, project, "An issue with a plan", "The spec.\n")
	type document struct{ name, id string }
	var documents []document
	var before int
	if err := builds.database.Pool.QueryRow(t.Context(), `select count(*) from artifact_version_forms where schema_version >= 24`).Scan(&before); err != nil || before != 0 {
		t.Fatalf("SCRATCH versions of the new form before any is saved: %d (%v), want 0", before, err)
	}
	for _, one := range []struct{ name, markdown string }{
		{"new-form", "The plan.\n\n:::plan_task{#build role=\"implementer\" agent=\"implementer\" merges=\"true\"}\nBuild it.\n:::\n"},
		{"old-form", "The plan.\n\n:::plan_task{#build steps=\"implementer tester reviewer\"}\nBuild it.\n:::\n"},
		{"plain", "Only words.\n"},
	} {
		answer := current.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", documentUpload(t, one.name+".md", one.markdown), asUser(dispatchTestLogin))
		if answer.status != http.StatusCreated {
			t.Fatalf("SCRATCH save %s through the current build: %s", one.name, answer)
		}
		id, _, err := uploadedDocument(answer.body)
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, document{name: one.name, id: id})
	}
	short := func(answer httpAnswer) string {
		if answer.status < 300 {
			return fmt.Sprint(answer.status)
		}
		return fmt.Sprintf("%d %s", answer.status, answer.code())
	}
	look := func(when string, server *dispatchProcess, write bool) {
		name := builds.buildName(server)
		for at := range documents {
			one := &documents[at]
			line := fmt.Sprintf("SCRATCH | %s | %s | %s", when, name, one.name)
			text := server.send(t, http.MethodGet, "/api/v1/artifacts/"+one.id+"/text", "", asUser(dispatchTestLogin))
			line += " | text " + short(text)
			if text.status == http.StatusOK {
				line += fmt.Sprintf(" (%d bytes)", len(text.body))
			} else {
				t.Logf("SCRATCH the refusal's words: %s", text)
			}
			line += " | version " + short(server.send(t, http.MethodGet, "/api/v1/artifacts/"+one.id+"/versions/1", "", asUser(dispatchTestLogin)))
			line += " | blocks " + short(server.send(t, http.MethodGet, "/api/v1/artifacts/"+one.id+"/versions/1/blocks", "", asUser(dispatchTestLogin)))
			if write {
				line += " | edit " + short(server.send(t, http.MethodPost, "/api/v1/artifacts/"+one.id+"/edits", paragraphEdit(t, "Added "+when+" by "+name+"."), asUser(dispatchTestLogin)))
			}
			t.Log(line)
			if one.name != "new-form" && text.status != http.StatusOK {
				t.Errorf("control: the %s answers %s with %s", name, one.name, text)
			}
		}
		t.Logf("SCRATCH | %s | %s | issue %s | its documents %s | its spec %s | issue list %s | comment %s", when, name,
			short(server.send(t, http.MethodGet, "/api/v1/issues/"+issue, "", asUser(dispatchTestLogin))),
			short(server.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts", "", asUser(dispatchTestLogin))),
			short(server.send(t, http.MethodGet, "/api/v1/artifacts/"+spec+"/text", "", asUser(dispatchTestLogin))),
			short(server.send(t, http.MethodGet, "/api/v1/issues?project="+project, "", asUser(dispatchTestLogin))),
			short(server.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "Written " + when + "."}), asUser(dispatchTestLogin))))
	}
	pages := func(when string, server *dispatchProcess) {
		for _, side := range sides {
			t.Logf("SCRATCH | %s | %s | a page of the %s on the plain document is %s", when, builds.buildName(server), side.name,
				openDocumentSocket(t, server, documents[2].id, side.page).scope)
		}
	}
	count := func(when string) {
		t.Helper()
		var newest, versions, held int
		if err := builds.database.Pool.QueryRow(t.Context(), `
			with held as materialized (select version_id, schema_version from artifact_version_forms where schema_version >= 24)
			select count(*) filter (where v.number = (select max(l.number) from artifact_versions l where l.artifact_id = v.artifact_id)), count(*), count(distinct v.artifact_id)
			from held join artifact_versions v on v.id = held.version_id`).Scan(&newest, &versions, &held); err != nil {
			t.Fatal(err)
		}
		t.Logf("SCRATCH | %s | the count query | documents 59.3.0 cannot open %d | versions it cannot read %d | documents with such a version %d", when, newest, versions, held)
		if newest != 1 || held != 1 {
			t.Errorf("COUNT %s: the query counts %d documents by their newest version and %d by any version, want 1 and 1", when, newest, held)
		}
		for _, one := range documents {
			var saved, recorded, highest int
			if err := builds.database.Pool.QueryRow(t.Context(), `
				select count(*), count(f.schema_version), coalesce(max(f.schema_version), 0)
				from artifact_versions v left join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1::uuid`, one.id).Scan(&saved, &recorded, &highest); err != nil {
				t.Fatal(err)
			}
			t.Logf("SCRATCH | %s | %s | saved versions %d | with a recorded document version %d | the highest %d", when, one.name, saved, recorded, highest)
			if counted := highest >= 24; recorded == 0 || counted != (one.name == "new-form") {
				t.Errorf("COUNT %s: %s has %d recorded versions, the highest %d; want one recorded, and 24 or more for the new form alone", when, one.name, recorded, highest)
			}
		}
	}
	name := func() string { return "while both serve" }
	count(name())
	look(name(), current, false)
	look(name(), previous, true)
	look(name(), current, true)
	pages(name(), previous)
	pages(name(), current)

	stop(t, current)
	stop(t, previous)
	previous = builds.startPrevious(t, nil)
	waitForThePreviousBuildToLeaveTheFleet(t, builds)
	count("after the way back")
	look("after the way back", previous, true)
	pages("after the way back", previous)
	for _, line := range strings.Split(previous.Output.String(), "\n") {
		if strings.Contains(line, documents[0].id) && (strings.Contains(line, "WARN") || strings.Contains(line, "ERROR")) {
			t.Logf("SCRATCH the previous build logs: %.600s", line)
		}
	}
	stop(t, previous)

	current = builds.startCurrent(t, nil)
	look("forward again", current, true)
	count("forward again")
	t.Logf("SCRATCH the new-form plan at the end:\n%s", current.documentText(t, documents[0].id))
}
