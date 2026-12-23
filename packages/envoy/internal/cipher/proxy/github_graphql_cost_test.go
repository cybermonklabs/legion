// packages/envoy/internal/cipher/proxy/github_graphql_cost_test.go
//
// The rows about what reading a GraphQL body costs the broker: the chooser reads every GraphQL
// body of a call it decides, up to the mebibyte the proxy reads (maxGraphQLBody), so its tokens,
// its argument lists and the names it spells are each read in time linear in the body's size.
// Each row holds the work of its read, the CPU time of the thread that runs it, to growth in
// proportion to its input (growsLinearly), so neither a wait for a core nor a stall decides it.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// growthScale is how many times larger the large input of a step of growsLinearly is than its
// small input, and a bound how many times the work of the read may grow over the step: work in
// proportion to the input grows about growthScale times, and work for each pair of its units about
// growthScale squared, 256. Every row's first step shares firstStepBound. Each row's second step
// has a bound of its own: its large input outgrows the caches its small one fits in, and in a run
// of the whole package other tests' memory traffic adds thread CPU time to it, more for some reads
// than for others. Each bound stands near the middle, on a log scale, of the highest growth the
// reads showed over that step and the lowest their defects showed (the named reverts, and main's
// read of $q for each search), at least 1.5 times from each, measured on a native build runner:
//
//	row                   step                 reads   defects   bound
//	every row             first                 51.0     127.8      78
//	block strings         65,536 to 1 MiB      100.5     257.8     161
//	nested lists          6,250 to 100,000      82.1     273.9     127
//	a mebibyte of names   65,536 to 1 MiB       42.0     175.6      86
//	held names            25,000 to 400,000     46.6     300.2     117
//	searches of one $q    65,536 to 1 MiB       30.1     242.1      82
//
// growthRounds is the most rounds a step measures.
const (
	growthScale             = 16
	firstStepBound          = 78
	blockStringsSecondBound = 161
	nestedListsSecondBound  = 127
	namesSecondBound        = 86
	heldNamesSecondBound    = 117
	searchesSecondBound     = 82
	growthRounds            = 3
)

// growsLinearly fails t unless the work of what grows in proportion to its input at each step, a
// large size of steps, in order, over a small size growthScale times smaller, measured on the
// thread clock (cputest.Growth): over the first step by under firstStepBound, and over each later
// step by under secondBound. It stops at the first step past its bound, so a read whose work
// grows as the square of its input fails at the first step, in seconds, rather than at the last,
// where it would take minutes. A step measures each side once a round and keeps the least of each,
// since a busy machine only adds to a side; a new round runs only while the step is past the
// bound. run is called on the test goroutine and builds the input of the read at a size, untimed;
// the read it returns runs on a goroutine of its own (testwait.Returns), which a test that gives up
// leaves running, so it does not use t. Each round's last read is one at its large size, so what
// the reads write is the last step's large input's once growsLinearly returns.
func growsLinearly(t *testing.T, what string, steps []int, secondBound int, run func(size int) func()) {
	t.Helper()
	for i, large := range steps {
		bound := float64(firstStepBound)
		if i > 0 {
			bound = float64(secondBound)
		}
		small := large / growthScale
		smallRead, largeRead := run(small), run(large)
		smallWork, largeWork := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
		var growth float64
		for round := 0; round < growthRounds && (round == 0 || growth >= bound); round++ {
			testwait.Returns(t, fmt.Sprintf("%s at %d and at %d", what, small, large), func() {
				_, smallOnce, largeOnce := cputest.Growth(1, growthScale, cputest.Again(smallRead), cputest.Again(largeRead))
				smallWork, largeWork = min(smallWork, smallOnce), min(largeWork, largeOnce)
			})
			growth = growthScale * float64(largeWork) / float64(smallWork)
		}
		verdict := fmt.Sprintf("%s took %v for %d reads at %d and %v for one at %d, %.1f times", what, smallWork, growthScale, small, largeWork, large, growth)
		if growth >= bound {
			t.Fatalf("%s; want under %.0f times", verdict, bound)
		}
		t.Log(verdict)
	}
}

// TestGraphQLBlockStringsAreReadOnce: a block string ("""…""") is one string token, its \"""
// read as """, a cut-off one ending with what it held, and its end is found by reading that
// string alone: the work of reading a document of empty block strings with one escaped quote after
// them grows in proportion to the document, up to a mebibyte, as large as a body the proxy reads
// (maxGraphQLBody). The named revert: proxy-graphql-block-string-search-rest, which finds each
// block string's end by searching the whole rest of the document with every \""" in it replaced,
// work that grows as the square of the document.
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
	var tokens []graphQLToken
	growsLinearly(t, "reading a document of empty block strings", []int{maxGraphQLBody / growthScale, maxGraphQLBody}, blockStringsSecondBound, func(size int) func() {
		document := strings.Repeat(`""""""`, (size-4)/6) + `\"""`
		return func() { tokens = graphQLTokens(document) }
	})
	if want := (maxGraphQLBody - 4) / 6; len(tokens) < want || tokens[want-1] != (graphQLToken{'s', ""}) {
		t.Fatalf("a document of %d empty block strings read as %d tokens; want each of them a string token", want, len(tokens))
	}
}

// TestGraphQLArgumentsReadNestedListsOnce: a document's argument lists and input objects are
// answered in the order they open, each with the first string or variable of each name and no
// variable's definition, a list cut off by the document's end answered as far as it went, and a
// stray closing punctuator of another list passed over; and the work of reading a document of
// nested lists grows in proportion to their depth, up to 100,000. The named revert:
// proxy-graphql-lists-copied-up, a call per list that answers its nested lists to the one around
// it, which copies them on, work that grows as the square of the depth.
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
	const depth = 100_000
	var lists []map[string]string
	growsLinearly(t, "reading a document of nested lists", []int{depth / growthScale, depth}, nestedListsSecondBound, func(size int) func() {
		tokens := graphQLTokens("query { a(b: " + strings.Repeat("[", size) + strings.Repeat("]", size) + `, owner: "acme") }`)
		return func() { lists = graphQLArguments(tokens) }
	})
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
// order the body names them, a name spelled twice held once; the work of parsing and deciding such
// a body grows in proportion to it. The named revert: proxy-account-names-scan-each, a set that
// finds a held name by reading each name held before it, work that grows as the square of the
// accounts. The first step is to a quarter of the body: to a sixteenth, the parse outweighs such a
// set, whose growth there is near the bound.
// If this test fails because it is brittle, delete it.
func TestAMebibyteOfNamesIsDecidedWithEachNameOnce(t *testing.T) {
	app := boundGitHubApp{name: routedApp}
	var request *http.Request
	var accounts int
	var graphql githubGraphQL
	var refusal *accountRefusal
	growsLinearly(t, "deciding a body that names accounts", []int{maxGraphQLBody / 4, maxGraphQLBody}, namesSecondBound, func(size int) func() {
		var document strings.Builder
		document.WriteString("query{")
		named := 0
		for document.Len()+2*named < size-200 {
			fmt.Fprintf(&document, `u%d:user(login:"u%d"){id} `, named, named)
			named++
		}
		document.WriteString(`again:user(login:"u0"){id} }`)
		body := graphQLBody(t, size, document.String(), nil)
		r := httptest.NewRequest(http.MethodPost, "https://"+boundHost+"/graphql", bytes.NewReader(body))
		return func() {
			request, accounts = r, named
			graphql = parseGitHubGraphQL(body)
			_, refusal = (&Server{gitHubAPIHost: boundHost}).bindGitHubAccount(request, boundHost, graphql, app, githubOwnerLookup{})
		}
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
// those held (githubNames), so the work of holding distinct names and each of them again grows in
// proportion to the names, up to 400,000. The named revert: proxy-account-names-scan-each, a set
// that reads every name held before each one, work that grows as the square of the names.
// If this test fails because it is brittle, delete it.
func TestAHeldNameIsFoundInOneLook(t *testing.T) {
	const distinct = 400_000
	var names githubNames
	var held [2]int
	growsLinearly(t, "holding distinct names twice", []int{distinct / growthScale, distinct}, heldNamesSecondBound, func(size int) func() {
		spelled := make([]githubName, size)
		for i := range spelled {
			spelled[i] = githubName{account: "u" + strconv.Itoa(i), source: sourceGraphQL}
		}
		return func() {
			names = githubNames{}
			for round := range 2 {
				for _, name := range spelled {
					names.add(name)
				}
				held[round] = len(names.list)
			}
		}
	})
	for round, n := range held {
		if n != distinct {
			t.Fatalf("after round %d the set holds %d names; want %d, each once", round+1, n, distinct)
		}
	}
	if names.list[0].account != "u0" || names.list[distinct-1].account != "u"+strconv.Itoa(distinct-1) {
		t.Errorf("the set holds %s first and %s last; want the order the names were first read", names.list[0].account, names.list[distinct-1].account)
	}
}

// TestManySearchesOfOneVariableReadItOnce: the searches of a GraphQL body that all give one query
// variable, many aliases of search(query: $q), name the accounts its qualifiers name once, and the
// work of reading the names of such a body grows in proportion to it, up to a mebibyte: a body
// whose first half is aliases and whose $q is as long as them. A read of $q for each search would
// take work in proportion to the aliases times $q, the square of the body.
//
//nolint:paralleltest // it holds a read's CPU time to a growth ratio (growsLinearly, on cputest.Growth), which the load the package's parallel tests put on the cores, their caches and their clock frequency moves, and Growth collects the whole process's heap (runtime.GC) before each window.
func TestManySearchesOfOneVariableReadItOnce(t *testing.T) {
	var names []githubName
	growsLinearly(t, "reading the names of searches over one query variable", []int{maxGraphQLBody / growthScale, maxGraphQLBody}, searchesSecondBound, func(size int) func() {
		var document strings.Builder
		document.WriteString("query($q:String!){")
		for alias := 0; document.Len() < size/2-100; alias++ {
			fmt.Fprintf(&document, "s%d:search(query:$q,type:REPOSITORY,first:1){repositoryCount} ", alias)
		}
		document.WriteString("}")
		const qualifier = " is:public"
		query := "repo:acme/widgets" + strings.Repeat(qualifier, (size/2-100)/len(qualifier))
		body := graphQLBody(t, size, document.String(), map[string]string{"q": query})
		graphql := parseGitHubGraphQL(body)
		return func() { names = graphQLNames(graphql) }
	})
	if want := []githubName{{account: "acme", repository: "widgets", source: sourceSearch}}; !slices.Equal(names, want) {
		t.Fatalf("the searches named %v; want %v, once", names, want)
	}
}

// graphQLBody is the JSON body of a GraphQL call of document with variables, if any, and fails t
// when it is longer than size, the size of the step it is the input of.
func graphQLBody(t *testing.T, size int, document string, variables map[string]string) []byte {
	t.Helper()
	fields := map[string]any{"query": document}
	if variables != nil {
		fields["variables"] = variables
	}
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > size {
		t.Fatalf("the body is %d bytes; want at most %d", len(body), size)
	}
	return body
}
