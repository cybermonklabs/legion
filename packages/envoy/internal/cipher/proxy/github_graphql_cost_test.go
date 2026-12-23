// packages/envoy/internal/cipher/proxy/github_graphql_cost_test.go
//
// The rows about what reading a GraphQL body costs the broker: the chooser reads every GraphQL
// body of a call it decides, up to the mebibyte the proxy reads (maxGraphQLBody), so its tokens,
// its argument lists and the names it spells are each read in time linear in the body's size.
// Each row counts the steps of the read it measures (readSteps) and allows at most c steps for each
// unit of its input, a count that a loaded machine does not change, and waits for the read's end
// until the test binary's give-up (testwait) rather than within a span of the wall clock.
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

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestGraphQLBlockStringsAreReadOnce: a block string ("""…""") is one string token, its \"""
// read as """, a cut-off one ending with what it held, and its end is found by reading that
// string alone. A document of a mebibyte of empty block strings with one escaped quote after them,
// as large as a body the proxy reads (maxGraphQLBody), is read in one step for each block string,
// since the walk finds an empty one's end at the first byte it looks at, and two steps for the
// \""" after them. The row allows c = 2 steps a block string, a small margin over that one step;
// a search of the whole rest of the document for each block string's end walks that rest each
// time, about 3n² steps for n block strings. The named revert:
// proxy-graphql-block-string-search-rest.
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
		if got := graphQLTokens(row.document, nil); !slices.Equal(got, row.want) {
			t.Errorf("graphQLTokens(%s) = %v; want %v", row.document, got, row.want)
		}
	}
	const c = 2
	blocks := (maxGraphQLBody - 4) / 6
	document := strings.Repeat(`""""""`, blocks) + `\"""`
	var steps readSteps
	var tokens []graphQLToken
	testwait.Returns(t, fmt.Sprintf("reading a %d-byte document of %d empty block strings", len(document), blocks), func() { tokens = graphQLTokens(document, &steps) })
	t.Logf("reading %d empty block strings took %d steps", blocks, steps.taken)
	if steps.taken > c*blocks {
		t.Fatalf("reading %d empty block strings took %d steps; want at most %d, %d a block string", blocks, steps.taken, c*blocks, c)
	}
	if len(tokens) < blocks || tokens[blocks-1] != (graphQLToken{'s', ""}) {
		t.Fatalf("a document of %d empty block strings read as %d tokens; want each of them a string token", blocks, len(tokens))
	}
}

// TestGraphQLArgumentsReadNestedListsOnce: a document's argument lists and input objects are
// answered in the order they open, each with the first string or variable of each name and no
// variable's definition, a list cut off by the document's end answered as far as it went, and a
// stray closing punctuator of another list passed over. A document of 100,000 nested lists is read
// in two steps a list: the reader's one loop turns once at each token but the colon after an
// argument's name, and a nested list is two tokens, its opening and its closing. The row allows
// c = 3 steps a list, a small margin over those two; a reader that answers each list's nested lists
// to the one around it copies each list once for each list around it, about depth²/2 steps. The
// named revert: proxy-graphql-lists-copied-up.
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
		if got := graphQLArguments(graphQLTokens(row.document, nil), nil); !slices.EqualFunc(got, row.want, maps.Equal) {
			t.Errorf("graphQLArguments(%s) = %v; want %v", row.document, got, row.want)
		}
	}
	const depth, c = 100_000, 3
	tokens := graphQLTokens("query { a(b: "+strings.Repeat("[", depth)+strings.Repeat("]", depth)+`, owner: "acme") }`, nil)
	var steps readSteps
	var lists []map[string]string
	testwait.Returns(t, fmt.Sprintf("reading a document of %d nested lists", depth), func() { lists = graphQLArguments(tokens, &steps) })
	t.Logf("reading %d nested lists took %d steps", depth, steps.taken)
	if steps.taken > c*depth {
		t.Fatalf("reading %d nested lists took %d steps; want at most %d, %d a list", depth, steps.taken, c*depth, c)
	}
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
// order the body names them, a name spelled twice held once. Parsing and deciding the body takes at
// most 43 steps an account: the tokenizer turns at each of the at most 32 bytes that spell it
// (u99999:user(login:"u99999"){id} ) but its string's closing quote, 31 steps; the argument reader
// at each of its 11 tokens but the colon after login, 10 steps; and the chooser looks its name up
// twice, as graphQLNames reads it and as namedAccounts holds it, 2 steps. The row allows c = 44
// steps an account, a small margin over those 43; a set that finds a held name by reading each name
// held before it takes about n² steps for n accounts. The named revert:
// proxy-account-names-scan-each.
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
	app := boundGitHubApp{name: routedApp}
	const c = 44
	var steps readSteps
	var graphql githubGraphQL
	var refusal *accountRefusal
	testwait.Returns(t, fmt.Sprintf("deciding a %d-byte body naming %d accounts", len(body), accounts), func() {
		graphql = parseCountedGitHubGraphQL(body, &steps)
		_, refusal = (&Server{gitHubAPIHost: boundHost}).bindGitHubAccount(request, boundHost, graphql, app, githubOwnerLookup{})
	})
	t.Logf("a %d-byte body naming %d accounts took %d steps to decide", len(body), accounts, steps.taken)
	if refusal == nil || refusal.code != codeGitHubAccountsMixed || !strings.Contains(refusal.why, "u0 and u1") {
		t.Fatalf("the chooser answered %+v; want GITHUB_ACCOUNTS_MIXED naming u0 and u1", refusal)
	}
	if steps.taken > c*accounts {
		t.Fatalf("a %d-byte body naming %d accounts took %d steps to decide; want at most %d, %d an account", len(body), accounts, steps.taken, c*accounts, c)
	}
	names, _ := namedAccounts(request, boundHost, boundHost, graphql)
	if len(names) != accounts || names[0].account != "u0" || names[accounts-1].account != fmt.Sprintf("u%d", accounts-1) {
		t.Fatalf("the body's %d accounts read as %d names; want each once, in the body's order", accounts, len(names))
	}
}

// TestAHeldNameIsFoundInOneLook: the chooser holds the names a request spells with the set of
// those held (githubNames), so holding 400,000 distinct names and each of them again takes one look,
// one step, a name. The row allows c = 2 steps a name, a small margin over that one; a set that
// reads every name held before each one takes about n²/2 steps for n names. The row reads the count
// after each 10,000 names and stops once it is past c a name, so such a set fails within its first
// 10,000 names rather than running for the minutes its reads would take. The named revert:
// proxy-account-names-scan-each.
func TestAHeldNameIsFoundInOneLook(t *testing.T) {
	const distinct, c = 400_000, 2
	var steps readSteps
	names := githubNames{steps: &steps}
	added := 0
	var held [2]int
	testwait.Returns(t, fmt.Sprintf("holding %d names twice", distinct), func() {
		for round := range 2 {
			for i := range distinct {
				names.add(githubName{account: "u" + strconv.Itoa(i), source: sourceGraphQL})
				added++
				if added%10_000 == 0 && steps.taken > c*added {
					return
				}
			}
			held[round] = len(names.list)
		}
	})
	t.Logf("holding %d names took %d steps", added, steps.taken)
	if steps.taken > c*added {
		t.Fatalf("holding %d names took %d steps; want at most %d, %d a name", added, steps.taken, c*added, c)
	}
	for round, n := range held {
		if n != distinct {
			t.Fatalf("after round %d the set holds %d names; want %d, each once", round+1, n, distinct)
		}
	}
	if names.list[0].account != "u0" || names.list[distinct-1].account != "u"+strconv.Itoa(distinct-1) {
		t.Errorf("the set holds %s first and %s last; want the order the names were first read", names.list[0].account, names.list[distinct-1].account)
	}
}
