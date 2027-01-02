package question

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const accessRead = "GET /api/v2/projects/{key}/access"

type eachReads struct {
	catalogue goingapi.Catalogue
	keys      []string
	filled    int
	listed    bool
}

func (r *eachReads) Catalogue() goingapi.Catalogue { return r.catalogue }

func (r *eachReads) Groups(covered string) map[string]string {
	return map[string]string{NoRead: covered, "projects": "The projects and who may see them."}
}

func (r *eachReads) Choose(_ context.Context, _ ReadSource, group agentloop.Decision, _ string, left []string) (string, error) {
	if group.Choice != "projects" || slices.Contains(left, accessRead) {
		return "", nil
	}
	return accessRead, nil
}

func (r *eachReads) Fill(ctx context.Context, source ReadSource, _ string, _ bool) ([]goingapi.Call, string, []string, error) {
	r.filled++
	if r.listed {
		if _, _, err := source.Read(ctx, "/api/v2/projects", nil); err != nil {
			return nil, "", nil, err
		}
	}
	calls := make([]goingapi.Call, len(r.keys))
	for at, key := range r.keys {
		calls[at] = goingapi.Call{Path: "/api/v2/projects/" + key + "/access"}
	}
	return calls, "", nil, nil
}

func eachCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: accessRead, Method: "GET", Pattern: "/api/v2/projects/{key}/access", Group: "projects", Description: "Who may see the project and who changes that."},
		{Name: "list_projects", Method: "GET", Pattern: "/api/v2/projects", Group: "projects", Description: "List the projects you can read."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

func TestACatalogueReadOfEachRecordReadsEveryRecordSideBySideAtEveryLevel(t *testing.T) {
	keys := []string{"P1", "P2", "P3", "P4", "P5", "P6"}
	for _, level := range []string{"fast", "standard", "deep", ""} {
		run := ferryRun("The projects are open to their members.")
		run.picks = map[string]string{pickReadGroup: "projects"}
		var want []string
		for _, key := range keys {
			run.reads["/api/v2/projects/"+key+"/access"] = fmt.Sprintf(`{"project":%q,"visibility":"public","owner":"ana@example.com"}`, key)
			want = append(want, "/api/v2/projects/"+key+"/access")
		}
		reads := &eachReads{catalogue: eachCatalogue(t), keys: keys}
		if _, err := Answer(t.Context(), run, Request{Words: "who may see each project", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: level}); err != nil {
			t.Fatal(err)
		}
		if len(run.eachReads) != 1 || !slices.Equal(run.eachReads[0], want) {
			t.Errorf("level %q read side by side %v, want the access of every project in one batch: %v", level, run.eachReads, want)
		}
		var made []string
		for _, step := range slices.Sorted(maps.Keys(run.steps)) {
			if path := run.steps[step]; strings.HasSuffix(path, "/access") {
				made = append(made, path)
			}
		}
		if !slices.Equal(made, want) {
			t.Errorf("level %q made the reads of access %v, want each once, in order: %v", level, made, want)
		}
		facts := factsOf(run)
		if strings.Contains(facts, "made the read") {
			t.Errorf("level %q read every project and says it read only some:\n%s", level, facts)
		}
		for _, key := range keys {
			if !strings.Contains(facts, key) {
				t.Errorf("level %q does not give the writer the access of %s:\n%s", level, key, facts)
			}
		}
	}
}

func TestACatalogueReadOfEachRecordSaysHowManyItReadOfHowManyItsReadsHold(t *testing.T) {
	run := ferryRun("The projects are open to their members.")
	run.picks = map[string]string{pickReadGroup: "projects"}
	var listed []string
	for n := 1; n <= 8; n++ {
		listed = append(listed, fmt.Sprintf(`{"key":"P%d","name":"Project %d"}`, n, n))
	}
	run.reads["/api/v2/projects?limit=200&offset=0"] = `{"items":[` + strings.Join(listed, ",") + `],"total":8}`
	keys := []string{"P1", "P2", "P3", "P4", "P5"}
	for _, key := range keys {
		run.reads["/api/v2/projects/"+key+"/access"] = fmt.Sprintf(`{"project":%q,"visibility":"public","owner":"ana@example.com"}`, key)
	}
	reads := &eachReads{catalogue: eachCatalogue(t), keys: keys, listed: true}
	if _, err := Answer(t.Context(), run, Request{Words: "who may see each project", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: "standard"}); err != nil {
		t.Fatal(err)
	}
	facts := factsOf(run)
	if !strings.Contains(facts, "each of the 8 projects that Dispatch's reads hold") || !strings.Contains(facts, "for 5 of them") {
		t.Errorf("a read of 5 of the 8 projects the reads hold does not give both numbers:\n%s", facts)
	}
}

func TestAQuestionGeneralKnowledgeAnswersMakesNoCatalogueRead(t *testing.T) {
	run := ferryRun("A ferry is a boat that carries people across water.")
	run.yes = map[string]bool{aspectGeneral: true}
	run.picks = map[string]string{pickReadGroup: "projects"}
	reads := &eachReads{catalogue: eachCatalogue(t), keys: []string{"P1"}}
	if _, err := Answer(t.Context(), run, Request{Words: "what is a ferry", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: "deep"}); err != nil {
		t.Fatal(err)
	}
	if reads.filled != 0 || len(run.steps) != 0 {
		t.Errorf("a question that general knowledge answers filled %d reads and saved the reads %v, want none", reads.filled, run.steps)
	}
	control := ferryRun("A ferry is a boat that carries people across water.")
	control.picks = map[string]string{pickReadGroup: "projects"}
	controlReads := &eachReads{catalogue: eachCatalogue(t), keys: []string{"P1"}}
	if _, err := Answer(t.Context(), control, Request{Words: "what is a ferry", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: controlReads, Level: "deep"}); err != nil {
		t.Fatal(err)
	}
	if _, asked := control.asked[pickReadGroup]; !asked || controlReads.filled != 1 {
		t.Errorf("the same question, not judged general, asked the group %t and filled %d reads, want the group asked and one read, so this test shows nothing", asked, controlReads.filled)
	}
	without := ferryRun("FERRY-7 is about the winter timetable.")
	ask(t, without, "what is FERRY-7 about")
	if _, asked := without.asked[pickReadGroup]; asked {
		t.Error("an answer with no Reads asked which group of reads to make")
	}
}

const membersRead = "GET /api/v2/projects/{key}/members"

type membersReads struct{ catalogue goingapi.Catalogue }

func (r *membersReads) Catalogue() goingapi.Catalogue { return r.catalogue }

func (r *membersReads) Groups(covered string) map[string]string {
	return map[string]string{NoRead: covered, "projects": "The projects and their members."}
}

func (r *membersReads) Choose(_ context.Context, _ ReadSource, group agentloop.Decision, _ string, left []string) (string, error) {
	if group.Choice != "projects" || slices.Contains(left, membersRead) {
		return "", nil
	}
	return membersRead, nil
}

func (r *membersReads) Fill(context.Context, ReadSource, string, bool) ([]goingapi.Call, string, []string, error) {
	return []goingapi.Call{{Path: "/api/v2/projects/FERRY/members", Query: map[string]goingapi.QueryValues{"limit": {"3"}}}}, "", nil, nil
}

func memberRow(login string) string { return fmt.Sprintf(`{"login":%q}`, login) }

func membersRun(t *testing.T, versions ...[]string) (*fakeRun, *membersReads) {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: membersRead, Method: "GET", Pattern: "/api/v2/projects/{key}/members", Group: "projects",
		Description: "The members of the project.", Query: []goingapi.Parameter{{Name: "limit"}, {Name: "offset"}}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := ferryRun("The members of FERRY are listed.")
	run.picks = map[string]string{pickReadGroup: "projects"}
	run.lists = append(run.lists, servedList("/api/v2/projects/FERRY/members", []string{""}, versions...))
	return run, &membersReads{catalogue: catalogue}
}

func TestACatalogueListThatLosesAMemberAndGainsOneBetweenTwoPagesIsReadAgain(t *testing.T) {
	before := []string{memberRow("m-a"), memberRow("m-1"), memberRow("m-2"), memberRow("m-x")}
	after := []string{memberRow("m-1"), memberRow("m-2"), memberRow("m-x"), memberRow("m-new")}
	run, reads := membersRun(t, before, after)
	if _, err := Answer(t.Context(), run, Request{Words: "who are the members of FERRY", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: "deep"}); err != nil {
		t.Fatal(err)
	}
	facts := factsOf(run)
	for _, held := range []string{"m-1", "m-2", "m-x", "m-new"} {
		if !strings.Contains(facts, held) {
			t.Errorf("the answer lacks the member %s:\n%.2000s", held, facts)
		}
	}
	if strings.Contains(facts, "m-a") || strings.Contains(facts, "changed each time") || strings.Contains(facts, "only part of it") {
		t.Errorf("the answer holds the member m-a, who left, or says the list is not whole:\n%.2000s", facts)
	}
	var made []string
	for _, step := range slices.Sorted(maps.Keys(run.steps)) {
		if path := run.steps[step]; strings.HasPrefix(path, "/api/v2/projects/FERRY/members") {
			made = append(made, path)
		}
	}
	want := []string{"/api/v2/projects/FERRY/members?limit=3", "/api/v2/projects/FERRY/members?limit=3&offset=2",
		"/api/v2/projects/FERRY/members?limit=3", "/api/v2/projects/FERRY/members?limit=3&offset=2"}
	if !slices.Equal(made, want) {
		t.Errorf("the reads are %v, want %v", made, want)
	}
}

func TestACatalogueListThatChangesAtEveryReadIsSaidToBePart(t *testing.T) {
	var versions [][]string
	for read := range 8 {
		versions = append(versions, rowsOf(1+read, 201, func(n int) string { return memberRow(fmt.Sprintf("m-%03d", n)) }))
	}
	run, reads := membersRun(t, versions...)
	if _, err := Answer(t.Context(), run, Request{Words: "who are the members of FERRY", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: "deep"}); err != nil {
		t.Fatal(err)
	}
	if facts := factsOf(run); !strings.Contains(facts, "changed each time Dispatch read it") {
		t.Errorf("a list that changed at every reading is not said to be part:\n%.2000s", facts)
	}
}

type projectsFirstReads struct {
	catalogue goingapi.Catalogue
	chosen    []string
}

func (r *projectsFirstReads) Catalogue() goingapi.Catalogue { return r.catalogue }

func (r *projectsFirstReads) Groups(covered string) map[string]string {
	return map[string]string{NoRead: covered, "projects": "The projects and who may see them."}
}

func (r *projectsFirstReads) Choose(ctx context.Context, source ReadSource, _ agentloop.Decision, _ string, left []string) (string, error) {
	for _, name := range []string{"list_projects", accessRead} {
		if slices.Contains(left, name) {
			continue
		}
		if _, err := source.Decide(ctx, []byte(`{}`), map[string]agentloop.Question{"route": choice(map[string]string{name: name, "none": "none"}, "Which read?")}); err != nil {
			return "", err
		}
		r.chosen = append(r.chosen, name)
		return name, nil
	}
	return "", nil
}

func (r *projectsFirstReads) Fill(ctx context.Context, source ReadSource, name string, _ bool) ([]goingapi.Call, string, []string, error) {
	if name == accessRead {
		if _, err := source.Decide(ctx, []byte(`{}`), map[string]agentloop.Question{"path:key": choice(map[string]string{"FERRY": "FERRY, the one on the open page", "none": "none"}, "Which project?")}); err != nil {
			return nil, "", nil, err
		}
		return []goingapi.Call{{Path: "/api/v2/projects/FERRY/access"}}, "", nil, nil
	}
	return []goingapi.Call{{Path: "/api/v2/projects", Query: map[string]goingapi.QueryValues{"limit": {"50"}}}}, "", nil, nil
}

func TestACatalogueReadThatTheAnswerMadeAlreadyIsNeverMadeAgain(t *testing.T) {
	for level, calls := range map[string]int{"fast": 6, "standard": 24} {
		run := ferryRun("FERRY is owned by ana@example.com.")
		run.limit = calls
		run.picks = map[string]string{pickReadGroup: "projects"}
		run.reads["/api/v2/projects?limit=50"] = run.reads["/api/v2/projects?limit=200&offset=0"]
		run.reads["/api/v2/projects/FERRY/access"] = `{"project":"FERRY","owner":"ana@example.com","visibility":"private","people":["bo@example.com"]}`
		reads := &projectsFirstReads{catalogue: eachCatalogue(t)}
		if _, err := Answer(t.Context(), run, Request{Words: "who owns this project and who may see it", Project: "FERRY", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: level}); err != nil {
			t.Fatal(err)
		}
		var projects, access int
		for _, path := range run.steps {
			switch {
			case path == "/api/v2/projects" || strings.HasPrefix(path, "/api/v2/projects?"):
				projects++
			case path == "/api/v2/projects/FERRY/access":
				access++
			}
		}
		if projects != 1 || access != 1 {
			t.Errorf("level %s read the list of projects %d times and the access of FERRY %d times (choices %v), want each once", level, projects, access, reads.chosen)
		}
		if facts := factsOf(run); !strings.Contains(facts, "bo@example.com") {
			t.Errorf("level %s does not give the writer who may see FERRY:\n%.1500s", level, facts)
		}
	}
}

func TestACatalogueListWithoutATotalIsReadThroughItsLastPage(t *testing.T) {
	rows := []string{memberRow("m-1"), memberRow("m-2"), memberRow("m-3"), memberRow("m-4"), memberRow("m-5")}
	for _, c := range []struct {
		name   string
		hidden []string
	}{
		{name: "an asker who may not see some private project", hidden: []string{"m-3"}},
		{name: "control: an asker who sees every project"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run, reads := membersRun(t, rows)
			if c.hidden != nil {
				run.lists[len(run.lists)-1] = servedOpen(run.lists[len(run.lists)-1], c.hidden...)
			}
			if _, err := Answer(t.Context(), run, Request{Words: "who are the members of FERRY", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: "deep"}); err != nil {
				t.Fatal(err)
			}
			facts := factsOf(run)
			for _, member := range []string{"m-1", "m-2", "m-3", "m-4", "m-5"} {
				if strings.Contains(facts, member) == slices.Contains(c.hidden, member) {
					t.Errorf("the answer holds the member %s %t, want %t:\n%.2000s", member, strings.Contains(facts, member), !slices.Contains(c.hidden, member), facts)
				}
			}
			var made []string
			for _, step := range slices.Sorted(maps.Keys(run.steps)) {
				if path := run.steps[step]; strings.HasPrefix(path, "/api/v2/projects/FERRY/members") {
					made = append(made, path)
				}
			}
			if want := []string{"/api/v2/projects/FERRY/members?limit=3", "/api/v2/projects/FERRY/members?limit=3&offset=2"}; !slices.Equal(made, want) {
				t.Errorf("the reads are %v, want %v", made, want)
			}
		})
	}
}

func TestOneDocumentsReadSaysTheDocumentThePlanShowsAndNoID(t *testing.T) {
	t.Parallel()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: "GET /api/v2/artifacts/{id}", Method: "GET", Pattern: documentPattern, Group: "artifacts", Description: "Read one artifact."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for called, want := range map[string]string{
		"":                     "Read one document",
		"“Export limits spec”": "Read the document “Export limits spec”",
		"the spec of DEMO-7":   "Read the spec of DEMO-7",
	} {
		if got := ReadLabel(catalogue, "/api/v2/artifacts/a-spec", called); got != want {
			t.Errorf("ReadLabel(%q) = %q, want %q", called, got, want)
		}
	}
}
