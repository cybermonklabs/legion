// packages/envoy/internal/cipher/proxy/github_graphql_cost_test.go
//
// The rows about what reading a GraphQL body costs the broker: the chooser reads every GraphQL
// body of a call it decides, up to the mebibyte the proxy reads (maxGraphQLBody), so its tokens,
// its argument lists and the names it spells are each read in time linear in the body's size.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestGraphQLBlockStringsAreReadOnce: a block string ("""…""") is one string token, its \"""
// read as """, a cut-off one ending with what it held, each token naming where its text stands,
// and its end is found by reading that string alone: a document of a mebibyte of empty block
// strings with one escaped quote after them, as large as a body the proxy reads (maxGraphQLBody),
// is read well inside the bound below. The row stops at the bound (endsWithin), so a read that
// grows as the square of the document fails there rather than running on. The named revert:
// proxy-graphql-block-string-search-rest, which finds each block string's end by searching the
// whole rest of the document with every \""" in it replaced, and read that document in about 49 s
// on a dev box on 2026-12-20, against about 12 ms for the one walk.
func TestGraphQLBlockStringsAreReadOnce(t *testing.T) {
	for _, row := range []struct {
		document string
		want     []graphQLToken
	}{
		{`"""a\"""b"""`, []graphQLToken{{kind: 's', text: `a"""b`, start: 0, end: 12}}},
		{`"""a\\"""`, []graphQLToken{{kind: 's', text: `a\"""`, start: 0, end: 9}}},
		{`"""unterminated`, []graphQLToken{{kind: 's', text: "unterminated", start: 0, end: 15}}},
		{`"""a"""b"""c"""`, []graphQLToken{{kind: 's', text: "a", start: 0, end: 7}, {kind: 'n', text: "b", start: 7, end: 8}, {kind: 's', text: "c", start: 8, end: 15}}},
		{`""""""x`, []graphQLToken{{kind: 's', text: "", start: 0, end: 6}, {kind: 'n', text: "x", start: 6, end: 7}}},
	} {
		if got := graphQLTokens(row.document); !slices.Equal(got, row.want) {
			t.Errorf("graphQLTokens(%s) = %v; want %v", row.document, got, row.want)
		}
	}
	const bound = 5 * time.Second
	document := strings.Repeat(`""""""`, (maxGraphQLBody-4)/6) + `\"""`
	var tokens []graphQLToken
	endsWithin(t, fmt.Sprintf("reading a %d-byte document of empty block strings", len(document)), bound, func() { tokens = graphQLTokens(document) })
	if want := (maxGraphQLBody - 4) / 6; len(tokens) < want || tokens[want-1].kind != 's' || tokens[want-1].text != "" {
		t.Fatalf("a document of %d empty block strings read as %d tokens; want each of them a string token", want, len(tokens))
	}
}

// TestGraphQLArgumentsReadNestedListsOnce: a document's argument lists and input objects are
// answered in the order they open, each with the first string or variable of each name and no
// variable's definition, a list cut off by the document's end answered as far as it went, and a
// stray closing punctuator of another list passed over; and a document of 100,000 nested lists is
// read well inside the bound below, the row stopping at the bound (endsWithin). The named revert:
// proxy-graphql-lists-copied-up, a call per list that answers its nested lists to the one around
// it, which copies them on, and took 6 s on a dev box for 40,000 nested lists on 2026-12-20,
// growing as the square of the depth.
func TestGraphQLArgumentsReadNestedListsOnce(t *testing.T) {
	for _, row := range []struct {
		document string
		want     []map[string]string
	}{
		{`query { repository(owner: "acme", name: "a") { id } }`, []map[string]string{{"owner": `"acme`, "name": `"a`}}},
		{`query Q($owner: String!) { repository(owner: $owner) { issues(filterBy: {createdBy: "x", labels: ["a"]}) { id } } }`,
			[]map[string]string{{}, {"owner": "$owner"}, {}, {"createdBy": `"x`}, {}}},
		{`query { a(owner: "x", owner: "y") }`, []map[string]string{{"owner": `"x`}}},
		{`query { a(b: [ ) ], c: "d") }`, []map[string]string{{"c": `"d`}, {}}},
		{`query { a(owner: "x" ( [ `, []map[string]string{{"owner": `"x`}, {}, {}}},
	} {
		if got := graphQLArguments(graphQLTokens(row.document)); !slices.EqualFunc(got, row.want, maps.Equal) {
			t.Errorf("graphQLArguments(%s) = %v; want %v", row.document, got, row.want)
		}
	}
	const depth, bound = 100_000, 5 * time.Second
	tokens := graphQLTokens("query { a(b: " + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `, owner: "acme") }`)
	var lists []map[string]string
	endsWithin(t, fmt.Sprintf("reading a document of %d nested lists", depth), bound, func() { lists = graphQLArguments(tokens) })
	if len(lists) != depth+1 {
		t.Fatalf("a document of %d nested lists in one argument list read as %d lists; want %d", depth, len(lists), depth+1)
	}
	if lists[0]["owner"] != `"acme` {
		t.Errorf("the argument list around the nested lists read as %v; want owner acme, named after them", lists[0])
	}
}

// TestAMebibyteOfNamesIsDecidedWithEachNameOnce: the chooser decides a GraphQL body as large as
// the proxy reads (maxGraphQLBody) that names tens of thousands of accounts, here
// GITHUB_ACCOUNTS_MIXED naming the first two, and the names it read are each account once, in the
// order the body names them, a name spelled twice held once. It took 0.27 s alone and 1.89 s in a
// run of the whole tree on a build pod (2026-12-20), so its bound is a cap on a stall, not the
// check of its cost: TestAHeldNameIsFoundInOneLook is. The named revert:
// proxy-account-names-scan-each, which decided this body in about 23 s of CPU on a dev box.
func TestAMebibyteOfNamesIsDecidedWithEachNameOnce(t *testing.T) {
	var document strings.Builder
	document.WriteString("query{")
	accounts := 0
	// Each account's two quotes are escaped in the body's JSON, a byte each.
	for document.Len()+2*accounts < maxGraphQLBody-200 {
		fmt.Fprintf(&document, `u%d:user(login:"u%d"){id} `, accounts, accounts)
		accounts++
	}
	document.WriteString(`again:user(login:"u0"){id} }`)
	body, err := json.Marshal(map[string]string{"query": document.String()})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > maxGraphQLBody {
		t.Fatalf("the body is %d bytes; want at most the %d the proxy reads", len(body), maxGraphQLBody)
	}
	request := httptest.NewRequest(http.MethodPost, "https://"+boundHost+"/graphql", bytes.NewReader(body))
	routed := []routedSecret{{Name: routedApp, Serves: []string{"u0/*"}, App: true}}
	start := time.Now()
	graphql := parseGitHubGraphQL(body)
	_, refusal := (&Server{}).chooseGitHubAccount(t.Context(), request, graphql, routed, nil)
	took := time.Since(start)
	t.Logf("a %d-byte body naming %d accounts took %v to decide", len(body), accounts, took)
	if refusal == nil || refusal.code != codeGitHubAccountsMixed || !strings.Contains(refusal.why, "u0 and u1") {
		t.Fatalf("the chooser answered %+v; want GITHUB_ACCOUNTS_MIXED naming u0 and u1", refusal)
	}
	const stall = 15 * time.Second
	if took > stall {
		t.Fatalf("a %d-byte body naming %d accounts took %v to decide; want under %v", len(body), accounts, took, stall)
	}
	names, _ := namedAccounts(request, graphql)
	if len(names) != accounts || names[0].account != "u0" || names[accounts-1].account != fmt.Sprintf("u%d", accounts-1) {
		t.Fatalf("the body's %d accounts read as %d names; want each once, in the body's order", accounts, len(names))
	}
}

// endsWithin runs read and fails the test once bound passes before read ends, naming what as the
// read that did not end. A read that grows as the square of its input so fails at the bound, not
// once it ends, which on a loaded pod can be past the test's deadline, where no verdict is given;
// the read goes on in its goroutine until the test binary ends.
func endsWithin(t *testing.T, what string, bound time.Duration, read func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		read()
	}()
	select {
	case <-done:
	case <-time.After(bound):
		t.Fatalf("%s did not end within %v", what, bound)
	}
}

// TestAHeldNameIsFoundInOneLook: the chooser holds the names a request spells with the set of
// those held (githubNames), so holding 400,000 distinct names and each of them again takes one look
// each: well under the bound below on a loaded build pod (0.65 s to 0.85 s on 2026-12-20), where
// reading every name held before each one would take minutes. The row stops at the bound, so a
// quadratic set fails it there rather than running on. The named revert:
// proxy-account-names-scan-each.
func TestAHeldNameIsFoundInOneLook(t *testing.T) {
	const distinct, bound = 400_000, 10 * time.Second
	start := time.Now()
	var names githubNames
	for round := range 2 {
		for i := range distinct {
			names.add(githubName{account: "u" + strconv.Itoa(i), source: sourceGraphQL})
			if i%10_000 == 0 && time.Since(start) > bound {
				t.Fatalf("holding names took %v by name %d of round %d; want %d names held twice under %v", time.Since(start), i, round+1, distinct, bound)
			}
		}
		if len(names.list) != distinct {
			t.Fatalf("after round %d the set holds %d names; want %d, each once", round+1, len(names.list), distinct)
		}
	}
	if took := time.Since(start); took > bound {
		t.Fatalf("holding %d names twice took %v; want under %v", distinct, took, bound)
	}
	if names.list[0].account != "u0" || names.list[distinct-1].account != "u"+strconv.Itoa(distinct-1) {
		t.Errorf("the set holds %s first and %s last; want the order the names were first read", names.list[0].account, names.list[distinct-1].account)
	}
}
