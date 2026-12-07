package githubrate

import (
	"encoding/json"
	"net/http"
	"strings"
)

// graphQLPaths are GitHub's GraphQL endpoint at its API root and at a GitHub Enterprise Server's,
// /api/graphql: a POST to either is a content write only where its operation is a mutation
// (ContentWrite).
var graphQLPaths = map[string]bool{"/graphql": true, "/api/graphql": true}

// GraphQLPeek is how much of a GraphQL request's body ContentWrite reads for the operation it
// runs, and so how much of it the Counter reads before the request is sent: an operation it cannot
// name in that much is a write.
const GraphQLPeek = 64 << 10

// contentWrite is whether request is a content write (ContentWrite), and the request to send. For
// a POST to GitHub's GraphQL endpoint that carries a token and a body, it reads the body's first
// GraphQLPeek bytes for the operation, and the request to send is a copy of request whose body is
// those bytes and then the rest, so the whole body is sent; the copy keeps request's GetBody,
// which gives the whole body again for a redirect or a retry. Every other request is sent as it
// is, and its body is not read. A body whose read fails is a write, and the copy sends the same
// failure.
func contentWrite(request *http.Request) (*http.Request, bool) {
	if request.Method != http.MethodPost || !graphQLPaths[request.URL.Path] ||
		request.Body == nil || request.Body == http.NoBody {
		return request, ContentWrite(request.Method, request.URL.Path, nil)
	}
	if _, ok := bearer(request.Header.Get("Authorization")); !ok {
		// No token the Counter can have registered, so no count reads the answer.
		return request, true
	}
	head, body, err := peek(request.Body, GraphQLPeek)
	sent := new(http.Request)
	*sent = *request
	sent.Body = body
	if err != nil {
		return sent, true
	}
	return sent, ContentWrite(request.Method, request.URL.Path, head)
}

// ContentWrite says whether a request to GitHub, method to path with body, is a content write,
// which a line counts in <counter>_own_writes: a REST POST, PATCH, PUT or DELETE, and a POST to
// GitHub's GraphQL endpoint (graphQLPaths) whose operation is a mutation, the one the JSON body's
// operationName names, else the document's only one. It reads at most the body's first
// GraphQLPeek bytes, and a body whose operation that read cannot name (cut there, no JSON object,
// a document it cannot read, an operationName no operation has, or several operations and no
// operationName) is a write, so a count of writes is never short. Every other method is no write.
// The Counter's Transport and the GitHub stand-in of the broker's tests both decide by it.
func ContentWrite(method, path string, body []byte) bool {
	switch method {
	case http.MethodPost:
		return !graphQLPaths[path] || graphQLMutation(body[:min(len(body), GraphQLPeek)])
	case http.MethodPatch, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// graphQLMutation says whether the operation a GraphQL request's body, head, runs is a mutation,
// and true where head names no operation (ContentWrite).
func graphQLMutation(head []byte) bool {
	var request struct {
		Query         string `json:"query"`
		OperationName string `json:"operationName"`
	}
	if json.Unmarshal(head, &request) != nil {
		return true
	}
	operations, read := graphQLOperations(request.Query)
	if !read {
		return true
	}
	if request.OperationName != "" {
		for _, operation := range operations {
			if operation.name == request.OperationName {
				return operation.kind == "mutation"
			}
		}
		return true
	}
	return len(operations) != 1 || operations[0].kind == "mutation"
}

// graphQLOperation is one operation a GraphQL document defines: query, mutation or subscription,
// and its name, "" for an anonymous one.
type graphQLOperation struct {
	kind, name string
}

// graphQLOperations reads the operations a GraphQL document defines, in order, skipping its
// fragments, strings, comments, variables, directives and every selection set, and false for a
// document it cannot read: a string left open, a bracket left open or closed twice, or a word at
// the top of the document that begins no definition.
func graphQLOperations(document string) ([]graphQLOperation, bool) {
	var operations []graphQLOperation
	depth := 0
	// defining is whether a definition has begun at the top whose selection set has not closed;
	// naming, whether the next word at the top is its operation's name.
	defining, naming := false, false
	for i := 0; i < len(document); {
		c := document[i]
		switch {
		case c == '#':
			end := strings.IndexByte(document[i:], '\n')
			if end < 0 {
				return operations, depth == 0 && !defining
			}
			i += end + 1
		case strings.HasPrefix(document[i:], `"""`):
			end := i + 3
			for !strings.HasPrefix(document[end:], `"""`) {
				if end >= len(document) {
					return nil, false
				}
				if strings.HasPrefix(document[end:], `\"""`) {
					end += 4
					continue
				}
				end++
			}
			i = end + 3
		case c == '"':
			end := i + 1
			for end < len(document) && document[end] != '"' {
				if document[end] == '\n' {
					return nil, false
				}
				if document[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(document) {
				return nil, false
			}
			i = end + 1
		case c == '{' || c == '(' || c == '[':
			if depth == 0 && c == '{' && !defining {
				// The shorthand: a selection set alone is an anonymous query.
				operations = append(operations, graphQLOperation{kind: "query"})
			}
			if depth == 0 {
				defining = true
			}
			naming = false
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			depth--
			if depth < 0 {
				return nil, false
			}
			if depth == 0 && c == '}' {
				defining = false
			}
			i++
		case c == '@':
			// A directive's name is no operation's.
			naming = false
			i++
			for i < len(document) && graphQLNameByte(document[i]) {
				i++
			}
		case graphQLNameByte(c):
			end := i
			for end < len(document) && graphQLNameByte(document[end]) {
				end++
			}
			word := document[i:end]
			i = end
			if depth > 0 {
				continue
			}
			switch {
			case naming:
				operations[len(operations)-1].name = word
				naming = false
			case defining:
			case word == "query" || word == "mutation" || word == "subscription":
				operations = append(operations, graphQLOperation{kind: word})
				defining, naming = true, true
			case word == "fragment":
				defining = true
			default:
				return nil, false
			}
		default:
			i++
		}
	}
	return operations, depth == 0 && !defining
}

// graphQLNameByte reports whether c may be part of a GraphQL name (or of a number, which the
// reader skips with the names inside a selection set).
func graphQLNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
