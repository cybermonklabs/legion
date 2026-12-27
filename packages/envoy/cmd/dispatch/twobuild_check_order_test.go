//go:build twobuild

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var (
	orderID   = regexp.MustCompile(`\b[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)
	orderTime = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
)

type orderFacts struct {
	status             int
	code               string
	namesKey, replayed bool
	repeats            bool // whether the body is the one that the case's first request under the key got
}

type orderAnswer struct {
	orderFacts
	text string
}

// orderSide is one build on a database of its own, and the table with the ids of that database.
type orderSide struct {
	process *dispatchProcess
	cases   []apitest.CheckOrderCase
	named   *strings.Replacer
}

func newOrderSide(t *testing.T, builds *twoBuilds, p *dispatchProcess) orderSide {
	t.Helper()
	const project = "ORDER"
	p.createProject(t, project, "The order of the checks")
	documents := "/api/v1/projects/" + project + "/artifacts"
	marked, _ := uploadText(t, p, documents, "marked.md", "# Marked\n", nil)
	holder, _ := createDocument(t, p, project, "Holds the document to remove", "# Holder\n")
	held := "/api/v1/issues/" + holder + "/artifacts"
	removable, _ := uploadAnswer(t, held, "Removable", p.call(t, http.MethodPost, held, `{"name":"Removable"}`, http.StatusCreated))
	var searched struct {
		SearchID string `json:"search_id"`
	}
	getJSON(t, p, "/api/v1/search?q=marked&project="+project, &searched)
	awaitStoredID(t, builds, "the record of the search", `select id::text from search_records where id = $1::uuid`, searched.SearchID)
	return orderSide{
		process: p,
		cases: apitest.CheckOrderCases(apitest.CheckOrderFixture{
			Person: dispatchTestLogin, Other: readBackReviewer, Document: marked, Removable: removable, Search: searched.SearchID,
		}),
		named: strings.NewReplacer(marked, "<the marked document>", removable, "<the removable document>", searched.SearchID, "<the search>"),
	}
}

func (side orderSide) answers(t *testing.T, c apitest.CheckOrderCase) []orderAnswer {
	t.Helper()
	first, ids := map[string][]byte{}, map[string]string{}
	var answers []orderAnswer
	for _, sent := range c.Requests {
		header := http.Header{"Content-Type": {cmp.Or(sent.ContentType, "application/json")}, "Accept-Encoding": {"identity"}}
		if sent.Login != "" {
			header.Set("X-Dispatch-User", sent.Login)
		} else {
			header.Set("Authorization", "Bearer "+dispatchTestAgentToken)
		}
		if sent.Key != "" {
			header.Set(contracts.IdempotencyKeyHeader, sent.Key)
		}
		got := side.process.send(t, sent.Method, sent.Path, sent.Body, header)
		before, again := first[sent.Key]
		if !again {
			first[sent.Key] = got.body
		}
		answers = append(answers, orderAnswer{
			orderFacts: orderFacts{
				status: got.status, code: got.code(),
				namesKey: got.header.Get(contracts.IdempotencyKeyHeader) != "",
				replayed: got.header.Get(contracts.IdempotencyReplayedHeader) == "?1",
				repeats:  again && sent.Key != "" && bytes.Equal(before, got.body),
			},
			text: side.text(sent, got, ids),
		})
	}
	return answers
}

// text is the whole answer, with a placeholder where two databases that the same requests filled differ by nature: the
// ids that each made for itself, the times, and the length of a body that holds them. An id that the request names
// stays. ids holds the placeholders of the case's answers so far, so that one id reads alike in all of them.
func (side orderSide) text(sent apitest.CheckOrderRequest, got httpAnswer, ids map[string]string) string {
	header := got.header.Clone()
	header.Del("Date")
	if header.Get("Content-Length") == strconv.Itoa(len(got.body)) {
		header.Set("Content-Length", "<the body's>")
	}
	var answer bytes.Buffer
	fmt.Fprintf(&answer, "%d\n", got.status)
	_ = header.Write(&answer)
	answer.WriteString("\n")
	answer.Write(got.body)
	text := orderID.ReplaceAllStringFunc(side.named.Replace(answer.String()), func(id string) string {
		if strings.Contains(sent.Path+sent.Body, id) {
			return id
		}
		if ids[id] == "" {
			ids[id] = fmt.Sprintf("<id %d>", len(ids)+1)
		}
		return ids[id]
	})
	return orderTime.ReplaceAllString(text, "<time>")
}

type orderRow struct {
	stated            apitest.CheckOrderCase
	previous, current []orderAnswer
}

// faults names each request that the previous build answers otherwise than the table states, and each that the current
// build answers otherwise than the previous one.
func (row orderRow) faults() []string {
	var faults []string
	for index, sent := range row.stated.Requests {
		request := fmt.Sprintf("%s: request %d, %s %s", row.stated.Name, index+1, sent.Method, sent.Path)
		stated := orderFacts{status: sent.Status, code: sent.Code, namesKey: sent.NamesKey, replayed: sent.Replayed, repeats: sent.Replayed}
		previous, current := row.previous[index], row.current[index]
		if previous.orderFacts != stated {
			faults = append(faults, fmt.Sprintf("%s: the table states %+v, and the previous build answers %+v:\n%s", request, stated, previous.orderFacts, previous.text))
		}
		if current != previous {
			faults = append(faults, fmt.Sprintf("%s: the current build answers %+v:\n%s\n\nwhere the previous build answers %+v:\n%s",
				request, current.orderFacts, current.text, previous.orderFacts, previous.text))
		}
	}
	return faults
}

// Each request of apitest.CheckOrderCases breaks two rules or repeats an earlier one, so its answer tells which check
// ran first. The previous build says what the right answer is: a row that states another one fails by name, and so does
// a row that the current build answers with another status, header or byte. Each build serves a database of its own, which
// the same requests filled.
func TestTheChecksOfAWriteRunInThePreviousBuildsOrder(t *testing.T) {
	t.Parallel()
	earlier, later := newTwoBuildsOnThePreviousSchema(t), newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	later.migrateLane(t, later.executable)
	previous := newOrderSide(t, earlier, earlier.startPrevious(t, nil))
	current := newOrderSide(t, later, later.startCurrent(t, nil))
	served := http.NewServeMux()
	for route := range servedRoutes(t, previous.process) {
		served.Handle(route.Method+" "+route.Path, http.NotFoundHandler())
	}

	var rows []orderRow
	for index, stated := range previous.cases {
		lacking := slices.IndexFunc(stated.Requests, func(sent apitest.CheckOrderRequest) bool {
			_, pattern := served.Handler(httptest.NewRequest(sent.Method, sent.Path, nil))
			return pattern == ""
		})
		if lacking >= 0 {
			sent := stated.Requests[lacking]
			t.Errorf("%s: the %s does not serve %s %s, so no answer of it says which check runs first there", stated.Name, earlier.previousName(), sent.Method, sent.Path)
			continue
		}
		rows = append(rows, orderRow{stated: stated, previous: previous.answers(t, stated), current: current.answers(t, current.cases[index])})
	}
	if len(rows) == 0 {
		t.Fatal("no row of the table was compared")
	}
	for _, row := range rows {
		for _, fault := range row.faults() {
			t.Error(fault)
		}
	}

	t.Run("control: a row that states another code, and an answer with one more byte, each fail by name", func(t *testing.T) {
		restated, changed := rows[0], rows[0]
		restated.stated.Requests = slices.Clone(restated.stated.Requests)
		restated.stated.Requests[0].Code += "_CHANGED"
		changed.current = slices.Clone(changed.current)
		changed.current[0].text += "."
		for what, row := range map[string]orderRow{"the changed row": restated, "the changed answer": changed} {
			if faults := row.faults(); len(faults) == 0 || !strings.HasPrefix(faults[0], rows[0].stated.Name+": request 1, ") {
				t.Errorf("%s fails with %q, want a fault that names %s", what, faults, rows[0].stated.Name)
			}
		}
	})
}
