// packages/envoy/internal/cipher/proxy/github_graphql_cost_test.go
//
// The rows about what reading a GraphQL body costs the broker: the chooser reads every GraphQL
// body of a call it decides, up to the mebibyte the proxy reads (maxGraphQLBody), so its tokens,
// its argument lists and the names it spells are each read in time linear in the body's size.
//
// The large input of the rows about block strings, nested lists and held names is sized for the 60 s
// that proxy_test has in Bazel: a read whose cost grows as the square of it is still running at the
// give-up of testwait.Returns. A run with a longer limit, such as a plain go test, can let such a
// read pass.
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestGraphQLBlockStringsAreReadOnce: a block string ("""…""") is one string token, its \"""
// read as """, a cut-off one ending with what it held, and its end is found by reading that
// string alone. The document of empty block strings is longer than a body the proxy reads, since the
// named revert reads one of a body's size within the limit. The named revert:
// proxy-graphql-block-string-search-rest, which finds each block string's end by searching the
// whole rest of the document with every \""" in it replaced.
// If this test fails because it is brittle, delete it.
func TestGraphQLBlockStringsAreReadOnce(t *testing.T) {
	for _, row := range []struct {
		document string
		want     []graphQLToken
	}{
		{`"""a\"""b"""`, []graphQLToken{{'s', `a"""b`}}},
		{`"""a\\"""`, []graphQLToken{{'s', `a\"""`}}},
		{`"""unterminated`, []graphQLToken{{'s', "unterminated"}}},
		{`"""a"""b"""c"""`, []graphQLToken{{'s', "a"}, {'n', "b"}, {'s', "c"}}},
		{`""""""x`, []graphQLToken{{'s', ""}, {'n', "x"}}},
	} {
		if got := graphQLTokens(row.document); !slices.Equal(got, row.want) {
			t.Errorf("graphQLTokens(%s) = %v; want %v", row.document, got, row.want)
		}
	}
	const blocks = 1_000_000
	document := strings.Repeat(`""""""`, blocks) + `\"""`
	var tokens []graphQLToken
	testwait.Returns(t, fmt.Sprintf("the read of a document of %d empty block strings", blocks), func() { tokens = graphQLTokens(document) })
	if len(tokens) < blocks || tokens[blocks-1] != (graphQLToken{'s', ""}) {
		t.Fatalf("a document of %d empty block strings read as %d tokens; want each of them a string token", blocks, len(tokens))
	}
}

// TestGraphQLArgumentsReadNestedListsOnce: a document's argument lists and input objects are
// answered in the order they open, each with the first string or variable of each name and no
// variable's definition, a list cut off by the document's end answered as far as it went, and a
// stray closing punctuator of another list passed over. The named revert:
// proxy-graphql-lists-copied-up, a call per list that answers its nested lists to the one around
// it, which copies them on.
// If this test fails because it is brittle, delete it.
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
	const depth = 400_000
	tokens := graphQLTokens("query { a(b: " + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `, owner: "acme") }`)
	var lists []map[string]string
	testwait.Returns(t, fmt.Sprintf("the read of a document of %d nested lists", depth), func() { lists = graphQLArguments(tokens) })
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
// order the body names them, a name spelled twice held once. It bounds the whole decision by the
// give-up alone, at the size of a real body, where a cost that grows as the square can still end in
// time. The rows beside it check how the cost grows of three of the decision's parts, each in one
// way: graphQLTokens with block strings, graphQLArguments with nested lists and githubNames.add with
// names.
// If this test fails because it is brittle, delete it.
func TestAMebibyteOfNamesIsDecidedWithEachNameOnce(t *testing.T) {
	var document strings.Builder
	document.WriteString("query{")
	accounts := 0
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
	app := boundGitHubApp{name: routedApp}
	var graphql graphQLCall
	var refusal *accountRefusal
	testwait.Returns(t, fmt.Sprintf("the decision on a body that names %d accounts", accounts), func() {
		graphql = graphQLCall{githubGraphQL: parseGitHubGraphQL(body)}
		_, refusal = (&Server{gitHubAPIHost: boundHost}).bindGitHubAccount(request, boundHost, graphql, app, githubOwnerLookup{})
	})
	if refusal == nil || refusal.code != codeGitHubAccountsMixed || !strings.Contains(refusal.why, "u0 and u1") {
		t.Fatalf("the chooser answered %+v; want GITHUB_ACCOUNTS_MIXED naming u0 and u1", refusal)
	}
	names, _ := namedAccounts(request, boundHost, boundHost, graphql)
	if len(names) != accounts || names[0].account != "u0" || names[accounts-1].account != fmt.Sprintf("u%d", accounts-1) {
		t.Fatalf("the body's %d accounts read as %d names; want each once, in the body's order", accounts, len(names))
	}
}

// TestAHeldNameIsFoundInOneLook: the chooser holds the names a request spells with the set of
// those held (githubNames), so each name takes one look, held already or not. The named revert:
// proxy-account-names-scan-each, a set that reads every name held before each one.
// If this test fails because it is brittle, delete it.
func TestAHeldNameIsFoundInOneLook(t *testing.T) {
	const distinct = 400_000
	var names githubNames
	var held [2]int
	testwait.Returns(t, fmt.Sprintf("the set to hold %d names twice", distinct), func() {
		for round := range held {
			for i := range distinct {
				names.add(githubName{account: "u" + strconv.Itoa(i), source: sourceGraphQL})
			}
			held[round] = len(names.list)
		}
	})
	if held != [2]int{distinct, distinct} {
		t.Fatalf("the set holds %d names after they were added once and %d after twice; want %d both times", held[0], held[1], distinct)
	}
	if names.list[0].account != "u0" || names.list[distinct-1].account != "u"+strconv.Itoa(distinct-1) {
		t.Errorf("the set holds %s first and %s last; want the order the names were first read", names.list[0].account, names.list[distinct-1].account)
	}
}
