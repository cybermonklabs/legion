package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	experimentLabelPrefix = "experiment:"

	experimentWindowMax = 7 * 24 * time.Hour

	experimentPagesAtOnce = 4
)

var experimentWindowDaysText = countInWords(wholeDurationUnits(experimentWindowMax, 24*time.Hour), "day")

var experimentPieceHoursText = countInWords(wholeDurationUnits(experimentPieceMax, time.Hour), "hour")

const (
	experimentTiesSource  = "events.experiment_session_ties_public"
	experimentHoursSource = "events.experiment_session_hours_public"
)

var experimentStateParts = map[string][]string{
	"model":              {"Work"},
	"tool_work":          {"Work"},
	"message_wait":       {"Waiting"},
	"poll_loop":          {"Waiting"},
	"parked":             {"Waiting"},
	"stalled":            {"Stalled"},
	"interrupted":        {"Interrupted"},
	"outside_classifier": {"OutsideClassifier"},
	"residual_gap":       {"ResidualGap"},
}

const experimentUnknownPart = "Unknown"

const experimentModelNetUnknown = "session hours give no model time net of failed requests"

const experimentToolWorkUnknown = "session hours give no tool work by class"

var experimentPartsAwaitingNet = map[string]bool{"ModelWork": true, "FailedRequestInModel": true}

var experimentMeasuredParts = map[string]bool{
	"Work": true, "Waiting": true, "Stalled": true, "Interrupted": true,
	"OutsideClassifier": true, "ResidualGap": true, experimentUnknownPart: true,
}

var experimentPartsWithNoFact = map[string]string{
	"BuildWait":          "a build wait",
	"CIWait":             "a CI wait",
	"MergeQueueWait":     "a merge-queue wait",
	"PersonWait":         "a wait on a person",
	"RefusedModelCall":   "a refused model call",
	"FailedModelRequest": "a failed model request",
	"AgentWait":          "a wait on another agent",
	"CommandWait":        "a wait on a command",
	"Idle":               "idle time",
	"InterruptedOther":   "an interruption that is neither a refused call nor a failed request",
	"CauseUnknown":       "time whose cause no record gives",
}

type experimentWindowRead struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type experimentIssuesRead struct {
	Count int      `json:"count"`
	Keys  []string `json:"keys" nullable:"false"`
}

type experimentPagesRead struct {
	Read       int      `json:"read"`
	SessionIDs []string `json:"session_ids" nullable:"false"`
}

type experimentPartsRead struct {
	Work                 *experimentDuration `json:"work"`
	ModelWork            *experimentDuration `json:"model_work"`
	FailedRequestInModel *experimentDuration `json:"failed_request_in_model"`
	Waiting              *experimentDuration `json:"waiting"`
	Stalled              *experimentDuration `json:"stalled"`
	Interrupted          *experimentDuration `json:"interrupted"`
	OutsideClassifier    *experimentDuration `json:"outside_classifier"`
	ResidualGap          *experimentDuration `json:"residual_gap"`
	Unknown              *experimentDuration `json:"unknown"`
	BuildWait            *experimentDuration `json:"build_wait"`
	CIWait               *experimentDuration `json:"ci_wait"`
	MergeQueueWait       *experimentDuration `json:"merge_queue_wait"`
	PersonWait           *experimentDuration `json:"person_wait"`
	RefusedModelCall     *experimentDuration `json:"refused_model_call"`
	FailedModelRequest   *experimentDuration `json:"failed_model_request"`
	AgentWait            *experimentDuration `json:"agent_wait"`
	CommandWait          *experimentDuration `json:"command_wait"`
	Idle                 *experimentDuration `json:"idle"`
	InterruptedOther     *experimentDuration `json:"interrupted_other"`
	CauseUnknown         *experimentDuration `json:"cause_unknown"`
}

type experimentUnknownPartRead struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

type experimentToolRead struct {
	Class  string              `json:"class"`
	MS     experimentDuration  `json:"ms"`
	WorkMS *experimentDuration `json:"work_ms"`
	Starts uint64              `json:"starts"`
}

type experimentPartMayIncludeRead struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

type experimentTotalRead struct {
	Sessions         *int                           `json:"sessions"`
	SessionsUnknown  *string                        `json:"sessions_unknown"`
	Hours            *uint64                        `json:"hours"`
	HoursUnknown     *string                        `json:"hours_unknown"`
	OpenMS           *experimentDuration            `json:"open_ms"`
	OpenMSUnknown    *string                        `json:"open_ms_unknown"`
	Parts            experimentPartsRead            `json:"parts"`
	PartsUnknown     []experimentUnknownPartRead    `json:"parts_unknown" nullable:"false"`
	PartsMayInclude  []experimentPartMayIncludeRead `json:"parts_may_include" nullable:"false"`
	Unmeasured       *int                           `json:"unmeasured"`
	Tools            []experimentToolRead           `json:"tools" nullable:"false"`
	ToolsUnknown     *string                        `json:"tools_unknown"`
	ToolsWorkUnknown *string                        `json:"tools_work_unknown"`
}

type experimentSessionCountUnknown struct {
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

type experimentRoleRead struct {
	Role             string                         `json:"role"`
	Sessions         *int                           `json:"sessions"`
	SessionsUnknown  *experimentSessionCountUnknown `json:"sessions_unknown"`
	Hours            *uint64                        `json:"hours"`
	HoursUnknown     *string                        `json:"hours_unknown"`
	Parts            experimentPartsRead            `json:"parts"`
	PartsUnknown     []experimentUnknownPartRead    `json:"parts_unknown" nullable:"false"`
	PartsMayInclude  []experimentPartMayIncludeRead `json:"parts_may_include" nullable:"false"`
	States           map[string]experimentDuration  `json:"states" nullable:"false"`
	Tools            []experimentToolRead           `json:"tools" nullable:"false"`
	ToolsUnknown     *string                        `json:"tools_unknown"`
	ToolsWorkUnknown *string                        `json:"tools_work_unknown"`
	ModelCalls       *uint64                        `json:"model_calls"`
	CallsUnknown     *string                        `json:"calls_unknown"`
	USD              *float64                       `json:"usd"`
	USDUnknown       *string                        `json:"usd_unknown"`
	Unpriced         *uint64                        `json:"unpriced"`
	Unmeasured       *int                           `json:"unmeasured"`
	Top              []experimentSessionRead        `json:"top" nullable:"false"`
}

type experimentCostRead struct {
	USD          *float64 `json:"usd"`
	USDUnknown   *string  `json:"usd_unknown"`
	ModelCalls   *uint64  `json:"model_calls"`
	Unpriced     *uint64  `json:"unpriced"`
	Uncosted     *int     `json:"uncosted"`
	CallsUnknown *string  `json:"calls_unknown"`
}

type experimentPerProofRead struct {
	WorkMS       *uint64  `json:"work_ms"`
	WorkMSReason *string  `json:"work_ms_reason"`
	USD          *float64 `json:"usd"`
	USDReason    *string  `json:"usd_reason"`
	Proofs       *int     `json:"proofs"`
}

type experimentOthersRead struct {
	Hosts            []string             `json:"hosts" nullable:"false"`
	Sessions         *int                 `json:"sessions"`
	SessionsUnknown  *string              `json:"sessions_unknown"`
	USD              *float64             `json:"usd"`
	USDUnknown       *string              `json:"usd_unknown"`
	Tools            []experimentToolRead `json:"tools" nullable:"false"`
	ToolsUnknown     *string              `json:"tools_unknown"`
	ToolsWorkUnknown *string              `json:"tools_work_unknown"`
}

type experimentMergeRead struct {
	Repo         string                      `json:"repo"`
	Number       *int                        `json:"number"`
	SHA          string                      `json:"sha"`
	MergedAt     time.Time                   `json:"merged_at"`
	Kind         string                      `json:"kind" enum:"proof,proof_change,other,unknown"`
	ChangedPaths []experimentChangedPathRead `json:"changed_paths"`
}

type experimentCommitRead struct {
	Repo         string                      `json:"repo"`
	SHA          string                      `json:"sha"`
	CommittedAt  time.Time                   `json:"committed_at"`
	Kind         string                      `json:"kind" enum:"proof,proof_change,other,unknown"`
	ChangedPaths []experimentChangedPathRead `json:"changed_paths"`
}

type experimentChangedPathRead struct {
	Path   string  `json:"path"`
	Reason *string `json:"reason"`
}

type experimentDeliveredDayRead struct {
	Day          time.Time `json:"day"`
	Merges       int       `json:"merges"`
	Proofs       *int      `json:"proofs"`
	ProofChanges *int      `json:"proof_changes"`
}

type experimentDeliveredRead struct {
	Repositories []string                     `json:"repositories" nullable:"false"`
	Merges       *int                         `json:"merges"`
	Proofs       *int                         `json:"proofs"`
	ProofChanges *int                         `json:"proof_changes"`
	Unknown      *int                         `json:"unknown"`
	Reason       *string                      `json:"reason"`
	Days         []experimentDeliveredDayRead `json:"days" nullable:"false"`
	Pulls        []experimentMergeRead        `json:"pulls" nullable:"false"`
	Commits      []experimentCommitRead       `json:"commits" nullable:"false"`
}

type experimentSessionRead struct {
	Host             string                         `json:"host"`
	SessionID        string                         `json:"session_id"`
	IssueKey         string                         `json:"issue_key"`
	Role             string                         `json:"role"`
	FoundBy          string                         `json:"found_by"`
	StartedAt        time.Time                      `json:"started_at"`
	EndedAt          *time.Time                     `json:"ended_at"`
	TieVersion       uint64                         `json:"tie_version"`
	Hours            *uint64                        `json:"hours"`
	HoursUnknown     *string                        `json:"hours_unknown"`
	OpenMS           *experimentDuration            `json:"open_ms"`
	OpenMSUnknown    *string                        `json:"open_ms_unknown"`
	Parts            experimentPartsRead            `json:"parts"`
	PartsUnknown     []experimentUnknownPartRead    `json:"parts_unknown" nullable:"false"`
	PartsMayInclude  []experimentPartMayIncludeRead `json:"parts_may_include" nullable:"false"`
	States           map[string]experimentDuration  `json:"states" nullable:"false"`
	Tools            []experimentToolRead           `json:"tools" nullable:"false"`
	ToolsUnknown     *string                        `json:"tools_unknown"`
	ToolsWorkUnknown *string                        `json:"tools_work_unknown"`
	USD              *float64                       `json:"usd"`
	USDUnknown       *string                        `json:"usd_unknown"`
	ModelCalls       *uint64                        `json:"model_calls"`
	CallsUnknown     *string                        `json:"calls_unknown"`
	Unpriced         *uint64                        `json:"unpriced"`
}

type experimentSourceRead struct {
	ObservedAt  *time.Time `json:"observed_at"`
	Version     *string    `json:"version"`
	PublishedAt *time.Time `json:"published_at"`
	Reason      *string    `json:"reason"`
}

type experimentSourcesRead struct {
	Sessions experimentSourceRead `json:"sessions"`
	Calls    experimentSourceRead `json:"calls"`
	Merges   experimentSourceRead `json:"merges"`
	Grades   experimentSourceRead `json:"grades"`
	Record   experimentSourceRead `json:"record"`
}

type experimentActivityRead struct {
	Experiment *string                  `json:"experiment"`
	Label      string                   `json:"label"`
	Window     experimentWindowRead     `json:"window"`
	Issues     experimentIssuesRead     `json:"issues"`
	Telemetry  telemetryStatus          `json:"telemetry"`
	Pages      experimentPagesRead      `json:"pages"`
	Delivered  experimentDeliveredRead  `json:"delivered"`
	Grades     experimentGradesRead     `json:"grades"`
	Record     *experimentRecordRead    `json:"record"`
	Total      experimentTotalRead      `json:"total"`
	Roles      []experimentRoleRead     `json:"roles" nullable:"false"`
	Cost       experimentCostRead       `json:"cost"`
	PerProof   experimentPerProofRead   `json:"per_proof"`
	Others     experimentOthersRead     `json:"others"`
	Sessions   *[]experimentSessionRead `json:"sessions,omitempty"`
	Sources    experimentSourcesRead    `json:"sources"`
	Notes      []string                 `json:"notes" nullable:"false"`
}

type experimentLabelRead struct {
	Label           string  `json:"label"`
	Experiment      *string `json:"experiment"`
	Issues          int     `json:"issues"`
	Sessions        *int    `json:"sessions"`
	SessionsUnknown *string `json:"sessions_unknown"`
}

type experimentLabelsRead struct {
	logPage[experimentLabelRead]
	TotalUnknown *experimentSessionCountUnknown `json:"total_unknown"`
	Window       experimentWindowRead           `json:"window"`
	Telemetry    telemetryStatus                `json:"telemetry"`
	Pages        experimentPagesRead            `json:"pages"`
}

type experimentsV2Query struct {
	pageQuery
	From *time.Time `query:"from" required:"true"`
	To   *time.Time `query:"to" required:"true"`
}

type experimentActivityV2Query struct {
	From    *time.Time `query:"from" required:"true"`
	To      *time.Time `query:"to" required:"true"`
	Include []string   `query:"include,comma" enum:"sessions"`
}

func experimentMember(of any, fields ...string) string {
	t := reflect.TypeOf(of)
	names := make([]string, 0, len(fields))
	for _, name := range fields {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
			t = t.Elem()
		}
		field, found := t.FieldByName(name)
		if !found {
			panic(fmt.Sprintf("experimentMember: %s has no field %s", t, name))
		}
		tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		names = append(names, tag)
		t = field.Type
	}
	return strings.Join(names, ".")
}

func experimentMembers(of any) []string {
	t := reflect.TypeOf(of)
	names := make([]string, 0, t.NumField())
	for index := range t.NumField() {
		names = append(names, experimentMember(of, t.Field(index).Name))
	}
	return names
}

var experimentPartNames = func() []string {
	var names []string
	t := reflect.TypeFor[experimentPartsRead]()
	for index := range t.NumField() {
		if experimentMeasuredParts[t.Field(index).Name] {
			names = append(names, experimentMember(experimentPartsRead{}, t.Field(index).Name))
		}
	}
	return names
}()

func experimentUSD(usd *float64) *float64 {
	if usd == nil {
		return nil
	}
	return new(math.Round(*usd*1e6) / 1e6)
}

var experimentIncludeSessions = func() string {
	field, _ := reflect.TypeFor[experimentActivityV2Query]().FieldByName("Include")
	return field.Tag.Get("enum")
}()

func experimentWindowOf(w http.ResponseWriter, r *http.Request, from, to *time.Time) (time.Time, time.Time, bool) {
	switch {
	case from == nil:
		writeError(w, r, apicode.InvalidQuery, "from is required: the window's start, an RFC3339 time, included")
		return time.Time{}, time.Time{}, false
	case to == nil:
		writeError(w, r, apicode.InvalidQuery, "to is required: the window's end, an RFC3339 time, excluded")
		return time.Time{}, time.Time{}, false
	case !from.Before(*to):
		writeError(w, r, apicode.InvalidQuery, "from must be before to")
		return time.Time{}, time.Time{}, false
	case to.Sub(*from) > experimentWindowMax:
		writeError(w, r, apicode.InvalidQuery, "the window is at most "+experimentWindowDaysText+
			", and this one is "+to.Sub(*from).String())
		return time.Time{}, time.Time{}, false
	}
	return from.UTC(), to.UTC(), true
}

// experimentPieceMax is the most whole hours one request of the store's scoped merge facts read or
// scoped grade read takes.
const experimentPieceMax = 168 * time.Hour

// experimentPiece is one request of a store read that takes whole hours: the hours [since, until).
type experimentPiece struct{ since, until time.Time }

// experimentCoveringHours gives the whole hours that cover [from, to): from the start of the hour
// that holds from to the first whole hour at or after to.
func experimentCoveringHours(from, to time.Time) (time.Time, time.Time) {
	since, until := from.UTC().Truncate(time.Hour), to.UTC().Truncate(time.Hour)
	if until.Before(to) {
		until = until.Add(time.Hour)
	}
	return since, until
}

// experimentCoveringPieces splits the whole hours that cover [from, to) into adjacent pieces of at
// most experimentPieceMax, in order, each one request of a store read that takes whole hours.
func experimentCoveringPieces(from, to time.Time) []experimentPiece {
	since, until := experimentCoveringHours(from, to)
	var pieces []experimentPiece
	for start := since; start.Before(until); start = start.Add(experimentPieceMax) {
		end := start.Add(experimentPieceMax)
		if end.After(until) {
			end = until
		}
		pieces = append(pieces, experimentPiece{since: start, until: end})
	}
	return pieces
}

// experimentMilliBound is the first whole millisecond at or after at. A row timed in milliseconds
// at t is in [from, to) exactly when experimentMilliBound(from) <= t < experimentMilliBound(to), so
// these are the bounds of MLflow's millisecond readings and the Store reads of point facts.
func experimentMilliBound(at time.Time) time.Time {
	bound := at.UTC().Truncate(time.Millisecond)
	if bound.Before(at) {
		bound = bound.Add(time.Millisecond)
	}
	return bound
}

func (s *server) experimentViewer(ctx context.Context, r *http.Request) (model.Viewer, error) {
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return model.Viewer{}, errNoAdmittedCaller
	}
	return s.viewerOf(ctx, caller)
}

var errExperimentOutOfReach = errors.New("api: the experiment's project left the caller's reach")

func (s *server) experimentLabelKeys(ctx context.Context, viewer model.Viewer, project, label string) ([]string, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select i.key
		from issues i
		where i.project_key = $1 and $2 = any(i.labels)
			and `+access.ProjectClause("i.project_key", "$3")+`
		order by i.key`, project, label, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *server) experimentOtherKeys(ctx context.Context, viewer model.Viewer, project, label string) ([]string, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select i.key
		from issues i
		where i.project_key = $1 and not ($2 = any(i.labels))
			and `+access.ProjectClause("i.project_key", "$3")+`
		order by i.key`, project, label, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *server) experimentProjectLabels(ctx context.Context, viewer model.Viewer, project string) ([]string, map[string][]string, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select item.label, i.key
		from issues i
		cross join lateral unnest(i.labels) as item(label)
		where i.project_key = $1 and starts_with(item.label, $2)
			and `+access.ProjectClause("i.project_key", "$3")+`
		order by item.label collate "C", i.key`,
		project, experimentLabelPrefix, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var order []string
	keys := map[string][]string{}
	for rows.Next() {
		var label, key string
		if err := rows.Scan(&label, &key); err != nil {
			return nil, nil, err
		}
		if _, held := keys[label]; !held {
			order = append(order, label)
		}
		keys[label] = append(keys[label], key)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return order, keys, nil
}

type experimentReading struct {
	ties              []telemetry.ExperimentSessionTie
	labelTies         []experimentLabelTies
	sums              []telemetry.ExperimentSessionSum
	exactHours        []telemetry.ExperimentPublishedHours
	exact             bool
	calledBefore      map[experimentSessionKey]bool
	measurementErrors map[experimentSessionKey]experimentMeasurementError
	pageError         experimentMeasurementError
	failure           error
	tieFailure        *string
	from, to          time.Time
	pagesRead         int
	pageStarts        []string
	withheldPages     int
	accessDenied      bool
	exactHoursAt      time.Time
	heldHoursAt       time.Time
}

func (read *experimentReading) appendPages(next experimentReading) {
	read.ties = append(read.ties, next.ties...)
	read.labelTies = append(read.labelTies, next.labelTies...)
	read.sums = append(read.sums, next.sums...)
	read.exactHours = append(read.exactHours, next.exactHours...)
	read.exact = read.exact || next.exact
	if read.calledBefore == nil {
		read.calledBefore = next.calledBefore
	} else {
		maps.Copy(read.calledBefore, next.calledBefore)
	}
	if read.measurementErrors == nil {
		read.measurementErrors = next.measurementErrors
	} else {
		maps.Copy(read.measurementErrors, next.measurementErrors)
	}
	read.pageError.hours = cmp.Or(read.pageError.hours, next.pageError.hours)
	read.pageError.exactHours = cmp.Or(read.pageError.exactHours, next.pageError.exactHours)
	read.failure = cmp.Or(read.failure, next.failure)
	read.tieFailure = cmp.Or(read.tieFailure, next.tieFailure)
	read.pagesRead += next.pagesRead
	read.pageStarts = append(read.pageStarts, next.pageStarts...)
	read.withheldPages += next.withheldPages
	read.accessDenied = read.accessDenied || next.accessDenied
	read.exactHoursAt = earliestExperimentObservation(read.exactHoursAt, next.exactHoursAt)
	read.heldHoursAt = earliestExperimentObservation(read.heldHoursAt, next.heldHoursAt)
}

func earliestExperimentObservation(current, next time.Time) time.Time {
	if !next.IsZero() && (current.IsZero() || next.Before(current)) {
		return next
	}
	return current
}

func (read experimentReading) pageSummary() experimentPagesRead {
	return experimentPagesRead{Read: read.pagesRead, SessionIDs: nonNil(read.pageStarts)}
}

func (read experimentReading) incompleteReason() *string {
	switch {
	case read.withheldPages == 1:
		return new("1 page was withheld because the caller could no longer read the project")
	case read.withheldPages > 1:
		return new(fmt.Sprintf("%d pages were withheld because the caller could no longer read the project", read.withheldPages))
	case read.accessDenied:
		return new("the caller could no longer read the project")
	default:
		return read.tieFailure
	}
}

type experimentSelection struct {
	keys          []string
	labelsOfIssue map[string][]string
}

type experimentSelectionOf func(ctx context.Context, viewer model.Viewer) (experimentSelection, error)

type experimentLabelTies struct {
	ties          []telemetry.ExperimentSessionTie
	labelsOfIssue map[string][]string
}

func (s *server) experimentKeys(
	ctx context.Context, r *http.Request, project string, selectionOf experimentSelectionOf,
) (telemetry.Scope, experimentSelection, error) {
	viewer, err := s.experimentViewer(ctx, r)
	if err != nil {
		return telemetry.Scope{}, experimentSelection{}, err
	}
	if !viewerReads(viewer, project) {
		return telemetry.Scope{}, experimentSelection{}, errExperimentOutOfReach
	}
	selected, err := selectionOf(ctx, viewer)
	if err != nil {
		return telemetry.Scope{}, experimentSelection{}, err
	}
	return telemetry.Scope{Project: project, Visible: viewer.Sees}, selected, nil
}

func (s *server) readExperimentWindow(
	ctx context.Context, r *http.Request, project string, selectionOf experimentSelectionOf, from, to time.Time, hostFilter string,
) (experimentReading, error) {
	scope, selected, err := s.experimentKeys(ctx, r, project, selectionOf)
	if errors.Is(err, errExperimentOutOfReach) {
		return experimentReading{accessDenied: true}, nil
	}
	if err != nil {
		return experimentReading{}, experimentReadFailure("could not check access to the experiment window", err)
	}
	if len(selected.keys) == 0 {
		return experimentReading{}, nil
	}
	read := experimentReading{from: from, to: to}
	pages, err := s.telemetry.ExperimentPageBounds(ctx, scope, selected.keys, from, to, hostFilter)
	if err != nil {
		return experimentReading{}, experimentReadFailure("could not read the session page bounds", err)
	}
	reads := make([]experimentReading, len(pages))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(experimentPagesAtOnce)
	for index, page := range pages {
		readCtx, err := poolguard.ForConcurrentRead(groupCtx)
		if err != nil {
			_ = group.Wait()
			return experimentReading{}, experimentReadFailure("could not start a concurrent session page read", err)
		}
		group.Go(func() error {
			pageRead, err := s.readExperimentPage(readCtx, r, project, selectionOf, from, to, page, hostFilter)
			if err != nil && (selected.labelsOfIssue != nil || s.telemetry.ExactExperimentHours()) {
				reads[index] = experimentTieRefusal(err)
				return nil
			}
			reads[index] = pageRead
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return experimentReading{}, err
	}
	for _, page := range reads {
		read.appendPages(page)
	}
	return read, nil
}

const experimentReadLimit = 307

type experimentPageSource string

const (
	experimentReadTies    experimentPageSource = "could not read the session ties"
	experimentReadExact   experimentPageSource = "could not read the exact session hours"
	experimentReadHours   experimentPageSource = "could not read the session hours"
	experimentReadBefore  experimentPageSource = "could not read the session hours before the window"
	experimentRecheckTies experimentPageSource = "could not recheck the exact session ties"
)

func experimentReadFailure(reason string, err error) error {
	var refused *telemetry.Error
	if errors.As(err, &refused) {
		return fmt.Errorf("%s: clickhouse answered %d (exception %d)", reason, refused.Status, refused.Code)
	}
	return errors.New(reason)
}

func (s *server) readExperimentPage(
	ctx context.Context, r *http.Request, project string, selectionOf experimentSelectionOf, from, to time.Time,
	page telemetry.ExperimentPage, hostFilter string,
) (experimentReading, error) {
	scope, selected, err := s.experimentKeys(ctx, r, project, selectionOf)
	switch {
	case errors.Is(err, errExperimentOutOfReach):
		return experimentReading{withheldPages: 1}, nil
	case err != nil:
		return experimentReading{}, experimentReadFailure("could not check access to the session page", err)
	case len(selected.keys) == 0:
		return experimentReading{}, nil
	}
	reader := s.telemetry
	keys := selected.keys
	read := experimentReading{exact: reader.ExactExperimentHours()}
	source := experimentReadTies
	read.ties, err = reader.ExperimentSessionTies(ctx, scope, keys, from, to, page, hostFilter)
	if err != nil && !telemetry.IsCode(err, experimentReadLimit) {
		return experimentTieRefusal(experimentReadFailure(string(source), err)), nil
	}
	if err == nil && selected.labelsOfIssue == nil && read.exact {
		source = experimentReadExact
		read.exactHoursAt = s.clock().Now().UTC()
		err = read.readExactHours(ctx, reader, scope, keys, from, to, page, hostFilter)
	}
	var metricsRead bool
	if err == nil && selected.labelsOfIssue == nil && read.failure == nil {
		source = experimentReadHours
		read.heldHoursAt = s.clock().Now().UTC()
		read.sums, err = reader.ExperimentSessionSums(ctx, scope, keys, from, to, page, hostFilter)
		metricsRead = err == nil
		if err != nil && !telemetry.IsCode(err, experimentReadLimit) {
			read.failMeasurements(experimentReadFailure(string(source), err), false)
			err = nil
		}
	}
	if err == nil && slices.ContainsFunc(read.sums, experimentToolsOnly) {
		source = experimentReadBefore
		start := experimentMilliBound(from)
		var before []telemetry.ExperimentSessionSum
		before, err = reader.ExperimentSessionSums(ctx, scope, keys, start.Add(-time.Hour), start, page, hostFilter)
		if err == nil {
			read.calledBefore = map[experimentSessionKey]bool{}
			ties := make(map[experimentSessionKey]telemetry.ExperimentSessionTie, len(read.ties))
			for _, tie := range read.ties {
				ties[experimentSessionKey{host: tie.Host, id: tie.SessionID}] = tie
			}
			for _, sum := range before {
				key := experimentSessionKey{host: sum.Host, id: sum.SessionID}
				if tie, ok := ties[key]; ok && sum.ModelCalls > 0 && sum.IssueKey == tie.IssueKey && sum.TieVersion == tie.Version {
					read.calledBefore[key] = true
				}
			}
		} else if !telemetry.IsCode(err, experimentReadLimit) {
			read.failMeasurements(experimentReadFailure(string(source), err), true)
			err = nil
		}
	}
	if err == nil && read.exact && metricsRead {
		source = experimentRecheckTies
		err = read.recheckExactTies(ctx, reader, scope, keys, from, to, page, hostFilter)
	}
	if err == nil {
		return read.completePage(page, selected.labelsOfIssue), nil
	}
	keepCompleted := read.exact || source == experimentReadBefore
	// The Store's read limit can be relieved with two smaller, freshly authorized pages.
	scope, selected, authErr := s.experimentKeys(ctx, r, project, selectionOf)
	switch {
	case errors.Is(authErr, errExperimentOutOfReach):
		return experimentReading{withheldPages: 1}, nil
	case authErr != nil:
		failure := experimentReadFailure("could not check access again after the store refused the session page", authErr)
		if keepCompleted {
			return experimentTieRefusal(failure), nil
		}
		return experimentReading{}, failure
	case len(selected.keys) == 0:
		if keepCompleted || selected.labelsOfIssue != nil {
			return experimentTieRefusal(experimentReadFailure("could not recheck access to the refused session page", err)), nil
		}
		return experimentReading{}, nil
	}
	middle, ids, midErr := reader.ExperimentPageMidpoint(ctx, scope, selected.keys, from, to, page, hostFilter)
	var splitFailure error
	switch {
	case midErr != nil:
		splitFailure = experimentReadFailure("could not read the midpoint after the store refused the session page", midErr)
	case ids == 0:
		splitFailure = experimentReadFailure("the store refused a page and its midpoint read found no session", err)
	case ids == 1:
		splitFailure = experimentReadFailure("the store refuses a page of one session past its read limit", err)
	case middle <= page.FirstID || (page.EndID != "" && middle >= page.EndID):
		splitFailure = experimentReadFailure("the store refused a page and its midpoint was outside the open page bounds", err)
	}
	if splitFailure != nil {
		if !keepCompleted {
			return experimentReading{}, splitFailure
		}
		failure := experimentReadFailure(string(source), err)
		if source == experimentReadTies || !slices.Equal(keys, selected.keys) {
			return experimentTieRefusal(failure), nil
		}
		switch source {
		case experimentReadExact:
			read.failExactHours(failure)
		case experimentReadBefore:
			read.failMeasurements(failure, true)
			if read.exact {
				if recheckErr := read.recheckExactTies(ctx, reader, scope, keys, from, to, page, hostFilter); recheckErr != nil {
					read.discardMeasurements(experimentReadFailure(string(experimentRecheckTies), recheckErr))
				}
			}
		default:
			read.discardMeasurements(failure)
		}
		return read.completePage(page, nil), nil
	}
	var split experimentReading
	for _, half := range []telemetry.ExperimentPage{{FirstID: page.FirstID, EndID: middle}, {FirstID: middle, EndID: page.EndID}} {
		next, err := s.readExperimentPage(ctx, r, project, selectionOf, from, to, half, hostFilter)
		if err != nil {
			if selected.labelsOfIssue == nil && !read.exact {
				return experimentReading{}, err
			}
			next = experimentTieRefusal(err)
		}
		split.appendPages(next)
	}
	return split, nil
}

func experimentTieRefusal(failure error) experimentReading {
	return experimentReading{failure: failure, tieFailure: new(failure.Error())}
}

func (read experimentReading) completePage(page telemetry.ExperimentPage, labelsOfIssue map[string][]string) experimentReading {
	read.pagesRead = 1
	if page.FirstID == "" || slices.ContainsFunc(read.ties, func(tie telemetry.ExperimentSessionTie) bool {
		return tie.SessionID == page.FirstID
	}) {
		read.pageStarts = []string{page.FirstID}
	}
	if labelsOfIssue != nil && len(read.ties) > 0 {
		labelsOfTiedIssues := make(map[string][]string)
		for _, tie := range read.ties {
			labelsOfTiedIssues[tie.IssueKey] = labelsOfIssue[tie.IssueKey]
		}
		read.labelTies = []experimentLabelTies{{ties: read.ties, labelsOfIssue: labelsOfTiedIssues}}
		read.ties = nil
	}
	return read
}

const experimentExactBindingChanged = "the exact session hour and tie bindings changed during the read"

type experimentTieBinding struct{ issue, host, session, binding string }

func experimentTieBindings(ties []telemetry.ExperimentSessionTie) map[experimentTieBinding]struct{} {
	bindings := make(map[experimentTieBinding]struct{}, len(ties))
	for _, tie := range ties {
		bindings[experimentTieBinding{tie.IssueKey, tie.Host, tie.SessionID, tie.ScopeBinding}] = struct{}{}
	}
	return bindings
}

func (read *experimentReading) readExactHours(ctx context.Context, reader *telemetry.Reader, scope telemetry.Scope,
	keys []string, from, to time.Time, page telemetry.ExperimentPage, hostFilter string,
) error {
	hours, err := reader.ExperimentExactHours(ctx, scope, keys, from, to, page, hostFilter)
	switch {
	case telemetry.IsCode(err, experimentReadLimit):
		return err
	case err != nil:
		read.failExactHours(experimentReadFailure(string(experimentReadExact), err))
		return nil
	}
	bindings := experimentTieBindings(read.ties)
	for _, hour := range hours {
		key := experimentTieBinding{hour.IssueKey, hour.Host, hour.SessionID, hour.ScopeBinding}
		if _, ok := bindings[key]; !ok {
			read.failExactHours(errors.New(experimentExactBindingChanged))
			return nil
		}
	}
	read.exactHours = hours
	return nil
}

func (read *experimentReading) recheckExactTies(ctx context.Context, reader *telemetry.Reader, scope telemetry.Scope,
	keys []string, from, to time.Time, page telemetry.ExperimentPage, hostFilter string,
) error {
	after, err := reader.ExperimentSessionTies(ctx, scope, keys, from, to, page, hostFilter)
	switch {
	case telemetry.IsCode(err, experimentReadLimit):
		return err
	case err != nil:
		err = experimentReadFailure(string(experimentRecheckTies), err)
	case !maps.Equal(experimentTieBindings(read.ties), experimentTieBindings(after)):
		err = errors.New(experimentExactBindingChanged)
	}
	if err != nil {
		read.discardMeasurements(err)
	}
	return nil
}

func (read *experimentReading) discardMeasurements(err error) {
	read.sums, read.calledBefore = nil, nil
	read.failMeasurements(err, false)
}

func (read *experimentReading) failExactHours(err error) {
	reason := new(err.Error())
	read.recordMeasurementError(err, experimentMeasurementError{hours: reason, exactHours: reason})
}

type experimentMeasurementError struct {
	hours, callsBefore, exactHours *string
}

func (read *experimentReading) failMeasurements(err error, before bool) {
	reason := new(err.Error())
	if before {
		read.recordMeasurementError(err, experimentMeasurementError{callsBefore: reason})
	} else {
		read.recordMeasurementError(err, experimentMeasurementError{hours: reason})
	}
}

func (read *experimentReading) recordMeasurementError(err error, failure experimentMeasurementError) {
	read.failure = err
	read.pageError = failure
	read.measurementErrors = make(map[experimentSessionKey]experimentMeasurementError, len(read.ties))
	for _, tie := range read.ties {
		read.measurementErrors[experimentSessionKey{host: tie.Host, id: tie.SessionID}] = failure
	}
}

func experimentToolsOnly(sum telemetry.ExperimentSessionSum) bool {
	return len(sum.Tools) > 0 && sum.ModelCalls == 0
}

type experimentToolSum struct{ ms, starts uint64 }

type experimentSplit struct {
	hours                               uint64
	edgeHours                           uint64
	exact                               bool
	exactHours                          uint64
	exactPublished, measuredPublished   time.Time
	unmeasured                          uint64
	openMS                              uint64
	parts                               map[string]uint64
	states                              map[string]uint64
	tools                               map[string]experimentToolSum
	usd                                 float64
	modelCalls                          uint64
	unpriced                            uint64
	published                           time.Time
	calledBefore                        bool
	firstHour                           time.Time
	hoursIncomplete, durationsImprecise bool
	toolPresenceImprecise               bool
	measurementError                    experimentMeasurementError
}

func (split *experimentSplit) addSum(sum telemetry.ExperimentSessionSum) {
	split.hours += sum.Hours
	split.edgeHours += sum.EdgeHours
	split.unmeasured += sum.Unmeasured
	if split.firstHour.IsZero() || sum.FirstHour.Before(split.firstHour) {
		split.firstHour = sum.FirstHour
	}
	split.openMS += sum.OpenMS
	for _, state := range sum.States {
		parts, known := experimentStateParts[state.State]
		if !known {
			parts = []string{experimentUnknownPart}
		}
		if split.parts == nil {
			split.parts, split.states = map[string]uint64{}, map[string]uint64{}
		}
		for _, part := range parts {
			split.parts[part] += state.MS
		}
		split.states[state.State] += state.MS
	}
	for _, tool := range sum.Tools {
		split.addTool(tool.Class, tool.MS, tool.Starts)
	}
	split.usd += sum.PricedUSD
	split.modelCalls += sum.ModelCalls
	split.unpriced += sum.Unpriced
	if sum.PublishedAt.After(split.published) {
		split.published = sum.PublishedAt
	}
	if sum.MeasuredPublishedAt.After(split.measuredPublished) {
		split.measuredPublished = sum.MeasuredPublishedAt
	}
}

func (split *experimentSplit) addTool(class string, ms, starts uint64) {
	if split.tools == nil {
		split.tools = map[string]experimentToolSum{}
	}
	held := split.tools[class]
	split.tools[class] = experimentToolSum{ms: held.ms + ms, starts: held.starts + starts}
}

func (split *experimentSplit) merge(other *experimentSplit) {
	split.hours += other.hours
	split.edgeHours += other.edgeHours
	split.exact = split.exact || other.exact
	split.exactHours += other.exactHours
	if other.exactPublished.After(split.exactPublished) {
		split.exactPublished = other.exactPublished
	}
	if other.measurementError.hours == nil && other.measuredPublished.After(split.measuredPublished) {
		split.measuredPublished = other.measuredPublished
	}
	split.unmeasured += other.unmeasured
	split.hoursIncomplete = split.hoursIncomplete || other.hoursIncomplete
	split.durationsImprecise = split.durationsImprecise || other.durationsImprecise
	split.measurementError.hours = cmp.Or(split.measurementError.hours, other.measurementError.hours)
	split.measurementError.exactHours = cmp.Or(split.measurementError.exactHours, other.measurementError.exactHours)
	split.openMS += other.openMS
	for part, ms := range other.parts {
		if split.parts == nil {
			split.parts = map[string]uint64{}
		}
		split.parts[part] += ms
	}
	for state, ms := range other.states {
		if split.states == nil {
			split.states = map[string]uint64{}
		}
		split.states[state] += ms
	}
	for class, tool := range other.tools {
		split.addTool(class, tool.ms, tool.starts)
	}
	split.usd += other.usd
	split.modelCalls += other.modelCalls
	split.unpriced += other.unpriced
	if other.measurementError.hours == nil && other.published.After(split.published) {
		split.published = other.published
	}
}

type experimentGroup struct {
	split           experimentSplit
	sessions        int
	uncosted        int
	withoutRow      int
	unpublished     int
	edgeOnly        int
	unpriced        int
	toolsOnly       int
	unmeasured      int
	costImprecise   bool
	priorCallsError *string
}

func (group *experimentGroup) add(session *experimentSplit) {
	group.sessions++
	group.split.merge(session)
	toolsOnly := len(session.tools) > 0 && session.modelCalls == 0 && !session.calledBefore
	if toolsOnly {
		group.priorCallsError = cmp.Or(group.priorCallsError, session.measurementError.callsBefore)
	}
	hasMetrics := session.hours > session.edgeHours
	if hasMetrics || !session.exact {
		group.costImprecise = group.costImprecise || (session.toolPresenceImprecise && session.modelCalls == 0 && !session.calledBefore)
	}
	hasPublishedHour := session.hours > 0
	if session.exact {
		hasPublishedHour = session.exactHours > 0
		if !hasPublishedHour {
			group.unpublished++
		}
	}
	switch {
	case !hasMetrics && !hasPublishedHour:
		group.withoutRow++
	case !hasMetrics:
		group.edgeOnly++
	case session.unpriced > 0:
		group.unpriced++
	case toolsOnly:
		group.toolsOnly++
	}
	if !hasMetrics || session.unpriced > 0 || toolsOnly {
		group.uncosted++
	}
	if !hasMetrics || session.unmeasured > 0 {
		group.unmeasured++
	}
}

const experimentNoTiedSessions = "the store answered no session of these issues in the window"
const experimentSourcePrecision = "source_precision"

func experimentSplitUnknown(group *experimentGroup) *string {
	if group.sessions == 0 {
		return new(experimentNoTiedSessions)
	}
	if reason := group.split.durationError(); reason != nil {
		return reason
	}
	var causes []string
	if group.withoutRow > 0 {
		causes = append(causes, fmt.Sprintf("%d of %d sessions have no hour row in the window", group.withoutRow, group.sessions))
	}
	if group.edgeOnly > 0 {
		causes = append(causes, experimentEdgeOnlyReason(group))
	}
	if group.split.unmeasured > 0 {
		causes = append(causes, fmt.Sprintf("%d of %d hours carry an empty state list, which is no measured split",
			group.split.unmeasured, group.split.hours-group.split.edgeHours))
	}
	if len(causes) == 0 {
		return nil
	}
	return new(strings.Join(causes, "; ") + ", so the time split is unknown, not lower")
}

func experimentPartsOf(group *experimentGroup, splitUnknown *string) (experimentPartsRead, []experimentUnknownPartRead) {
	var parts experimentPartsRead
	unknown := []experimentUnknownPartRead{}
	fields := reflect.ValueOf(&parts).Elem()
	for index := range fields.NumField() {
		field := fields.Type().Field(index).Name
		name := experimentMember(parts, field)
		switch waits, noFact := experimentPartsWithNoFact[field]; {
		case experimentPartsAwaitingNet[field]:
			unknown = append(unknown, experimentUnknownPartRead{Part: name, Reason: experimentModelNetUnknown})
		case noFact:
			unknown = append(unknown, experimentUnknownPartRead{
				Part: name, Reason: experimentHoursSource + " carries no column and no R6 state for " + waits,
			})
		case splitUnknown != nil:
			unknown = append(unknown, experimentUnknownPartRead{Part: name, Reason: *splitUnknown})
		default:
			fields.Field(index).Set(reflect.ValueOf(new(experimentMilliseconds(group.split.parts[field], 0))))
		}
	}
	return parts, unknown
}

func experimentHoursOf(group *experimentGroup) (hours *uint64, unknown *string) {
	if group.split.exact {
		if reason := group.split.measurementError.exactHours; reason != nil {
			return nil, reason
		}
		if group.unpublished > 0 {
			return nil, experimentHourRowsUnknown(group.unpublished, group.sessions)
		}
		return new(group.split.exactHours), nil
	}
	if unknown := experimentMetricHoursUnknownOf(group); unknown != nil {
		return nil, unknown
	}
	return new(group.split.hours), nil
}

func experimentMetricHoursUnknownOf(group *experimentGroup) *string {
	switch {
	case group.sessions == 0:
		return new(experimentNoTiedSessions)
	case group.split.measurementError.hours != nil:
		return group.split.measurementError.hours
	case group.split.exact && group.withoutRow > 0:
		return experimentHourRowsUnknown(group.withoutRow, group.sessions)
	case group.split.hoursIncomplete:
		return new(experimentSourcePrecision)
	case group.withoutRow > 0:
		return experimentHourRowsUnknown(group.withoutRow, group.sessions)
	}
	return nil
}

func experimentHourRowsUnknown(count, sessions int) *string {
	return new(fmt.Sprintf("%d of %d sessions have no hour row in the window, which is unknown and not idle time", count, sessions))
}

func experimentOpenTimeOf(group *experimentGroup) (openMS *experimentDuration, unknown *string) {
	if unknown := experimentMetricHoursUnknownOf(group); unknown != nil {
		return nil, unknown
	}
	if reason := group.split.durationError(); reason != nil {
		return nil, reason
	}
	if group.edgeOnly > 0 {
		return nil, new(experimentEdgeOnlyReason(group))
	}
	return new(experimentMilliseconds(group.split.openMS, 0)), nil
}

func experimentEdgeOnlyReason(group *experimentGroup) string {
	return fmt.Sprintf("%d of %d sessions have published hours but no row in the millisecond measurement window", group.edgeOnly, group.sessions)
}

func experimentToolsUnknownOf(group *experimentGroup) *string {
	if reason := group.split.durationError(); reason != nil {
		return reason
	}
	switch {
	case group.withoutRow > 0:
		return new(fmt.Sprintf("%d of %d sessions have no hour row in the window, so their tool calls are in none of these tools",
			group.withoutRow, group.sessions))
	case group.edgeOnly > 0:
		return new(experimentEdgeOnlyReason(group))
	default:
		return nil
	}
}

func experimentUSDOf(group *experimentGroup) (*float64, *string) {
	if group.sessions == 0 {
		return nil, new(experimentNoTiedSessions)
	}
	if group.split.measurementError.hours != nil {
		return nil, group.split.measurementError.hours
	}
	if group.costImprecise {
		return nil, new(experimentSourcePrecision)
	}
	if group.priorCallsError != nil {
		return nil, group.priorCallsError
	}
	if group.uncosted == 0 {
		return experimentUSD(new(group.split.usd)), nil
	}
	var causes []string
	for _, cause := range []struct {
		count int
		what  string
	}{
		{group.withoutRow, "no hour in the window"},
		{group.edgeOnly, "published hours but no row in the millisecond measurement window"},
		{group.unpriced, "a model call the store has no price for"},
		{group.toolsOnly, "tool calls and no model call in the window or the hour before it"},
	} {
		if cause.count > 0 {
			causes = append(causes, fmt.Sprintf("%d with %s", cause.count, cause.what))
		}
	}
	return nil, new(fmt.Sprintf("%d of %d sessions have no known cost (%s), so the cost is unknown, not lower",
		group.uncosted, group.sessions, strings.Join(causes, "; ")))
}

func experimentCallsOf(group *experimentGroup) (modelCalls, unpriced *uint64, unknown *string) {
	switch {
	case group.sessions == 0:
		return nil, nil, new(experimentNoTiedSessions)
	case group.split.measurementError.hours != nil:
		return nil, nil, group.split.measurementError.hours
	case group.withoutRow > 0:
		return nil, nil, new(fmt.Sprintf("%d of %d sessions have no hour row in the window, so their call counts are unknown",
			group.withoutRow, group.sessions))
	case group.edgeOnly > 0:
		return nil, nil, new(experimentEdgeOnlyReason(group))
	default:
		return new(group.split.modelCalls), new(group.split.unpriced), nil
	}
}

// experimentNoPartMayInclude is every parts_may_include Dispatch sends: it runs no rule whose
// unread input could have taken a known part's seconds, so no part may include more.
func experimentNoPartMayInclude() []experimentPartMayIncludeRead {
	return []experimentPartMayIncludeRead{}
}

func experimentToolsOf(sum *experimentSplit) []experimentToolRead {
	tools := make([]experimentToolRead, 0, len(sum.tools))
	if sum.durationError() != nil {
		return tools
	}
	for _, class := range slices.Sorted(maps.Keys(sum.tools)) {
		tool := sum.tools[class]
		tools = append(tools, experimentToolRead{Class: class, MS: experimentMilliseconds(tool.ms, 0), Starts: tool.starts})
	}
	return tools
}

func experimentStatesOf(sum *experimentSplit) map[string]experimentDuration {
	states := make(map[string]experimentDuration, len(sum.states))
	if sum.durationError() == nil {
		for name, ms := range sum.states {
			states[name] = experimentMilliseconds(ms, 0)
		}
	}
	return states
}

func (split *experimentSplit) durationError() *string {
	if split.measurementError.hours != nil {
		return split.measurementError.hours
	}
	if split.durationsImprecise {
		return new(experimentSourcePrecision)
	}
	return nil
}

func experimentUnmeasured(group *experimentGroup) *int {
	if group.split.durationError() != nil {
		return nil
	}
	return new(group.unmeasured)
}

type experimentSessionKey struct{ host, id string }

type experimentSums struct {
	total    experimentGroup
	roles    map[string]*experimentGroup
	sessions map[experimentSessionKey]*experimentSplit
	ties     map[experimentSessionKey]telemetry.ExperimentSessionTie
	order    []experimentSessionKey
}

func experimentSumsOf(read experimentReading) *experimentSums {
	sums := &experimentSums{
		roles:    map[string]*experimentGroup{},
		sessions: map[experimentSessionKey]*experimentSplit{},
		ties:     map[experimentSessionKey]telemetry.ExperimentSessionTie{},
	}
	for _, tie := range read.ties {
		key := experimentSessionKey{host: tie.Host, id: tie.SessionID}
		if _, held := sums.ties[key]; held {
			continue
		}
		sums.ties[key] = tie
		sums.sessions[key] = &experimentSplit{
			exact:        read.exact,
			calledBefore: read.calledBefore[key], measurementError: read.measurementErrors[key],
		}
		sums.order = append(sums.order, key)
	}
	for _, hour := range read.exactHours {
		if session := sums.sessions[experimentSessionKey{host: hour.Host, id: hour.SessionID}]; session != nil {
			session.exactHours = hour.Hours
			session.exactPublished = hour.PublishedAt
		}
	}
	for _, sum := range read.sums {
		key := experimentSessionKey{host: sum.Host, id: sum.SessionID}
		session, held := sums.sessions[key]
		if !held {
			continue
		}
		if tie := sums.ties[key]; tie.IssueKey != sum.IssueKey || tie.Version != sum.TieVersion {
			session.measurementError.hours = new("the session hour and tie bindings changed during the read")
			continue
		}
		session.addSum(sum)
	}
	slices.SortFunc(sums.order, func(left, right experimentSessionKey) int {
		if order := strings.Compare(left.id, right.id); order != 0 {
			return order
		}
		return strings.Compare(left.host, right.host)
	})
	for _, key := range sums.order {
		session := sums.sessions[key]
		session.checkPrecision(read.from, read.to, sums.ties[key].FoundBy)
		sums.total.add(session)
		role := sums.ties[key].WorkerRole
		group, held := sums.roles[role]
		if !held {
			group = &experimentGroup{}
			sums.roles[role] = group
		}
		group.add(session)
	}
	return sums
}
func (split *experimentSplit) checkPrecision(from, to time.Time, foundBy string) {
	if !from.Before(to) {
		return
	}
	claimed := foundBy == "claim" || foundBy == "parent"
	first, after := experimentCoveringHours(from, to)
	allHours := uint64(after.Sub(first) / time.Hour)
	if split.measurementError.hours == nil && split.hours < allHours {
		stamp := split.published.Truncate(time.Millisecond)
		// The held view can suppress the partial hour when publication leaves an empty slice.
		leftUnobserved := !from.Equal(first) && !split.firstHour.Equal(first) &&
			(stamp.IsZero() || (stamp.After(first) && !stamp.After(from)))
		split.hoursIncomplete = claimed || leftUnobserved
	}
	if split.measurementError.hours == nil && split.exactHours > split.hours-split.edgeHours {
		split.hoursIncomplete = true
	}
	split.toolPresenceImprecise = claimed || !from.Equal(from.Truncate(time.Millisecond))
	split.durationsImprecise = split.hoursIncomplete || split.toolPresenceImprecise || !to.Equal(to.Truncate(time.Millisecond))
}

const experimentTopSessions = 8

func (sums *experimentSums) roleReads(incomplete *string, withheld bool) []experimentRoleRead {
	keysByRole := make(map[string][]experimentSessionKey, len(sums.roles))
	for _, key := range sums.order {
		name := sums.ties[key].WorkerRole
		keysByRole[name] = append(keysByRole[name], key)
	}
	roles := make([]experimentRoleRead, 0, len(sums.roles))
	for _, name := range slices.Sorted(maps.Keys(sums.roles)) {
		group := sums.roles[name]
		total, cost, _ := experimentTotalsOf(group, nil)
		var sessionsUnknown *experimentSessionCountUnknown
		if incomplete != nil {
			total.Sessions, total.Unmeasured = nil, nil
			code := "membership_refused"
			if withheld {
				code = "page_withheld"
			}
			sessionsUnknown = &experimentSessionCountUnknown{Reason: code, Detail: *incomplete}
		}
		roles = append(roles, experimentRoleRead{
			Role: name, Sessions: total.Sessions, SessionsUnknown: sessionsUnknown, Hours: total.Hours, HoursUnknown: total.HoursUnknown,
			Parts: total.Parts, PartsUnknown: total.PartsUnknown, PartsMayInclude: total.PartsMayInclude,
			States: experimentStatesOf(&group.split), Tools: total.Tools, ToolsUnknown: total.ToolsUnknown, ToolsWorkUnknown: total.ToolsWorkUnknown,
			USD: cost.USD, USDUnknown: cost.USDUnknown, ModelCalls: cost.ModelCalls, Unpriced: cost.Unpriced,
			CallsUnknown: cost.CallsUnknown, Unmeasured: total.Unmeasured, Top: sums.topSessions(keysByRole[name]),
		})
	}
	return roles
}

func (sums *experimentSums) topSessions(keys []experimentSessionKey) []experimentSessionRead {
	// Keys arrive sorted by session ID and host. Keep that order for equal work.
	slices.SortStableFunc(keys, func(left, right experimentSessionKey) int {
		l, r := sums.sessions[left], sums.sessions[right]
		lKnown := l.hours > l.edgeHours && l.unmeasured == 0 && l.durationError() == nil
		rKnown := r.hours > r.edgeHours && r.unmeasured == 0 && r.durationError() == nil
		switch {
		case lKnown && rKnown:
			return cmp.Compare(r.parts["Work"], l.parts["Work"])
		case lKnown:
			return -1
		case rKnown:
			return 1
		default:
			return 0
		}
	})
	return sums.sessionReads(keys[:min(len(keys), experimentTopSessions)])
}

func (sums *experimentSums) sessionReads(keys []experimentSessionKey) []experimentSessionRead {
	reads := make([]experimentSessionRead, 0, len(keys))
	for _, key := range keys {
		tie, split := sums.ties[key], sums.sessions[key]
		one := &experimentGroup{}
		one.add(split)
		parts, unknown := experimentPartsOf(one, experimentSplitUnknown(one))
		hours, hoursUnknown := experimentHoursOf(one)
		openMS, openMSUnknown := experimentOpenTimeOf(one)
		usd, usdUnknown := experimentUSDOf(one)
		modelCalls, unpriced, callsUnknown := experimentCallsOf(one)
		reads = append(reads, experimentSessionRead{
			Host: tie.Host, SessionID: tie.SessionID, IssueKey: tie.IssueKey, Role: tie.WorkerRole,
			FoundBy: tie.FoundBy, StartedAt: tie.StartedAt, EndedAt: tie.EndedAt, TieVersion: tie.Version,
			Hours: hours, HoursUnknown: hoursUnknown, OpenMS: openMS, OpenMSUnknown: openMSUnknown, Parts: parts, PartsUnknown: unknown,
			PartsMayInclude: experimentNoPartMayInclude(), States: experimentStatesOf(split), Tools: experimentToolsOf(split),
			ToolsUnknown: experimentToolsUnknownOf(one), ToolsWorkUnknown: new(experimentToolWorkUnknown),
			USD: usd, USDUnknown: usdUnknown, ModelCalls: modelCalls, Unpriced: unpriced, CallsUnknown: callsUnknown,
		})
	}
	return reads
}

func (sums *experimentSums) hosts() ([]string, *string) {
	hosts := map[string]struct{}{}
	missingHost := false
	for key := range sums.ties {
		if key.host == "" {
			missingHost = true
			continue
		}
		hosts[key.host] = struct{}{}
	}
	var unknown *string
	switch {
	case missingHost:
		unknown = new("a tied session of the experiment has no host")
	case len(hosts) == 0:
		unknown = new("the experiment has no tied session in the window, so it has no known host")
	}
	return nonNil(slices.Sorted(maps.Keys(hosts))), unknown
}

func experimentPublication(at time.Time) *string {
	if at.IsZero() {
		return nil
	}
	return new(at.UTC().Format(time.RFC3339Nano))
}

// experimentPublishedAt is the instant of a publication made at at, or nil for the zero time,
// which names none.
func experimentPublishedAt(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return new(at.UTC())
}

func experimentMissingPublication(unpublished, sessions int) string {
	return fmt.Sprintf("%d of %d sessions have no hour the store has published in the window", unpublished, sessions)
}

func experimentSourceReads(status telemetryStatus, read experimentReading, sums *experimentSums,
	merges, grades, record experimentSourceRead, to, now time.Time,
) experimentSourcesRead {
	var hours, calls experimentSourceRead
	incomplete := read.incompleteReason()
	switch {
	case status.State != telemetryConfigured:
		hours.Reason = status.Note
		calls = hours
	case read.pagesRead == 0:
		hours.Reason = cmp.Or(incomplete, new("no session hours were read for the window"))
		calls = hours
	default:
		split := &sums.total.split
		hourPublished, callPublished := split.published, split.published
		callError := cmp.Or(split.measurementError.hours, read.pageError.hours)
		hourError := callError
		hourObserved := read.heldHoursAt
		if read.exact {
			hourPublished, callPublished = split.exactPublished, split.measuredPublished
			hourError = cmp.Or(split.measurementError.exactHours, read.pageError.exactHours)
			hourObserved = read.exactHoursAt
		}
		var reasons []string
		if incomplete != nil {
			reasons = append(reasons, *incomplete)
		}
		if sums.total.sessions == 0 {
			reasons = append(reasons, "no tied sessions were read, so there is no session-hour publication for the window")
		}
		hourLag, callLag := sums.publicationLag(to, now)
		sourceOf := func(observed, published time.Time, failure *string, lagging int) (experimentSourceRead, []string) {
			details := slices.Clone(reasons)
			if failure != nil {
				details = append(details, *failure)
			}
			if lagging > 0 {
				details = append(details, fmt.Sprintf("%d of %d sessions were last published before the end of their work in the window, "+
					"so their later work is in none of these numbers", lagging, sums.total.sessions))
			}
			var observedAt *time.Time
			if !observed.IsZero() {
				observedAt = &observed
			}
			return experimentSourceRead{
				ObservedAt: observedAt, Version: experimentPublication(published), PublishedAt: experimentPublishedAt(published),
			}, details
		}
		var hourReasons, callReasons []string
		hours, hourReasons = sourceOf(hourObserved, hourPublished, hourError, hourLag)
		calls, callReasons = sourceOf(read.heldHoursAt, callPublished, callError, callLag)
		if callError == nil && sums.total.withoutRow > 0 {
			callReasons = append(callReasons, experimentMissingPublication(sums.total.withoutRow, sums.total.sessions))
		}
		unpublished := sums.total.withoutRow
		if read.exact {
			unpublished = sums.total.unpublished
		}
		if hourError == nil && unpublished > 0 && (read.exact || !split.hoursIncomplete) {
			hourReasons = append(hourReasons, experimentMissingPublication(unpublished, sums.total.sessions))
		}
		if sums.total.edgeOnly > 0 && (callError == nil || !read.exact) {
			edgeOnly := experimentEdgeOnlyReason(&sums.total)
			callReasons = append(callReasons, edgeOnly)
			if !read.exact && !split.durationsImprecise {
				hourReasons = append(hourReasons, edgeOnly)
			}
		}
		if hourError == nil {
			if split.hoursIncomplete && !read.exact {
				hours.Version, hours.PublishedAt = nil, nil
			}
			if split.durationsImprecise {
				hourReasons = append(hourReasons, experimentSourcePrecision)
			}
		}
		if len(hourReasons) > 0 {
			hours.Reason = new(strings.Join(hourReasons, "; "))
		}
		if len(callReasons) > 0 {
			calls.Reason = new(strings.Join(callReasons, "; "))
		}
	}
	if calls.Reason == nil {
		calls.Reason = sums.total.priorCallsError
	}
	return experimentSourcesRead{Sessions: hours, Calls: calls, Merges: merges, Grades: grades, Record: record}
}

func (sums *experimentSums) publicationLag(to, now time.Time) (hourLag, callLag int) {
	if now.Before(to) {
		to = now
	}
	for _, key := range sums.order {
		split := sums.sessions[key]
		end := to
		if ended := sums.ties[key].EndedAt; ended != nil && ended.Before(end) {
			end = *ended
		}
		if !split.exact {
			if split.hours > 0 && split.published.Before(end) {
				hourLag++
				callLag++
			}
			continue
		}
		hoursBehind := split.exactHours > 0 && split.exactPublished.Before(end)
		if hoursBehind {
			hourLag++
		}
		if split.measurementError.hours != nil {
			continue
		}
		if split.measuredPublished.IsZero() {
			if split.hours == split.edgeHours && hoursBehind {
				callLag++
			}
		} else if split.measuredPublished.Before(end) {
			callLag++
		}
	}
	return hourLag, callLag
}

func (s *server) getProjectExperimentActivity(w http.ResponseWriter, r *http.Request) {
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	label := r.PathValue("label")
	query := v2Query[experimentActivityV2Query](r)
	from, to, ok := experimentWindowOf(w, r, query.From, query.To)
	if !ok {
		return
	}
	id, named := experimentOfLabel(label)
	if !named {
		writeError(w, r, apicode.InvalidQuery, experimentNoID)
		return
	}
	ctx := r.Context()
	viewer, err := s.experimentViewer(ctx, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	keys, err := s.experimentLabelKeys(ctx, viewer, project, label)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(keys) == 0 {
		writeError(w, r, apicode.NotFound, "no issue of "+project+" this caller may read carries the label "+label)
		return
	}
	delivered, merges := s.experimentMergesRead(ctx, project, id, from, to)
	graded, grades := s.experimentGradesRead(ctx, project, id, from, to)
	record, recordAt, recordVersion, recordReason := s.experimentRecord(ctx, id, from, to)
	recordSource := experimentSourceRead{ObservedAt: recordAt, Reason: recordReason}
	if recordVersion != nil {
		recordSource.Version, recordSource.PublishedAt = experimentPublication(*recordVersion), experimentPublishedAt(*recordVersion)
	}
	var read experimentReading
	var readErr error
	if s.telemetry != nil {
		read, readErr = s.readExperimentWindow(ctx, r, project,
			func(ctx context.Context, viewer model.Viewer) (experimentSelection, error) {
				keys, err := s.experimentLabelKeys(ctx, viewer, project, label)
				return experimentSelection{keys: keys}, err
			}, from, to, "")
	}
	readStatus := telemetryStatusOf(s.telemetry, readErr)
	sums := experimentSumsOf(read)
	incomplete := read.incompleteReason()
	total, cost, splitUnknown := experimentTotalsOf(&sums.total, cmp.Or(readStatus.Note, incomplete))
	if cost.CallsUnknown == nil {
		cost.CallsUnknown = sums.total.priorCallsError
		if cost.CallsUnknown == nil && sums.total.costImprecise {
			cost.CallsUnknown = new(experimentSourcePrecision)
		}
		if cost.CallsUnknown == nil {
			cost.Uncosted = new(sums.total.uncosted)
		} else {
			cost.ModelCalls, cost.Unpriced = nil, nil
		}
	}
	var workMS *uint64
	if total.Parts.Work != nil {
		workMS = new(sums.total.split.parts["Work"])
	}
	perProof := experimentPerProofOf(delivered, workMS, splitUnknown, cost.USD, cost.USDUnknown)

	hosts, hostUnknown := sums.hosts()
	var others experimentReading
	var othersErr error
	if readStatus.State == telemetryConfigured && incomplete == nil && hostUnknown == nil {
		others, othersErr = s.readExperimentOthers(ctx, r, project, label, from, to, hosts)
		others.ties = slices.DeleteFunc(others.ties, func(tie telemetry.ExperimentSessionTie) bool {
			_, selected := sums.ties[experimentSessionKey{host: tie.Host, id: tie.SessionID}]
			return selected
		})
	}
	status := telemetryStatusOf(s.telemetry, cmp.Or(readErr, read.failure, othersErr, others.failure))
	notes := experimentNotes(telemetryStatusOf(s.telemetry, cmp.Or(readErr, read.failure)), sums, incomplete)
	othersGap := others.incompleteReason()
	if othersErr != nil {
		othersGap = telemetryStatusOf(s.telemetry, othersErr).Note
	}
	othersRead, otherMeasurementFailure := experimentOthersOf(hosts, others, cmp.Or(readStatus.Note, incomplete, othersGap, hostUnknown))
	sources := experimentSourceReads(readStatus, read, sums, merges, grades, recordSource, to, s.clock().Now().UTC())
	otherSourceReason := othersGap
	if otherSourceReason == nil && others.failure != nil {
		otherSourceReason = new(others.failure.Error())
	}
	otherSourceReason = cmp.Or(otherSourceReason, otherMeasurementFailure)
	if otherSourceReason != nil {
		notes = append(notes, *otherSourceReason)
		for _, source := range []*experimentSourceRead{&sources.Sessions, &sources.Calls} {
			if source.Reason == nil {
				source.Reason = otherSourceReason
			} else {
				source.Reason = new(*source.Reason + ". " + *otherSourceReason)
			}
		}
	}
	answer := experimentActivityRead{
		Experiment: new(id),
		Label:      label,
		Window:     experimentWindowRead{From: from, To: to},
		Issues:     experimentIssuesRead{Count: len(keys), Keys: keys},
		Telemetry:  status,
		Pages:      read.pageSummary(),
		Delivered:  delivered,
		Grades:     graded,
		Record:     record,
		Total:      total,
		Roles:      sums.roleReads(incomplete, read.withheldPages > 0),
		Cost:       cost,
		PerProof:   perProof,
		Others:     othersRead,
		Sources:    sources,
		Notes:      notes,
	}
	if slices.Contains(query.Include, experimentIncludeSessions) {
		sessions := sums.sessionReads(sums.order)
		answer.Sessions = &sessions
	}
	WriteJSON(w, http.StatusOK, answer)
}

func experimentTotalsOf(group *experimentGroup, unavailable *string) (experimentTotalRead, experimentCostRead, *string) {
	total := experimentTotalRead{
		Tools: []experimentToolRead{}, ToolsWorkUnknown: new(experimentToolWorkUnknown),
		PartsMayInclude: experimentNoPartMayInclude(),
	}
	var cost experimentCostRead
	splitUnknown := unavailable
	if unavailable != nil {
		total.SessionsUnknown, total.HoursUnknown, total.OpenMSUnknown, total.ToolsUnknown = unavailable, unavailable, unavailable, unavailable
		cost.USDUnknown, cost.CallsUnknown = unavailable, unavailable
	} else {
		splitUnknown = experimentSplitUnknown(group)
		total.OpenMS, total.OpenMSUnknown = experimentOpenTimeOf(group)
		total.Tools, total.ToolsUnknown = experimentToolsOf(&group.split), experimentToolsUnknownOf(group)
		if group.sessions == 0 {
			total.SessionsUnknown, total.ToolsUnknown = total.OpenMSUnknown, total.OpenMSUnknown
		} else {
			total.Sessions, total.Unmeasured = new(group.sessions), experimentUnmeasured(group)
		}
		total.Hours, total.HoursUnknown = experimentHoursOf(group)
		cost.USD, cost.USDUnknown = experimentUSDOf(group)
		cost.ModelCalls, cost.Unpriced, cost.CallsUnknown = experimentCallsOf(group)
	}
	total.Parts, total.PartsUnknown = experimentPartsOf(group, splitUnknown)
	return total, cost, splitUnknown
}

func (s *server) readExperimentOthers(
	ctx context.Context, r *http.Request, project, label string, from, to time.Time, hosts []string,
) (experimentReading, error) {
	selectionOf := func(ctx context.Context, viewer model.Viewer) (experimentSelection, error) {
		keys, err := s.experimentOtherKeys(ctx, viewer, project, label)
		return experimentSelection{keys: keys}, err
	}
	others := experimentReading{from: from, to: to}
	for _, host := range hosts {
		read, err := s.readExperimentWindow(ctx, r, project, selectionOf, from, to, host)
		if err != nil {
			return experimentReading{}, err
		}
		others.appendPages(read)
	}
	return others, nil
}

func experimentOthersOf(hosts []string, others experimentReading, unknown *string) (experimentOthersRead, *string) {
	read := experimentOthersRead{Hosts: hosts, Tools: []experimentToolRead{}, ToolsWorkUnknown: new(experimentToolWorkUnknown)}
	if unknown != nil {
		read.SessionsUnknown, read.USDUnknown, read.ToolsUnknown = unknown, unknown, unknown
		return read, nil
	}
	sideways := experimentSumsOf(others)
	read.Sessions = new(sideways.total.sessions)
	read.USD, read.USDUnknown = experimentUSDOf(&sideways.total)
	read.Tools, read.ToolsUnknown = experimentToolsOf(&sideways.total.split), experimentToolsUnknownOf(&sideways.total)
	return read, sideways.total.split.measurementError.hours
}

func experimentNotes(status telemetryStatus, sums *experimentSums, incomplete *string) []string {
	notes := []string{}
	if status.Note != nil {
		notes = append(notes, *status.Note)
	}
	if status.State != telemetryConfigured {
		return notes
	}
	if incomplete != nil {
		notes = append(notes, *incomplete)
	} else if sums.total.sessions == 0 {
		notes = append(notes, experimentNoTiedSessions)
	}
	if sums.total.withoutRow > 0 && !sums.total.split.hoursIncomplete {
		notes = append(notes, fmt.Sprintf("%d of %d sessions have no hour in the window: "+
			"the store has built none, which is unknown and not idle time", sums.total.withoutRow, sums.total.sessions))
	}
	if sums.total.edgeOnly > 0 {
		notes = append(notes, experimentEdgeOnlyReason(&sums.total))
	}
	if sums.total.split.unmeasured > 0 {
		notes = append(notes, fmt.Sprintf("%d of %d hours carry an empty state list, which is no measured split, "+
			"so the time split reads unknown", sums.total.split.unmeasured, sums.total.split.hours-sums.total.split.edgeHours))
	}
	return notes
}

const experimentNoProof = "no delivered proof in the window"

func experimentPerProofOf(
	delivered experimentDeliveredRead, work *uint64, workUnknown *string, usd *float64, usdUnknown *string,
) experimentPerProofRead {
	read := experimentPerProofRead{Proofs: delivered.Proofs}
	switch {
	case delivered.Proofs == nil:
		read.WorkMSReason, read.USDReason = delivered.Reason, delivered.Reason
		return read
	case *delivered.Proofs == 0:
		read.WorkMSReason, read.USDReason = new(experimentNoProof), new(experimentNoProof)
		return read
	}
	if work != nil {
		read.WorkMS = new(*work / uint64(*delivered.Proofs))
	} else {
		read.WorkMSReason = workUnknown
	}
	if usd != nil {
		read.USD = experimentUSD(new(*usd / float64(*delivered.Proofs)))
	} else {
		read.USDReason = usdUnknown
	}
	return read
}

func (s *server) listProjectExperiments(w http.ResponseWriter, r *http.Request) {
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	query := v2Query[experimentsV2Query](r)
	from, to, ok := experimentWindowOf(w, r, query.From, query.To)
	if !ok {
		return
	}
	ctx := r.Context()
	viewer, err := s.experimentViewer(ctx, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	labels, keysOfLabel, err := s.experimentProjectLabels(ctx, viewer, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var read experimentReading
	var readErr error
	if s.telemetry != nil && len(labels) > 0 {
		read, readErr = s.readExperimentWindow(ctx, r, project,
			func(ctx context.Context, viewer model.Viewer) (experimentSelection, error) {
				_, keysByLabel, err := s.experimentProjectLabels(ctx, viewer, project)
				if err != nil {
					return experimentSelection{}, err
				}
				labelsOfIssue := map[string][]string{}
				for label, keys := range keysByLabel {
					for _, key := range keys {
						labelsOfIssue[key] = append(labelsOfIssue[key], label)
					}
				}
				return experimentSelection{keys: slices.Sorted(maps.Keys(labelsOfIssue)), labelsOfIssue: labelsOfIssue}, nil
			}, from, to, "")
	}
	status := telemetryStatusOf(s.telemetry, cmp.Or(readErr, read.failure))
	incomplete := read.incompleteReason()
	unavailable := cmp.Or(status.Note, incomplete)
	sessionsOfLabel := map[string]map[experimentSessionKey]struct{}{}
	for _, page := range read.labelTies {
		for _, tie := range page.ties {
			session := experimentSessionKey{host: tie.Host, id: tie.SessionID}
			for _, label := range page.labelsOfIssue[tie.IssueKey] {
				sessions := sessionsOfLabel[label]
				if sessions == nil {
					sessions = map[experimentSessionKey]struct{}{}
					sessionsOfLabel[label] = sessions
				}
				sessions[session] = struct{}{}
			}
		}
	}
	rows := make([]experimentLabelRead, 0, len(labels))
	for _, label := range labels {
		count := len(sessionsOfLabel[label])
		if count == 0 {
			continue
		}
		row := experimentLabelRead{Label: label, Issues: len(keysOfLabel[label])}
		if id, named := experimentOfLabel(label); named {
			row.Experiment = new(id)
		}
		if unavailable != nil {
			row.SessionsUnknown = unavailable
		} else {
			row.Sessions = new(count)
		}
		rows = append(rows, row)
	}
	var totalUnknown *experimentSessionCountUnknown
	switch {
	case incomplete != nil:
		totalUnknown = &experimentSessionCountUnknown{Reason: "membership_refused", Detail: *incomplete}
	case readErr != nil:
		totalUnknown = &experimentSessionCountUnknown{Reason: "membership_refused", Detail: *status.Note}
	case len(rows) < len(labels):
		unverified := len(labels) - len(rows)
		var detail string
		switch {
		case status.Note != nil:
			detail = *status.Note
		case unverified == 1:
			detail = "1 linked experiment candidate has no confirmed session in this window"
		default:
			detail = fmt.Sprintf("%d linked experiment candidates have no confirmed session in this window", unverified)
		}
		totalUnknown = &experimentSessionCountUnknown{Reason: "unverified_candidate", Detail: detail}
	}
	paged := pageOf(rows, query.pageQuery)
	result := logPage[experimentLabelRead]{Items: paged.Items, Limit: paged.Limit, Offset: paged.Offset}
	if totalUnknown == nil {
		result.Total = new(paged.Total)
	}
	WriteJSON(w, http.StatusOK, experimentLabelsRead{
		logPage: result, TotalUnknown: totalUnknown,
		Window: experimentWindowRead{From: from, To: to}, Telemetry: status, Pages: read.pageSummary(),
	})
}
