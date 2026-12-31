package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/agentedits"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const agentEditShareLabel = "agent-edit-share"

const (
	agentEditClockSkew    = 2 * time.Second
	agentEditVersionBound = 10*time.Minute + 10*time.Second
	agentEditStoreBound   = 15 * time.Minute
	agentEditLineBound    = 10 * time.Minute
	agentEditLineMargin   = 15 * time.Minute
	agentEditShareBound   = 0.10
)

var agentEditRoutes = []string{
	"/api/v1/issues/{key}/artifacts/{slug}/edits",
	"/api/v1/projects/{key}/artifacts/{slug}/edits",
	"/api/v1/artifacts/{id}/edits",
	"/api/v2/artifacts/{id}/edits",
}

var agentEditIDRoutes = []string{"/api/v1/artifacts/{id}/edits", "/api/v2/artifacts/{id}/edits"}

var agentEditPathKinds = []string{"warm", "cold"}

const agentEditVerbatimCause = "verbatim text"

var agentEditWriters = [...]string{
	"first front matter", "later front matter", "inline html",
	"attribute written as it stands", "code span across lines",
}

const agentEditInlineHTMLWriter = "inline html"

var agentEditResidue = []string{
	"a write transaction open longer than 10 minutes 10 seconds whose request's line ran no longer than 10 minutes",
	"a settlement, which is no request and writes no line of its own",
	"an update a room held unstored longer than 15 minutes after the request that saw it",
	"a change one process saw that another process's stored change masked before it was stored",
}

const agentEditSettlementDuration = "no log of the server records a settlement's duration"

func agentEditShare(ctx context.Context, args []string, databaseURL string, in io.Reader, out io.Writer) int {
	flags := flag.NewFlagSet(agentEditShareLabel, flag.ContinueOnError)
	flags.SetOutput(out)
	from := flags.String("from", "", "an RFC 3339 time: the start of the day measured")
	hours := flags.Int("hours", 0, "how many hours the window runs")
	printFilter := flags.Bool("print-filter", false, "print the `gcloud logging read` filter of the window's lines and read nothing")
	tally := flags.Bool("tally", false, "count the `dispatch: agent edit` lines on stdin in place of the access log's")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		return agentEditRefuse(out, fmt.Sprintf("%q is no argument of this command", flags.Arg(0)))
	}
	if *tally {
		if *printFilter || *from != "" || *hours != 0 {
			return agentEditRefuse(out, "--tally counts the lines it is given and takes no window")
		}
		return agentEditTally(in, out)
	}
	window, ok := readAgentEditWindow(*from, *hours, out)
	if !ok {
		return 2
	}
	if *printFilter {
		if _, err := fmt.Fprintln(out, agentEditFilter(window)); err != nil {
			return 2
		}
		return 0
	}
	if strings.TrimSpace(databaseURL) == "" {
		return agentEditRefuse(out, "DATABASE_URL names no database to read the documents' states from")
	}
	measured := newAgentEditMeasurement(window)
	if err := agentedits.Read(in, measured.take); err != nil {
		return agentEditRefuse(out, err.Error())
	}
	if err := measured.classify(ctx, databaseURL); err != nil {
		return agentEditRefuse(out, err.Error())
	}
	return measured.report(out)
}

func agentEditRefuse(out io.Writer, reason string) int {
	_, _ = fmt.Fprintf(out, "%s: %s\n", agentEditShareLabel, reason)
	return 2
}

type agentEditWindow struct {
	from, to time.Time
	hours    int
}

func readAgentEditWindow(from string, hours int, out io.Writer) (agentEditWindow, bool) {
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		agentEditRefuse(out, "--from takes an RFC 3339 time")
		return agentEditWindow{}, false
	}
	if hours <= 0 {
		agentEditRefuse(out, "--hours takes the hours the window runs, above zero")
		return agentEditWindow{}, false
	}
	return agentEditWindow{from: start, to: start.Add(time.Duration(hours) * time.Hour), hours: hours}, true
}

func agentEditFilter(window agentEditWindow) string {
	methods := []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	forms := make([]string, 0, len(methods)+1)
	for _, method := range methods {
		forms = append(forms, fmt.Sprintf(`textPayload:"msg=\"%s\" method=%s"`, accesslog.Message, method))
	}
	forms = append(forms, fmt.Sprintf(`(jsonPayload.message=%q AND jsonPayload.method=("%s"))`, accesslog.Message, strings.Join(methods, `" OR "`)))
	return fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" `+
		`AND resource.labels.container_name="envoy-dispatch" AND (%s) AND timestamp>=%q AND timestamp<%q`,
		strings.Join(forms, " OR "),
		window.from.Add(-agentEditLineMargin).UTC().Format(time.RFC3339),
		window.to.Add(agentEditLineMargin).UTC().Format(time.RFC3339))
}

type agentEditReason int

const (
	agentEditStatesDiffer agentEditReason = iota
	agentEditUnknownState
	agentEditNoState
	agentEditCallerKind
	agentEditReference
	agentEditReasons
)

var agentEditReasonNames = [agentEditReasons]string{
	"states_differ", "unknown_state", "no_state", "caller_kind", "reference",
}

type agentEditRequest struct {
	document   string
	start, end time.Time
	route      string
	callerKind string
	reasons    [agentEditReasons]bool
	flagged    bool
	states     agentEditStates
	causes     []string
	narrowed   agentEditNarrowed
	current    agentEditCurrentTree
}

func (r *agentEditRequest) uncertain() bool {
	return slices.Contains(r.reasons[:], true)
}

func (r *agentEditRequest) reason() agentEditReason {
	return agentEditReason(slices.Index(r.reasons[:], true))
}

type agentEditMeasurement struct {
	window                              agentEditWindow
	linesRead, requestLines, otherLines int
	editLines, otherRequestLines        int
	inWindow, outsideWindow             int
	otherRoutes                         int
	routeLines                          map[string]int
	statusLines                         map[int]int
	longestEdit                         time.Duration
	pastTheBound                        bool
	requests                            []agentEditRequest
	currentTrees, currentTreeEdits      [agentEditClasses]int
	diagnostic                          agentEditDiagnostic
	narrowed                            agentEditNarrowedRun
	currentReads                        agentEditCurrentReads
}

func newAgentEditMeasurement(window agentEditWindow) *agentEditMeasurement {
	return &agentEditMeasurement{window: window, routeLines: map[string]int{}, statusLines: map[int]int{}}
}

func (m *agentEditMeasurement) take(line agentedits.Line) {
	m.linesRead++
	if line.Message != accesslog.Message {
		m.otherLines++
		return
	}
	m.requestLines++
	if line.Elapsed > agentEditLineBound {
		m.pastTheBound = true
	}
	if line.Method != http.MethodPost || !slices.Contains(agentEditRoutes, line.Route) {
		if line.Method == http.MethodPost && strings.HasSuffix(line.Route, "/edits") {
			m.otherRoutes++
		}
		m.otherRequestLines++
		return
	}
	m.editLines++
	start := line.At.Add(-line.Elapsed).Add(-agentEditClockSkew)
	end := line.At.Add(agentEditClockSkew)
	if end.Before(m.window.from) || start.After(m.window.to) {
		m.outsideWindow++
		return
	}
	m.inWindow++
	m.routeLines[line.Route]++
	m.statusLines[line.Status]++
	m.longestEdit = max(m.longestEdit, line.Elapsed)
	if !agentEditStatus(line.Status) {
		return
	}
	m.requests = append(m.requests, agentEditRequest{
		document: agentEditDocument(line), start: start, end: end,
		route: line.Route, callerKind: line.CallerKind,
	})
}

func agentEditStatus(status int) bool {
	return status == http.StatusOK
}

func agentEditUnknownOutcome(status int) bool {
	return status >= http.StatusInternalServerError || status == accesslog.StatusClientClosed
}

func agentEditDocument(line agentedits.Line) string {
	if !slices.Contains(agentEditIDRoutes, line.Route) {
		return ""
	}
	path := strings.TrimSuffix(line.Path, "/edits")
	id, err := uuid.Parse(path[strings.LastIndexByte(path, '/')+1:])
	if err != nil {
		return ""
	}
	return id.String()
}

type agentEditDB interface {
	docs.StoredOrderDB
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

var agentEditConnect = func(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	return store.Connect(ctx, databaseURL, "envoy-dispatch "+agentEditShareLabel)
}

var agentEditBetweenReads = func() {}

func readAgentEdit[T any](ctx context.Context, databaseURL string, read func(db agentEditDB) (T, error)) (T, error) {
	conn, err := agentEditConnect(ctx, databaseURL)
	if err != nil {
		var none T
		return none, fmt.Errorf("open the database: %w", err)
	}
	answer, err := read(conn)
	_ = conn.Close(ctx)
	agentEditBetweenReads()
	return answer, err
}

func (m *agentEditMeasurement) classify(ctx context.Context, databaseURL string) error {
	ofDocument := make(map[string][]int)
	for at := range m.requests {
		request := &m.requests[at]
		if request.callerKind != accesslog.KindSession {
			request.reasons[agentEditCallerKind] = true
		}
		if request.document == "" {
			request.reasons[agentEditReference] = true
		}
		request.narrowed.reasons = request.reasons
		if request.document == "" {
			request.narrowed.undecided, request.narrowed.reason = true, agentEditFoldNoState
			request.narrowed.currentUnknown, request.current.unknown = true, true
			continue
		}
		ofDocument[request.document] = append(ofDocument[request.document], at)
	}
	for _, document := range slices.Sorted(maps.Keys(ofDocument)) {
		if err := m.classifyDocument(ctx, databaseURL, document, ofDocument[document]); err != nil {
			return err
		}
	}
	markdownStands := !m.diagnostic.marksMarkdownUnsure()
	narrowedStands := !m.narrowed.marksMarkdownUnsure()
	for at := range m.requests {
		m.requests[at].settle(markdownStands)
		m.requests[at].settleNarrowed(narrowedStands)
	}
	return nil
}

func (m *agentEditMeasurement) classifyDocument(ctx context.Context, databaseURL, document string, requests []int) error {
	var history agentEditHistory
	cursors := make([][]int64, len(requests))
	read, err := readAgentEdit(ctx, databaseURL, func(db agentEditDB) ([]docs.StoredTree, error) {
		var err error
		if history, err = readAgentEditHistory(ctx, db, document); err != nil {
			return nil, err
		}
		asked := make(map[int64]bool)
		for index, at := range requests {
			cursors[index] = history.cursors(m.requests[at])
			for _, cursor := range cursors[index] {
				asked[cursor] = true
			}
		}
		return docs.TreesAtVersions(ctx, db, document, slices.Sorted(maps.Keys(asked)))
	})
	if err != nil {
		return err
	}
	states := make(map[int64]agentEditState, len(read))
	narrowed := make(map[int64]agentEditNarrowedState, len(read))
	for _, state := range read {
		flag := agentEditFlag(state)
		states[state.Cursor] = flag
		m.diagnostic.takeFlagged(flag, state.Tree)
		narrowedFlag := agentEditNarrowedFlag(state)
		narrowed[state.Cursor] = narrowedFlag
		m.narrowed.take(narrowedFlag)
	}
	for index, at := range requests {
		m.requests[at].read(cursors[index], states)
		m.requests[at].readNarrowed(cursors[index], narrowed)
	}
	return m.diagnose(ctx, databaseURL, document, history, requests, cursors, states, narrowed)
}

type agentEditDiagnosed struct {
	before, after int64
	unknownState  bool
}

func (m *agentEditMeasurement) diagnose(ctx context.Context, databaseURL, document string,
	history agentEditHistory, requests []int, cursors [][]int64,
	states map[int64]agentEditState, narrowed map[int64]agentEditNarrowedState) error {
	read := make([]agentEditDiagnosed, 0, len(requests))
	asked := make(map[int64]bool, 2*len(requests))
	narrowedExact := make([]int, 0, len(requests))
	for index, at := range requests {
		request := &m.requests[at]
		if request.narrowedExactToTheFold() {
			narrowedExact = append(narrowedExact, index)
			for _, cursor := range cursors[index] {
				asked[cursor] = true
			}
		}
		unknownState := request.unknownToTheFold()
		if !unknownState && !request.exactToTheFold() {
			continue
		}
		before, after := history.boundaries(cursors[index])
		read = append(read, agentEditDiagnosed{before: before, after: after, unknownState: unknownState})
		asked[before], asked[after] = true, true
	}
	parsed := make(map[int64]agentEditClass, len(asked))
	narrowedParsed := make(map[int64]agentEditClass, len(asked))
	if len(asked) > 0 {
		markdown, err := readAgentEdit(ctx, databaseURL, func(db agentEditDB) ([]docs.StoredTree, error) {
			return docs.MarkdownTreesAtVersions(ctx, db, document, slices.Sorted(maps.Keys(asked)))
		})
		if err != nil {
			return err
		}
		for _, state := range markdown {
			parsed[state.Cursor] = agentEditClassOf(state)
			narrowedParsed[state.Cursor] = agentEditNarrowedClassOf(state)
		}
	}
	state, err := readAgentEdit(ctx, databaseURL, func(db agentEditDB) (docs.StoredTree, error) {
		return docs.CurrentStoredTree(ctx, db, document)
	})
	if err != nil {
		return err
	}
	current := agentEditClassOf(state)
	m.currentTrees[current]++
	m.currentTreeEdits[current] += len(requests)
	m.currentReads.at(time.Now())
	class := m.narrowed.takeCurrent(state, len(requests))
	tree := agentEditCurrentTreeOf(state, class)
	for _, at := range requests {
		m.requests[at].current = tree
		m.requests[at].narrowed.currentUnknown = class == agentEditNoStateRead || class == agentEditStateRefused
	}
	for _, index := range narrowedExact {
		for _, cursor := range cursors[index] {
			m.narrowed.count(narrowed[cursor].flagged, narrowedParsed[cursor])
		}
	}
	for _, row := range read {
		if !row.unknownState {
			m.diagnostic.count(states[row.before].flagged, parsed[row.before])
			m.diagnostic.count(states[row.after].flagged, parsed[row.after])
			continue
		}
		m.diagnostic.requests++
		m.diagnostic.before[parsed[row.before]]++
		m.diagnostic.after[parsed[row.after]]++
		m.diagnostic.current[current]++
		if !history.versionAbove(row.after) {
			m.diagnostic.noLaterVersion++
		}
	}
	return nil
}
