package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// absent_target.go serves a request for a target its caller may not see as the request for a
// target that does not exist, by making it one: serveAsAbsent runs the route's own handler with the
// target's path value replaced by a value no row can hold, then writes the caller's own value back
// into the answer. The handler cannot reach the hidden row, whichever loader it reads through, and
// it answers exactly what it answers a missing target, in the order it checks its input, so a
// refusal of a malformed body, a bad query value or a version 0 comes out as it does for a missing
// target. The layers around the handler see only the written-back answer: the keyed layer stores it
// and replays it under the request's Idempotency-Key.

// absentKind is the shape of the value a route's hidden target is named by, which decides the
// value put in its place (absentValue).
type absentKind int

const (
	// absentUUID is a uuid, in any spelling Postgres reads (postgresUUID): a document's id.
	absentUUID absentKind = iota
	// absentIssueKey is an issue key, <project>-<number>.
	absentIssueKey
	// absentProjectKey is a project key.
	absentProjectKey
)

// absentProject is the project key no project can hold: it is a well-formed key
// (contracts.ProjectKeyPattern), so a route that checks a key's form answers it as it answers any
// missing project, and both create-project routes refuse it (createProject), so no project is ever
// written under it.
const absentProject = "ZZ0ABSENT0"

// absentTarget names the path wildcard of a route that holds a target its caller may not see, and
// the kind of value it holds.
type absentTarget struct {
	wildcard string
	kind     absentKind
}

// serveAsAbsent runs handler for r with target's path value, in the path values and in the URL,
// replaced by a value no row can ever hold (absentValue), buffers the answer, and writes it to w with
// the caller's own value written back in every header value and in the body (absentAnswer).
func (s *server) serveAsAbsent(w http.ResponseWriter, r *http.Request, target absentTarget, handler http.HandlerFunc) {
	original := r.PathValue(target.wildcard)
	issueNumber := 0
	if target.kind == absentIssueKey {
		number, err := s.absentIssueNumber(r.Context(), issueKeyProject(original))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		issueNumber = number
	}
	substitute, writeBack := absentValue(target.kind, original, issueNumber)
	inner := r.Clone(r.Context())
	inner.SetPathValue(target.wildcard, substitute)
	inner.URL.Path = replacePathSegment(r.URL.Path, original, substitute)
	if r.URL.RawPath != "" {
		inner.URL.RawPath = replacePathSegment(r.URL.RawPath, url.PathEscape(original), url.PathEscape(substitute))
	}
	answer := &absentAnswer{outer: w, header: w.Header().Clone()}
	handler(answer, inner)
	answer.writeTo(w, writeBack)
}

// absentIssueNumber is the first issue number from math.MaxInt32 down that no issue of project
// holds, read from public's rows so a request at a cut reads the present ones. Numbers are handed
// out from a project's next_number upward from 1, so a project reaches that number only after
// some two billion issues: the read finds it free at once, and the step down is only a guard.
func (s *server) absentIssueNumber(ctx context.Context, project string) (int, error) {
	for number := math.MaxInt32; ; number-- {
		var held bool
		if err := s.deps.Store.Pool.QueryRow(asof.WithoutCut(ctx), `select exists (select 1 from public.issues where key = $1)`,
			project+"-"+strconv.Itoa(number)).Scan(&held); err != nil {
			return 0, fmt.Errorf("read whether an issue holds the number a hidden issue is answered under: %w", err)
		}
		if !held {
			return number, nil
		}
	}
}

// issueKeyProject is the project part of an issue key, everything before its last hyphen.
func issueKeyProject(key string) string {
	if cut := strings.LastIndex(key, "-"); cut >= 0 {
		return key[:cut]
	}
	return key
}

// absentValue answers the value put in place of original, a value of kind, and the replacer that
// writes original back over it, in each form an answer may echo it in.
//
//   - A uuid keeps the caller's spelling - its case, its hyphens, its braces - with its digits drawn
//     at random and its version digit 0, a version no generator Dispatch uses makes (uuid.New and
//     Postgres's gen_random_uuid make version 4, uuid.NewV7 version 7). The write-back covers the
//     value as spelled and its canonical, upper-case and bare-hex forms, so an answer that echoes the
//     id as the caller wrote it or in canonical form gets the caller's value in that form.
//   - An issue key is the issue of the caller's own project numbered issueNumber, one no issue
//     holds (absentIssueNumber): the project stays the caller's, so a handler that compares the
//     path's project with its body's or its credential's answers as for a missing issue of that
//     project. The write-back covers the whole key alone: the number by itself is the largest int4,
//     which a handler's own text names as a bound ("from 1 to 2147483647"), so it is left as written.
//   - A project key is absentProject.
func absentValue(kind absentKind, original string, issueNumber int) (string, *strings.Replacer) {
	switch kind {
	case absentIssueKey:
		substitute := issueKeyProject(original) + "-" + strconv.Itoa(issueNumber)
		return substitute, strings.NewReplacer(substitute, original)
	case absentProjectKey:
		return absentProject, strings.NewReplacer(absentProject, original)
	}
	substitute := randomSpelling(original)
	pairs := []string{bareOf(substitute), bareOf(original)}
	if canonicalSubstitute, ok := postgresUUID(substitute); ok {
		canonicalOriginal, _ := postgresUUID(original)
		hexSubstitute, hexOriginal := strings.ReplaceAll(canonicalSubstitute, "-", ""), strings.ReplaceAll(canonicalOriginal, "-", "")
		pairs = append(pairs,
			canonicalSubstitute, canonicalOriginal,
			strings.ToUpper(canonicalSubstitute), strings.ToUpper(canonicalOriginal),
			hexSubstitute, hexOriginal,
			strings.ToUpper(hexSubstitute), strings.ToUpper(hexOriginal))
	}
	return substitute, strings.NewReplacer(pairs...)
}

// randomSpelling is original with each hex digit replaced by a random one of its own kind - a digit
// by a digit, a lower-case letter by a lower-case letter a-f, an upper-case one by an upper-case one
// - and the version digit, the thirteenth hex digit, by 0. Every other byte is kept.
func randomSpelling(original string) string {
	random := make([]byte, len(original))
	_, _ = rand.Read(random)
	spelled := []byte(original)
	digits := 0
	for index, c := range spelled {
		switch {
		case '0' <= c && c <= '9':
			spelled[index] = '0' + random[index]%10
		case 'a' <= c && c <= 'f':
			spelled[index] = 'a' + random[index]%6
		case 'A' <= c && c <= 'F':
			spelled[index] = 'A' + random[index]%6
		default:
			continue
		}
		if digits == 12 {
			spelled[index] = '0'
		}
		digits++
	}
	return string(spelled)
}

// bareOf is a uuid's spelling without its braces, the part a URL-encoded copy of it keeps as is.
func bareOf(spelling string) string {
	return strings.TrimSuffix(strings.TrimPrefix(spelling, "{"), "}")
}

// replacePathSegment is path with its first segment that is exactly from replaced by to.
func replacePathSegment(path, from, to string) string {
	segments := strings.Split(path, "/")
	for index, segment := range segments {
		if segment == from {
			segments[index] = to
			break
		}
	}
	return strings.Join(segments, "/")
}

// absentAnswer is the handler's answer to a request serveAsAbsent rewrote, held until the handler
// returns, so the caller's value is written back into all of it before any byte reaches the
// caller. Its header starts as a copy of the server writer's, so the handler reads and changes the
// headers the layers around it set as it would on that writer. None of the document routes streams
// (TestEveryRouteThatNamesADocumentHoldsItToItsProject holds none to declare a stream), so holding
// the answer changes nothing but its timing; Flush is a no-op until then, and
// http.ResponseController reaches the server's writer for a deadline (Unwrap).
type absentAnswer struct {
	outer  http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *absentAnswer) Header() http.Header { return a.header }

func (a *absentAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *absentAnswer) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(b)
}

// Flush holds the answer: it is written whole once the handler returns.
func (a *absentAnswer) Flush() {}

// Unwrap gives http.ResponseController the server's writer, for a deadline.
func (a *absentAnswer) Unwrap() http.ResponseWriter { return a.outer }

// writeTo writes the held answer to w with writeBack applied to every header value and to the body:
// w's headers become the held ones, as they would be had the handler written to w itself. A
// Content-Length the handler set is set again to the written-back body's length.
func (a *absentAnswer) writeTo(w http.ResponseWriter, writeBack *strings.Replacer) {
	body := writeBack.Replace(a.body.String())
	for key := range w.Header() {
		if _, kept := a.header[key]; !kept {
			w.Header().Del(key)
		}
	}
	for key, values := range a.header {
		written := make([]string, len(values))
		for index, value := range values {
			written[index] = writeBack.Replace(value)
		}
		if key == "Content-Length" {
			written = []string{strconv.Itoa(len(body))}
		}
		w.Header()[key] = written
	}
	if a.status == 0 {
		a.status = http.StatusOK
	}
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(body))
}
