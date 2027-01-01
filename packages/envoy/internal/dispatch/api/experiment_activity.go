package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	experimentLabelPrefix = "experiment:"

	experimentWindowMax = 7 * 24 * time.Hour

	experimentPagesAtOnce = 4
)

var experimentWindowDaysText = core.CountInWords(core.WholeDurationUnits(experimentWindowMax, 24*time.Hour), "day")

var experimentPieceHoursText = core.CountInWords(core.WholeDurationUnits(experimentPieceMax, time.Hour), "hour")

const (
	experimentTiesSource  = "events.experiment_session_ties_public"
	experimentHoursSource = "events.experiment_session_hours_public"
)

const experimentMembershipNotProved = "membership_not_proved"

const experimentMembershipUnknown = "the store does not yet show whether its records of which sessions belong to the experiment are complete, so a sum over its sessions could leave some out"

const experimentUnattributedTime = "time also tied to an issue not proved to be in the project is left out"

func experimentMembershipReason(coverage core.ExperimentMembershipCoverage, to time.Time) *string {
	for _, through := range []time.Time{coverage.Memberships, coverage.Experiment} {
		if through.IsZero() || through.Before(to) {
			return new(experimentMembershipUnknown)
		}
	}
	return nil
}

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

const experimentWaitCauseUnknown = "the store does not yet show whether its records of asks to people and of lost time are complete, and a missing record would move time from one wait cause to another"

const experimentToolWorkUnknown = "session hours give no tool work by class"

var experimentPartsAwaitingNet = map[string]bool{"ModelWork": true, "FailedRequestInModel": true}

var experimentMeasuredParts = map[string]bool{
	"Work": true, "Waiting": true, "Stalled": true, "Interrupted": true,
	"OutsideClassifier": true, "ResidualGap": true, experimentUnknownPart: true,
}

var experimentWaitCauseParts = map[string]bool{
	"BuildWait": true, "CIWait": true, "MergeQueueWait": true, "PersonWait": true,
	"RefusedModelCall": true, "FailedModelRequest": true, "AgentWait": true, "CommandWait": true,
	"Idle": true, "InterruptedOther": true, "CauseUnknown": true,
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
	TopUnknown       *string                        `json:"top_unknown"`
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
	Experiment *string                 `json:"experiment"`
	Label      string                  `json:"label"`
	Window     experimentWindowRead    `json:"window"`
	Issues     experimentIssuesRead    `json:"issues"`
	Telemetry  core.TelemetryStatus    `json:"telemetry"`
	Pages      experimentPagesRead     `json:"pages"`
	Delivered  experimentDeliveredRead `json:"delivered"`
	Grades     experimentGradesRead    `json:"grades"`
	Record     *experimentRecordRead   `json:"record"`
	Total      experimentTotalRead     `json:"total"`
	Roles      []experimentRoleRead    `json:"roles" nullable:"false"`
	Cost       experimentCostRead      `json:"cost"`
	PerProof   experimentPerProofRead  `json:"per_proof"`
	Others     experimentOthersRead    `json:"others"`
	Sources    experimentSourcesRead   `json:"sources"`
	Notes      []string                `json:"notes" nullable:"false"`
}

type experimentCacheRead struct {
	State      string     `json:"state" enum:"live,hit,withheld"`
	Generation *uint64    `json:"generation"`
	Cutoff     *time.Time `json:"cutoff"`
}

type experimentLabelRead struct {
	Label               string                   `json:"label"`
	Experiment          *string                  `json:"experiment"`
	Issues              int                      `json:"issues"`
	SessionCount        *int                     `json:"session_count"`
	SessionCountUnknown *string                  `json:"session_count_unknown"`
	Cache               *experimentCacheRead     `json:"cache"`
	Numbers             *experimentActivityRead  `json:"numbers,omitempty"`
	Sessions            *[]experimentSessionRead `json:"sessions,omitempty"`
}

type experimentLabelsRead struct {
	core.LogPage[experimentLabelRead]
	TotalUnknown *experimentSessionCountUnknown `json:"total_unknown"`
	Window       experimentWindowRead           `json:"window"`
	Telemetry    core.TelemetryStatus           `json:"telemetry"`
	Pages        experimentPagesRead            `json:"pages"`
}

type activityV2Query struct {
	core.PageQuery
	Project string     `query:"project" required:"true"`
	From    *time.Time `query:"from" required:"true" exact_time:"true"`
	To      *time.Time `query:"to" required:"true" exact_time:"true"`
	By      string     `query:"by" required:"true" enum:"experiment"`
	Label   []string   `query:"label"`
	Include []string   `query:"include,comma" enum:"numbers,sessions"`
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

// experimentMicroUSD rounds a cost of whole pico-dollars once, half away from zero, to whole
// micro-dollars, the unit Dispatch sends. A nil cost stays unknown.
func experimentMicroUSD(pico *big.Int) *big.Int {
	if pico == nil {
		return nil
	}
	return experimentHalfAway(pico, 1_000_000)
}

// experimentDollars writes whole micro-dollars as the float64 nearest their value in dollars, so
// the JSON number reads back as exactly that many millionths. A nil amount stays unknown.
func experimentDollars(micros *big.Int) *float64 {
	if micros == nil {
		return nil
	}
	dollars, _ := new(big.Rat).SetFrac(micros, big.NewInt(1_000_000)).Float64()
	return &dollars
}

// experimentHalfAway divides n by a positive divisor in integers, rounding half away from zero.
func experimentHalfAway(n *big.Int, divisor int64) *big.Int {
	d := big.NewInt(divisor)
	quotient, remainder := new(big.Int).QuoRem(n, d, new(big.Int))
	if remainder.Lsh(remainder.Abs(remainder), 1).Cmp(d) >= 0 {
		quotient.Add(quotient, big.NewInt(int64(n.Sign())))
	}
	return quotient
}

// experimentPicoSum adds two pico-dollar sums, nil reading as 0, into a new value: splits are
// copied, so a sum one of them holds is never changed in place.
func experimentPicoSum(held, more *big.Int) *big.Int {
	sum := new(big.Int)
	if held != nil {
		sum.Set(held)
	}
	if more != nil {
		sum.Add(sum, more)
	}
	return sum
}

const (
	experimentIncludeNumbers  = "numbers"
	experimentIncludeSessions = "sessions"
	experimentLabelsMax       = 2
)

func experimentWindowOf(w http.ResponseWriter, r *http.Request, from, to *time.Time) (time.Time, time.Time, bool) {
	switch {
	case from == nil:
		core.WriteError(w, r, apicode.InvalidInput, "from is required: the window's start, an RFC3339 time, included")
		return time.Time{}, time.Time{}, false
	case to == nil:
		core.WriteError(w, r, apicode.InvalidInput, "to is required: the window's end, an RFC3339 time, excluded")
		return time.Time{}, time.Time{}, false
	case !from.Before(*to):
		core.WriteError(w, r, apicode.InvalidInput, "to must be after from")
		return time.Time{}, time.Time{}, false
	case to.Sub(*from) > experimentWindowMax:
		core.WriteError(w, r, apicode.InvalidInput, "to must be at most "+experimentWindowDaysText+
			" after from, and this window is "+to.Sub(*from).String())
		return time.Time{}, time.Time{}, false
	}
	return from.UTC(), to.UTC(), true
}

// experimentLabelsOf checks the labels a request names: at most experimentLabelsMax, each once, each
// experiment:<id> with an ID of the rule.
func experimentLabelsOf(w http.ResponseWriter, r *http.Request, labels []string) ([]string, bool) {
	if len(labels) > experimentLabelsMax {
		core.WriteError(w, r, apicode.CapExceeded, fmt.Sprintf("label is given %d times; its cap is %d labels", len(labels), experimentLabelsMax))
		return nil, false
	}
	for index, label := range labels {
		if _, named := experimentOfLabel(label); !named {
			core.WriteError(w, r, apicode.InvalidInput, "label "+strconv.Quote(label)+": "+experimentNoID)
			return nil, false
		}
		if slices.Contains(labels[:index], label) {
			core.WriteError(w, r, apicode.InvalidInput, "label "+strconv.Quote(label)+" is given twice")
			return nil, false
		}
	}
	return slices.Sorted(slices.Values(labels)), true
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
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return model.Viewer{}, core.ErrNoAdmittedCaller
	}
	return s.ViewerOf(ctx, caller)
}

func (s *server) checkExperimentProjectPublication(r *http.Request, project string, revoked bool) error {
	if revoked {
		return core.Errorf(apicode.ProjectNotFound, "project not found")
	}
	request, err := s.experimentItemRequest(r, experimentCacheKey{project: project})
	if err != nil {
		return err
	}
	if err := s.checkExperimentCaller(r, request); err != nil {
		return err
	}
	_, err = s.experimentCacheSelect(r.Context(), request, false)
	return err
}

var errExperimentOutOfReach = errors.New("api: the experiment's project left the caller's reach")

func (s *server) experimentLabelKeys(ctx context.Context, viewer model.Viewer, project, label string) ([]string, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `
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
	rows, err := s.Deps.Store.Pool.Query(ctx, `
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
	rows, err := s.Deps.Store.Pool.Query(ctx, `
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
	credited          bool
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
	return experimentPagesRead{Read: read.pagesRead, SessionIDs: checkkit.NonNilStrings(read.pageStarts)}
}

func (read experimentReading) projectRevoked() bool {
	return read.accessDenied || read.withheldPages > 0
}

// incompleteReason is why the read is not whole. Each route refuses a read the caller lost the
// project during (projectRevoked) before it sends any of it, so that reason only keeps the read out
// of the cache and of the counts.
func (read experimentReading) incompleteReason() *string {
	if read.projectRevoked() {
		return new("the caller could no longer read the project")
	}
	return read.tieFailure
}

type experimentSelection struct {
	keys          []string
	labelsOfIssue map[string][]string
}

type experimentSelectionOf func(ctx context.Context, viewer model.Viewer) (experimentSelection, error)

type experimentSelect func(context.Context) (telemetry.Scope, experimentSelection, error)

type experimentLabelTies struct {
	ties          []telemetry.ExperimentSessionTie
	labelsOfIssue map[string][]string
}

func (s *server) experimentSelect(r *http.Request, project string, selectionOf experimentSelectionOf) experimentSelect {
	return func(ctx context.Context) (telemetry.Scope, experimentSelection, error) {
		return selectExperiment(ctx, project, selectionOf, func(ctx context.Context) (model.Viewer, error) {
			return s.experimentViewer(ctx, r)
		})
	}
}

func selectExperiment(ctx context.Context, project string, selectionOf experimentSelectionOf,
	viewerOf func(context.Context) (model.Viewer, error),
) (telemetry.Scope, experimentSelection, error) {
	viewer, err := viewerOf(ctx)
	if err != nil {
		return telemetry.Scope{}, experimentSelection{}, err
	}
	if !viewer.Reads(project) {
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
	return s.readExperimentWindowOf(ctx, s.experimentSelect(r, project, selectionOf), from, to, hostFilter)
}

func (s *server) readExperimentWindowOf(ctx context.Context, selectIssues experimentSelect, from, to time.Time, hostFilter string) (experimentReading, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	current := selectIssues
	selectIssues = func(ctx context.Context) (telemetry.Scope, experimentSelection, error) {
		if errors.Is(context.Cause(ctx), errExperimentOutOfReach) {
			return telemetry.Scope{}, experimentSelection{}, errExperimentOutOfReach
		}
		scope, selected, err := current(ctx)
		if errors.Is(err, errExperimentOutOfReach) {
			cancel(err)
		}
		return scope, selected, err
	}
	scope, selected, err := selectIssues(ctx)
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
	pages, err := s.Telemetry.ExperimentPageBounds(ctx, scope, selected.keys, from, to, hostFilter)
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
			if errors.Is(context.Cause(ctx), errExperimentOutOfReach) {
				return experimentReading{accessDenied: true}, nil
			}
			return experimentReading{}, experimentReadFailure("could not start a concurrent session page read", err)
		}
		group.Go(func() error {
			pageRead, err := s.readExperimentPageOf(readCtx, selectIssues, from, to, page, hostFilter)
			if err != nil && (selected.labelsOfIssue != nil || s.Telemetry.ExactExperimentHours()) {
				reads[index] = experimentTieRefusal(err)
				return nil
			}
			reads[index] = pageRead
			return err
		})
	}
	if err := group.Wait(); errors.Is(context.Cause(ctx), errExperimentOutOfReach) {
		read.accessDenied = true
	} else if err != nil {
		return experimentReading{}, err
	}
	var ties, sums, hours int
	for _, page := range reads {
		ties += len(page.ties)
		sums += len(page.sums)
		hours += len(page.exactHours)
	}
	read.ties = slices.Grow(read.ties, ties)
	read.sums = slices.Grow(read.sums, sums)
	read.exactHours = slices.Grow(read.exactHours, hours)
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

type experimentReadError struct {
	reason string
	cause  error
}

func (e experimentReadError) Error() string { return e.reason }
func (e experimentReadError) Unwrap() error { return e.cause }

func experimentReadFailure(reason string, err error) error {
	var refused *telemetry.Error
	if errors.As(err, &refused) {
		reason = fmt.Sprintf("%s: clickhouse answered %d (exception %d)", reason, refused.Status, refused.Code)
	}
	return experimentReadError{reason: reason, cause: err}
}

func (s *server) readExperimentPage(
	ctx context.Context, r *http.Request, project string, selectionOf experimentSelectionOf, from, to time.Time,
	page telemetry.ExperimentPage, hostFilter string,
) (experimentReading, error) {
	return s.readExperimentPageOf(ctx, s.experimentSelect(r, project, selectionOf), from, to, page, hostFilter)
}

func (s *server) readExperimentPageOf(ctx context.Context, selectIssues experimentSelect, from, to time.Time,
	page telemetry.ExperimentPage, hostFilter string,
) (experimentReading, error) {
	scope, selected, err := selectIssues(ctx)
	switch {
	case errors.Is(err, errExperimentOutOfReach):
		return experimentReading{withheldPages: 1}, nil
	case err != nil:
		return experimentReading{}, experimentReadFailure("could not check access to the session page", err)
	case len(selected.keys) == 0:
		return experimentReading{}, nil
	}
	reader := s.Telemetry
	keys := selected.keys
	read := experimentReading{exact: reader.ExactExperimentHours()}
	source := experimentReadTies
	read.ties, err = reader.ExperimentSessionTies(ctx, scope, keys, from, to, page, hostFilter)
	if err != nil && !telemetry.IsCode(err, experimentReadLimit) {
		return experimentTieRefusal(experimentReadFailure(string(source), err)), nil
	}
	if err == nil && selected.labelsOfIssue == nil {
		var shapeErr error
		read.credited, shapeErr = experimentCreditedTies(read.ties)
		if shapeErr != nil {
			read.failExactHours(shapeErr)
		}
	}
	if err == nil && selected.labelsOfIssue == nil && read.exact && read.failure == nil {
		source = experimentReadExact
		read.exactHoursAt = s.Clock().Now().UTC()
		err = read.readExactHours(ctx, reader, scope, keys, from, to, page, hostFilter)
	}
	var heldAttempted bool
	if err == nil && selected.labelsOfIssue == nil && read.failure == nil {
		heldAttempted = true
		source = experimentReadHours
		read.heldHoursAt = s.Clock().Now().UTC()
		measure := reader.ExperimentSessionSums
		if read.credited {
			measure = reader.ExperimentCreditedSums
		}
		read.sums, err = measure(ctx, scope, keys, from, to, page, hostFilter)
		if err == nil && read.credited && !read.matchesCreditedMeasurements() {
			read.discardMeasurements(errExperimentExactBindingChanged)
		}
		if err != nil && !telemetry.IsCode(err, experimentReadLimit) {
			read.failMeasurements(experimentReadFailure(string(source), err), false)
			err = nil
		}
	}
	if err == nil && slices.ContainsFunc(read.sums, experimentToolsOnly) {
		source = experimentReadBefore
		var before []telemetry.ExperimentSessionSum
		if read.credited {
			before, err = experimentPriorCreditedSums(ctx, reader, scope, keys, from.Add(-time.Hour), from, page, hostFilter, read.exact)
		} else {
			start := experimentMilliBound(from)
			before, err = reader.ExperimentSessionSums(ctx, scope, keys, start.Add(-time.Hour), start, page, hostFilter)
		}
		if err == nil {
			read.calledBefore = map[experimentSessionKey]bool{}
			ties := experimentCanonicalTies(read.ties)
			for _, sum := range before {
				key := experimentSessionKey{host: sum.Host, id: sum.SessionID}
				if tie, ok := ties[key]; ok && sum.ModelCalls > 0 &&
					(read.credited || (sum.IssueKey == tie.IssueKey && sum.TieVersion == tie.Version)) {
					read.calledBefore[key] = true
				}
			}
		} else if !telemetry.IsCode(err, experimentReadLimit) {
			if !errors.Is(err, errExperimentExactBindingChanged) {
				err = experimentReadFailure(string(source), err)
			}
			read.failMeasurements(err, true)
			err = nil
		}
	}
	if err == nil && read.exact && heldAttempted {
		source = experimentRecheckTies
		err = read.recheckExactTies(ctx, reader, scope, keys, from, to, page, hostFilter)
	}
	if err == nil {
		return read.completePage(page, selected.labelsOfIssue), nil
	}
	keepCompleted := read.exact || read.credited || source == experimentReadBefore
	// The Store's read limit can be relieved with two smaller, freshly authorized pages.
	scope, selected, authErr := selectIssues(ctx)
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
			read.recheckAfterLimit(ctx, reader, scope, keys, from, to, page, hostFilter)
		case experimentReadHours:
			read.failMeasurements(failure, false)
			read.recheckAfterLimit(ctx, reader, scope, keys, from, to, page, hostFilter)
		default:
			read.discardMeasurements(failure)
		}
		return read.completePage(page, nil), nil
	}
	var split experimentReading
	for _, half := range []telemetry.ExperimentPage{{FirstID: page.FirstID, EndID: middle}, {FirstID: middle, EndID: page.EndID}} {
		next, err := s.readExperimentPageOf(ctx, selectIssues, from, to, half, hostFilter)
		if err != nil {
			if selected.labelsOfIssue == nil && !keepCompleted {
				return experimentReading{}, err
			}
			next = experimentTieRefusal(err)
		}
		split.appendPages(next)
		if next.projectRevoked() {
			break
		}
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

var errExperimentExactBindingChanged = errors.New("the exact session hour and tie bindings changed during the read")

type experimentTieBinding struct{ issue, host, session, binding string }

type experimentTieAttribution struct {
	credited, overlap, fullyUnattributed bool
}

type experimentBoundTie struct {
	version uint64
	experimentTieAttribution
}

func experimentAttributionOf(tie telemetry.ExperimentSessionTie) experimentTieAttribution {
	return experimentTieAttribution{
		credited:          tie.UnattributedOverlap != nil && tie.FullyUnattributed != nil,
		overlap:           tie.UnattributedOverlap != nil && *tie.UnattributedOverlap == 1,
		fullyUnattributed: tie.FullyUnattributed != nil && *tie.FullyUnattributed == 1,
	}
}

func experimentCreditedTies(ties []telemetry.ExperimentSessionTie) (bool, error) {
	credited := len(ties) > 0 && experimentAttributionOf(ties[0]).credited
	var seen map[experimentTieBinding]bool
	var bySession map[experimentSessionKey]telemetry.ExperimentSessionTie
	if credited {
		seen = make(map[experimentTieBinding]bool, len(ties))
		bySession = make(map[experimentSessionKey]telemetry.ExperimentSessionTie, len(ties))
	}
	for _, tie := range ties {
		if !credited && tie.UnattributedOverlap == nil && tie.FullyUnattributed == nil {
			continue
		}
		if !credited || tie.UnattributedOverlap == nil || tie.FullyUnattributed == nil ||
			*tie.UnattributedOverlap > 1 || *tie.FullyUnattributed > *tie.UnattributedOverlap || tie.ScopeBinding == "" {
			return false, errors.New("the Store did not establish one attribution binding for the session page")
		}
		session := experimentSessionKey{host: tie.Host, id: tie.SessionID}
		key := experimentTieBinding{issue: tie.IssueKey, host: tie.Host, session: tie.SessionID}
		current, found := bySession[session]
		if seen[key] || (found && (tie.ScopeBinding != current.ScopeBinding ||
			experimentAttributionOf(tie) != experimentAttributionOf(current))) {
			return false, errExperimentExactBindingChanged
		}
		seen[key] = true
		bySession[session] = tie
	}
	return credited, nil
}

func experimentCanonicalTies(ties []telemetry.ExperimentSessionTie) map[experimentSessionKey]telemetry.ExperimentSessionTie {
	canonical := make(map[experimentSessionKey]telemetry.ExperimentSessionTie, len(ties))
	for _, tie := range ties {
		session := experimentSessionKey{host: tie.Host, id: tie.SessionID}
		if current, held := canonical[session]; !held || tie.IssueKey < current.IssueKey {
			canonical[session] = tie
		}
	}
	return canonical
}

func experimentTieBindings(ties []telemetry.ExperimentSessionTie) map[experimentTieBinding]experimentBoundTie {
	bindings := make(map[experimentTieBinding]experimentBoundTie, len(ties))
	for _, tie := range ties {
		bindings[experimentTieBinding{tie.IssueKey, tie.Host, tie.SessionID, tie.ScopeBinding}] =
			experimentBoundTie{version: tie.Version, experimentTieAttribution: experimentAttributionOf(tie)}
	}
	return bindings
}

func (read *experimentReading) matchesCreditedMeasurements() bool {
	ties := experimentCanonicalTies(read.ties)
	hours := make(map[experimentTieBinding][]string, len(read.exactHours))
	for _, hour := range read.exactHours {
		key := experimentTieBinding{hour.IssueKey, hour.Host, hour.SessionID, hour.ScopeBinding}
		hours[key] = hour.MeasurementBindings
	}
	seen := make(map[experimentSessionKey]bool, len(read.sums))
	for _, sum := range read.sums {
		key := experimentTieBinding{sum.IssueKey, sum.Host, sum.SessionID, sum.ScopeBinding}
		session := experimentSessionKey{host: sum.Host, id: sum.SessionID}
		tie, authorized := ties[session]
		if !authorized || experimentAttributionOf(tie).fullyUnattributed || sum.IssueKey != tie.IssueKey ||
			sum.ScopeBinding != tie.ScopeBinding || sum.TieVersion != tie.Version || seen[session] || sum.DurationPrecise > 1 ||
			sum.Hours == 0 || uint64(len(sum.MeasurementBindings)) != sum.Hours || slices.Contains(sum.MeasurementBindings, "") {
			return false
		}
		if read.exact && !slices.Equal(sum.MeasurementBindings, hours[key]) {
			return false
		}
		seen[session] = true
		delete(hours, key)
	}
	return len(hours) == 0
}

func (read *experimentReading) readExactHours(ctx context.Context, reader *telemetry.Reader, scope telemetry.Scope,
	keys []string, from, to time.Time, page telemetry.ExperimentPage, hostFilter string,
) error {
	measure := reader.ExperimentExactHours
	if read.credited {
		measure = reader.ExperimentCreditedHours
	}
	hours, err := measure(ctx, scope, keys, from, to, page, hostFilter)
	switch {
	case telemetry.IsCode(err, experimentReadLimit):
		return err
	case err != nil:
		read.failExactHours(experimentReadFailure(string(experimentReadExact), err))
		return nil
	}
	bindings := experimentTieBindings(read.ties)
	var seen map[experimentSessionKey]bool
	var canonical map[experimentSessionKey]telemetry.ExperimentSessionTie
	if read.credited {
		seen = make(map[experimentSessionKey]bool, len(hours))
		canonical = experimentCanonicalTies(read.ties)
	}
	for _, hour := range hours {
		key := experimentTieBinding{hour.IssueKey, hour.Host, hour.SessionID, hour.ScopeBinding}
		attribution, ok := bindings[key]
		if !ok || (read.credited && (attribution.fullyUnattributed || hour.Hours == 0 ||
			uint64(len(hour.MeasurementBindings)) != hour.Hours || slices.Contains(hour.MeasurementBindings, ""))) {
			read.failExactHours(errExperimentExactBindingChanged)
			return nil
		}
		if read.credited {
			session := experimentSessionKey{host: hour.Host, id: hour.SessionID}
			if seen[session] || canonical[session].IssueKey != hour.IssueKey {
				read.failExactHours(errExperimentExactBindingChanged)
				return nil
			}
			seen[session] = true
		}
	}
	read.exactHours = hours
	return nil
}

func experimentPriorCreditedSums(ctx context.Context, reader *telemetry.Reader, scope telemetry.Scope,
	keys []string, from, to time.Time, page telemetry.ExperimentPage, hostFilter string, exact bool,
) ([]telemetry.ExperimentSessionSum, error) {
	ties, err := reader.ExperimentSessionTies(ctx, scope, keys, from, to, page, hostFilter)
	if err != nil || len(ties) == 0 {
		return nil, err
	}
	credited, err := experimentCreditedTies(ties)
	if err != nil {
		return nil, err
	}
	if !credited {
		return nil, errExperimentExactBindingChanged
	}
	prior := experimentReading{ties: ties, credited: true, exact: exact}
	if exact {
		if err := prior.readExactHours(ctx, reader, scope, keys, from, to, page, hostFilter); err != nil {
			return nil, err
		}
		if prior.failure != nil {
			return nil, prior.failure
		}
	}
	prior.sums, err = reader.ExperimentCreditedSums(ctx, scope, keys, from, to, page, hostFilter)
	if telemetry.IsCode(err, experimentReadLimit) {
		return nil, err
	}
	if err == nil && !prior.matchesCreditedMeasurements() {
		err = errExperimentExactBindingChanged
	}
	if exact {
		recheckErr := prior.recheckExactTies(ctx, reader, scope, keys, from, to, page, hostFilter)
		err = cmp.Or(err, recheckErr, prior.failure)
	}
	if err != nil {
		return nil, err
	}
	return prior.sums, nil
}

func (read *experimentReading) recheckExactTies(ctx context.Context, reader *telemetry.Reader, scope telemetry.Scope,
	keys []string, from, to time.Time, page telemetry.ExperimentPage, hostFilter string,
) error {
	after, err := reader.ExperimentExactTieBindings(ctx, scope, keys, from, to, page, hostFilter)
	switch {
	case telemetry.IsCode(err, experimentReadLimit):
		return err
	case err != nil:
		err = experimentReadFailure(string(experimentRecheckTies), err)
	case !read.hasMatchingTies(after):
		err = errExperimentExactBindingChanged
	}
	if err != nil {
		read.discardMeasurements(err)
	}
	return nil
}

func (read *experimentReading) hasMatchingTies(after []telemetry.ExperimentSessionTie) bool {
	if read.credited {
		credited, err := experimentCreditedTies(after)
		if err != nil || !credited {
			return false
		}
	}
	return len(read.ties) == len(after) && maps.Equal(experimentTieBindings(read.ties), experimentTieBindings(after))
}

func (read *experimentReading) recheckAfterLimit(ctx context.Context, reader *telemetry.Reader, scope telemetry.Scope,
	keys []string, from, to time.Time, page telemetry.ExperimentPage, hostFilter string,
) {
	if read.exact {
		if err := read.recheckExactTies(ctx, reader, scope, keys, from, to, page, hostFilter); err != nil {
			read.discardMeasurements(experimentReadFailure(string(experimentRecheckTies), err))
		}
	}
}

func (read *experimentReading) discardMeasurements(err error) {
	read.sums, read.calledBefore = nil, nil
	first := cmp.Or(read.failure, err)
	failure := read.pageError
	failure.hours = new(first.Error())
	read.recordMeasurementError(first, failure, false)
}

func (read *experimentReading) failExactHours(err error) {
	reason := new(err.Error())
	read.recordMeasurementError(err, experimentMeasurementError{hours: reason, exactHours: reason}, false)
}

type experimentMeasurementError struct {
	hours, callsBefore, exactHours *string
}

func (read *experimentReading) failMeasurements(err error, before bool) {
	reason := new(err.Error())
	if before {
		read.recordMeasurementError(err, experimentMeasurementError{callsBefore: reason}, false)
	} else {
		read.recordMeasurementError(err, experimentMeasurementError{hours: reason}, read.credited)
	}
}

func (read *experimentReading) recordMeasurementError(err error, failure experimentMeasurementError, keepProvedZero bool) {
	read.failure = err
	read.pageError = failure
	read.measurementErrors = make(map[experimentSessionKey]experimentMeasurementError, len(read.ties))
	for _, tie := range read.ties {
		if keepProvedZero && experimentAttributionOf(tie).fullyUnattributed {
			continue
		}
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
	pusd                                *big.Int
	pusdOverflow                        bool
	modelCalls                          uint64
	unpriced                            uint64
	nonFiniteHours                      uint64
	nullPUSDHours                       uint64
	published                           time.Time
	calledBefore                        bool
	firstHour                           time.Time
	hoursIncomplete, durationsImprecise bool
	toolPresenceImprecise               bool
	measurementError                    experimentMeasurementError
	attribution                         experimentTieAttribution
}

func (split *experimentSplit) addSum(sum telemetry.ExperimentSessionSum) {
	if split.attribution.credited && sum.DurationPrecise == 0 {
		split.durationsImprecise = true
	}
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
	split.pusd = experimentPicoSum(split.pusd, sum.PricedPUSD)
	split.pusdOverflow = split.pusdOverflow || sum.PUSDOverflow
	split.modelCalls += sum.ModelCalls
	split.unpriced += sum.Unpriced
	split.nonFiniteHours += sum.NonFiniteHours
	split.nullPUSDHours += sum.NullPUSDHours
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
	split.attribution.overlap = split.attribution.overlap || other.attribution.overlap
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
	split.pusd = experimentPicoSum(split.pusd, other.pusd)
	split.pusdOverflow = split.pusdOverflow || other.pusdOverflow
	split.modelCalls += other.modelCalls
	split.unpriced += other.unpriced
	split.nonFiniteHours += other.nonFiniteHours
	split.nullPUSDHours += other.nullPUSDHours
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
	if session.attribution.fullyUnattributed && session.measurementError.exactHours == nil {
		return
	}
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
	// The store counts a call whose cost is a NaN or an infinity as priced, not in unpriced, and
	// shows it in its hour's priced_usd, and in a NULL priced_pusd beside priced calls, which the
	// sums would otherwise add as 0: the session has no known cost either way.
	unpriced := session.unpriced > 0 || session.nonFiniteHours > 0 || session.nullPUSDHours > 0
	switch {
	case !hasMetrics && !hasPublishedHour:
		group.withoutRow++
	case !hasMetrics:
		group.edgeOnly++
	case unpriced:
		group.unpriced++
	case toolsOnly:
		group.toolsOnly++
	}
	if !hasMetrics || unpriced || toolsOnly {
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
		switch {
		case experimentPartsAwaitingNet[field]:
			unknown = append(unknown, experimentUnknownPartRead{Part: name, Reason: experimentModelNetUnknown})
		case experimentWaitCauseParts[field]:
			unknown = append(unknown, experimentUnknownPartRead{Part: name, Reason: experimentWaitCauseUnknown})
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
	if group.split.attribution.overlap {
		unknown = new(experimentUnattributedTime)
	}
	return new(experimentMilliseconds(group.split.openMS, 0)), unknown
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

// Why a cost is unknown when one of its hours has pusd_overflow: a model call, or the hour's sum,
// of more pico-dollars than a signed 64-bit integer holds. Each cost that includes the hour gives
// its own words, the window's, a role's, a session's or the other sessions'; a figure that is not a
// cost keeps its value.
const (
	experimentWindowCostTooLarge  = "The window has an hour with a model cost too large to count exactly, so the model cost is unknown."
	experimentRoleCostTooLarge    = "this role has an hour with a model cost too large to count exactly"
	experimentSessionCostTooLarge = "this session has an hour with a model cost too large to count exactly"
	experimentOthersCostTooLarge  = "the other sessions have an hour with a model cost too large to count exactly"
)

// experimentUSDOf is the group's cost as sent, rounded once from the group's own pico-dollar sum.
// tooLarge is the group's reason when one of its hours has a cost too large to count.
func experimentUSDOf(group *experimentGroup, tooLarge string) (*float64, *string) {
	micros, unknown := experimentMicroUSDOf(group, tooLarge)
	return experimentDollars(micros), unknown
}

// experimentMicroUSDOf is the group's cost in whole micro-dollars, or nil beside its reason.
func experimentMicroUSDOf(group *experimentGroup, tooLarge string) (*big.Int, *string) {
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
	// The hour's cost is not in the sum, so the sum is too low: unknown, never the rest alone.
	if group.split.pusdOverflow {
		return nil, new(tooLarge)
	}
	if group.uncosted == 0 {
		return experimentMicroUSD(experimentPicoSum(group.split.pusd, nil)), nil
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
		if current, held := sums.ties[key]; held {
			if experimentAttributionOf(tie).credited && tie.IssueKey < current.IssueKey {
				sums.ties[key] = tie
				sums.sessions[key].attribution = experimentAttributionOf(tie)
			}
			continue
		}
		sums.ties[key] = tie
		sums.sessions[key] = &experimentSplit{
			exact:        read.exact,
			attribution:  experimentAttributionOf(tie),
			calledBefore: read.calledBefore[key], measurementError: read.measurementErrors[key],
		}
		sums.order = append(sums.order, key)
	}
	for _, tie := range read.ties {
		if reason := experimentPeriodsUnknownReason(tie.PeriodsUnknown); reason != nil {
			session := sums.sessions[experimentSessionKey{host: tie.Host, id: tie.SessionID}]
			session.measurementError.hours = cmp.Or(session.measurementError.hours, reason)
			session.measurementError.exactHours = cmp.Or(session.measurementError.exactHours, reason)
		}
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

// experimentNoCoveringBuild is the reason for the hours of a tie that the exact view marks
// no_covering_build.
const experimentNoCoveringBuild = "the session was open before the window started and the store has no published build " +
	"that covers the window's start, so its hours in the window are unknown"

func experimentPeriodsUnknownReason(unknown string) *string {
	switch unknown {
	case "":
		return nil
	case "no_covering_build":
		return new(experimentNoCoveringBuild)
	}
	return new("the store cannot give the session's periods in the window (" + unknown + "), so its hours in the window are unknown")
}

func (split *experimentSplit) checkPrecision(from, to time.Time, foundBy string) {
	if split.attribution.credited || !from.Before(to) {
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

func (sums *experimentSums) roleReads(incomplete, membershipUnknown *string) []experimentRoleRead {
	keysByRole := make(map[string][]experimentSessionKey, len(sums.roles))
	if membershipUnknown == nil {
		for _, key := range sums.order {
			name := sums.ties[key].WorkerRole
			keysByRole[name] = append(keysByRole[name], key)
		}
	}
	roles := make([]experimentRoleRead, 0, len(sums.roles))
	for _, name := range slices.Sorted(maps.Keys(sums.roles)) {
		group := sums.roles[name]
		total, cost, splitUnknown := experimentTotalsOf(group, nil, experimentRoleCostTooLarge)
		total, cost, _ = experimentWithholdMembership(group, total, cost, splitUnknown, membershipUnknown)
		var sessionsUnknown *experimentSessionCountUnknown
		if incomplete != nil {
			total.Sessions, total.Unmeasured = nil, nil
			sessionsUnknown = &experimentSessionCountUnknown{Reason: "membership_refused", Detail: *incomplete}
		} else if membershipUnknown != nil {
			sessionsUnknown = &experimentSessionCountUnknown{Reason: experimentMembershipNotProved, Detail: *membershipUnknown}
		}
		states, top := map[string]experimentDuration{}, []experimentSessionRead{}
		if membershipUnknown == nil {
			states, top = experimentStatesOf(&group.split), sums.topSessions(keysByRole[name])
		}
		roles = append(roles, experimentRoleRead{
			Role: name, Sessions: total.Sessions, SessionsUnknown: sessionsUnknown, Hours: total.Hours, HoursUnknown: total.HoursUnknown,
			Parts: total.Parts, PartsUnknown: total.PartsUnknown, PartsMayInclude: total.PartsMayInclude,
			States: states, Tools: total.Tools, ToolsUnknown: total.ToolsUnknown, ToolsWorkUnknown: total.ToolsWorkUnknown,
			USD: cost.USD, USDUnknown: cost.USDUnknown, ModelCalls: cost.ModelCalls, Unpriced: cost.Unpriced,
			CallsUnknown: cost.CallsUnknown, Unmeasured: total.Unmeasured, Top: top, TopUnknown: membershipUnknown,
		})
	}
	experimentOrderRoles(roles)
	return roles
}

// experimentOrderRoles orders roles by parts.work as sent, compared on exact nanoseconds, largest
// first. A role whose work is null comes after every known one; equal work, and nulls, go by name.
func experimentOrderRoles(roles []experimentRoleRead) {
	work := make(map[string]*big.Int, len(roles))
	for _, role := range roles {
		if role.Parts.Work != nil {
			work[role.Role] = role.Parts.Work.nanoseconds()
		}
	}
	slices.SortFunc(roles, func(left, right experimentRoleRead) int {
		l, r := work[left.Role], work[right.Role]
		switch {
		case l != nil && r != nil:
			if order := r.Cmp(l); order != 0 {
				return order
			}
		case l != nil:
			return -1
		case r != nil:
			return 1
		}
		return strings.Compare(left.Role, right.Role)
	})
}

func (sums *experimentSums) topSessions(keys []experimentSessionKey) []experimentSessionRead {
	// Keys arrive sorted by session ID and host. Keep that order for equal work.
	slices.SortStableFunc(keys, func(left, right experimentSessionKey) int {
		l, r := sums.sessions[left], sums.sessions[right]
		lKnown := l.hasRankedWork()
		rKnown := r.hasRankedWork()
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

func (split *experimentSplit) hasRankedWork() bool {
	return split.durationError() == nil && split.unmeasured == 0 &&
		(split.hours > split.edgeHours || (split.attribution.fullyUnattributed && split.measurementError.exactHours == nil))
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
		usd, usdUnknown := experimentUSDOf(one, experimentSessionCostTooLarge)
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
	return checkkit.NonNilStrings(slices.Sorted(maps.Keys(hosts))), unknown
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

func experimentSourceReads(status core.TelemetryStatus, read experimentReading, sums *experimentSums,
	merges, grades, record experimentSourceRead, to, now time.Time,
) experimentSourcesRead {
	var hours, calls experimentSourceRead
	incomplete := read.incompleteReason()
	switch {
	case status.State != core.TelemetryConfigured:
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

// experimentItem is what the read of one experiment answers: its numbers, its sessions and how its
// primary session window was read.
type experimentItem struct {
	numbers  experimentActivityRead
	sessions []experimentSessionRead
	cache    experimentCacheRead
}

// errExperimentLabelGone says that no issue the caller may read carries the label any longer, so the
// list has no row for it.
var errExperimentLabelGone = errors.New("no readable issue carries the label")

// experimentAuthFailure is a refusal of the caller's access found during a read: the whole answer is
// refused with it, never one row.
type experimentAuthFailure struct{ err error }

func (failure experimentAuthFailure) Error() string { return failure.err.Error() }
func (failure experimentAuthFailure) Unwrap() error { return failure.err }

func (s *server) experimentItemRead(r *http.Request, viewer model.Viewer, project, label string, from, to time.Time,
	includeSessions bool,
) (experimentItem, error) {
	id, _ := experimentOfLabel(label)
	ctx := r.Context()
	keys, err := s.experimentLabelKeys(ctx, viewer, project, label)
	if err != nil {
		return experimentItem{}, err
	}
	if len(keys) == 0 {
		if err := s.checkExperimentProjectPublication(r, project, false); err != nil {
			return experimentItem{}, experimentAuthFailure{err: err}
		}
		if cache := s.experimentResults; cache != nil {
			cache.mu.Lock()
			cache.forgetOtherRosters(project, label, experimentCacheScope{})
			cache.mu.Unlock()
		}
		return experimentItem{}, errExperimentLabelGone
	}
	cacheKey := experimentCacheKey{project: project, label: label, from: from, to: to}
	request := experimentCacheRequest{key: cacheKey}
	if s.experimentResults != nil {
		request, err = s.experimentItemRequest(r, cacheKey)
		if err != nil {
			return experimentItem{}, experimentAuthFailure{err: err}
		}
	}
	var window experimentItemWindow
	if s.experimentResults != nil {
		window = s.experimentPrimaryWindow(r, request, keys, false)
		if window.authorizationErr != nil {
			return experimentItem{}, experimentAuthFailure{err: window.authorizationErr}
		}
	}
	authorizeSource := func() error {
		return s.checkExperimentProjectPublication(r, project, window.read.projectRevoked())
	}
	delivered, merges, err := s.experimentMergesRead(ctx, project, id, from, to, authorizeSource)
	if err != nil {
		return experimentItem{}, experimentAuthFailure{err: err}
	}
	graded, grades, err := s.experimentGradesRead(ctx, project, id, from, to, authorizeSource)
	if err != nil {
		return experimentItem{}, experimentAuthFailure{err: err}
	}
	record, recordAt, recordVersion, recordReason := s.experimentRecord(ctx, id, from, to)
	recordSource := experimentSourceRead{ObservedAt: recordAt, Reason: recordReason}
	if recordVersion != nil {
		recordSource.Version, recordSource.PublishedAt = experimentPublication(*recordVersion), experimentPublishedAt(*recordVersion)
	}
	if s.experimentResults == nil {
		window = s.experimentPrimaryWindow(r, request, keys, false)
	}
	base := experimentActivityRead{
		Experiment: new(id), Label: label, Window: experimentWindowRead{From: from, To: to},
		Delivered: delivered, Grades: graded, Record: record,
		Sources: experimentSourcesRead{Merges: merges, Grades: grades, Record: recordSource},
	}
	for {
		if window.authorizationErr != nil {
			return experimentItem{}, experimentAuthFailure{err: window.authorizationErr}
		}
		if window.read.projectRevoked() {
			return experimentItem{}, experimentAuthFailure{err: core.Errorf(apicode.ProjectNotFound, "project not found")}
		}
		answer, sessions, revoked := s.experimentActivityAnswer(r, cacheKey, &window, base, includeSessions)
		if revoked || s.experimentResults == nil {
			if err := s.checkExperimentProjectPublication(r, project, revoked); err != nil {
				return experimentItem{}, experimentAuthFailure{err: err}
			}
		}
		status, keys, othersCurrent, err := s.checkExperimentWindow(r, window)
		if err != nil {
			return experimentItem{}, experimentAuthFailure{err: err}
		}
		switch {
		case status == window.status && !othersCurrent && window.otherScope != nil:
			window.skipOthers, window.otherScope = true, nil
		case status == window.status:
			answer.Issues = experimentIssuesRead{Count: len(keys), Keys: checkkit.NonNilStrings(keys)}
			return experimentItem{numbers: answer, sessions: sessions, cache: window.cacheRead()}, nil
		case status == experimentCacheLive:
			window = s.experimentPrimaryWindow(r, request, keys, true)
		default:
			window = withheldExperimentWindow(request, keys)
		}
	}
}

func (s *server) experimentActivityAnswer(r *http.Request, key experimentCacheKey, window *experimentItemWindow,
	answer experimentActivityRead, includeSessions bool,
) (experimentActivityRead, []experimentSessionRead, bool) {
	read, readErr := window.read, window.err
	readStatus, incomplete := window.telemetryStatus(s.Telemetry, nil), read.incompleteReason()
	sums := experimentSumsOf(read)
	membershipUnknown := experimentMembershipReason(s.Deps.ExperimentMembership, key.to)
	total, cost, splitUnknown := experimentTotalsOf(&sums.total, cmp.Or(readStatus.Note, incomplete), experimentWindowCostTooLarge)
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
	if core.Deref(total.HoursUnknown) == experimentNoTiedSessions {
		total.HoursUnknown = cmp.Or(read.pageError.exactHours, read.pageError.hours, total.HoursUnknown)
	}
	total, cost, splitUnknown = experimentWithholdMembership(&sums.total, total, cost, splitUnknown, membershipUnknown)
	if membershipUnknown == nil && incomplete == nil && readErr == nil && read.failure == nil &&
		read.pagesRead > 0 && sums.total.sessions == 0 {
		total.Sessions, total.SessionsUnknown, total.Unmeasured = new(0), nil, new(0)
		total.Hours, total.HoursUnknown = new(uint64(0)), nil
	}
	var workMS *uint64
	if total.Parts.Work != nil {
		workMS = new(sums.total.split.parts["Work"])
	}
	var costMicros *big.Int
	if cost.USD != nil {
		costMicros, _ = experimentMicroUSDOf(&sums.total, experimentWindowCostTooLarge)
	}
	perProof := experimentPerProofOf(answer.Delivered, workMS, splitUnknown, costMicros, cost.USDUnknown)
	if window.status == experimentCacheWithheld {
		perProof.WorkMSReason, perProof.USDReason = readStatus.Note, readStatus.Note
	}

	hosts, hostUnknown := sums.hosts()
	if len(sums.ties) == 0 {
		hostUnknown = cmp.Or(membershipUnknown, hostUnknown)
	}
	var others experimentReading
	var othersErr error
	othersProved := true
	if readStatus.State == core.TelemetryConfigured && incomplete == nil && membershipUnknown == nil && hostUnknown == nil {
		others, othersErr, othersProved = s.experimentActivityOthers(r, key, window, hosts)
		others.ties = slices.DeleteFunc(others.ties, func(tie telemetry.ExperimentSessionTie) bool {
			_, selected := sums.ties[experimentSessionKey{host: tie.Host, id: tie.SessionID}]
			return selected
		})
	}
	status := window.telemetryStatus(s.Telemetry, cmp.Or(read.failure, othersErr, others.failure))
	notesStatus := window.telemetryStatus(s.Telemetry, read.failure)
	notes := experimentNotes(notesStatus, sums, incomplete, membershipUnknown)
	othersGap := others.incompleteReason()
	if othersErr != nil {
		othersGap = core.TelemetryStatusOf(s.Telemetry, othersErr).Note
	}
	if !othersProved {
		othersGap = new(experimentCacheUnavailable)
	}
	othersRead, otherMeasurementFailure := experimentOthersOf(hosts, others,
		cmp.Or(readStatus.Note, incomplete, othersGap, hostUnknown, membershipUnknown))
	sources := experimentSourceReads(readStatus, read, sums, answer.Sources.Merges, answer.Sources.Grades,
		answer.Sources.Record, key.to, s.Clock().Now().UTC())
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
	answer.Telemetry, answer.Pages = status, read.pageSummary()
	answer.Total, answer.Roles = total, sums.roleReads(incomplete, membershipUnknown)
	answer.Cost, answer.PerProof, answer.Others = cost, perProof, othersRead
	answer.Sources, answer.Notes = sources, notes
	var sessions []experimentSessionRead
	if includeSessions {
		sessions = sums.sessionReads(sums.order)
	}
	return answer, sessions, others.projectRevoked()
}

func (s *server) experimentActivityOthers(r *http.Request, key experimentCacheKey, window *experimentItemWindow, hosts []string) (experimentReading, error, bool) {
	ctx := r.Context()
	cache := s.experimentResults
	if cache == nil {
		read, err := s.readExperimentOthers(ctx, r, key.project, key.label, key.from, key.to, hosts)
		return read, err, true
	}
	if window.skipOthers {
		return experimentReading{}, nil, false
	}
	selected, err := s.experimentCacheSelect(ctx, window.request, true)
	if refused := experimentCacheAuthorizationError(err); refused != nil {
		window.authorizationErr = refused
	}
	if err != nil || selected.scope != window.scope {
		return experimentReading{}, nil, false
	}
	read := experimentReading{from: key.from, to: key.to}
	readHosts := func(ctx context.Context) error {
		for _, host := range hosts {
			hostRead, err := s.experimentCacheWindow(ctx, window.request, selected.others, host, true)
			if err != nil {
				if refused := experimentCacheAuthorizationError(err); refused != nil {
					window.authorizationErr = refused
				}
				return err
			}
			read.appendPages(hostRead)
		}
		return nil
	}
	if cache.provider == nil {
		if err := readHosts(ctx); err != nil {
			if errors.Is(err, errExperimentCacheScopeChanged) {
				return experimentReading{}, nil, false
			}
			return experimentReading{}, err, true
		}
	} else if !s.readExperimentWithinProof(ctx, selected.store, window.signal, window.fence, readHosts) {
		cache.mu.Lock()
		if s.experimentCacheFenceLocked() == window.fence {
			window.retiredGeneration = cache.published != nil && cache.published == window.generation
			cache.published, cache.recent = nil, nil
		}
		cache.mu.Unlock()
		return experimentReading{}, nil, false
	}
	window.otherScope = &selected.others
	return read, nil, true
}

// experimentTotalsOf is the group's totals and cost. tooLarge is the cost's reason, in the group's
// words, when one of its hours has a cost too large to count.
func experimentTotalsOf(group *experimentGroup, unavailable *string, tooLarge string) (experimentTotalRead, experimentCostRead, *string) {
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
		cost.USD, cost.USDUnknown = experimentUSDOf(group, tooLarge)
		cost.ModelCalls, cost.Unpriced, cost.CallsUnknown = experimentCallsOf(group)
	}
	total.Parts, total.PartsUnknown = experimentPartsOf(group, splitUnknown)
	return total, cost, splitUnknown
}

func experimentWithholdMembership(
	group *experimentGroup, total experimentTotalRead, cost experimentCostRead, splitUnknown, membershipUnknown *string,
) (experimentTotalRead, experimentCostRead, *string) {
	if membershipUnknown == nil {
		return total, cost, splitUnknown
	}
	reason := func(earlier *string) *string {
		if earlier == nil || *earlier == experimentNoTiedSessions {
			return membershipUnknown
		}
		return earlier
	}
	if total.OpenMS != nil {
		total.OpenMSUnknown = nil
	}
	total.Sessions, total.Hours, total.OpenMS, total.Unmeasured = nil, nil, nil, nil
	total.SessionsUnknown, total.HoursUnknown, total.OpenMSUnknown = reason(total.SessionsUnknown), reason(total.HoursUnknown), reason(total.OpenMSUnknown)
	total.Tools, total.ToolsUnknown = []experimentToolRead{}, reason(total.ToolsUnknown)
	splitUnknown = reason(splitUnknown)
	total.Parts, total.PartsUnknown = experimentPartsOf(group, splitUnknown)
	cost = experimentCostRead{USDUnknown: reason(cost.USDUnknown), CallsUnknown: reason(cost.CallsUnknown)}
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
		if read.projectRevoked() {
			break
		}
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
	if sideways.total.sessions == 0 && others.pageError.hours != nil {
		read.USDUnknown, read.ToolsUnknown = others.pageError.hours, others.pageError.hours
		return read, others.pageError.hours
	}
	read.USD, read.USDUnknown = experimentUSDOf(&sideways.total, experimentOthersCostTooLarge)
	read.Tools, read.ToolsUnknown = experimentToolsOf(&sideways.total.split), experimentToolsUnknownOf(&sideways.total)
	if sideways.total.split.attribution.overlap {
		notice := new("time the other sessions share with an issue that is not proved to be in this project is unattributed and not counted")
		read.SessionsUnknown = notice
		if read.USD != nil {
			read.USDUnknown = notice
		}
	}
	return read, sideways.total.split.measurementError.hours
}

func experimentNotes(status core.TelemetryStatus, sums *experimentSums, incomplete, membershipUnknown *string) []string {
	notes := []string{}
	if status.Note != nil {
		notes = append(notes, *status.Note)
	}
	if status.State != core.TelemetryConfigured {
		return notes
	}
	if incomplete != nil {
		notes = append(notes, *incomplete)
	}
	if membershipUnknown != nil {
		return notes
	}
	if incomplete == nil && sums.total.sessions == 0 {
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

// experimentPerProofOf divides the sent work and cost by the delivered proofs. The cost is the
// sent usd's whole micro-dollars, divided in integers and rounded half away from zero.
func experimentPerProofOf(
	delivered experimentDeliveredRead, work *uint64, workUnknown *string, usdMicros *big.Int, usdUnknown *string,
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
	if usdMicros != nil {
		read.USD = experimentDollars(experimentHalfAway(usdMicros, int64(*delivered.Proofs)))
	} else {
		read.USDReason = usdUnknown
	}
	return read
}

func (s *server) listActivity(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[activityV2Query](r)
	project := query.Project
	if project == "" {
		core.WriteError(w, r, apicode.InvalidInput, "project is required: the key of the project whose activity is read")
		return
	}
	if !core.ProjectKeyPattern.MatchString(project) {
		core.WriteError(w, r, apicode.InvalidInput, core.ProjectKeyProblem("project", project))
		return
	}
	if query.By == "" {
		core.WriteError(w, r, apicode.InvalidInput, "by is required; it takes experiment")
		return
	}
	from, to, ok := experimentWindowOf(w, r, query.From, query.To)
	if !ok {
		return
	}
	named, ok := experimentLabelsOf(w, r, query.Label)
	if !ok {
		return
	}
	includeNumbers := slices.Contains(query.Include, experimentIncludeNumbers)
	includeSessions := slices.Contains(query.Include, experimentIncludeSessions)
	if (includeNumbers || includeSessions) && len(named) == 0 {
		core.WriteError(w, r, apicode.InvalidInput, "include takes "+experimentIncludeNumbers+" or "+experimentIncludeSessions+
			" only beside label=<label>, one or two of them")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	viewer, err := s.experimentViewer(ctx, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !viewer.Reads(project) {
		core.WriteError(w, r, apicode.ProjectNotFound, "project not found")
		return
	}
	labels, keysOfLabel, err := s.experimentProjectLabels(ctx, viewer, project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(named) > 0 {
		labels = slices.DeleteFunc(labels, func(label string) bool { return !slices.Contains(named, label) })
	}
	if includeNumbers || includeSessions {
		s.listActivityItems(w, r, query, viewer, project, labels, from, to, includeNumbers, includeSessions)
		return
	}
	var read experimentReading
	var readErr error
	if s.Telemetry != nil && len(labels) > 0 {
		read, readErr = s.readExperimentWindow(ctx, r, project,
			func(ctx context.Context, viewer model.Viewer) (experimentSelection, error) {
				_, keysByLabel, err := s.experimentProjectLabels(ctx, viewer, project)
				if err != nil {
					return experimentSelection{}, err
				}
				labelsOfIssue := map[string][]string{}
				for label, keys := range keysByLabel {
					if len(named) > 0 && !slices.Contains(named, label) {
						continue
					}
					for _, key := range keys {
						labelsOfIssue[key] = append(labelsOfIssue[key], label)
					}
				}
				return experimentSelection{keys: slices.Sorted(maps.Keys(labelsOfIssue)), labelsOfIssue: labelsOfIssue}, nil
			}, from, to, "")
	}
	status := core.TelemetryStatusOf(s.Telemetry, cmp.Or(readErr, read.failure))
	incomplete := read.incompleteReason()
	membershipUnknown := experimentMembershipReason(s.Deps.ExperimentMembership, to)
	unavailable := cmp.Or(status.Note, incomplete, membershipUnknown)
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
		if count == 0 && len(named) == 0 {
			continue
		}
		row := experimentLabelRead{Label: label, Issues: len(keysOfLabel[label])}
		if id, named := experimentOfLabel(label); named {
			row.Experiment = new(id)
		}
		if unavailable != nil {
			row.SessionCountUnknown = unavailable
		} else {
			row.SessionCount = new(count)
		}
		rows = append(rows, row)
	}
	var totalUnknown *experimentSessionCountUnknown
	switch {
	case len(named) > 0:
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
	case len(rows) > 0 && membershipUnknown != nil:
		totalUnknown = &experimentSessionCountUnknown{Reason: experimentMembershipNotProved, Detail: *membershipUnknown}
	}
	paged := core.PageOf(rows, query.PageQuery)
	result := core.LogPage[experimentLabelRead]{Items: paged.Items, Limit: paged.Limit, Offset: paged.Offset}
	if totalUnknown == nil {
		result.Total = new(paged.Total)
	}
	if err := s.checkExperimentProjectPublication(r, project, read.projectRevoked()); err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, experimentLabelsRead{
		LogPage: result, TotalUnknown: totalUnknown,
		Window: experimentWindowRead{From: from, To: to}, Telemetry: status, Pages: read.pageSummary(),
	})
}

// listActivityItems answers a request with include: one read of each named label that a readable
// issue carries, whose row holds the read's session count and cache state beside what include names.
func (s *server) listActivityItems(w http.ResponseWriter, r *http.Request, query activityV2Query, viewer model.Viewer,
	project string, labels []string, from, to time.Time, includeNumbers, includeSessions bool,
) {
	rows := make([]experimentLabelRead, 0, len(labels))
	var status core.TelemetryStatus
	var pages experimentPagesRead
	for _, label := range labels {
		item, err := s.experimentItemRead(r, viewer, project, label, from, to, includeSessions)
		var refused experimentAuthFailure
		switch {
		case errors.Is(err, errExperimentLabelGone):
			continue
		case errors.As(err, &refused):
			s.WriteAuthenticationError(w, r, refused.err)
			return
		case err != nil:
			s.WriteHandlerError(w, r, err)
			return
		}
		row := experimentLabelRead{Label: label, Experiment: item.numbers.Experiment, Issues: item.numbers.Issues.Count,
			SessionCount: item.numbers.Total.Sessions, SessionCountUnknown: item.numbers.Total.SessionsUnknown, Cache: &item.cache}
		if includeNumbers {
			row.Numbers = &item.numbers
		}
		if includeSessions {
			row.Sessions = new(nonNilSessions(item.sessions))
		}
		if len(rows) == 0 || status.State == core.TelemetryConfigured && status.Note == nil {
			status = item.numbers.Telemetry
		}
		pages.Read += item.numbers.Pages.Read
		pages.SessionIDs = append(pages.SessionIDs, item.numbers.Pages.SessionIDs...)
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		status = core.TelemetryStatusOf(s.Telemetry, nil)
	}
	slices.Sort(pages.SessionIDs)
	pages.SessionIDs = checkkit.NonNilStrings(slices.Compact(pages.SessionIDs))
	paged := core.PageOf(rows, query.PageQuery)
	core.WriteJSON(w, http.StatusOK, experimentLabelsRead{
		LogPage: core.LogPage[experimentLabelRead]{Items: paged.Items, Limit: paged.Limit, Offset: paged.Offset, Total: new(paged.Total)},
		Window:  experimentWindowRead{From: from, To: to}, Telemetry: status, Pages: pages,
	})
}

func nonNilSessions(sessions []experimentSessionRead) []experimentSessionRead {
	if sessions == nil {
		return []experimentSessionRead{}
	}
	return sessions
}
