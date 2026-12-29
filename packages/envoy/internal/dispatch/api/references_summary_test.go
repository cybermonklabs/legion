package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type summaryTestRow struct {
	Row            json.RawMessage `json:"row"`
	AlsoReferences bool            `json:"also_references"`
}

type summaryTestSide struct {
	Deliberate []summaryTestRow     `json:"deliberate"`
	Mentions   page[summaryTestRow] `json:"mentions"`
}

type summaryTestRead struct {
	Form string          `json:"form"`
	Out  summaryTestSide `json:"out"`
	In   summaryTestSide `json:"in"`
}

type summaryTestWhole struct {
	Links      []json.RawMessage `json:"links"`
	LinkedFrom []json.RawMessage `json:"linked_from"`
}

func summaryTestLink(t testing.TB, row json.RawMessage) model.ReferenceLink {
	t.Helper()
	var link model.ReferenceLink
	if err := json.Unmarshal(row, &link); err != nil {
		t.Fatalf("decode the row %s: %v", row, err)
	}
	return link
}

func summaryTestNode(t testing.TB, row json.RawMessage) string {
	t.Helper()
	link := summaryTestLink(t, row)
	return link.Node.Kind + " " + link.Node.ID
}

func summaryTestNodes(t testing.TB, rows []summaryTestRow) []string {
	t.Helper()
	nodes := make([]string, len(rows))
	for index, row := range rows {
		nodes[index] = summaryTestNode(t, row.Row)
	}
	return nodes
}

func summaryTestGet(t testing.TB, handler http.Handler, key, query string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/issues/" + key + "/references"
	if query != "" {
		target += "?" + query
	}
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response
}

func summaryTestIssue(t *testing.T, handler http.Handler, project, title, parent, spec string) model.Issue {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	if spec != "" {
		body["spec"] = spec
	}
	response := createIssueRequest(t, handler, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

func summaryTestTrees(trees bool) string {
	if trees {
		return "with trees"
	}
	return "without trees"
}

func TestTheSummaryListsEveryDeliberateLinkAndTheNewestFiftyMentionsEachWay(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "SUMMARY")
	other := summaryTestIssue(t, handler, "SUMMARY", "Ledger export format", "", ":::requirement{#r1}\nExports are CSV.\n:::\n")
	issue := summaryTestIssue(t, handler, "SUMMARY", "Harbour crane schedule", other.Key, ":::requirement{#r1}\nCranes run at dawn.\n:::\n")
	source := summaryTestIssue(t, handler, "SUMMARY", "Weekly tide notes", issue.Key, "")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+other.Key+"/spec#b-r1\"}\nAn old pointer out, at the parent's requirement.\n:::\n")
	pointedIn := uploadDocument(t, handler, "/api/v1/issues/"+source.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\"}\nAn old pointer in, from a child.\n:::\n").Artifact
	pointedBoth := uploadDocument(t, handler, "/api/v1/issues/"+source.Key, "cross-checks.md",
		":::check{#k1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\"}\nA pointer in that is only mentioned out.\n:::\n").Artifact
	createReferenceAPIComment(t, handler, issue.Key, "It mentions dispatch://"+source.Key+"/artifact/"+pointedBoth.Slug)
	both := createReferenceAPIComment(t, handler, source.Key, "It cites dispatch://"+issue.Key)
	createReferenceAPIComment(t, handler, issue.Key, "It links dispatch://"+source.Key+"/comment/"+both.ID)
	var out, in []string
	for index := range 53 {
		target := createReferenceAPIComment(t, handler, other.Key, fmt.Sprintf("Target %d.", index))
		createReferenceAPIComment(t, handler, issue.Key, "It links dispatch://"+other.Key+"/comment/"+target.ID)
		out = append(out, "comment "+target.ID)
		citing := createReferenceAPIComment(t, handler, source.Key, fmt.Sprintf("Citation %d of dispatch://%s", index, issue.Key))
		in = append(in, "comment "+citing.ID)
	}
	createReferenceAPIComment(t, handler, issue.Key, "It mentions dispatch://"+other.Key+"/spec")
	slices.Reverse(out)
	slices.Reverse(in)
	out = append(out, "comment "+both.ID)
	outDeliberate := []string{"artifact " + other.PrimaryArtifactID, "artifact " + pointedBoth.ID}
	slices.Sort(outDeliberate)
	counts := decodeBody[issueReferenceCounts](t, summaryTestGet(t, handler, issue.Key, "counts=only", false))
	if counts.ReferencesCount != 56 || counts.ReferencedByCount != 54 || counts.Truncated {
		t.Fatalf("the counts are %+v, want 56 out and 54 in without truncation", counts)
	}

	for _, trees := range []bool{false, true} {
		t.Run(summaryTestTrees(trees), func(t *testing.T) {
			whole := summaryTestGet(t, handler, issue.Key, "", trees)
			full := decodeBody[summaryTestWhole](t, whole)
			plain := map[string]*httptest.ResponseRecorder{}
			for _, direction := range []string{"out", "in"} {
				plain[direction] = summaryTestGet(t, handler, issue.Key, "direction="+direction+"&limit=200", trees)
			}
			response := summaryTestGet(t, handler, issue.Key, "form=summary", trees)
			read := decodeBody[summaryTestRead](t, response)
			if read.Form != "summary" {
				t.Fatalf("form=summary answered no summary: %s", response.Body.String())
			}
			if fields := decodeBody[map[string]json.RawMessage](t, response); len(fields) != 3 {
				t.Errorf("the summary answers fields beside form, out and in: %s", response.Body.String())
			}
			for _, side := range []struct {
				direction  string
				read       summaryTestSide
				deliberate []string
				kinds      map[string][]string
				mentions   []string
				whole      []json.RawMessage
				total      int
			}{
				{"out", read.Out, outDeliberate, map[string][]string{
					"artifact " + other.PrimaryArtifactID: {"mentions", "serves"},
					"artifact " + pointedBoth.ID:          {"mentions"},
				}, out, full.Links, counts.ReferencesCount},
				{"in", read.In, []string{"artifact " + pointedIn.ID}, map[string][]string{
					"artifact " + pointedIn.ID: {"serves"},
				}, in, full.LinkedFrom, counts.ReferencedByCount},
			} {
				if got := summaryTestNodes(t, side.read.Deliberate); !slices.Equal(got, side.deliberate) {
					t.Errorf("the deliberate rows %s are %v, want the old pointers' nodes %v", side.direction, got, side.deliberate)
				}
				for _, row := range side.read.Deliberate {
					node := summaryTestNode(t, row.Row)
					if kinds := summaryTestLink(t, row.Row).Kinds; !slices.Equal(kinds, side.kinds[node]) {
						t.Errorf("the deliberate row %s of %s has the kinds %v, want %v", side.direction, node, kinds, side.kinds[node])
					}
				}
				mentions := side.read.Mentions
				if got := summaryTestNodes(t, mentions.Items); mentions.Total != len(side.mentions) || mentions.Limit != 50 || mentions.Offset != 0 ||
					!slices.Equal(got, side.mentions[:50]) {
					t.Errorf("the mentions %s are %v of %d (limit %d, offset %d), want the newest 50 of %d: %v",
						side.direction, got, mentions.Total, mentions.Limit, mentions.Offset, len(side.mentions), side.mentions[:50])
				}
				if len(side.read.Deliberate)+mentions.Total != side.total {
					t.Errorf("the summary %s counts %d deliberate and %d mentions, want %d nodes", side.direction, len(side.read.Deliberate), mentions.Total, side.total)
				}
				wholeRows := map[string]json.RawMessage{}
				for _, row := range side.whole {
					wholeRows[summaryTestNode(t, row)] = row
				}
				for _, row := range slices.Concat(side.read.Deliberate, mentions.Items) {
					node := summaryTestNode(t, row.Row)
					if !bytes.Equal(row.Row, wholeRows[node]) {
						t.Errorf("the summary's row %s of %s is %s, want the whole read's %s", side.direction, node, row.Row, wholeRows[node])
					}
					if want := side.direction == "out" && node == "artifact "+pointedBoth.ID; row.AlsoReferences != want {
						t.Errorf("the summary's row %s of %s says also_references %t, want %t", side.direction, node, row.AlsoReferences, want)
					}
				}
				for _, order := range []string{"", "&order=newest"} {
					classTotal := 0
					for _, class := range []struct {
						name  string
						nodes []string
					}{{"deliberate", side.deliberate}, {"mentions", side.mentions}} {
						query := "direction=" + side.direction + "&kind_class=" + class.name + order + "&limit=200"
						got := decodeBody[page[summaryTestRow]](t, summaryTestGet(t, handler, issue.Key, query, trees))
						classTotal += got.Total
						if nodes := slices.Sorted(slices.Values(summaryTestNodes(t, got.Items))); got.Total != len(class.nodes) ||
							!slices.Equal(nodes, slices.Sorted(slices.Values(class.nodes))) {
							t.Errorf("?%s lists %v of %d, want %v of %d", query, nodes, got.Total, class.nodes, len(class.nodes))
						}
						if order != "" && class.name == "mentions" {
							if nodes := summaryTestNodes(t, got.Items); !slices.Equal(nodes, side.mentions) {
								t.Errorf("?%s lists %v, want newest mentions %v", query, nodes, side.mentions)
							}
						}
						for _, row := range got.Items {
							node := summaryTestNode(t, row.Row)
							if !bytes.Equal(row.Row, wholeRows[node]) {
								t.Errorf("?%s row %s is %s, want the whole read's %s", query, node, row.Row, wholeRows[node])
							}
							if want := side.direction == "out" && (node == "artifact "+pointedBoth.ID || node == "comment "+both.ID); row.AlsoReferences != want {
								t.Errorf("?%s row %s says also_references %t, want %t", query, node, row.AlsoReferences, want)
							}
						}
					}
					if classTotal != side.total {
						t.Errorf("the class pages %s%s count %d nodes, want %d", side.direction, order, classTotal, side.total)
					}
				}
				rest := decodeBody[page[summaryTestRow]](t, summaryTestGet(t, handler, issue.Key,
					"direction="+side.direction+"&kind_class=mentions&order=newest&limit=200&offset=50", trees))
				if got := summaryTestNodes(t, rest.Items); rest.Total != len(side.mentions) || rest.Limit != 200 || rest.Offset != 50 ||
					!slices.Equal(got, side.mentions[50:]) {
					t.Errorf("the rest of the mentions %s are %v of %d, want %v of %d", side.direction, got, rest.Total, side.mentions[50:], len(side.mentions))
				}
				for _, row := range rest.Items {
					node := summaryTestNode(t, row.Row)
					if want := side.direction == "out" && node == "comment "+both.ID; row.AlsoReferences != want {
						t.Errorf("the rest row %s of %s says also_references %t, want %t", side.direction, node, row.AlsoReferences, want)
					}
					if !bytes.Equal(row.Row, wholeRows[node]) {
						t.Errorf("the rest row %s of %s is %s, want the whole read's %s", side.direction, node, row.Row, wholeRows[node])
					}
				}
				past := decodeBody[page[summaryTestRow]](t, summaryTestGet(t, handler, issue.Key,
					"direction="+side.direction+"&kind_class=mentions&order=newest&limit=1&offset=200", trees))
				if past.Items == nil || len(past.Items) != 0 || past.Total != len(side.mentions) {
					t.Errorf("the mentions %s past their end answer %+v, want no rows and the total %d", side.direction, past, len(side.mentions))
				}
				query := "direction=" + side.direction + "&limit=200"
				again := summaryTestGet(t, handler, issue.Key, query, trees)
				before := plain[side.direction]
				if !bytes.Equal(again.Body.Bytes(), before.Body.Bytes()) || again.Header().Get("ETag") != before.Header().Get("ETag") {
					t.Errorf("the plain page ?%s changed its bytes or ETag after the class reads", query)
				}
				if got := decodeBody[page[summaryTestRow]](t, again); got.Total != side.total || len(got.Items) != side.total {
					t.Errorf("the plain page ?%s lists %d of %d nodes, want %d", query, len(got.Items), got.Total, side.total)
				}
			}
			for _, query := range []string{"", "versions=all"} {
				again := summaryTestGet(t, handler, issue.Key, query, trees)
				if !bytes.Equal(again.Body.Bytes(), whole.Body.Bytes()) || again.Header().Get("ETag") != whole.Header().Get("ETag") {
					t.Errorf("the whole read ?%s answers ETag %s and %s, want ETag %s and %s",
						query, again.Header().Get("ETag"), again.Body.String(), whole.Header().Get("ETag"), whole.Body.String())
				}
			}
			etag := response.Header().Get("ETag")
			if etag == "" || etag == whole.Header().Get("ETag") {
				t.Fatalf("the summary's ETag is %q beside the whole read's %q", etag, whole.Header().Get("ETag"))
			}
			if trees {
				return
			}
			if again := issueReferencesQueryRequest(t, handler, issue.Key, "form=summary", etag); again.Code != http.StatusNotModified {
				t.Errorf("the summary asked again with its ETag answers %d, want 304", again.Code)
			}
		})
	}
}

func TestANewestPageOrdersLinksOfOneTimeByKindThenID(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "TIE")
	issue := summaryTestIssue(t, handler, "TIE", "Orchard pruning plan", "", "")
	newer := summaryTestIssue(t, handler, "TIE", "Bakery oven repair", "", "")
	tied := summaryTestIssue(t, handler, "TIE", "Choir rehearsal rota", "", "")
	var comments []string
	var body strings.Builder
	for index := range 3 {
		comment := createReferenceAPIComment(t, handler, newer.Key, fmt.Sprintf("Tied target %d.", index))
		comments = append(comments, "comment "+comment.ID)
		fmt.Fprintf(&body, "dispatch://%s/comment/%s ", newer.Key, comment.ID)
	}
	fmt.Fprintf(&body, "dispatch://%s dispatch://%s", newer.Key, tied.Key)
	createReferenceAPIComment(t, handler, issue.Key, body.String())
	createReferenceAPIComment(t, handler, issue.Key, "Again dispatch://"+newer.Key)
	slices.Sort(comments)
	for _, read := range []struct{ query string }{
		{"direction=out&order=newest&limit=200"},
		{"direction=out&kind_class=mentions&order=newest&limit=200"},
	} {
		want := slices.Concat([]string{"issue " + newer.Key}, comments, []string{"issue " + tied.Key})
		got := decodeBody[page[summaryTestRow]](t, summaryTestGet(t, handler, issue.Key, read.query, false))
		if nodes := summaryTestNodes(t, got.Items); got.Total != 5 || !slices.Equal(nodes, want) {
			t.Errorf("?%s lists %v of %d, want %v", read.query, nodes, got.Total, want)
		}
	}
	summary := decodeBody[summaryTestRead](t, summaryTestGet(t, handler, issue.Key, "form=summary", false))
	want := slices.Concat([]string{"issue " + newer.Key}, comments, []string{"issue " + tied.Key})
	if nodes := summaryTestNodes(t, summary.Out.Mentions.Items); !slices.Equal(nodes, want) {
		t.Errorf("the summary's mentions out are %v, want %v", nodes, want)
	}
	plain := decodeBody[page[summaryTestRow]](t, summaryTestGet(t, handler, issue.Key, "direction=out&limit=200", false))
	ordered := slices.Concat(comments, []string{"issue " + newer.Key, "issue " + tied.Key})
	if nodes := summaryTestNodes(t, plain.Items); !slices.Equal(nodes, ordered) {
		t.Errorf("the page without order lists %v, want %v", nodes, ordered)
	}
}

func TestTheNewReferencesOptionsRefuseWhatTheyCannotAnswer(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "REFUSE")
	issue := createReferenceAPIIssue(t, handler, "REFUSE")
	for _, query := range []string{
		"form=", "form=whole", "form=summary&form=summary", "form=summary&counts=only", "form=summary&direction=in",
		"form=summary&limit=50", "form=summary&offset=0", "form=summary&kind_class=mentions", "form=summary&order=newest",
		"kind_class=mentions", "order=newest", "kind_class=deliberate&limit=5", "counts=only&kind_class=mentions", "counts=only&order=newest",
		"direction=out&kind_class=", "direction=in&kind_class=all", "direction=out&kind_class=mentions&kind_class=deliberate",
		"direction=in&order=", "direction=out&order=oldest", "direction=in&order=newest&order=newest",
		"direction=out&kind_class=mentions&limit=201", "direction=in&order=newest&offset=-1",
	} {
		response := issueReferencesQueryRequest(t, handler, issue.Key, query, "")
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" {
			t.Errorf("?%s: status=%d body=%s, want 400 INVALID_QUERY", query, response.Code, response.Body.String())
		}
	}
	for _, query := range []string{
		"direction=in&kind_class=deliberate", "direction=out&kind_class=mentions", "direction=out&order=newest",
		"direction=in&kind_class=mentions&order=newest&limit=200&offset=3", "versions=latest&direction=out&kind_class=deliberate",
	} {
		got := decodeBody[page[summaryTestRow]](t, summaryTestGet(t, handler, issue.Key, query, false))
		if got.Items == nil || len(got.Items) != 0 || got.Total != 0 {
			t.Errorf("?%s answers %+v, want an empty page", query, got)
		}
	}
	for _, query := range []string{"form=summary", "versions=latest&form=summary"} {
		response := summaryTestGet(t, handler, issue.Key, query, false)
		got := decodeBody[summaryTestRead](t, response)
		if got.Form != "summary" || got.Out.Deliberate == nil || got.In.Deliberate == nil || got.Out.Mentions.Items == nil ||
			got.In.Mentions.Items == nil || got.Out.Mentions.Total != 0 || got.In.Mentions.Total != 0 || got.Out.Mentions.Limit != 50 {
			t.Errorf("?%s answers %s, want an empty summary with [] for each list", query, response.Body.String())
		}
	}
	if whole := decodeBody[summaryTestWhole](t, summaryTestGet(t, handler, issue.Key, "limit=5", false)); whole.Links == nil {
		t.Error("?limit=5 alone no longer answers the whole read")
	}
}

func TestEachKindClassPageInTheDefaultOrderIsTheDefaultPageSplitByClass(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "SPLIT")
	other := summaryTestIssue(t, handler, "SPLIT", "Ferry ticket pricing", "", ":::requirement{#r1}\nFares round to whole coins.\n:::\n")
	issue := summaryTestIssue(t, handler, "SPLIT", "Lighthouse lamp survey", other.Key, ":::requirement{#r1}\nLamps are checked monthly.\n:::\n")
	source := summaryTestIssue(t, handler, "SPLIT", "Garden irrigation log", issue.Key, "")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+other.Key+"/spec#b-r1\"}\nA pointer out, at the parent's requirement.\n:::\n")
	pointedIn := uploadDocument(t, handler, "/api/v1/issues/"+source.Key, "checks.md",
		":::check{#k1 serves=\"dispatch://"+issue.Key+"/spec#b-r1\"}\nA pointer in, from a child.\n:::\n").Artifact
	both := createReferenceAPIComment(t, handler, source.Key, "It cites dispatch://"+issue.Key)
	cited := createReferenceAPIComment(t, handler, source.Key, "It cites dispatch://"+issue.Key+" too")
	target := createReferenceAPIComment(t, handler, other.Key, "A target.")
	createReferenceAPIComment(t, handler, issue.Key,
		"It links dispatch://"+source.Key+"/comment/"+both.ID+" and dispatch://"+other.Key+"/comment/"+target.ID)
	counts := decodeBody[issueReferenceCounts](t, summaryTestGet(t, handler, issue.Key, "counts=only", false))
	for _, trees := range []bool{false, true} {
		summary := decodeBody[summaryTestRead](t, summaryTestGet(t, handler, issue.Key, "form=summary", trees))
		for _, direction := range []struct {
			name       string
			total      int
			deliberate []string
			mentions   []string
			summary    summaryTestSide
		}{
			{"out", counts.ReferencesCount, []string{"artifact " + other.PrimaryArtifactID}, []string{"comment " + both.ID, "comment " + target.ID}, summary.Out},
			{"in", counts.ReferencedByCount, []string{"artifact " + pointedIn.ID}, []string{"comment " + cited.ID}, summary.In},
		} {
			today := decodeBody[page[summaryTestRow]](t, summaryTestGet(t, handler, issue.Key, "direction="+direction.name+"&limit=200", trees))
			if today.Total != direction.total || len(today.Items) != direction.total {
				t.Fatalf("today's page %s holds %d rows of %d, want the counts' %d", direction.name, len(today.Items), today.Total, direction.total)
			}
			classes := map[string][]summaryTestRow{}
			for _, row := range today.Items {
				class := "mentions"
				if slices.ContainsFunc(summaryTestLink(t, row.Row).Kinds, func(kind string) bool { return kind != "mentions" }) {
					class = "deliberate"
				}
				classes[class] = append(classes[class], row)
			}
			slices.Sort(direction.mentions)
			for _, class := range []struct {
				name  string
				nodes []string
			}{{"deliberate", direction.deliberate}, {"mentions", direction.mentions}} {
				if got := slices.Sorted(slices.Values(summaryTestNodes(t, classes[class.name]))); !slices.Equal(got, class.nodes) {
					t.Fatalf("today's page %s holds the %s nodes %v, want %v", direction.name, class.name, got, class.nodes)
				}
				response := summaryTestGet(t, handler, issue.Key, "direction="+direction.name+"&kind_class="+class.name+"&limit=200", trees)
				got := decodeBody[page[summaryTestRow]](t, response)
				if got.Total != len(class.nodes) || got.Limit != 200 || got.Offset != 0 || len(got.Items) != len(classes[class.name]) {
					t.Errorf("kind_class=%s %s answers %s, want today's %d rows of that class", class.name, direction.name, response.Body.String(), len(class.nodes))
					continue
				}
				for index, row := range got.Items {
					if want := classes[class.name][index]; !bytes.Equal(row.Row, want.Row) || row.AlsoReferences != want.AlsoReferences {
						t.Errorf("kind_class=%s %s row %d is %s (also_references %t), want today's %s (%t)",
							class.name, direction.name, index, row.Row, row.AlsoReferences, want.Row, want.AlsoReferences)
					}
				}
			}
			listed := slices.Concat(summaryTestNodes(t, direction.summary.Deliberate), summaryTestNodes(t, direction.summary.Mentions.Items))
			if want := slices.Concat(direction.deliberate, direction.mentions); !slices.Equal(slices.Sorted(slices.Values(listed)), slices.Sorted(slices.Values(want))) ||
				len(direction.summary.Deliberate)+direction.summary.Mentions.Total != direction.total {
				t.Errorf("the summary %s lists %v (%d mentions counted), want %v", direction.name, listed, direction.summary.Mentions.Total, want)
			}
		}
	}
}

func TestAPageOfANewOptionNamesItAndAPageOfNoneNamesNothing(t *testing.T) {
	t.Parallel()
	handler, key, _ := referenceSectionsForTest(t)
	for _, read := range []struct {
		query, class, order string
	}{
		{"direction=in&kind_class=mentions&order=newest", "mentions", "newest"},
		{"direction=out&kind_class=deliberate&limit=1", "deliberate", ""},
		{"direction=out&order=newest&offset=5", "", "newest"},
		{"direction=out", "", ""},
		{"direction=in&limit=1&offset=1", "", ""},
	} {
		fields := decodeBody[map[string]json.RawMessage](t, summaryTestGet(t, handler, key, read.query, false))
		want := map[string]string{"kind_class": read.class, "order": read.order}
		for name, value := range want {
			raw, named := fields[name]
			if value == "" {
				if named {
					t.Errorf("?%s names %s %s, which it was not asked for", read.query, name, raw)
				}
				continue
			}
			if string(raw) != strconv.Quote(value) {
				t.Errorf("?%s names %s %s, want %q", read.query, name, raw, value)
			}
		}
		for _, name := range []string{"items", "total", "limit", "offset"} {
			if _, named := fields[name]; !named {
				t.Errorf("?%s answers no %s", read.query, name)
			}
		}
	}
	for _, query := range []string{"", "counts=only", "form=summary"} {
		fields := decodeBody[map[string]json.RawMessage](t, summaryTestGet(t, handler, key, query, false))
		if _, named := fields["kind_class"]; named {
			t.Errorf("?%s names a kind_class", query)
		}
		if _, named := fields["order"]; named {
			t.Errorf("?%s names an order", query)
		}
	}
}
