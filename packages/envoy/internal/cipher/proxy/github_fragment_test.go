package proxy

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
)

// The two mutations the documents below run.
const (
	createIssueField = `createIssue(input: {repositoryId: "R_1", title: "t"}) { clientMutationId }`
	addCommentField  = `addComment(input: {subjectId: "I_1", body: "b"}) { clientMutationId }`
)

// operationSent is the GraphQL operation the decision read for a POST /graphql of body, sent
// through the proxy under a live grant and naming its repository by header.
func operationSent(t *testing.T, body string) *ghrequest.GraphQLOperation {
	t.Helper()
	rr, asked := newDecidedRig(t, nil)
	rr.call(http.MethodPost, "/graphql", body, rr.holder(routedApp, "acme"), "Cipher-Repository", "acme/a")
	return asked.only(t).GraphQL
}

// TestGraphQLFragmentRootField: the fields a fragment brings to an operation's top level are its
// root fields, by name and never by alias, so a forbid on a root field sees them. GraphQL takes
// "..." as a token of its own, so a document may write "...A...B" with no space. A reader that
// takes that as one spread finds no such fragment and misses both fields, so each no-space row
// here is the one its spaced neighbour cannot stand in for.
func TestGraphQLFragmentRootField(t *testing.T) {
	const fragments = ` fragment Make on Mutation { ` + createIssueField + ` } fragment Say on Mutation { ` + addCommentField + ` }`
	for _, row := range []struct {
		name, document string
		want           []string
	}{
		{"two spreads with a space", `mutation { ...Make ...Say }` + fragments, []string{"addComment", "createIssue"}},
		{"two spreads with no space", `mutation { ...Make...Say }` + fragments, []string{"addComment", "createIssue"}},
		{"a spread right after a field", `mutation { ` + addCommentField + `...Make }` + fragments, []string{"addComment", "createIssue"}},
		{"a spread right before an inline fragment", `mutation { ...Say...on Mutation { ` + createIssueField + ` } }` + fragments, []string{"addComment", "createIssue"}},
		{"an inline fragment with no type", `mutation { ... { ` + createIssueField + ` } }`, []string{"createIssue"}},
		{"an inline fragment inside another", `mutation { ... on Mutation { ... @include(if: true) { ` + createIssueField + ` } ` + addCommentField + ` } }`, []string{"addComment", "createIssue"}},
		{"a fragment that spreads another", `mutation { ...Outer } fragment Outer on Mutation { ...Make }` + fragments, []string{"createIssue"}},
		{"a fragment that spreads itself", `mutation { ...Loop } fragment Loop on Mutation { ` + createIssueField + ` ...Loop }`, []string{"createIssue"}},
		{"an alias", `mutation { x: ` + createIssueField + ` }`, []string{"createIssue"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			operation := operationSent(t, graphQL(row.document, `{}`))
			if operation == nil || !operation.Readable || operation.Type != "mutation" || !slices.Equal(operation.RootFields, row.want) {
				t.Fatalf("the decision read %+v; want a readable mutation of %v", operation, row.want)
			}
		})
	}
}

// TestGraphQLOperationByNameAndField: the decision reads the operation GitHub runs, and one it
// cannot tell, or a field it cannot name, is not Readable, which the decision refuses. A body past
// the proxy's bound is one it did not read.
func TestGraphQLOperationByNameAndField(t *testing.T) {
	const two = `query Read { repository(owner: "acme", name: "a") { id } } mutation Write { ` + createIssueField + ` }`
	named := func(name string) string {
		body := graphQL(two, `{}`)
		return body[:len(body)-1] + `,"operationName":"` + name + `"}`
	}
	for _, row := range []struct {
		name, body, kind string
		want             []string
	}{
		{"operationName picks the mutation", named("Write"), "mutation", []string{"createIssue"}},
		{"operationName picks the query", named("Read"), "query", []string{"repository"}},
		{"two operations and no operationName", graphQL(two, `{}`), "", nil},
		{"an operationName of no operation", named("Other"), "", nil},
		{"a spread of a fragment the document lacks", graphQL(`mutation { ...Make }`, `{}`), "", nil},
		{"a body past the bound", graphQL(`mutation { `+createIssueField+` }`, `{"pad":"`+string(make64KiB(17))+`"}`), "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			operation := operationSent(t, row.body)
			if operation == nil {
				t.Fatal("the decision read no GraphQL operation for a GraphQL request")
			}
			if operation.Readable != (row.kind != "") || operation.Type != row.kind || !slices.Equal(operation.RootFields, row.want) {
				t.Fatalf("the decision read %+v; want type %q and root fields %v", operation, row.kind, row.want)
			}
		})
	}
}

// make64KiB is n times 64 KiB of one letter.
func make64KiB(n int) []byte { return slices.Repeat([]byte("x"), n<<16) }

// TestGraphQLFragmentsAreReadOnce bounds the work a caller's document can ask for by the
// selection sets read, not by a clock: each layer of fragments below spreads both of the next, so
// a reader that followed every spread would read 2^20 sets for 40 fragments.
func TestGraphQLFragmentsAreReadOnce(t *testing.T) {
	const layers = 20
	fragments := map[string][]graphQLToken{}
	name := func(layer int, side string) string { return side + string(rune('a'+layer)) }
	for layer := range layers {
		selection := createIssueField
		if layer+1 < layers {
			selection = "..." + name(layer+1, "L") + "..." + name(layer+1, "R")
		}
		for _, side := range []string{"L", "R"} {
			fragments[name(layer, side)] = graphQLTokens(selection)
		}
	}
	fields, selections, followed := graphQLRootFields(graphQLTokens("..."+name(0, "L")+"..."+name(0, "R")), fragments)
	if !followed || !slices.Equal(fields, []string{"createIssue"}) {
		t.Fatalf("root fields = %v, followed %t; want createIssue through every layer", fields, followed)
	}
	if want := len(fragments) + 1; selections != want {
		t.Fatalf("read %d selection sets of %d fragments; want %d, each once and the operation's own", selections, len(fragments), want)
	}
}
