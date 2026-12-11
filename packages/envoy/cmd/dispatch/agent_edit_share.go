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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// agentEditShareLabel is the label every line of this command's output stands under, as `census`
// and `stored-order` write theirs.
const agentEditShareLabel = "agent-edit-share"

// The bounds the measurement reads a request's states between (dispatch://INFRA-7453, the plan's
// section 18).
const (
	// agentEditClockSkew widens each end of a request's span, for the clock difference between
	// the pod that wrote the line and the database that stamped the rows.
	agentEditClockSkew = 2 * time.Second
	// agentEditVersionBound is how far before a request a version that commits after it can be
	// dated: a version takes its transaction's start, a keyed write runs at most
	// keyedHandlerLimit (10 minutes) and keyedBookkeeping (10 s) past its client, so the state
	// the request read is at or after the last version this far before its span.
	agentEditVersionBound = 10*time.Minute + 10*time.Second
	// agentEditStoreBound is how long after a request an update a room held unstored can be
	// written, the collection's margin: a no-op edit stores none of the updates it saw, and
	// another process can write a version at an older cursor before they are stored.
	agentEditStoreBound = 15 * time.Minute
	// agentEditLineBound is the server's bound on a keyed write (keyedHandlerLimit and
	// keyedBookkeeping), which is how far outside the window a line of a request that meets it
	// can lie, and how long a write line may run before the run says so: a write without a key
	// has no server bound, so a line that ran longer makes an unseen longer one plausible.
	agentEditLineBound = 10 * time.Minute
	// agentEditLineMargin is how far outside the window the lines are read, the same bound
	// rounded to the quarter hour the filter writes.
	agentEditLineMargin = 15 * time.Minute
	// agentEditShareBound is the share of flagged agent edits the check passes at or below.
	agentEditShareBound = 0.10
)

// agentEditRoutes are the four agent edit routes, each named by the route pattern the mux mounted
// and the access log writes (api/going_catalogue.go's rows, in the table's own order). A request
// of an id route names its document in its path; a slug route's does not (agentEditDocument).
var agentEditRoutes = []string{
	"/api/v1/issues/{key}/artifacts/{slug}/edits",
	"/api/v1/projects/{key}/artifacts/{slug}/edits",
	"/api/v1/artifacts/{id}/edits",
	"/api/v2/artifacts/{id}/edits",
}

// agentEditIDRoutes are the agent edit routes whose path names the document edited.
var agentEditIDRoutes = []string{"/api/v1/artifacts/{id}/edits", "/api/v2/artifacts/{id}/edits"}

// agentEditPathKinds are the paths an agent edit takes, which the tally counts the edits of.
var agentEditPathKinds = []string{"warm", "cold"}

// agentEditVerbatimCause is the cause pmdoc.VerbatimTextCause answers for a block holding text
// the renderer writes as it stands: the one cause the measurement's share is of, and the cause a
// whole render names on an agent edit's line where its document holds such text.
const agentEditVerbatimCause = "verbatim text"

// agentEditWriters are the writers of R1's seventh case, in the order the diagnostic counts
// them: the names pmdoc.VerbatimTextWriters answers, whose doc comment holds what each is.
var agentEditWriters = [...]string{
	"first front matter", "later front matter", "inline html",
	"attribute written as it stands", "code span across lines",
}

// agentEditInlineHTMLWriter is the writer of agentEditWriters whose values the diagnostic also
// counts complete tags among (agentEditCompleteHTML).
const agentEditInlineHTMLWriter = "inline html"

// agentEditResidue is what the measurement cannot see, which the output names after the verdict
// so the post of a run carries it (the architect's round-86 and round-88 decisions). Each is rare
// and nothing stored can close it.
var agentEditResidue = []string{
	"a write transaction open longer than 10 minutes 10 seconds whose request's line ran no longer than 10 minutes",
	"a settlement, which is no request and writes no line of its own",
	"an update a room held unstored longer than 15 minutes after the request that saw it",
	"a change one process saw that another process's stored change masked before it was stored",
}

// agentEditSettlementDuration is what the output says of the longest settlement of the window.
// No line, counter or row of this build records how long a settlement ran: the settlement's lines
// name its errors, its shutdown and its resumption alone (docs/service.go:1497-1591, :1935-2326,
// docs/settlement.go:458, docs/resume.go:49, :117), and no column of the store holds a duration.
// A build that comes to record one reads it here and posts the longest.
const agentEditSettlementDuration = "no log of the server records a settlement's duration"

// agentEditShare is `envoy-dispatch agent-edit-share`, the measurement of Verification document
// v19's `c-edit-cost` (dispatch://INFRA-7453, the plan's section 18): the share of a day's agent
// edits whose document held, at the edit, text that the seventh case of R1 names - the text the
// layout flags with pmdoc.VerbatimTextCause, which makes an edit render the document whole.
//
// It reads DATABASE_URL and the access log's lines on stdin, one line per entry, and writes
// nothing. Of each line it keeps what the measurement counts and no caller (agentedits), and of
// each edit line in the window it reads the states its request could have seen - every stored
// state between the last version dated before the span and the newest update stored after it
// (docs.TreesAtVersions) - and flags each with the layout's own function. It prints counts,
// shares and a verdict, and never a document's text, a path, an id or a caller.
//
// After every line above it it prints the diagnostic (agentEditDiagnostic): what the stored
// version markdown and the documents' current states say of the states the fold cannot read,
// the table of the exact class against that markdown's, and the states it flagged counted by
// the writer that flags them. The rule the classes stand on is `c-edit-cost`'s (Verification
// document v30): a state the command reads only as its stored version's markdown is classified
// by the layout's flag on that markdown's parse, a state with no stored markdown at its cursor
// stays uncertain, and a markdown class of not flagged counts as flagged for the high share
// where any state of the exactly classed requests is flagged by its exact class and not by its
// markdown's, which the table posts.
//
// `--from <RFC 3339> --hours <n>` is the window measured. `--print-filter` prints the `gcloud
// logging read` filter of that window's lines and reads nothing, so the call that pipes it into
// `gcloud` and the command that reads the lines bound the range once. `--tally` reads the
// `dispatch: agent edit` lines instead and prints what `c-production` counts.
//
// Its exit status is the verdict's: 0 `pass`, where the high share is at most 10% and so is the
// share by the documents' current stored trees; 1 `fail`, where the low share, or that share by
// the current trees, is above 10% (Verification document v37's `c-edit-cost`: "Where the high
// share, or the share by the documents' current stored trees, is above 10%, the check fails" -
// the current trees are exact, so a share above the bound is proven and the verdict fails on it
// where the high share alone would leave the day inconclusive); 3 `inconclusive`, otherwise and
// wherever a write line read ran longer than the server's bound on a keyed write; and 2 where it
// could not run.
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
		fmt.Fprintf(out, "%s: %q is no argument of this command\n", agentEditShareLabel, flags.Arg(0))
		return 2
	}
	if *tally {
		if *printFilter || *from != "" || *hours != 0 {
			fmt.Fprintf(out, "%s: --tally counts the lines it is given and takes no window\n", agentEditShareLabel)
			return 2
		}
		return agentEditTally(in, out)
	}
	window, ok := readAgentEditWindow(*from, *hours, out)
	if !ok {
		return 2
	}
	if *printFilter {
		fmt.Fprintln(out, agentEditFilter(window))
		return 0
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintf(out, "%s: DATABASE_URL names no database to read the documents' states from\n", agentEditShareLabel)
		return 2
	}
	measured := newAgentEditMeasurement(window)
	if err := agentedits.Read(in, measured.take); err != nil {
		fmt.Fprintf(out, "%s: %v\n", agentEditShareLabel, err)
		return 2
	}
	// One connection, no pool: the read login's limit is two, and every statement reads one
	// document's rows for one range (pgx.Connect, the plan's section 18).
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(out, "%s: open the database: %v\n", agentEditShareLabel, err)
		return 2
	}
	defer conn.Close(ctx)
	if err := measured.classify(ctx, conn); err != nil {
		fmt.Fprintf(out, "%s: %v\n", agentEditShareLabel, err)
		return 2
	}
	return measured.report(out)
}

// agentEditWindow is the day measured.
type agentEditWindow struct {
	from, to time.Time
	hours    int
}

// readAgentEditWindow is the window --from and --hours name, or a refusal on out.
func readAgentEditWindow(from string, hours int, out io.Writer) (agentEditWindow, bool) {
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		fmt.Fprintf(out, "%s: --from takes an RFC 3339 time\n", agentEditShareLabel)
		return agentEditWindow{}, false
	}
	if hours <= 0 {
		fmt.Fprintf(out, "%s: --hours takes the hours the window runs, above zero\n", agentEditShareLabel)
		return agentEditWindow{}, false
	}
	return agentEditWindow{from: start, to: start.Add(time.Duration(hours) * time.Hour), hours: hours}, true
}

// agentEditFilter is the `gcloud logging read` filter of the lines the measurement reads: the
// `dispatch: request` lines of the writes of Dispatch's own container, from agentEditLineMargin
// before the window to the same after it, since a keyed write's line is written when its handler
// returns, which can be that far past its client.
func agentEditFilter(window agentEditWindow) string {
	methods := make([]string, 0, 4)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		methods = append(methods, fmt.Sprintf(`textPayload:"msg=\"%s\" method=%s"`, accesslog.Message, method))
	}
	return fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" `+
		`AND resource.labels.container_name="envoy-dispatch" AND (%s) AND timestamp>=%q AND timestamp<%q`,
		strings.Join(methods, " OR "),
		window.from.Add(-agentEditLineMargin).UTC().Format(time.RFC3339),
		window.to.Add(agentEditLineMargin).UTC().Format(time.RFC3339))
}

// The reasons a request's class is unknown, in the order the output names them: a request
// uncertain for more than one counts under the first of them.
type agentEditReason int

const (
	// agentEditStatesDiffer is a request whose states hold a flagged one and an unflagged one:
	// which of them it read is unknown.
	agentEditStatesDiffer agentEditReason = iota
	// agentEditUnknownState is a state the command cannot classify: one with no tree at all -
	// a cursor no stored version stands at, markdown the parse refused, and an update the fold
	// could not apply - and a state read only as a version's markdown whose parse is not
	// flagged, where the run's own table holds a state its exact class flags and that
	// markdown calls not flagged (agentEditDiagnostic.marksMarkdownUnsure).
	agentEditUnknownState
	// agentEditNoState is a request whose document the store holds no state of.
	agentEditNoState
	// agentEditCallerKind is a caller kind other than `session`: a person's call, a personal
	// token's and the shared token's may not be an agent's edit.
	agentEditCallerKind
	// agentEditNon200 is a line whose status is a server error or 499: a commit error leaves the
	// outcome unknown, and a committed edit can write no version.
	agentEditNon200
	// agentEditReference is a slug route's request, whose document is unknown whatever it
	// resolves to today: a rename changes a filename and keeps the slug.
	agentEditReference
	agentEditReasons
)

// agentEditReasonNames name the reasons on the output's `uncertain` line, in their own order.
var agentEditReasonNames = [agentEditReasons]string{
	"states_differ", "unknown_state", "no_state", "caller_kind", "non_200", "reference",
}

// agentEditRequest is one agent edit of the window: the line's facts the measurement keeps, and
// what reading its document's states made of it.
type agentEditRequest struct {
	// document is the id an id route's path names, and empty for a slug route's request.
	document string
	// start and end are the request's span, each end widened by agentEditClockSkew.
	start, end time.Time
	status     int
	callerKind string
	// reasons are why the request's class is unknown; a request with none is flagged or not.
	reasons [agentEditReasons]bool
	flagged bool
	// states is what the stored states it could have read came to, which settle makes its
	// class of once the run's table is complete.
	states agentEditStates
	// causes are the causes the request's flagged states hold, each once.
	causes []string
	// narrowed is the same reading at the narrowed flag of R1's seventh case, which changes no
	// class, share or verdict above: the diagnostic the architect asked for before R1's
	// narrowed words go up (dispatch://INFRA-7453's plan, section 19).
	narrowed agentEditNarrowed
}

// uncertain reports whether anything left the request's class unknown.
func (r *agentEditRequest) uncertain() bool {
	return slices.Contains(r.reasons[:], true)
}

// reason is the first reason the request is uncertain, which it counts under.
func (r *agentEditRequest) reason() agentEditReason {
	return agentEditReason(slices.Index(r.reasons[:], true))
}

// agentEditMeasurement is a run's reading of the lines and the states behind them.
type agentEditMeasurement struct {
	window agentEditWindow
	// The lines read, by kind.
	linesRead, requestLines, otherLines int
	// The request lines, by whether they are edit lines, and the edit lines by the window.
	editLines, otherRequestLines int
	inWindow, outsideWindow      int
	// otherRoutes counts the lines of another route ending in `/edits`, counted by route alone:
	// a POST of a route that is no agent edit route and whose path ends in an edit's. They are
	// no edit lines, so they stand in otherRequestLines with every other route's requests, and
	// this count is over every one read, whatever the window: its route is all the measurement
	// reads of it.
	otherRoutes int
	routeLines  map[string]int
	statusLines map[int]int
	longestEdit time.Duration
	// pastTheBound is whether a write line read ran longer than the server's bound on a keyed
	// write, which makes the day inconclusive.
	pastTheBound bool
	requests     []agentEditRequest
	// currentTrees is the class of each edited document's current stored tree by the writer
	// rule, one count per document, and currentTreeEdits the window's agent edits counted by
	// the class of their own document's tree: the share by the documents' current stored
	// trees, which Verification document v37's `c-edit-cost` reads per edit and the verdict
	// fails above the bound.
	currentTrees, currentTreeEdits [agentEditClasses]int
	// diagnostic is what the run's diagnostic counted of the requests whose states left their
	// class unknown, and of the states behind the requests whose class is exact.
	diagnostic agentEditDiagnostic
	// narrowed is what the run counted at the narrowed flag of R1's seventh case, beside every
	// count above and changing none of them.
	narrowed agentEditNarrowedRun
}

func newAgentEditMeasurement(window agentEditWindow) *agentEditMeasurement {
	return &agentEditMeasurement{window: window, routeLines: map[string]int{}, statusLines: map[int]int{}}
}

// take reads one line of the access log into the measurement: it counts the line by kind, keeps
// the window's edit lines, and keeps of every other write line its elapsed alone, for the bound
// below which the lines read are all the window's writes.
func (m *agentEditMeasurement) take(line agentedits.Line) {
	m.linesRead++
	if line.Message != accesslog.Message {
		m.otherLines++
		return
	}
	m.requestLines++
	if line.Elapsed() > agentEditLineBound {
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
	start := line.At.Add(-line.Elapsed()).Add(-agentEditClockSkew)
	end := line.At.Add(agentEditClockSkew)
	if end.Before(m.window.from) || start.After(m.window.to) {
		m.outsideWindow++
		return
	}
	m.inWindow++
	m.routeLines[line.Route]++
	m.statusLines[line.Status]++
	m.longestEdit = max(m.longestEdit, line.Elapsed())
	if !agentEdit(line.Status) {
		return
	}
	m.requests = append(m.requests, agentEditRequest{
		document: agentEditDocument(line), start: start, end: end,
		status: line.Status, callerKind: line.CallerKind,
	})
}

// agentEdit reports whether an edit line of that status is an agent edit: a success, and a
// server error or a client that closed, whose outcome no stored row proves or disproves. Any
// other status is a refusal, whose transaction rolled back.
func agentEdit(status int) bool {
	return status == http.StatusOK || status >= http.StatusInternalServerError || status == accesslog.StatusClientClosed
}

// agentEditDocument is the document an id route's path names, and the empty string for a slug
// route's path, whose document is unknown. A path that names no document id is empty too.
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

// agentEditDB is what a run reads the documents through: one connection, which both the history
// reads and docs.TreesAtVersions take.
type agentEditDB interface {
	docs.StoredOrderDB
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// classify reads the states of every request's document and flags each request by them. A
// request of a slug route, and one whose path names no document, is read from the line alone.
func (m *agentEditMeasurement) classify(ctx context.Context, db agentEditDB) error {
	ofDocument := make(map[string][]int)
	for at := range m.requests {
		request := &m.requests[at]
		if request.callerKind != accesslog.KindSession {
			request.reasons[agentEditCallerKind] = true
		}
		if request.status != http.StatusOK {
			request.reasons[agentEditNon200] = true
		}
		if request.document == "" {
			request.reasons[agentEditReference] = true
		}
		// The reasons the line itself gives stand at the narrowed flag too: the narrowed
		// reading differs in what it makes of a state, never in what the line says.
		request.narrowed.reasons = request.reasons
		if request.document == "" {
			// A request whose path names no document has no state the command can read, as
			// a document the store holds no state of has none, so no reading of it can
			// prove its labels unfolded (readNarrowed).
			request.narrowed.undecided, request.narrowed.reason = true, agentEditFoldNoState
			continue
		}
		ofDocument[request.document] = append(ofDocument[request.document], at)
	}
	for _, document := range slices.Sorted(maps.Keys(ofDocument)) {
		if err := m.classifyDocument(ctx, db, document, ofDocument[document]); err != nil {
			return err
		}
	}
	// The rule of `c-edit-cost` (Verification document v30): a markdown parse that is not
	// flagged stands for the state it was read from, unless the run's own table holds a state
	// its exact class flags that the same cursor's markdown calls not flagged, when such a
	// state leaves its request uncertain and so counts as flagged for the high share. The
	// table is of the requests the fold classes exactly, so it is complete once every
	// document has been read, and the classes follow it.
	markdownStands := !m.diagnostic.marksMarkdownUnsure()
	// The same rule over the narrowed table, which the narrowed classes alone read.
	narrowedStands := !m.narrowed.marksMarkdownUnsure()
	for at := range m.requests {
		m.requests[at].settle(markdownStands)
		m.requests[at].settleNarrowed(narrowedStands)
	}
	return nil
}

// classifyDocument reads one document's states once for every request of it: the history bounds
// each request's cursors, and the fold of all of them together answers each state's tree.
func (m *agentEditMeasurement) classifyDocument(ctx context.Context, db agentEditDB, document string, requests []int) error {
	history, err := readAgentEditHistory(ctx, db, document)
	if err != nil {
		return err
	}
	asked := make(map[int64]bool)
	cursors := make([][]int64, len(requests))
	for index, at := range requests {
		cursors[index] = history.cursors(m.requests[at])
		for _, cursor := range cursors[index] {
			asked[cursor] = true
		}
	}
	states := make(map[int64]agentEditState, len(asked))
	narrowed := make(map[int64]agentEditNarrowedState, len(asked))
	if len(asked) > 0 {
		read, err := docs.TreesAtVersions(ctx, db, document, slices.Sorted(maps.Keys(asked)))
		if err != nil {
			return err
		}
		for _, state := range read {
			flag := agentEditFlag(state)
			states[state.Cursor] = flag
			m.diagnostic.takeFlagged(flag, state.Tree)
			narrowedFlag := agentEditNarrowedFlag(state)
			narrowed[state.Cursor] = narrowedFlag
			m.narrowed.take(narrowedFlag)
		}
	}
	for index, at := range requests {
		m.requests[at].read(cursors[index], states)
		m.requests[at].readNarrowed(cursors[index], narrowed)
	}
	return m.diagnose(ctx, db, document, history, requests, cursors, states, narrowed)
}

// agentEditDiagnosed is one request the diagnostic reads: the two states it reads of it, and
// which of its counts that request stands in.
type agentEditDiagnosed struct {
	// before and after are the cursors of the request's two states (agentEditHistory.boundaries).
	before, after int64
	// unknownState is whether the run counts the request `unknown_state`, which the diagnostic's
	// three groups are of. Every other request it reads has an exact class, which the table of
	// that class against the stored markdown's is over.
	unknownState bool
}

// diagnose counts what the diagnostic holds of one document's requests, once the states they
// could have read are known (agentEditDiagnostic): the three groups over the requests the fold
// alone leaves unknown, and the two states of every request the fold classes exactly as two
// rows of the table. It reads the stored version markdown at those states' cursors, and the
// document's current stored state; each read is its own read-only transaction over this
// document's rows.
//
// It counts the narrowed flag's own table beside them, which the plan's section 19 asks of
// every state of each exactly classed request - its before, every state inside its span and
// its after - rather than of its two boundaries alone, and the document's current stored tree
// at the narrowed flag, which the narrowed share by documents is of.
func (m *agentEditMeasurement) diagnose(ctx context.Context, db agentEditDB, document string,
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
		// The diagnostic's two populations, which the states the fold read answer on their
		// own, before the rule settles a markdown parse into a class: the requests the fold
		// leaves unknown, which the three groups are of, and the requests it classes exactly,
		// which the table is of. A request with no state at all is neither.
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
		markdown, err := docs.MarkdownTreesAtVersions(ctx, db, document, slices.Sorted(maps.Keys(asked)))
		if err != nil {
			return err
		}
		for _, state := range markdown {
			parsed[state.Cursor] = agentEditClassOf(state)
			narrowedParsed[state.Cursor] = agentEditNarrowedClassOf(state)
		}
	}
	// The document's state today, which the three groups read where the fold leaves a request
	// of it unknown and which the share by the documents' current stored trees is of: one
	// count per document, and one per agent edit of that document, which the share is per
	// (Verification document v37's `c-edit-cost`).
	state, err := docs.CurrentStoredTree(ctx, db, document)
	if err != nil {
		return err
	}
	current := agentEditClassOf(state)
	m.currentTrees[current]++
	m.currentTreeEdits[current] += len(requests)
	m.narrowed.takeCurrent(state, len(requests))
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

// agentEditState is one stored state as the measurement reads it: whether the command could
// classify it, how it was read, the flag, the causes the flag stands on and the writers behind
// them.
type agentEditState struct {
	known bool
	// fromMarkdown says the state is the parse of the stored markdown of the version standing
	// at its cursor, which no fold reached (docs.StoredTree.FromMarkdown).
	fromMarkdown bool
	flagged      bool
	causes       []string
	// writers are the writers of R1's seventh case the flagged state holds, each once
	// (pmdoc.VerbatimTextWriters).
	writers []string
}

// agentEditFlag classifies one stored state with the function the layout's record calls, over
// each top-level block: a state is flagged where any block holds text the renderer writes as it
// stands. A state read back from a version's markdown is classified by the flag on that parse,
// which the rule of `c-edit-cost` stands on, and carries fromMarkdown, since the parse of a
// rendering is not the tree that rendering was written from: a later front-matter node never
// parses back, and a parse can add a flag the live tree did not hold. A state with no tree at
// all - no stored markdown at its cursor, markdown the parse refused, an update the fold could
// not apply - has no class.
func agentEditFlag(state docs.StoredTree) agentEditState {
	if state.Tree == nil {
		return agentEditState{}
	}
	flag := agentEditFlagTree(state.Tree)
	flag.fromMarkdown = state.FromMarkdown
	return flag
}

// agentEditFlagTree is the layout's flag over one tree's top-level blocks, with the causes it
// stands on and the writers behind them, whatever the tree was read from: the record's own rule
// (pmdoc.VerbatimTextCause) and the writers of the blocks it flags (pmdoc.VerbatimTextWriters).
func agentEditFlagTree(tree *pmdoc.Node) agentEditState {
	flag := agentEditState{known: true}
	for at, block := range tree.Children {
		cause := pmdoc.VerbatimTextCause(block, at == 0)
		if cause == "" {
			continue
		}
		flag.flagged = true
		if !slices.Contains(flag.causes, cause) {
			flag.causes = append(flag.causes, cause)
		}
		for _, writer := range pmdoc.VerbatimTextWriters(block, at == 0) {
			if !slices.Contains(flag.writers, writer) {
				flag.writers = append(flag.writers, writer)
			}
		}
	}
	return flag
}

// agentEditClass is what the diagnostic makes of one state it read, in the order the output
// names the classes.
type agentEditClass int

const (
	// agentEditFlagged is a state whose tree holds text the renderer writes as it stands.
	agentEditFlagged agentEditClass = iota
	// agentEditNotFlagged is a state whose tree holds none.
	agentEditNotFlagged
	// agentEditNoStateRead is a state the store holds nothing of: no version stands at the
	// cursor whose stored markdown was read, or the document holds no stored update at all.
	agentEditNoStateRead
	// agentEditStateRefused is a state refused: markdown the parse would not read back, or a
	// fold that an update does not apply to.
	agentEditStateRefused
	agentEditClasses
)

// agentEditClassOf is the class of one state the diagnostic read, by the layout's own flag over
// the tree it came back with: a refusal first, since a refused state carries no tree, then a
// state with no tree at all.
func agentEditClassOf(state docs.StoredTree) agentEditClass {
	switch {
	case state.Refused != "":
		return agentEditStateRefused
	case state.Tree == nil:
		return agentEditNoStateRead
	case agentEditFlagTree(state.Tree).flagged:
		return agentEditFlagged
	}
	return agentEditNotFlagged
}

// agentEditNarrowedState is what the narrowed flag made of one stored state: whether the
// command could class it, how it was read, the flag, and what its footnote labels say.
type agentEditNarrowedState struct {
	known bool
	// fromMarkdown says the state is the stored markdown of the version standing at its
	// cursor, read by the round-trip class below rather than by the flag on a tree.
	fromMarkdown bool
	flagged      bool
	// unmarkedChange says the render of the state's own parse changes bytes of M, the stored
	// markdown it was read from, in no block the writer rule marks: a block that did not read
	// back can lose its writer's mark in that parse - a code span or an inline html value
	// holding a line `~~~` parses as a fence - so the state is not flagged for the low share
	// and flagged for the high one (Verification document v37's `c-edit-cost`).
	unmarkedChange bool
	// htmlBlockStart is the kind of block of HTML outliving a blank line the flagged state's
	// inline html values open, and 0 where none does or the state is not flagged
	// (agentEditHTMLBlockStart).
	htmlBlockStart int
	// folded says a reading of the state proved its labels hold two spellings the parser reads
	// as one, which is R1's first case and marks no block.
	folded bool
	// undecided says no reading of the state proves its labels unfolded, and foldReason is the
	// first reason it does not.
	undecided  bool
	foldReason agentEditFoldReason
	// otherRenderer says the state is the markdown of a version another renderer version
	// stored, or one no renderer stamped (docs.StoredTree.OtherRenderer), whose spelling of a
	// marked node can differ from this build's with no misread behind it.
	otherRenderer bool
}

// agentEditNarrowedFlag classes one stored state at the narrowed flag. A state the fold read as
// a tree is classed by pmdoc.NarrowedVerbatimBlocks of that tree: the writer rule's mark, and
// no read-back at the block's place. A state read only as its stored version's markdown M is
// classed by the round-trip class (pmdoc.NarrowedMarkdownBlocks): M is the rendering of that
// version's tree, and where the tree read back, rendering M's parse gives M again, so a block
// the writer rule marks whose bytes that rendering changes flags the state. A tree the render
// refuses, markdown the parse refuses and a state nothing read are uncertain.
//
// The folded answer stands on the same states, and under the same uncertainty, as that flag
// (the architect's decision dispatch://INFRA-7453/comment/e850bf81-3860-41de-9bcd-ba734bffb207):
//
//   - a state the fold read as a tree is folded where the labels its blocks' own parses define
//     hold two spellings the parser reads as one, which is what NarrowedVerbatimBlocks answers
//     of that tree;
//   - a state read only as M whose own parse renders M again reads back, so that parse is the
//     tree M was written from, and the same reading answers it: the per-block source labels of
//     the render of M's parse are that tree's own. M's own parse answers the labels it spells
//     beside them, and a fold either shows is the state's;
//   - a state whose parse renders anything else does not read back, so its parse is not the
//     tree M was written from and nothing read of it proves its labels unfolded; neither does a
//     state a reading refused, nor one nothing stands at.
func agentEditNarrowedFlag(state docs.StoredTree) agentEditNarrowedState {
	if state.FromMarkdown {
		blocks, folded, err := pmdoc.NarrowedMarkdownBlocks(state.Markdown)
		narrowed := agentEditNarrowedState{
			known: err == nil, fromMarkdown: true, flagged: err == nil && len(blocks) > 0,
			folded: folded, otherRenderer: state.OtherRenderer,
		}
		switch {
		case !narrowed.known || state.Tree == nil:
			narrowed.undecided, narrowed.foldReason = true, agentEditFoldRefused
		case narrowed.flagged:
			narrowed.undecided, narrowed.foldReason = true, agentEditFoldMarkdownChanged
			narrowed.htmlBlockStart = agentEditHTMLBlockStart(state.Tree)
		default:
			narrowed.readBack(state)
		}
		return narrowed
	}
	switch {
	case state.Refused != "":
		return agentEditNarrowedState{undecided: true, foldReason: agentEditFoldRefused}
	case state.Tree == nil:
		return agentEditNarrowedState{undecided: true, foldReason: agentEditFoldNoState}
	}
	blocks, folded, err := pmdoc.NarrowedVerbatimBlocks(state.Tree)
	if err != nil {
		return agentEditNarrowedState{undecided: true, foldReason: agentEditFoldRefused}
	}
	narrowed := agentEditNarrowedState{known: true, flagged: len(blocks) > 0, folded: folded}
	if narrowed.flagged {
		narrowed.htmlBlockStart = agentEditHTMLBlockStart(state.Tree)
	}
	return narrowed
}

// The kinds of block of HTML that outlive a blank line, as CommonMark numbers them and
// pmdoc.HTMLBlockStartOutlivingABlankLine answers them: an open `<pre>`, `<script>`, `<style>`
// or `<textarea>` tag is 1, `<!--` 2, `<?` 3, `<!` and an ASCII letter 4 and `<![CDATA[` 5. A
// block holding one reads back alone and can still swallow the block after it, which the gap in
// the narrowed seventh case names
// (dispatch://INFRA-7453/comment/3c870971-f4b0-4d4f-8cba-87ddd1dc6c9b): the count `c-edit-cost`
// asks for is the states holding one of kinds 1, 2, 3 and 5, and kind 4, a declaration, stands
// beside that sum and not in it.
//
// The count is of the starts a state holds, not of the blocks it leaves open: a value that
// closes its own block, `<pre>x</pre>`, holds a start of kind 1 as one that leaves it open
// does, and counts.
var agentEditHTMLStartKinds = [...]int{1, 2, 3, 5}

const (
	// agentEditHTMLDeclarationKind is kind 4, which the sum leaves out.
	agentEditHTMLDeclarationKind = 4
	// agentEditHTMLStartKindCount is one past the highest kind, the width of a count by kind.
	agentEditHTMLStartKindCount = 6
)

// agentEditHTMLBlockStart is the kind of block of HTML outliving a blank line that tree's inline
// html values hold a start of, and 0 where they hold none: the lowest of kinds 1, 2, 3 and 5 any
// value of it holds, and kind 4 only where no value holds one of those, so one state counts once
// and the counts of those four kinds sum to the states `c-edit-cost` names. A value holds such a
// start where one opens at the start of one of its lines, which is where the renderer writes an
// inline html node whose block the layout flags (pmdoc.HTMLBlockStartOutlivingABlankLine).
func agentEditHTMLBlockStart(tree *pmdoc.Node) int {
	start, declaration := 0, false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "html" {
			return true
		}
		value, _ := node.Attrs["value"].(string)
		switch kind := pmdoc.HTMLBlockStartOutlivingABlankLine(value); {
		case kind == agentEditHTMLDeclarationKind:
			declaration = true
		case kind > 0 && (start == 0 || kind < start):
			start = kind
		}
		return true
	})
	if start == 0 && declaration {
		return agentEditHTMLDeclarationKind
	}
	return start
}

// readBack takes what the render of a markdown-only state's own parse says of it, where the
// round-trip class marks no block of it: the state reads back where that render gives M, the
// stored markdown it was read from, and then the labels of that render's blocks are the labels
// of the tree M was written from (NarrowedVerbatimBlocks of the parse). A render that gives
// anything else changed a block the writer rule does not mark, which v37's `c-edit-cost` counts
// as not flagged for the low share and flagged for the high one, and which proves no label; a
// render refused classes the state not at all.
func (narrowed *agentEditNarrowedState) readBack(state docs.StoredTree) {
	rendering, _, _, err := pmdoc.RenderWithLayout(state.Tree)
	switch {
	case err != nil:
		narrowed.known = false
		narrowed.undecided, narrowed.foldReason = true, agentEditFoldRefused
	case !pmdoc.SameRendering(rendering, state.Markdown):
		narrowed.unmarkedChange = true
		narrowed.undecided, narrowed.foldReason = true, agentEditFoldMarkdownChanged
	default:
		if _, folded, err := pmdoc.NarrowedVerbatimBlocks(state.Tree); err == nil {
			narrowed.folded = narrowed.folded || folded
		} else {
			narrowed.undecided, narrowed.foldReason = true, agentEditFoldRefused
		}
	}
}

// agentEditNarrowedClassOf is the class of the stored version markdown at one cursor at the
// narrowed flag, which is one column of the narrowed table: the round-trip class of that
// markdown, the markdown the parse refuses, or no state where no version stands at the cursor.
func agentEditNarrowedClassOf(state docs.StoredTree) agentEditClass {
	if !state.FromMarkdown {
		return agentEditNoStateRead
	}
	switch blocks, _, err := pmdoc.NarrowedMarkdownBlocks(state.Markdown); {
	case err != nil:
		return agentEditStateRefused
	case len(blocks) > 0:
		return agentEditFlagged
	}
	return agentEditNotFlagged
}

// agentEditStates is one request's stored states by how each was read and what the layout's
// flag made of it: the states the fold read, the states read only as the markdown of the
// version standing at their cursor, and the states nothing could read.
type agentEditStates struct {
	folded, foldedFlagged     int
	markdown, markdownFlagged int
	unread                    int
}

// read takes the states the request could have read, with the causes of every flagged one. Its
// class follows once the run's table is complete (settle).
func (r *agentEditRequest) read(cursors []int64, states map[int64]agentEditState) {
	if len(cursors) == 0 {
		r.reasons[agentEditNoState] = true
		return
	}
	for _, cursor := range cursors {
		state := states[cursor]
		switch {
		case !state.known:
			r.states.unread++
			continue
		case state.fromMarkdown:
			r.states.markdown++
			if state.flagged {
				r.states.markdownFlagged++
			}
		default:
			r.states.folded++
			if state.flagged {
				r.states.foldedFlagged++
			}
		}
		if !state.flagged {
			continue
		}
		for _, cause := range state.causes {
			if !slices.Contains(r.causes, cause) {
				r.causes = append(r.causes, cause)
			}
		}
	}
}

// settle classifies the request by the states it could have read, once the run's table says
// whether a markdown parse that is not flagged stands for the state it was read from
// (markdownStands, the rule in classify): flagged where every state is flagged, not flagged
// where every state is classified and unflagged, and uncertain in every other case.
func (r *agentEditRequest) settle(markdownStands bool) {
	flagged := r.states.foldedFlagged + r.states.markdownFlagged
	unflagged := r.states.folded - r.states.foldedFlagged
	unknown := r.states.unread
	if markdownStands {
		unflagged += r.states.markdown - r.states.markdownFlagged
	} else {
		unknown += r.states.markdown - r.states.markdownFlagged
	}
	if unknown > 0 {
		r.reasons[agentEditUnknownState] = true
	}
	if flagged > 0 && unflagged > 0 {
		r.reasons[agentEditStatesDiffer] = true
	}
	r.flagged = !r.uncertain() && flagged > 0
}

// unknownToTheFold reports whether the states the fold read leave the request's class unknown:
// it holds a state the fold did not read, and the states it did read do not differ. The
// diagnostic's three groups are over these requests, whatever the rule then settles them to, so
// one run's lines count the population the run before it counted.
func (r *agentEditRequest) unknownToTheFold() bool {
	return r.states.markdown+r.states.unread > 0 &&
		!(r.states.foldedFlagged > 0 && r.states.folded > r.states.foldedFlagged)
}

// exactToTheFold reports whether the fold read every state the request could have read and they
// agree, which is the exact class the table stands on - and which the rule reads that table
// for. A line its own fields leave uncertain stands outside the table, as it stands outside
// every class.
func (r *agentEditRequest) exactToTheFold() bool {
	if r.states.markdown+r.states.unread > 0 || r.states.folded == 0 {
		return false
	}
	if r.states.foldedFlagged > 0 && r.states.folded > r.states.foldedFlagged {
		return false
	}
	return !r.reasons[agentEditCallerKind] && !r.reasons[agentEditNon200] && !r.reasons[agentEditReference]
}

// The reading at the narrowed flag of R1's seventh case, which stands beside the reading above
// and changes no class, share or verdict of it (dispatch://INFRA-7453's plan, section 19). The
// narrowing marks a block the writer rule marks only where that block's rendering, read at its
// place, is refused or does not read back as the block as written, and the measurement posts
// the share of the window's agent edits it would hold before R1's narrowed words go up.
//
// Every rule above holds here, over the narrowed classes: a request is flagged where every
// state it could have read is flagged, not flagged where every state is classed and unflagged,
// and uncertain otherwise; and a markdown class of not flagged counts as flagged for the high
// share where the run's own narrowed table holds a state its exact narrowed class flags that
// the same cursor's markdown does not.

// agentEditNarrowed is one request's reading at the narrowed flag: the states it could have
// read, the reasons its class is unknown, its class, and where it stands in the folded-label
// bracket, which counts R1's first case - two labels the parser reads as one - outside the
// seventh case's share.
type agentEditNarrowed struct {
	states  agentEditNarrowedStates
	reasons [agentEditReasons]bool
	flagged bool
	// folded says a state of the request is proven to hold two labels the parser reads as one,
	// which the bracket's low share counts.
	folded bool
	// undecided says no reading of the request can prove its labels unfolded, which the
	// bracket's high share adds, and reason is the first reason it cannot.
	undecided bool
	reason    agentEditFoldReason
}

// agentEditNarrowedStates is one request's stored states at the narrowed flag, as
// agentEditStates counts them: the states the fold read as trees, the states read only as the
// markdown of the version standing at their cursor, and the states nothing could class.
// markdownUnmarked are the markdown states of the third class v37 names, whose re-rendered
// parse changes a block the writer rule does not mark: they stand in markdown and in no class
// of it, since they are not flagged for the low share and flagged for the high one.
type agentEditNarrowedStates struct {
	exact, exactFlagged       int
	markdown, markdownFlagged int
	markdownUnmarked          int
	unread                    int
}

// The reasons the folded-label bracket cannot decide a request, in the order the output names
// them: a request undecided for more than one counts under the first of them.
type agentEditFoldReason int

const (
	// agentEditFoldMarkdownChanged: a state read only as its stored version's markdown M that
	// the render of its own parse does not give M back, whether the block it changes is one
	// the writer rule marks or not. Such a markdown does not read back, so its parse is not
	// the tree M was written from, and the labels that parse spells prove nothing of that
	// tree's.
	agentEditFoldMarkdownChanged agentEditFoldReason = iota
	// agentEditFoldNoState: a cursor no stored markdown and no fold answers, and a request the
	// store holds no state of at all, neither of which answers a label.
	agentEditFoldNoState
	// agentEditFoldRefused: a state a reading refused, which is every other state the narrowed
	// share leaves uncertain: markdown the parse refuses, an update no fold applies, and a tree
	// or a parse the render refuses.
	agentEditFoldRefused
	agentEditFoldReasons
)

// agentEditFoldReasonNames name the reasons on the bracket's `undecided` line, in their order.
// `markdown_changed` stood as `markdown_only` and `refused` as `compacted` while a markdown
// state showing no folded pair, and every request on a compacted document, were undecided on
// their own: neither reason exists under the refinement of the fold's own count (the
// architect's decision dispatch://INFRA-7453/comment/e850bf81-3860-41de-9bcd-ba734bffb207).
var agentEditFoldReasonNames = [agentEditFoldReasons]string{"markdown_changed", "no_state", "refused"}

// readNarrowed takes the states the request could have read at the narrowed flag, with the
// folded answer of each and the reason of every state that leaves the bracket unable to decide
// it. Its class follows once the run's narrowed table is complete (settleNarrowed).
func (r *agentEditRequest) readNarrowed(cursors []int64, states map[int64]agentEditNarrowedState) {
	var undecided [agentEditFoldReasons]bool
	if len(cursors) == 0 {
		r.narrowed.reasons[agentEditNoState] = true
		// A request the store holds no state of holds no label a reading could answer, as a
		// cursor nothing stands at holds none.
		undecided[agentEditFoldNoState] = true
	}
	for _, cursor := range cursors {
		state := states[cursor]
		switch {
		case !state.known:
			r.narrowed.states.unread++
		case state.fromMarkdown:
			r.narrowed.states.markdown++
			switch {
			case state.flagged:
				r.narrowed.states.markdownFlagged++
			case state.unmarkedChange:
				r.narrowed.states.markdownUnmarked++
			}
		default:
			r.narrowed.states.exact++
			if state.flagged {
				r.narrowed.states.exactFlagged++
			}
		}
		r.narrowed.folded = r.narrowed.folded || state.folded
		if state.undecided {
			undecided[state.foldReason] = true
		}
	}
	if at := slices.Index(undecided[:], true); at >= 0 {
		r.narrowed.undecided, r.narrowed.reason = true, agentEditFoldReason(at)
	}
}

// settleNarrowed classifies the request at the narrowed flag, as settle classifies it at the
// writer rule's: markdownStands is the run's own narrowed table's answer, taken in classify.
func (r *agentEditRequest) settleNarrowed(markdownStands bool) {
	flagged := r.narrowed.states.exactFlagged + r.narrowed.states.markdownFlagged
	unflagged := r.narrowed.states.exact - r.narrowed.states.exactFlagged
	// A markdown state whose re-rendered parse changes a block the writer rule does not mark
	// is flagged for the high share alone, whatever the run's table says of the markdown that
	// reads back (v37's `c-edit-cost`).
	unknown := r.narrowed.states.unread + r.narrowed.states.markdownUnmarked
	stood := r.narrowed.states.markdown - r.narrowed.states.markdownFlagged - r.narrowed.states.markdownUnmarked
	if markdownStands {
		unflagged += stood
	} else {
		unknown += stood
	}
	if unknown > 0 {
		r.narrowed.reasons[agentEditUnknownState] = true
	}
	if flagged > 0 && unflagged > 0 {
		r.narrowed.reasons[agentEditStatesDiffer] = true
	}
	r.narrowed.flagged = !r.narrowedUncertain() && flagged > 0
}

// narrowedUncertain reports whether anything left the request's narrowed class unknown.
func (r *agentEditRequest) narrowedUncertain() bool {
	return slices.Contains(r.narrowed.reasons[:], true)
}

// narrowedReason is the first reason the request's narrowed class is unknown.
func (r *agentEditRequest) narrowedReason() agentEditReason {
	return agentEditReason(slices.Index(r.narrowed.reasons[:], true))
}

// narrowedExactToTheFold reports whether the fold read every state the request could have read
// and the narrowed flag makes one class of them, which is the exact class the narrowed table
// stands on, as exactToTheFold is the one the table above stands on.
func (r *agentEditRequest) narrowedExactToTheFold() bool {
	if r.narrowed.states.markdown+r.narrowed.states.unread > 0 || r.narrowed.states.exact == 0 {
		return false
	}
	if r.narrowed.states.exactFlagged > 0 && r.narrowed.states.exact > r.narrowed.states.exactFlagged {
		return false
	}
	return !r.reasons[agentEditCallerKind] && !r.reasons[agentEditNon200] && !r.reasons[agentEditReference]
}

// agentEditVersion is one version of a document as the measurement reads it: when its transaction
// started, and the stored update it records.
type agentEditVersion struct {
	cursor    int64
	createdAt time.Time
}

// agentEditUpdate is one stored update: its version, the cursor a state stands at, and when the
// flush stored it.
type agentEditUpdate struct {
	version   int64
	createdAt time.Time
}

// agentEditHistory is what one document's rows say of the states a request could have read: the
// versions' times and cursors, the stored updates' times, and the base, the oldest update
// retained, below which a compaction has folded the history away.
type agentEditHistory struct {
	base     int64
	versions []agentEditVersion
	updates  []agentEditUpdate
}

// readAgentEditHistory reads one document's versions and stored updates, their times and their
// cursors alone: no markdown and no update leaves the database here, and each statement reads one
// document's rows.
func readAgentEditHistory(ctx context.Context, db agentEditDB, document string) (agentEditHistory, error) {
	var history agentEditHistory
	versions, err := db.Query(ctx, `
		select doc_update_version, created_at from artifact_versions where artifact_id = $1 order by number
	`, document)
	if err != nil {
		return history, fmt.Errorf("read a document's versions: %w", err)
	}
	for versions.Next() {
		var version agentEditVersion
		if err := versions.Scan(&version.cursor, &version.createdAt); err != nil {
			versions.Close()
			return history, fmt.Errorf("scan a document's version: %w", err)
		}
		history.versions = append(history.versions, version)
	}
	versions.Close()
	if err := versions.Err(); err != nil {
		return history, fmt.Errorf("read a document's versions: %w", err)
	}
	updates, err := db.Query(ctx, `
		select version, created_at from doc_updates where artifact_id = $1 order by version
	`, document)
	if err != nil {
		return history, fmt.Errorf("read a document's stored updates: %w", err)
	}
	defer updates.Close()
	for updates.Next() {
		var update agentEditUpdate
		if err := updates.Scan(&update.version, &update.createdAt); err != nil {
			return history, fmt.Errorf("scan a document's stored update: %w", err)
		}
		history.updates = append(history.updates, update)
	}
	if err := updates.Err(); err != nil {
		return history, fmt.Errorf("read a document's stored updates: %w", err)
	}
	if len(history.updates) > 0 {
		history.base = history.updates[0].version
	}
	return history, nil
}

// cursors are the stored states the request could have read: the before boundary, the last
// version dated at or before the span's start less agentEditVersionBound, or the document's first
// stored update where there is none; every stored update between that cursor and the after
// boundary, the newest update stored at or before the span's end plus agentEditStoreBound; and
// every version recorded between the two, whose own cursor a compaction can have folded past.
func (h agentEditHistory) cursors(request agentEditRequest) []int64 {
	before := h.base
	var dated time.Time
	for _, version := range h.versions {
		if version.cursor == 0 || version.createdAt.After(request.start.Add(-agentEditVersionBound)) {
			continue
		}
		if dated.IsZero() || !version.createdAt.Before(dated) {
			before, dated = version.cursor, version.createdAt
		}
	}
	if before == 0 {
		return nil
	}
	var after int64
	for _, update := range h.updates {
		if !update.createdAt.After(request.end.Add(agentEditStoreBound)) {
			after = update.version
		}
	}
	cursors := []int64{before}
	for _, update := range h.updates {
		if update.version > before && update.version <= after {
			cursors = append(cursors, update.version)
		}
	}
	for _, version := range h.versions {
		if version.cursor > before && version.cursor <= after && !slices.Contains(cursors, version.cursor) {
			cursors = append(cursors, version.cursor)
		}
	}
	return cursors
}

// boundaries are the cursors of the two states the diagnostic reads of one request: the before
// state, its before boundary, which is the first cursor this history gave it (cursors); and the
// after state, the newest version cursor among its cursors - the version that request most
// plausibly wrote - or its newest cursor where none of its cursors is a version's standing
// above the before boundary. cursors is one request's own, which holds at least one: a request
// with no state at all is counted under no_state and read no further.
func (h agentEditHistory) boundaries(cursors []int64) (before, after int64) {
	before = cursors[0]
	for _, version := range h.versions {
		if version.cursor > max(before, after) && slices.Contains(cursors, version.cursor) {
			after = version.cursor
		}
	}
	if after == 0 {
		for _, cursor := range cursors {
			after = max(after, cursor)
		}
	}
	return before, after
}

// versionAbove reports whether the document holds a version standing above cursor, which is a
// version written after the one a request at that cursor most plausibly wrote: without one, the
// document's current tree is the state that edit left, apart from the margins the measurement
// cannot see (agentEditResidue).
func (h agentEditHistory) versionAbove(cursor int64) bool {
	return slices.ContainsFunc(h.versions, func(version agentEditVersion) bool { return version.cursor > cursor })
}

// report prints what the run measured, one line per fact, and answers the verdict's exit status.
// No line holds a document's text, a path, an id or a caller.
func (m *agentEditMeasurement) report(out io.Writer) int {
	fmt.Fprintf(out, "%s: window from=%s to=%s hours=%d\n", agentEditShareLabel,
		m.window.from.Format(time.RFC3339), m.window.to.Format(time.RFC3339), m.window.hours)
	fmt.Fprintf(out, "%s: lines read=%d requests=%d other=%d\n", agentEditShareLabel, m.linesRead, m.requestLines, m.otherLines)
	fmt.Fprintf(out, "%s: request lines edits=%d other=%d\n", agentEditShareLabel, m.editLines, m.otherRequestLines)
	fmt.Fprintf(out, "%s: edit lines in_window=%d outside_window=%d other_routes=%d\n", agentEditShareLabel,
		m.inWindow, m.outsideWindow, m.otherRoutes)
	for _, route := range agentEditRoutes {
		if lines := m.routeLines[route]; lines > 0 {
			fmt.Fprintf(out, "%s: route %s lines=%d\n", agentEditShareLabel, route, lines)
		}
	}
	for _, status := range slices.Sorted(maps.Keys(m.statusLines)) {
		fmt.Fprintf(out, "%s: status %d lines=%d\n", agentEditShareLabel, status, m.statusLines[status])
	}

	var flagged, notFlagged, uncertain int
	var reasons [agentEditReasons]int
	causes := map[string]int{}
	var causeOrder []string
	documents, flaggedDocuments, uncertainDocuments := map[string]bool{}, map[string]bool{}, map[string]bool{}
	references := 0
	for at := range m.requests {
		request := &m.requests[at]
		switch {
		case request.uncertain():
			uncertain++
			reasons[request.reason()]++
		case request.flagged:
			flagged++
		default:
			notFlagged++
		}
		if request.flagged {
			for _, cause := range request.causes {
				if causes[cause] == 0 {
					causeOrder = append(causeOrder, cause)
				}
				causes[cause]++
			}
		}
		if request.document == "" {
			references++
			continue
		}
		documents[request.document] = true
		switch {
		case request.flagged:
			flaggedDocuments[request.document] = true
			uncertainDocuments[request.document] = true
		case request.uncertain():
			uncertainDocuments[request.document] = true
		}
	}
	agentEdits := flagged + notFlagged + uncertain
	low, high := agentEditShareOf(flagged, agentEdits), agentEditShareOf(flagged+uncertain, agentEdits)

	fmt.Fprintf(out, "%s: agent edits=%d flagged=%d not_flagged=%d uncertain=%d\n", agentEditShareLabel,
		agentEdits, flagged, notFlagged, uncertain)
	counted := make([]string, 0, agentEditReasons)
	for reason, name := range agentEditReasonNames {
		counted = append(counted, fmt.Sprintf("%s=%d", name, reasons[reason]))
	}
	fmt.Fprintf(out, "%s: uncertain %s\n", agentEditShareLabel, strings.Join(counted, " "))
	fmt.Fprintf(out, "%s: share low=%.2f high=%.2f\n", agentEditShareLabel, low, high)
	for _, cause := range causeOrder {
		fmt.Fprintf(out, "%s: cause %q flagged=%d\n", agentEditShareLabel, cause, causes[cause])
	}
	fmt.Fprintf(out, "%s: documents edited low=%d high=%d\n", agentEditShareLabel, len(documents), len(documents)+references)
	fmt.Fprintf(out, "%s: flagged documents low=%d high=%d\n", agentEditShareLabel,
		len(flaggedDocuments), len(uncertainDocuments)+references)
	// The share by the documents' current stored trees, counted per agent edit: each request
	// by the class of its own document's tree today, which the fold of the stored history
	// reads exactly (Verification document v37's `c-edit-cost`). A request whose path names
	// no document stands in no class and in the share's whole, as it does in every share
	// above.
	currentEdits := m.currentTreeEdits[agentEditFlagged]
	currentShare := agentEditShareOf(currentEdits, agentEdits)
	fmt.Fprintf(out, "%s: current trees documents=%d flagged=%d not_flagged=%d no_state=%d refused=%d flagged_edits=%d share=%.2f\n",
		agentEditShareLabel, agentEditClassTotal(m.currentTrees), m.currentTrees[agentEditFlagged],
		m.currentTrees[agentEditNotFlagged], m.currentTrees[agentEditNoStateRead],
		m.currentTrees[agentEditStateRefused], currentEdits, currentShare)
	fmt.Fprintf(out, "%s: longest edit line elapsed_ms=%d\n", agentEditShareLabel, m.longestEdit.Milliseconds())

	verdict, code := "pass", 0
	switch {
	case m.pastTheBound:
		verdict, code = "inconclusive", 3
	case low > agentEditShareBound || currentShare > agentEditShareBound:
		verdict, code = "fail", 1
	case high > agentEditShareBound:
		verdict, code = "inconclusive", 3
	}
	fmt.Fprintf(out, "%s: verdict %s\n", agentEditShareLabel, verdict)
	for _, residue := range agentEditResidue {
		fmt.Fprintf(out, "%s: residue %s\n", agentEditShareLabel, residue)
	}
	fmt.Fprintf(out, "%s: residue settlement duration: %s\n", agentEditShareLabel, agentEditSettlementDuration)
	m.reportNarrowed(out, agentEdits)
	m.diagnostic.report(out)
	return code
}

// agentEditFoldedBound is the share of the window's agent edits the folded-label bracket passes
// silently at or below: above it, the counts go to the architect before R1's narrowed words go
// up, since R1's Design rests each of its earlier exceptions on its being rare.
const agentEditFoldedBound = 0.01

// reportNarrowed prints what the run made of the same agent edits at the narrowed flag of R1's
// seventh case, which changes no line above it and no verdict (dispatch://INFRA-7453's plan,
// section 19): the edits and shares the narrowed flag gives, the states behind them, the
// two-by-two of the stored markdown's class against the exact narrowed class with the
// dangerous cell apart, the share by the documents' current stored trees, and, apart, the
// folded-label bracket, which counts R1's first case - two labels the parser reads as one -
// outside the seventh case's share. agentEdits is the window's agent edits, the whole every
// share here is of. It holds counts alone, as every line before it does.
//
// The bracket's low share is the requests a reading proved folded and its high share adds
// every request no reading can decide, counted by its reason (agentEditFoldReasonNames); its
// own `current trees` line is the same fold over each edited document's current stored tree,
// which the fold of the stored history reads exactly, as the narrowed share posts its own
// (the architect's decision dispatch://INFRA-7453/comment/e850bf81-3860-41de-9bcd-ba734bffb207).
func (m *agentEditMeasurement) reportNarrowed(out io.Writer, agentEdits int) {
	var flagged, notFlagged, uncertain int
	var reasons [agentEditReasons]int
	var foldedRequests, undecidedRequests int
	var foldReasons [agentEditFoldReasons]int
	var references int
	foldedDocuments, bracketDocuments := map[string]bool{}, map[string]bool{}
	flaggedDocuments, uncertainDocuments := map[string]bool{}, map[string]bool{}
	for at := range m.requests {
		request := &m.requests[at]
		switch {
		case request.narrowedUncertain():
			uncertain++
			reasons[request.narrowedReason()]++
		case request.narrowed.flagged:
			flagged++
		default:
			notFlagged++
		}
		// The folded labels alone count in no share of the seventh case, and a request whose
		// states hold both a marked block and two labels read as one counts in both, each
		// independently.
		if request.narrowed.folded {
			foldedRequests++
		}
		if request.narrowed.folded || request.narrowed.undecided {
			undecidedRequests++
			if !request.narrowed.folded {
				foldReasons[request.narrowed.reason]++
			}
		}
		if request.document == "" {
			references++
			continue
		}
		switch {
		case request.narrowed.flagged:
			flaggedDocuments[request.document] = true
			uncertainDocuments[request.document] = true
		case request.narrowedUncertain():
			uncertainDocuments[request.document] = true
		}
		if request.narrowed.folded {
			foldedDocuments[request.document] = true
		}
		if request.narrowed.folded || request.narrowed.undecided {
			bracketDocuments[request.document] = true
		}
	}
	low, high := agentEditShareOf(flagged, agentEdits), agentEditShareOf(flagged+uncertain, agentEdits)
	fmt.Fprintf(out, "%s: narrowed agent edits=%d flagged=%d not_flagged=%d uncertain=%d\n", agentEditShareLabel,
		flagged+notFlagged+uncertain, flagged, notFlagged, uncertain)
	counted := make([]string, 0, agentEditReasons)
	for reason, name := range agentEditReasonNames {
		counted = append(counted, fmt.Sprintf("%s=%d", name, reasons[reason]))
	}
	fmt.Fprintf(out, "%s: narrowed uncertain %s\n", agentEditShareLabel, strings.Join(counted, " "))
	fmt.Fprintf(out, "%s: narrowed share low=%.2f high=%.2f\n", agentEditShareLabel, low, high)
	fmt.Fprintf(out, "%s: narrowed flagged documents low=%d high=%d\n", agentEditShareLabel,
		len(flaggedDocuments), len(uncertainDocuments)+references)
	fmt.Fprintf(out, "%s: narrowed states exact=%d exact_flagged=%d markdown=%d markdown_flagged=%d unread=%d\n",
		agentEditShareLabel, m.narrowed.exactStates, m.narrowed.exactFlagged,
		m.narrowed.markdownStates, m.narrowed.markdownFlagged, m.narrowed.unreadStates)
	fmt.Fprintf(out, "%s: narrowed states other_renderer flagged=%d\n", agentEditShareLabel, m.narrowed.otherRendererFlagged)
	fmt.Fprintf(out, "%s: narrowed states markdown unmarked_change=%d\n", agentEditShareLabel, m.narrowed.markdownUnmarked)
	starts := make([]string, 0, len(agentEditHTMLStartKinds))
	outliving := 0
	for _, kind := range agentEditHTMLStartKinds {
		starts = append(starts, fmt.Sprintf("kind_%d=%d", kind, m.narrowed.htmlBlockStarts[kind]))
		outliving += m.narrowed.htmlBlockStarts[kind]
	}
	fmt.Fprintf(out, "%s: narrowed states flagged inline_html block_start %s sum=%d kind_%d=%d\n",
		agentEditShareLabel, strings.Join(starts, " "), outliving,
		agentEditHTMLDeclarationKind, m.narrowed.htmlBlockStarts[agentEditHTMLDeclarationKind])
	fmt.Fprintf(out, "%s: narrowed exact_class flagged_markdown_flagged=%d flagged_markdown_not_flagged=%d not_flagged_markdown_flagged=%d not_flagged_markdown_not_flagged=%d\n",
		agentEditShareLabel, m.narrowed.exact[0][0], m.narrowed.exact[0][1], m.narrowed.exact[1][0], m.narrowed.exact[1][1])
	fmt.Fprintf(out, "%s: narrowed exact_class no_markdown=%d refused=%d dangerous=%d\n", agentEditShareLabel,
		m.narrowed.exactNoMarkdown, m.narrowed.exactRefused, m.narrowed.exact[agentEditTableAt(true)][agentEditTableAt(false)])
	fmt.Fprintf(out, "%s: narrowed current trees documents=%d flagged=%d not_flagged=%d no_state=%d refused=%d flagged_edits=%d share=%.2f\n",
		agentEditShareLabel, m.narrowed.documents(), m.narrowed.current[agentEditFlagged],
		m.narrowed.current[agentEditNotFlagged], m.narrowed.current[agentEditNoStateRead],
		m.narrowed.current[agentEditStateRefused], m.narrowed.currentEdits[agentEditFlagged],
		agentEditShareOf(m.narrowed.currentEdits[agentEditFlagged], agentEdits))

	foldedLow, foldedHigh := agentEditShareOf(foldedRequests, agentEdits), agentEditShareOf(undecidedRequests, agentEdits)
	fmt.Fprintf(out, "%s: folded labels requests low=%d high=%d share low=%.2f high=%.2f\n", agentEditShareLabel,
		foldedRequests, undecidedRequests, foldedLow, foldedHigh)
	fmt.Fprintf(out, "%s: folded labels documents low=%d high=%d\n", agentEditShareLabel,
		len(foldedDocuments), len(bracketDocuments)+references)
	undecided := make([]string, 0, agentEditFoldReasons)
	for reason, name := range agentEditFoldReasonNames {
		undecided = append(undecided, fmt.Sprintf("%s=%d", name, foldReasons[reason]))
	}
	fmt.Fprintf(out, "%s: folded labels undecided %s\n", agentEditShareLabel, strings.Join(undecided, " "))
	fmt.Fprintf(out, "%s: folded labels current trees documents=%d folded=%d unfolded=%d no_state=%d refused=%d folded_edits=%d share=%.2f\n",
		agentEditShareLabel, m.narrowed.documents(), m.narrowed.currentFolded, m.narrowed.currentUnfolded,
		m.narrowed.current[agentEditNoStateRead], m.narrowed.current[agentEditStateRefused],
		m.narrowed.currentFoldedEdits, agentEditShareOf(m.narrowed.currentFoldedEdits, agentEdits))
	if foldedHigh > agentEditFoldedBound {
		fmt.Fprintf(out, "%s: folded labels above the bound high=%.2f: the counts go to the architect before R1's narrowed words go up\n",
			agentEditShareLabel, foldedHigh)
	}
}

// agentEditDiagnostic is what a run's diagnostic counted, which the architect's decisions on the
// first measurement's `inconclusive` verdict ask of it
// (dispatch://INFRA-7453/comment/018bb0cd-0044-4da7-a9cf-ca9ae2cdb7f1,
// dispatch://INFRA-7453/comment/da07355f-7dfb-4fb9-9519-b82106c91f72 and
// dispatch://INFRA-7453/comment/32bbf57d-18d5-4d2f-9355-078d1eb7b1b3): what the stored version
// markdown and the document's current state say of the states the fold cannot read, how far
// that markdown agrees with the states the fold does read - the table the rule of
// `c-edit-cost` reads (marksMarkdownUnsure) - and which writers of R1's seventh case flag the
// states the run flagged.
type agentEditDiagnostic struct {
	// requests is how many requests the fold alone leaves unknown (unknownToTheFold) the
	// diagnostic read, the whole the three groups' shares are of. The rule classifies most of
	// them, and the groups count them whatever it settles them to, so one run's lines count
	// the population the run before it counted.
	requests int
	// before, after and current are the classes of those requests' states, one count per
	// request in each: the parse of the stored version markdown at the request's before
	// boundary and at its after state (agentEditHistory.boundaries), and the fold of the
	// document's whole stored history (docs.CurrentStoredTree).
	before, after, current [agentEditClasses]int
	// noLaterVersion is how many of those requests stand under a document holding no version
	// above their after state's cursor.
	noLaterVersion int
	// exact is the 2x2 of a state's exact class, the flag of the tree the fold read, against
	// the class of the parse of the stored version markdown at the same cursor, over the before
	// and after states of every request whose class is exact, each state one row of the table.
	// The first index is the exact class and the second the markdown's: 0 flagged, 1 not
	// flagged (agentEditTableAt).
	exact [2][2]int
	// exactNoMarkdown and exactRefused are the states of those requests the table holds no cell
	// for: a cursor no stored version stands at, and one whose markdown the parse refused.
	exactNoMarkdown, exactRefused int
	// flaggedStates is how many stored states the run read and the layout's flag holds, each
	// document's cursor counted once, and flaggedFromMarkdown how many of them are the parse
	// of a version's stored markdown rather than a tree the fold read.
	flaggedStates, flaggedFromMarkdown int
	// writerStates and writerAlone count, by the writer's place in agentEditWriters, the
	// flagged states that writer is present in and the states it alone flags.
	writerStates, writerAlone [len(agentEditWriters)]int
	// completeInlineHTML is how many of the flagged states holding an inline html node hold
	// only values that are one complete tag or one closed comment (agentEditCompleteHTML).
	completeInlineHTML int
}

// agentEditTableAt is the row, or the column, one flag stands in: 0 flagged, 1 not flagged.
func agentEditTableAt(flagged bool) int {
	if flagged {
		return 0
	}
	return 1
}

// count takes one state of a request whose class is exact into the table: into its cell, or
// beside the table where no stored version stands at its cursor or the parse refused what one
// holds.
func (d *agentEditDiagnostic) count(flagged bool, markdown agentEditClass) {
	switch markdown {
	case agentEditNoStateRead:
		d.exactNoMarkdown++
	case agentEditStateRefused:
		d.exactRefused++
	default:
		d.exact[agentEditTableAt(flagged)][agentEditTableAt(markdown == agentEditFlagged)]++
	}
}

// marksMarkdownUnsure reports whether the table holds a state its exact class flags that the
// stored version markdown at the same cursor calls not flagged: the one cell that moves a
// markdown class of not flagged to the high share (the rule of `c-edit-cost`, Verification
// document v30). The other disagreeing cell moves nothing; the output posts all four.
func (d agentEditDiagnostic) marksMarkdownUnsure() bool {
	return d.exact[agentEditTableAt(true)][agentEditTableAt(false)] > 0
}

// takeFlagged counts one stored state the run read by the writers that flag it, where the
// layout's flag holds it: each document's cursor once, whether the fold read its tree or the
// markdown of the version standing there parsed it.
func (d *agentEditDiagnostic) takeFlagged(state agentEditState, tree *pmdoc.Node) {
	if !state.flagged {
		return
	}
	d.flaggedStates++
	if state.fromMarkdown {
		d.flaggedFromMarkdown++
	}
	for _, writer := range state.writers {
		at := slices.Index(agentEditWriters[:], writer)
		if at < 0 {
			continue
		}
		d.writerStates[at]++
		if len(state.writers) == 1 {
			d.writerAlone[at]++
		}
	}
	if slices.Contains(state.writers, agentEditInlineHTMLWriter) && agentEditCompleteHTML(tree) {
		d.completeInlineHTML++
	}
}

// agentEditCompleteHTML reports whether every inline html value the tree holds is one complete
// tag or one closed comment, by this command's own rule, which nothing else reads: a value
// opening `<!--` is complete where it ends with `-->` and holds no other `-->`, and any other
// value is complete where it opens with `<` or `</`, a letter follows that, it ends with `>`,
// and no `<` or `>` stands between them. A value the rule calls incomplete is one that can
// leave a construct open across the blocks after it; a complete one cannot.
func agentEditCompleteHTML(tree *pmdoc.Node) bool {
	complete := true
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "html" {
			value, _ := node.Attrs["value"].(string)
			complete = complete && agentEditCompleteHTMLValue(value)
		}
		return complete
	})
	return complete
}

// agentEditCompleteHTMLValue is agentEditCompleteHTML's rule over one html node's value.
func agentEditCompleteHTMLValue(value string) bool {
	if comment, opens := strings.CutPrefix(value, "<!--"); opens {
		body, closed := strings.CutSuffix(comment, "-->")
		return closed && !strings.Contains(body, "-->")
	}
	if len(value) < 3 || value[0] != '<' || value[len(value)-1] != '>' {
		return false
	}
	name := strings.TrimPrefix(value[1:len(value)-1], "/")
	if name == "" || !agentEditTagLetter(name[0]) {
		return false
	}
	return !strings.ContainsAny(name, "<>")
}

// agentEditTagLetter reports whether char opens a tag's name, which is a letter.
func agentEditTagLetter(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
}

// report prints the diagnostic under the command's own label, each line marked `diagnostic`:
// the three groups over the requests the fold alone leaves unknown, each with the shares of
// flagged and not flagged among them as the lines above write a share; the table of the exact
// class against the stored markdown's, which the rule reads; and the states the run flagged by
// the writer that flags them. It holds counts alone, as every line before it does.
func (d agentEditDiagnostic) report(out io.Writer) {
	for _, group := range []struct {
		name, missing string
		counts        [agentEditClasses]int
	}{
		{"before", "no_markdown", d.before},
		{"after", "no_markdown", d.after},
		{"current", "no_state", d.current},
	} {
		fmt.Fprintf(out, "%s: diagnostic unknown_state %s flagged=%d not_flagged=%d %s=%d refused=%d share_flagged=%.2f share_not_flagged=%.2f\n",
			agentEditShareLabel, group.name, group.counts[agentEditFlagged], group.counts[agentEditNotFlagged],
			group.missing, group.counts[agentEditNoStateRead], group.counts[agentEditStateRefused],
			agentEditShareOf(group.counts[agentEditFlagged], d.requests),
			agentEditShareOf(group.counts[agentEditNotFlagged], d.requests))
	}
	fmt.Fprintf(out, "%s: diagnostic unknown_state no_later_version requests=%d\n", agentEditShareLabel, d.noLaterVersion)
	fmt.Fprintf(out, "%s: diagnostic exact_class flagged_markdown_flagged=%d flagged_markdown_not_flagged=%d not_flagged_markdown_flagged=%d not_flagged_markdown_not_flagged=%d\n",
		agentEditShareLabel, d.exact[0][0], d.exact[0][1], d.exact[1][0], d.exact[1][1])
	fmt.Fprintf(out, "%s: diagnostic exact_class no_markdown=%d refused=%d\n",
		agentEditShareLabel, d.exactNoMarkdown, d.exactRefused)
	fmt.Fprintf(out, "%s: diagnostic flagged states=%d folded=%d markdown=%d\n", agentEditShareLabel,
		d.flaggedStates, d.flaggedStates-d.flaggedFromMarkdown, d.flaggedFromMarkdown)
	for at, writer := range agentEditWriters {
		fmt.Fprintf(out, "%s: diagnostic flagged writer %q present=%d alone=%d\n", agentEditShareLabel,
			writer, d.writerStates[at], d.writerAlone[at])
	}
	fmt.Fprintf(out, "%s: diagnostic flagged inline_html complete_values=%d\n",
		agentEditShareLabel, d.completeInlineHTML)
}

// agentEditNarrowedRun is what a run counted at the narrowed flag of R1's seventh case
// (dispatch://INFRA-7453's plan, section 19), beside every count of the lines above and
// changing none of them: the states it classed, the two-by-two of the stored markdown's class
// against the exact narrowed class, and the documents' current stored trees.
type agentEditNarrowedRun struct {
	// exactStates and exactFlagged are the stored states the fold read as trees, each
	// document's cursor once, and the ones the narrowed flag holds; markdownStates and
	// markdownFlagged the same of the states read only as a version's stored markdown;
	// markdownUnmarked those of them whose re-rendered parse changes a block the writer rule
	// does not mark, which are flagged for the high share alone (v37's `c-edit-cost`); and
	// unreadStates the states no reading classed.
	exactStates, exactFlagged       int
	markdownStates, markdownFlagged int
	markdownUnmarked                int
	unreadStates                    int
	// otherRendererFlagged is how many of the flagged markdown states another renderer
	// version stored, or none stamped: such a version can spell a marked node otherwise than
	// this build does with no misread behind it, so it counts as flagged, which can only
	// raise the high share.
	otherRendererFlagged int
	// htmlBlockStarts counts the flagged states by the kind of block of HTML outliving a
	// blank line their inline html values open, under the kind's own index: the count the gap
	// in the narrowed seventh case asks for
	// (dispatch://INFRA-7453/comment/3c870971-f4b0-4d4f-8cba-87ddd1dc6c9b). Each state counts
	// once (agentEditHTMLBlockStart), so the counts of kinds 1, 2, 3 and 5 sum to the states
	// `c-edit-cost` names and kind 4 stands beside that sum.
	htmlBlockStarts [agentEditHTMLStartKindCount]int
	// exact is the 2x2 of a state's exact narrowed class against the class of the stored
	// version markdown at the same cursor, over every state of each request the fold classes
	// exactly at the narrowed flag. The first index is the exact class and the second the
	// markdown's: 0 flagged, 1 not flagged (agentEditTableAt).
	exact [2][2]int
	// exactNoMarkdown and exactRefused are the states of those requests the table holds no
	// cell for: a cursor no stored version stands at, and one whose markdown the parse
	// refused.
	exactNoMarkdown, exactRefused int
	// current is the class of each edited document's current stored tree at the narrowed
	// flag, one count per document, and currentEdits the window's agent edits counted by the
	// class of their own document's tree, which the share by those trees is per (v37's
	// `c-edit-cost`).
	current, currentEdits [agentEditClasses]int
	// currentFolded and currentUnfolded are those documents' current stored trees whose
	// blocks' own parses do, and do not, spell two labels the parser reads as one, which is
	// the folded-label bracket's own reading of them, and currentFoldedEdits the agent edits
	// of a document whose tree is folded: a tree no reading classed stands in none of them,
	// and is counted under current's own no_state or refused.
	currentFolded, currentUnfolded, currentFoldedEdits int
}

// take counts one stored state the run read at the narrowed flag, each document's cursor once.
func (n *agentEditNarrowedRun) take(state agentEditNarrowedState) {
	switch {
	case !state.known:
		n.unreadStates++
	case state.fromMarkdown:
		n.markdownStates++
		switch {
		case state.flagged:
			n.markdownFlagged++
			if state.otherRenderer {
				n.otherRendererFlagged++
			}
		case state.unmarkedChange:
			n.markdownUnmarked++
		}
	default:
		n.exactStates++
		if state.flagged {
			n.exactFlagged++
		}
	}
	if state.htmlBlockStart > 0 {
		n.htmlBlockStarts[state.htmlBlockStart]++
	}
}

// takeCurrent counts one edited document's current stored tree at the narrowed flag, its
// labels in the folded-label bracket's own count of those trees, and the document's own agent
// edits under each: the fold of the stored history reads each tree exactly, so
// NarrowedVerbatimBlocks answers both counts at once. edits is how many of the window's agent
// edits the document took.
func (n *agentEditNarrowedRun) takeCurrent(state docs.StoredTree, edits int) {
	var class agentEditClass
	switch {
	case state.Refused != "":
		class = agentEditStateRefused
	case state.Tree == nil:
		class = agentEditNoStateRead
	default:
		blocks, folded, err := pmdoc.NarrowedVerbatimBlocks(state.Tree)
		switch {
		case err != nil:
			class = agentEditStateRefused
		case len(blocks) > 0:
			class = agentEditFlagged
		default:
			class = agentEditNotFlagged
		}
		switch {
		case err != nil:
		case folded:
			n.currentFolded, n.currentFoldedEdits = n.currentFolded+1, n.currentFoldedEdits+edits
		default:
			n.currentUnfolded++
		}
	}
	n.current[class]++
	n.currentEdits[class] += edits
}

// count takes one state of a request the fold classes exactly at the narrowed flag into the
// table, as the diagnostic's own count takes one into its table.
func (n *agentEditNarrowedRun) count(flagged bool, markdown agentEditClass) {
	switch markdown {
	case agentEditNoStateRead:
		n.exactNoMarkdown++
	case agentEditStateRefused:
		n.exactRefused++
	default:
		n.exact[agentEditTableAt(flagged)][agentEditTableAt(markdown == agentEditFlagged)]++
	}
}

// marksMarkdownUnsure reports whether the narrowed table holds a state its exact narrowed class
// flags that the stored version markdown at the same cursor calls not flagged: the dangerous
// cell, which moves a markdown class of not flagged to the high share. The other disagreeing
// cell moves nothing; the output posts all four and that cell's count apart.
func (n agentEditNarrowedRun) marksMarkdownUnsure() bool {
	return n.exact[agentEditTableAt(true)][agentEditTableAt(false)] > 0
}

// documents is how many edited documents the run read a current stored tree of.
func (n agentEditNarrowedRun) documents() int {
	return agentEditClassTotal(n.current)
}

// agentEditClassTotal is how many a count by class holds in all.
func agentEditClassTotal(counts [agentEditClasses]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

// agentEditShareOf is part over whole, and zero where nothing was counted.
func agentEditShareOf(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole)
}

// agentEditTally is `agent-edit-share --tally`: the `dispatch: agent edit` lines of the serving
// pods, of which it keeps the `path` and the `whole_causes` alone, counted as `c-production`
// counts them (dispatch://INFRA-7453, the plan's section 18). It prints the agent edits, the
// edits by path, the edits by each cause of a whole render - an edit whose line names two causes
// counted once under each - and the share with the cause the seventh case of R1 names, whose
// denominator counts each edit once. It opens no database and prints nothing else.
func agentEditTally(in io.Reader, out io.Writer) int {
	edits, verbatim := 0, 0
	paths, causes := map[string]int{}, map[string]int{}
	var pathOrder, causeOrder []string
	var held []string
	if err := agentedits.Read(in, func(line agentedits.Line) {
		if line.Message != agentedits.AgentEditMessage {
			return
		}
		edits++
		if paths[line.Path] == 0 && !slices.Contains(agentEditPathKinds, line.Path) {
			pathOrder = append(pathOrder, line.Path)
		}
		paths[line.Path]++
		held = held[:0]
		for cause := range strings.SplitSeq(line.WholeCauses, ",") {
			if cause = strings.TrimSpace(cause); cause == "" || slices.Contains(held, cause) {
				continue
			}
			held = append(held, cause)
			if causes[cause] == 0 {
				causeOrder = append(causeOrder, cause)
			}
			causes[cause]++
		}
		if slices.Contains(held, agentEditVerbatimCause) {
			verbatim++
		}
	}); err != nil {
		fmt.Fprintf(out, "%s: %v\n", agentEditShareLabel, err)
		return 2
	}
	fmt.Fprintf(out, "%s: agent edits=%d\n", agentEditShareLabel, edits)
	counted := make([]string, 0, len(agentEditPathKinds)+len(pathOrder))
	for _, path := range append(slices.Clone(agentEditPathKinds), pathOrder...) {
		counted = append(counted, fmt.Sprintf("%s=%d", path, paths[path]))
	}
	fmt.Fprintf(out, "%s: path %s\n", agentEditShareLabel, strings.Join(counted, " "))
	for _, cause := range causeOrder {
		fmt.Fprintf(out, "%s: cause %q edits=%d\n", agentEditShareLabel, cause, causes[cause])
	}
	fmt.Fprintf(out, "%s: share cause %q=%.2f\n", agentEditShareLabel, agentEditVerbatimCause,
		agentEditShareOf(verbatim, edits))
	return 0
}
