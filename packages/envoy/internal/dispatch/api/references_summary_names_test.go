package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestTheSummaryNamesOnlyTheRowsItAnswers holds the summary to the names it computes: of an issue
// with 55 mentions out, 54 in and a pointer each way, it names the two pointers' rows and the 50
// newest mentions each way, the rows it answers, and no other; each answered row is named as the
// whole read names it.
func TestTheSummaryNamesOnlyTheRowsItAnswers(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "NAMES")
	other := summaryTestIssue(t, handler, "NAMES", "Library loan limits", "", ":::requirement{#r1}\nLoans last two weeks.\n:::\n")
	issue := summaryTestIssue(t, handler, "NAMES", "Quarry blasting permit", other.Key, ":::requirement{#r1}\nBlasts wait for noon.\n:::\n")
	source := summaryTestIssue(t, handler, "NAMES", "Canal lock timetable", issue.Key, "")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+other.Key+"/spec#b-r1\"}\nA pointer out, at the parent's requirement.\n:::\n")
	uploadDocument(t, handler, "/api/v1/issues/"+source.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\"}\nA pointer in, from a child.\n:::\n")
	for index := range 55 {
		target := createReferenceAPIComment(t, handler, other.Key, fmt.Sprintf("Target %d.", index))
		createReferenceAPIComment(t, handler, issue.Key, "It links dispatch://"+other.Key+"/comment/"+target.ID)
		if index < 54 {
			createReferenceAPIComment(t, handler, source.Key, fmt.Sprintf("Citation %d of dispatch://%s", index, issue.Key))
		}
	}
	read, err := refs.NewestClosureLinks(context.Background(), database.Pool, model.ServerReader, issue.Key, text.Origins{})
	if err != nil {
		t.Fatalf("read the references of %s: %v", issue.Key, err)
	}
	if len(read.Links) != 56 || len(read.LinkedFrom) != 55 {
		t.Fatalf("the fixture holds %d rows out and %d in, want 56 and 55", len(read.Links), len(read.LinkedFrom))
	}
	var named []string
	summary := referenceSummaryOf(read, func(links []model.ReferenceLink) {
		for _, link := range links {
			named = append(named, link.Node.Kind+" "+link.Node.ID)
		}
		read.Name(links)
	}, false)
	var answered []string
	for _, side := range []referenceSummarySide{summary.Out, summary.In} {
		for _, row := range slices.Concat(side.Deliberate, side.Mentions.Items) {
			answered = append(answered, row.Row.Node.Kind+" "+row.Row.Node.ID)
			if row.Row.Name == "" {
				t.Errorf("the summary answers %s %s with no name", row.Row.Node.Kind, row.Row.Node.ID)
			}
		}
	}
	slices.Sort(named)
	slices.Sort(answered)
	if len(answered) != 102 || !slices.Equal(named, answered) {
		t.Errorf("the summary named %d rows %v, want the %d it answers %v", len(named), named, len(answered), answered)
	}
}

func referenceNamingFixture(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "WINDOW")
	other := summaryTestIssue(t, handler, "WINDOW", "Library loan limits", "", ":::requirement{#r1}\nLoans last two weeks.\n:::\n")
	issue := summaryTestIssue(t, handler, "WINDOW", "Quarry blasting permit", other.Key, ":::requirement{#r1}\nBlasts wait for noon.\n:::\n")
	source := summaryTestIssue(t, handler, "WINDOW", "Canal lock timetable", issue.Key, "")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+other.Key+"/spec#b-r1\"}\nThe permit needs this requirement.\n:::\n")
	uploadDocument(t, handler, "/api/v1/issues/"+source.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\"}\nThe timetable needs this requirement.\n:::\n")
	for index := range 3 {
		body := fmt.Sprintf("Target %d.", index)
		if index == 0 {
			body += " It cites dispatch://" + issue.Key + " back."
		}
		target := createReferenceAPIComment(t, handler, other.Key, body)
		createReferenceAPIComment(t, handler, issue.Key, "It links dispatch://"+other.Key+"/comment/"+target.ID)
		createReferenceAPIComment(t, handler, source.Key, fmt.Sprintf("Citation %d of dispatch://%s", index, issue.Key))
	}
	return handler, database, issue.Key
}

func TestAPlainReferencePageNamesOnlyItsWindow(t *testing.T) {
	t.Parallel()
	_, database, key := referenceNamingFixture(t)
	for _, direction := range []string{"out", "in"} {
		for _, offset := range []int{1, 4, 9} {
			t.Run(fmt.Sprintf("%s at %d", direction, offset), func(t *testing.T) {
				read, err := refs.ClosureLinks(t.Context(), database.Pool, model.ServerReader, key, text.Origins{})
				if err != nil {
					t.Fatal(err)
				}
				if len(read.Links) != 4 || len(read.LinkedFrom) != 5 {
					t.Fatalf("the fixture has %d out and %d in, want 4 and 5 before deduplication", len(read.Links), len(read.LinkedFrom))
				}
				for _, link := range slices.Concat(read.Links, read.LinkedFrom) {
					if link.Name != "" {
						t.Fatalf("the unnamed read already named %s %s", link.Node.Kind, link.Node.ID)
					}
				}
				var served server
				answer := served.referenceDisclosurePage(read, direction, 1, offset, false)
				if want := min(1, max(4-offset, 0)); answer.Total != 4 || len(answer.Items) != want {
					t.Fatalf("the page answers %d of %d rows, want %d of 4", len(answer.Items), answer.Total, want)
				}
				selected := map[string]bool{}
				for _, row := range answer.Items {
					if row.Row.Name == "" {
						t.Errorf("the page did not name %s %s", row.Row.Node.Kind, row.Row.Node.ID)
					}
					selected[referenceDisclosureKey(row.Row.Node)] = true
				}
				for _, side := range []struct {
					direction string
					links     []model.ReferenceLink
				}{{"out", read.Links}, {"in", read.LinkedFrom}} {
					for _, link := range side.links {
						wantNamed := direction == "out" && side.direction == "out" && selected[referenceDisclosureKey(link.Node)]
						if (link.Name != "") != wantNamed {
							t.Errorf("%s page at %d left the %s candidate %s named %t, want %t",
								direction, offset, side.direction, referenceDisclosureKey(link.Node), link.Name != "", wantNamed)
						}
					}
				}
			})
		}
	}
}
