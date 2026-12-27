package api

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

var referenceRowsRoutes = []string{"/api/v1/reference-rows", "/api/v2/reference-rows", "/api/v1/reference-row-count", "/api/v2/reference-row-count"}

func readReferenceRowsKinds(t *testing.T, handler http.Handler, route, issue string, kinds, nodeKinds []string) (int, []byte) {
	t.Helper()
	query := referenceRowsQuery("dispatch://"+issue, "header")
	query["kind"], query["node_kind"] = kinds, nodeKinds
	response := listRead(t, handler, route+"?"+query.Encode(), listReadOptions{})
	return response.Code, slices.Clone(response.Body.Bytes())
}

func requireReferenceRowsHold(t *testing.T, route string, status int, body []byte, want ...string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("GET %s: %d %s, want 200", route, status, body)
	}
	if !strings.HasSuffix(route, "/reference-rows") {
		if count := decodeAnswer[referencedByCountV2](t, body).Count; count != len(want) {
			t.Fatalf("GET %s answers %s, want a count of %d", route, body, len(want))
		}
		return
	}
	page := decodeAnswer[referenceRowsPage](t, body)
	held := []string{}
	for _, edge := range decodeReferenceRowsEdges(t, page.Items) {
		held = append(held, edge.name())
	}
	if !slices.Equal(held, want) || page.More || (len(page.Sources) == 0) != (len(want) == 0) {
		t.Fatalf("GET %s answers %s, want the rows %v and no row after them", route, body, want)
	}
}

func newReferenceRowsKindsSeed(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "ACME")
	issue := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Kinds read"}, "alice").Key
	child := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Its child", "parent": issue}, "alice").Key
	return handler, issue, "child_of issue/" + child
}

func TestReferencedByRoutesSkipAKindTheBuildDoesNotRead(t *testing.T) {
	t.Parallel()
	handler, issue, row := newReferenceRowsKindsSeed(t)
	for _, route := range referenceRowsRoutes {
		status, known := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of"}, []string{"issue"})
		requireReferenceRowsHold(t, route, status, known, row)
		status, mixed := readReferenceRowsKinds(t, handler, route, issue, []string{"unknown_kind,child_of,other_unknown"}, []string{"issue,unknown_kind"})
		if status != http.StatusOK || !bytes.Equal(mixed, known) {
			t.Errorf("GET %s naming unknown kinds beside child_of and issue answers %d\n  %s\nand naming child_of and issue alone\n  %s", route, status, mixed, known)
		}
		for _, kinds := range [][2][]string{
			{{"unknown_kind"}, {"issue"}},
			{{"child_of"}, {"unknown_kind"}},
			{{"unknown_kind", "other_unknown"}, {"unknown_kind"}},
		} {
			status, body := readReferenceRowsKinds(t, handler, route, issue, kinds[0], kinds[1])
			requireReferenceRowsHold(t, route, status, body)
		}
		for _, kinds := range [][2][]string{{{" , "}, {"issue"}}, {{"child_of"}, {","}}} {
			query := referenceRowsQuery("dispatch://"+issue, "header")
			query["kind"], query["node_kind"] = kinds[0], kinds[1]
			response := listRead(t, handler, route+"?"+query.Encode(), listReadOptions{})
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("GET %s naming only blank kinds %v: %d %s, want 400 INVALID_QUERY", route, kinds, response.Code, response.Body.String())
			}
		}
	}
}

func TestReferencedByRoutesReadTheInstalledSchemasLinkKinds(t *testing.T) {
	handler, issue, row := newReferenceRowsKindsSeed(t)
	read := func(installed string) {
		t.Helper()
		for _, route := range referenceRowsRoutes {
			status, known := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of"}, []string{"issue"})
			requireReferenceRowsHold(t, route, status, known, row)
			if status, mixed := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of,supports"}, []string{"issue"}); status != http.StatusOK || !bytes.Equal(mixed, known) {
				t.Errorf("GET %s naming child_of and supports %s answers %d\n  %s\nand naming child_of alone\n  %s", route, installed, status, mixed, known)
			}
			status, alone := readReferenceRowsKinds(t, handler, route, issue, []string{"supports"}, []string{"issue"})
			requireReferenceRowsHold(t, route, status, alone)
		}
	}
	read("before any installed type declares it")
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(pmdoc.BlockAttributes{
		{Name: "supports", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList}},
	}))
	read("once the installed claim declares it")
}

func TestReferencedByRoutesReadARepeatedKindAsOneMember(t *testing.T) {
	t.Parallel()
	handler, issue, row := newReferenceRowsKindsSeed(t)
	for _, route := range referenceRowsRoutes {
		status, once := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of"}, []string{"issue"})
		requireReferenceRowsHold(t, route, status, once, row)
		status, repeated := readReferenceRowsKinds(t, handler, route, issue,
			[]string{strings.Repeat("child_of,unknown_kind,", 4096), " child_of "}, []string{strings.Repeat("issue,,", 4096), " issue "})
		if status != http.StatusOK || !bytes.Equal(repeated, once) {
			t.Errorf("GET %s naming child_of and issue thousands of times answers %d\n  %s\nand naming each once\n  %s", route, status, repeated, once)
		}
	}
}

func TestReferencedByRoutesRefuseASessionOtherThanTheCredentialProved(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, rig.handler, "ACME")
	reference := "dispatch://" + createAdvancingIssue(t, rig.handler, map[string]any{"project": "ACME", "title": "Session read"}, "alice").Key
	caller := newBrokerCaller(t)
	for _, person := range []bool{false, true} {
		token := fmt.Sprintf("a-token-that-reads-the-list-as-a-person-%t", person)
		answer := liveJobPublicToken(caller.jkt)
		if person {
			answer = personScopedTokenAnswer(caller.jkt)
		}
		rig.broker.Says(token, answer)
		for _, route := range referenceRowsRoutes {
			for _, session := range []string{"", " " + brokerTestSession + " ", "another-session"} {
				query := referenceRowsQuery(reference, "header")
				if session != "" {
					query.Set("session", session)
				}
				response := rig.serve(caller.presenting(t, http.MethodGet, route+"?"+query.Encode(), token, nil))
				if session != "another-session" {
					if response.Code != http.StatusOK {
						t.Errorf("GET %s on the token of a person %t naming the session %q: %d %s, want 200", route, person, session, response.Code, response.Body.String())
					}
					continue
				}
				if code, words := refusalOf(t, response); response.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" ||
					!strings.Contains(words, "/api/v1/whoami") || strings.Contains(words, brokerTestSession) {
					t.Errorf("GET %s on the token of a person %t naming another session: %d %s, want 403 ACTOR_SESSION_MISMATCH pointing at whoami",
						route, person, response.Code, response.Body.String())
				}
			}
		}
	}
	for _, route := range referenceRowsRoutes {
		query := referenceRowsQuery(reference, "header")
		query.Set("session", "another-session")
		if response := listRead(t, rig.handler, route+"?"+query.Encode(), listReadOptions{}); response.Code != http.StatusOK {
			t.Errorf("GET %s from alice's browser naming a session: %d %s, want 200", route, response.Code, response.Body.String())
		}
	}
}

func TestReferencedByCountReadsTheIssuesRowAndNotItsNode(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	handler, _, _, _ := referenceRowsParentFixture(t, testServerOptions{tracer: counter})
	loadsTheIssuesNode := func(statements []string) bool {
		return slices.ContainsFunc(statements, func(statement string) bool {
			return strings.Contains(statement, "i.title, i.status") && strings.Contains(statement, "change.actor, change.created_at")
		})
	}
	traced := func(target, login string) ([]string, int, string) {
		t.Helper()
		counter.take()
		response := listRead(t, handler, target, listReadOptions{login: login, counted: true})
		trips, batched := counter.takeBatched()
		return append(trips, batched...), response.Code, response.Body.String()
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, surface := range []string{"header", "details"} {
			for _, read := range []struct {
				issue, login string
				status       int
			}{
				{"ACME-1", "bob", http.StatusOK},
				{"ACME-404", "bob", http.StatusNotFound},
				{"PRIV-1", "bob", http.StatusNotFound},
				{"ACME-4", "bob", http.StatusNotFound},
				{"PRIV-1", "alice", http.StatusOK},
				{"ACME-4", "alice", http.StatusOK},
			} {
				target := prefix + "/reference-row-count?" + referenceRowsQuery("dispatch://"+read.issue, surface).Encode()
				statements, status, body := traced(target, read.login)
				if status != read.status {
					t.Errorf("GET %s as %s: %d %s, want %d", target, read.login, status, body, read.status)
				}
				if len(statements) == 0 {
					t.Fatalf("GET %s as %s recorded no statement", target, read.login)
				}
				if loadsTheIssuesNode(statements) {
					t.Errorf("GET %s as %s loaded the issue's node:\n%s", target, read.login, strings.Join(statements, "\n----\n"))
				}
			}
		}
		target := prefix + "/reference-rows?" + referenceRowsQuery("dispatch://ACME-1", "header").Encode()
		if statements, status, body := traced(target, "bob"); status != http.StatusOK || !loadsTheIssuesNode(statements) {
			t.Fatalf("control: GET %s as bob: %d %s, and loaded the issue's node %t; want 200 and the node read", target, status, body, loadsTheIssuesNode(statements))
		}
	}
}
