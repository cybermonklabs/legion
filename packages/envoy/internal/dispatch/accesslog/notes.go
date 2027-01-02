package accesslog

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// The forms of an issue list's advances filter that its line names as advances_form
// (NoteAdvancesForm).
const (
	// AdvancesFormOne is one priority id alone: the list of one priority, which the load harness's
	// report reads a row of its own for.
	AdvancesFormOne     = "one"
	advancesFormKeyword = "keyword"
	advancesFormSeveral = "several"
)

// NotePrioritiesForm labels a read before it can fail, so failures keep the form they tried.
// Call it on the handler's goroutine before any response write.
func NotePrioritiesForm(ctx context.Context, api prioritiesAPI, form PrioritiesForm) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.priorities = prioritiesLabels{api, form}
		rec.prioritiesLastWrite = time.Time{}
	}
}

// DryRunSuffix ends the route that a dry run is observed under, after the pattern of the route it tries.
const DryRunSuffix = "?" + routing.DryRunKey + "=true"

// NoteDryRun marks a request that only tries what its route does. Its line says dry_run, and its time
// is observed beside the route's, as a route of its own. Call it on the handler's goroutine before any
// response write.
func NoteDryRun(ctx context.Context) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.dryRun = true
	}
}

// NoteComparison records on the request's line how long the comparison of a question waited for each
// of its steps. What is left of elapsed_ms is the server's own work.
func NoteComparison(ctx context.Context, waited []slog.Attr) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.comparison = waited
	}
}

func (rec *recorder) observedRoute() string {
	if rec.dryRun {
		return rec.route + DryRunSuffix
	}
	return rec.route
}

// NoteDirectSend records the message and, when present, its settled attempt's Envoy envelope.
// Both IDs are assigned by the servers. No message content is recorded.
func NoteDirectSend(ctx context.Context, id, envelopeID string) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.mu.Lock()
		rec.messageID = id
		rec.envoyEnvelopeID = envelopeID
		rec.mu.Unlock()
	}
}

// NoteDeliveryAccept records a fresh accept's message ID. A zero storedAt omits both optional
// fields. The handler supplies only a parsed store time and a validated elapsed duration.
func NoteDeliveryAccept(ctx context.Context, id string, storedAt time.Time, elapsedMs float64) {
	if rec, _ := ctx.Value(callerKey{}).(*recorder); rec != nil {
		rec.mu.Lock()
		rec.messageID = id
		rec.envoyStoredAt = storedAt
		rec.pluginReceiptAcceptMS = elapsedMs
		rec.mu.Unlock()
	}
}

// NoteSearch records a search on its request's line: key, the keyed hash of the normalized
// request, which the line names as search_key, and shape, the statement the search chose, as
// search_shape. The search calls it when it chooses a statement, before the statement runs, so a
// search that then fails or whose client closes it still names both; a later call replaces what
// an earlier one recorded. The key is the caller's to
// make: this package writes it as it is given, so it must be one no reader can reverse.
func NoteSearch(ctx context.Context, key, shape string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.searchKey, rec.searchShape = key, shape
	rec.mu.Unlock()
}

func NoteFilePickerUpload(ctx context.Context, artifactID string, version int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.uploadArtifactID, rec.uploadArtifactVersion = artifactID, version
	rec.mu.Unlock()
}

// FilePickerUpload returns the recorded artifact ID and version for a keyed response to keep.
// It returns an empty ID and zero version if the request recorded no file picker upload.
func FilePickerUpload(ctx context.Context) (artifactID string, version int) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return "", 0
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.uploadArtifactID, rec.uploadArtifactVersion
}

func NoteDirectMessage(ctx context.Context, messageID string, liveView bool) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.directMessageID, rec.liveViewMessage = messageID, liveView
	rec.mu.Unlock()
}

// SearchShape returns the primary statement's shape for a diagnostic log.
func SearchShape(ctx context.Context) string {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return ""
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.searchShape
}

// NoteSearchFallback records a second statement without replacing the primary shape.
func NoteSearchFallback(ctx context.Context, fallback string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.searchFallback = fallback
	rec.mu.Unlock()
}

const searchCausePrefix = "search_"

// NoteSearchDegraded records the mark of a search's answer on its request's line: reason, the value
// of the answer's degraded member, which the line names as search_degraded, and cause, the
// reason's cause, which it names under the field search_<reason> and leaves out where it is empty.
// A later call replaces what an earlier one recorded. Both are fixed words, never text a caller
// wrote.
func NoteSearchDegraded(ctx context.Context, reason, cause string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.searchDegraded, rec.searchDegradedCause = reason, cause
	rec.mu.Unlock()
}

// The words an issue create's line names its steps by (NoteCreateSteps). The near-copy gate is
// CreateStepRan for a read that answered, CreateStepBound for one its bound ended (or whose
// request went away under it), CreateStepFailed for one that failed, and CreateStepExternal for an
// import of a GitHub issue, which no gate reads. The related-item check is CreateStepRan once it
// ran after the create's commit, and CreateStepRefused for a create answered before its commit:
// the gate's 409, or any later refusal, so no check ran.
const (
	CreateStepRan      = "ran"
	CreateStepBound    = "bound"
	CreateStepFailed   = "failed"
	CreateStepExternal = "external"
	CreateStepRefused  = "refused"
)

// CreateStep is one step of an issue create as its line names it (NoteCreateSteps): Step, one of
// the CreateStep words, and MS, how long the create waited on the step in milliseconds, nil for a
// step that did not run (CreateStepExternal, CreateStepRefused). AnswerMS and EmbedMS are the
// related-item check's alone. AnswerMS is how long the check took from the moment it chose its
// answer to the moment that answer was ready, its work after the choice (fillRelatedItems), nil
// where it chose none. EmbedMS is how long its embedding call to the model provider ran, which
// starts with the create's request and runs beside both steps, nil where no call ran.
type CreateStep struct {
	Step     string
	MS       *int
	AnswerMS *int
	EmbedMS  *int
}

type notedStep struct {
	step     string
	ms       int
	timed    bool
	answerMS int
	answered bool
	embedMS  int
	embedded bool
}

func noted(step CreateStep) notedStep {
	kept := notedStep{step: step.Step}
	if step.MS != nil {
		kept.ms, kept.timed = *step.MS, true
	}
	if step.AnswerMS != nil {
		kept.answerMS, kept.answered = *step.AnswerMS, true
	}
	if step.EmbedMS != nil {
		kept.embedMS, kept.embedded = *step.EmbedMS, true
	}
	return kept
}

func (s notedStep) attrs(attrs []slog.Attr, stepName, msName, answerName, embedName string) []slog.Attr {
	if s.step == "" {
		return attrs
	}
	attrs = append(attrs, slog.String(stepName, s.step))
	if s.timed {
		attrs = append(attrs, slog.Int(msName, s.ms))
	}
	if s.answered {
		attrs = append(attrs, slog.Int(answerName, s.answerMS))
	}
	if s.embedded {
		attrs = append(attrs, slog.Int(embedName, s.embedMS))
	}
	return attrs
}

// NoteCreateSteps records on an issue create's line (POST /api/v1/issues, POST /api/v2/issues)
// the two searches the create makes of its project: nearCopy, the near-copy gate before its
// write, as near_copy_step and near_copy_ms, and relatedCheck, the related-item check after its
// commit, as related_check_step and related_check_ms, each _ms left off for a step that did not
// run, with the check's time from its choice of answer to its answer as related_answer_ms where it
// chose one and its embedding call as related_embed_ms where one ran. The create calls it once
// its gate has answered, naming the check CreateStepRefused, so any answer it makes before its
// commit names both, and again once the check has run, before it writes its answer; a later call
// replaces the earlier, as NoteSearch's does. A create answered before its gate's turn (a body it
// refuses, an import Dispatch already holds) names neither.
func NoteCreateSteps(ctx context.Context, nearCopy, relatedCheck CreateStep) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.nearCopy, rec.relatedCheck = noted(nearCopy), noted(relatedCheck)
	rec.mu.Unlock()
}

// NoteReadShape records on its request's line the form a route that reads in more than one form
// read the request in, which the line names as read_shape: the line holds the path and never the
// query, so a reader of the log tells the forms of one path apart by it. The route calls it once it
// has parsed its query, before it reads, so a read that then fails or whose client closes it
// still names its form; a later call replaces the earlier, and a request nothing was noted on
// carries no read_shape. The shape is the caller's to build: this package writes it as it is
// given, so it must hold no text a caller typed, only what the route parsed its query into (api's
// readShape).
func NoteReadShape(ctx context.Context, shape string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.readShape = shape
	rec.mu.Unlock()
}

const unmatchedMember = "unmatched"

// NoteMemberRoute counts on its request's line one member of a read of several single reads (graph's
// ReferenceRead), under the route that serves that single read: the line names each route once
// with its count, as member_routes, since a member that answered below 500 writes no line of its own
// (Member). route is the registered pattern without its method, which is always GET, as Member takes
// it, or "" for a member that no route serves or that the request does not take, which counts as
// unmatched. The line writes route as it is given, so it must hold no text of the request. Then the
// field is no longer than the routes are many, however many members a request names.
func NoteMemberRoute(ctx context.Context, route string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	if rec.memberRoutes == nil {
		rec.memberRoutes = map[string]int{}
	}
	rec.memberRoutes[cmp.Or(route, unmatchedMember)]++
	rec.mu.Unlock()
}

func routeCounts(counts map[string]int) string {
	named := make([]string, 0, len(counts))
	for _, route := range slices.Sorted(maps.Keys(counts)) {
		named = append(named, route+"="+strconv.Itoa(counts[route]))
	}
	return strings.Join(named, ",")
}

// NoteOverloadRefusal records that the request's answer refuses work to stay within a limit, under
// the refusal's error code, which OverloadRefusalsMetric counts once for the answer. A later call
// replaces the earlier.
func NoteOverloadRefusal(ctx context.Context, code string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.overloadRefusal = code
	rec.mu.Unlock()
}

// CutSource is where the cut of a past-time request came from. Zero means no cut.
type CutSource uint8

const (
	// CutFromAsOf is a cut set by the query's as_of.
	CutFromAsOf CutSource = iota + 1
	// CutFromToken is a cut from the caller's read-only token.
	CutFromToken
)

func (source CutSource) word() string {
	switch source {
	case CutFromAsOf:
		return "as_of"
	case CutFromToken:
		return "token"
	default:
		return ""
	}
}

// NoteCut records where the cut came from on its request's line. The caller notes it when it
// serves the request at the cut. A context with no recorder, or one Detached masks, does nothing.
func NoteCut(ctx context.Context, source CutSource) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.cut = source
	rec.mu.Unlock()
}

// NoteRefusal records name, the wire name of a refusal written to w, on the line of the request w
// answers, so the line carries it as code. It follows each layer's Unwrap to the request's
// recorder, as MarkClosedByClient does. A Part records nothing, since a part's answer is a member
// of its request's answer and not that answer, and nor does a writer this package did not wrap
// and that hides what it wraps (a buffer, httptest.ResponseRecorder), whose answer is not sent as
// the request's. A RefusalHolder is handed the name and the walk goes no further. The last call
// wins. The line masks name and cuts it to fieldBytes (ClipShown).
func NoteRefusal(w http.ResponseWriter, name string) {
	for {
		switch layer := w.(type) {
		case *recorder:
			layer.mu.Lock()
			layer.refusal = name
			layer.mu.Unlock()
			return
		case Part:
			return
		case RefusalHolder:
			layer.HoldRefusal(name)
			return
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return
		}
	}
}

// NoteAdvancesForm records on ctx's request's line the form of an issue list's advances filter, as
// advances_form, from what the listing read of it (api's ParseAdvancesFilter): priorities, how many
// distinct priority ids it names, and keyword, whether it names none or any. One id alone is one,
// the list of one priority; none, any or both, with no id, are keyword; any other set, two ids or
// an id beside a keyword, is several; a filter that names nothing names no form. It takes no id, so
// the line never names the priority, and the form alone tells the list of one priority from the
// keyword reads and the unions. A listing notes it once it has read the filter, so a request it
// refuses before then names no form; a later call replaces the earlier.
func NoteAdvancesForm(ctx context.Context, priorities int, keyword bool) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	form := ""
	switch {
	case priorities == 1 && !keyword:
		form = AdvancesFormOne
	case priorities == 0 && keyword:
		form = advancesFormKeyword
	case priorities > 0:
		form = advancesFormSeveral
	}
	rec.mu.Lock()
	rec.advancesForm = form
	rec.mu.Unlock()
}

// NoteListQuery records on ctx's request's line, as query_keys, which of a list's declared query keys
// the request sends, in the order given. The /api/v2 decoder notes them for every list that it reads,
// so a count over the log says which callers still send no sort or page by offset. It takes names that
// the route declares and never a value or a name of the caller's own, which can hold a secret.
func NoteListQuery(ctx context.Context, declared []string) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.listQueryKeys = strings.Join(declared, ",")
	rec.mu.Unlock()
}

// NotePlacePage records that the page_token of ctx's request holds the place of a row, so the
// request's line does not name it a later page of a kept list (ContinuationLater).
func NotePlacePage(ctx context.Context) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.placePage = true
	rec.mu.Unlock()
}

// CIHeads counts the heads a read of Dispatch's CI record read: Whole, those no gap touches;
// NotWhole, those a gap touches; Unknown, those the record holds no row of; Failed, those whose
// read failed.
type CIHeads struct {
	Whole, NotWhole, Unknown, Failed int
}

// NoteCIHeads adds counts to its request's line, as ci_heads_whole, ci_heads_not_whole,
// ci_heads_unknown and ci_heads_failed: a read that reads the record more than once (the results
// read's scopes) adds each count to the line's. A context with no recorder, the merge bot gate's
// among them, does nothing.
func NoteCIHeads(ctx context.Context, counts CIHeads) {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.ciHeads.Whole += counts.Whole
	rec.ciHeads.NotWhole += counts.NotWhole
	rec.ciHeads.Unknown += counts.Unknown
	rec.ciHeads.Failed += counts.Failed
	rec.ciHeadsSet = true
	rec.mu.Unlock()
}

// Part is a writer that records one part of a request's answer apart from the request's own
// writer, on a goroutine of its own: a member of a read of several records (api's readAnswer). It
// names the writer of the request it is a part of (PartOf), whose client's close it reads and whose
// logger its lines go to, and a lookup through it marks nothing, since a part runs beside other
// parts and the request's handler marks the request itself once every part is done.
type Part interface {
	PartOf() http.ResponseWriter
}

// RefusalHolder is a writer that holds back the answer it wraps: NoteRefusal hands it the
// refusal's name and walks no further, and it names the refusal on the request's line once its
// answer goes out.
type RefusalHolder interface {
	HoldRefusal(name string)
}
