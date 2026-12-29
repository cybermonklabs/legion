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
	Work                 *uint64 `json:"work"`
	ModelWork            *uint64 `json:"model_work"`
	FailedRequestInModel *uint64 `json:"failed_request_in_model"`
	Waiting              *uint64 `json:"waiting"`
	Stalled              *uint64 `json:"stalled"`
	Interrupted          *uint64 `json:"interrupted"`
	OutsideClassifier    *uint64 `json:"outside_classifier"`
	ResidualGap          *uint64 `json:"residual_gap"`
	Unknown              *uint64 `json:"unknown"`
	BuildWait            *uint64 `json:"build_wait"`
	CIWait               *uint64 `json:"ci_wait"`
	MergeQueueWait       *uint64 `json:"merge_queue_wait"`
	PersonWait           *uint64 `json:"person_wait"`
	RefusedModelCall     *uint64 `json:"refused_model_call"`
	FailedModelRequest   *uint64 `json:"failed_model_request"`
	AgentWait            *uint64 `json:"agent_wait"`
	CommandWait          *uint64 `json:"command_wait"`
	Idle                 *uint64 `json:"idle"`
	InterruptedOther     *uint64 `json:"interrupted_other"`
	CauseUnknown         *uint64 `json:"cause_unknown"`
}

type experimentUnknownPartRead struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

type experimentToolRead struct {
	Class  string  `json:"class"`
	MS     uint64  `json:"ms"`
	WorkMS *uint64 `json:"work_ms"`
	Starts uint64  `json:"starts"`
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
	OpenMS           *uint64                        `json:"open_ms"`
	OpenMSUnknown    *string                        `json:"open_ms_unknown"`
	Parts            experimentPartsRead            `json:"parts"`
	PartsUnknown     []experimentUnknownPartRead    `json:"parts_unknown" nullable:"false"`
	PartsMayInclude  []experimentPartMayIncludeRead `json:"parts_may_include" nullable:"false"`
	Unmeasured       *int                           `json:"unmeasured"`
	Tools            []experimentToolRead           `json:"tools" nullable:"false"`
	ToolsUnknown     *string                        `json:"tools_unknown"`
	ToolsWorkUnknown *string                        `json:"tools_work_unknown"`
}

type experimentRoleRead struct {
	Role             string                         `json:"role"`
	Sessions         int                            `json:"sessions"`
	Parts            experimentPartsRead            `json:"parts"`
	PartsUnknown     []experimentUnknownPartRead    `json:"parts_unknown" nullable:"false"`
	PartsMayInclude  []experimentPartMayIncludeRead `json:"parts_may_include" nullable:"false"`
	States           map[string]uint64              `json:"states" nullable:"false"`
	Tools            []experimentToolRead           `json:"tools" nullable:"false"`
	ToolsUnknown     *string                        `json:"tools_unknown"`
	ToolsWorkUnknown *string                        `json:"tools_work_unknown"`
	ModelCalls       uint64                         `json:"model_calls"`
	USD              *float64                       `json:"usd"`
	USDUnknown       *string                        `json:"usd_unknown"`
	Unpriced         uint64                         `json:"unpriced"`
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
	Hours            uint64                         `json:"hours"`
	OpenMS           *uint64                        `json:"open_ms"`
	OpenMSUnknown    *string                        `json:"open_ms_unknown"`
	Parts            experimentPartsRead            `json:"parts"`
	PartsUnknown     []experimentUnknownPartRead    `json:"parts_unknown" nullable:"false"`
	PartsMayInclude  []experimentPartMayIncludeRead `json:"parts_may_include" nullable:"false"`
	States           map[string]uint64              `json:"states" nullable:"false"`
	Tools            []experimentToolRead           `json:"tools" nullable:"false"`
	ToolsUnknown     *string                        `json:"tools_unknown"`
	ToolsWorkUnknown *string                        `json:"tools_work_unknown"`
	USD              *float64                       `json:"usd"`
	USDUnknown       *string                        `json:"usd_unknown"`
	ModelCalls       uint64                         `json:"model_calls"`
	Unpriced         uint64                         `json:"unpriced"`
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
	page[experimentLabelRead]
	Window    experimentWindowRead `json:"window"`
	Telemetry telemetryStatus      `json:"telemetry"`
	Pages     experimentPagesRead  `json:"pages"`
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
// these are the bounds of a read of millisecond times: the session views, whose since and until are
// DateTime64(3), and MLflow's readings.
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
	ties         []telemetry.ExperimentSessionTie
	labelTies    []experimentLabelTies
	sums         []telemetry.ExperimentSessionSum
	calledBefore map[experimentSessionKey]bool
	pages        []telemetry.ExperimentPage
	tiesAt       time.Time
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
	ctx context.Context, r *http.Request, project string, selectionOf experimentSelectionOf, from, to time.Time,
) (experimentReading, error) {
	from, to = experimentMilliBound(from), experimentMilliBound(to)
	scope, selected, err := s.experimentKeys(ctx, r, project, selectionOf)
	if errors.Is(err, errExperimentOutOfReach) {
		return experimentReading{}, nil
	}
	if err != nil {
		return experimentReading{}, err
	}
	if len(selected.keys) == 0 {
		return experimentReading{}, nil
	}
	read := experimentReading{tiesAt: s.clock().Now().UTC(), calledBefore: map[experimentSessionKey]bool{}}
	pages, err := s.telemetry.ExperimentPageBounds(ctx, scope, selected.keys, from, to)
	if err != nil {
		return experimentReading{}, err
	}
	if len(pages) == 0 {
		pages = []telemetry.ExperimentPage{{}}
	}
	reads := make([]experimentPageRead, len(pages))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(experimentPagesAtOnce)
	for index, page := range pages {
		readCtx, err := poolguard.ForConcurrentRead(groupCtx)
		if err != nil {
			_ = group.Wait()
			return experimentReading{}, err
		}
		group.Go(func() error {
			pageRead, err := s.readExperimentPage(readCtx, r, project, selectionOf, from, to, page)
			reads[index] = pageRead
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return experimentReading{}, err
	}
	for _, page := range reads {
		read.pages = append(read.pages, page.pages...)
		read.ties = append(read.ties, page.ties...)
		read.labelTies = append(read.labelTies, page.labelTies...)
		read.sums = append(read.sums, page.sums...)
		for _, sum := range page.before {
			if sum.ModelCalls > 0 {
				read.calledBefore[experimentSessionKey{host: sum.Host, id: sum.SessionID}] = true
			}
		}
	}
	return read, nil
}

const experimentReadLimit = 307

type experimentPageRead struct {
	pages     []telemetry.ExperimentPage
	ties      []telemetry.ExperimentSessionTie
	labelTies []experimentLabelTies
	sums      []telemetry.ExperimentSessionSum
	before    []telemetry.ExperimentSessionSum
}

func (s *server) readExperimentPage(
	ctx context.Context, r *http.Request, project string, selectionOf experimentSelectionOf, from, to time.Time, page telemetry.ExperimentPage,
) (experimentPageRead, error) {
	read := experimentPageRead{pages: []telemetry.ExperimentPage{page}}
	scope, selected, err := s.experimentKeys(ctx, r, project, selectionOf)
	if errors.Is(err, errExperimentOutOfReach) {
		return read, nil
	}
	keys := selected.keys
	if err != nil || len(keys) == 0 {
		return read, err
	}
	reader := s.telemetry
	err = func() error {
		var err error
		if read.ties, err = reader.ExperimentSessionTies(ctx, scope, keys, from, to, page); err != nil {
			return err
		}
		if read.sums, err = reader.ExperimentSessionSums(ctx, scope, keys, from, to, page); err != nil {
			return err
		}
		if slices.ContainsFunc(read.sums, experimentToolsOnly) {
			read.before, err = reader.ExperimentSessionSums(ctx, scope, keys, from.Add(-time.Hour), from, page)
		}
		return err
	}()
	if !telemetry.IsCode(err, experimentReadLimit) {
		if err == nil && selected.labelsOfIssue != nil && len(read.ties) > 0 {
			labelsOfTiedIssues := map[string][]string{}
			for _, tie := range read.ties {
				if _, seen := labelsOfTiedIssues[tie.IssueKey]; !seen {
					labelsOfTiedIssues[tie.IssueKey] = selected.labelsOfIssue[tie.IssueKey]
				}
			}
			read.labelTies = []experimentLabelTies{{ties: read.ties, labelsOfIssue: labelsOfTiedIssues}}
			read.ties = nil
		}
		return read, err
	}
	middle, ids, midErr := reader.ExperimentPageMidpoint(ctx, scope, keys, from, to, page)
	if midErr != nil {
		return experimentPageRead{}, midErr
	}
	switch ids {
	case 0:
		return experimentPageRead{pages: []telemetry.ExperimentPage{page}}, nil
	case 1:
		return experimentPageRead{}, fmt.Errorf("the store refuses a page of one session past its read limit: %w", err)
	}
	var split experimentPageRead
	for _, half := range []telemetry.ExperimentPage{{FirstID: page.FirstID, EndID: middle}, {FirstID: middle, EndID: page.EndID}} {
		halfRead, err := s.readExperimentPage(ctx, r, project, selectionOf, from, to, half)
		if err != nil {
			return experimentPageRead{}, err
		}
		split.pages = append(split.pages, halfRead.pages...)
		split.ties = append(split.ties, halfRead.ties...)
		split.labelTies = append(split.labelTies, halfRead.labelTies...)
		split.sums = append(split.sums, halfRead.sums...)
		split.before = append(split.before, halfRead.before...)
	}
	return split, nil
}

func experimentToolsOnly(sum telemetry.ExperimentSessionSum) bool {
	return len(sum.Tools) > 0 && sum.ModelCalls == 0
}

type experimentSplit struct {
	hours        uint64
	unmeasured   uint64
	openMS       uint64
	parts        map[string]uint64
	states       map[string]uint64
	tools        map[string]experimentToolRead
	usd          float64
	modelCalls   uint64
	unpriced     uint64
	published    time.Time
	calledBefore bool
}

func (split *experimentSplit) addSum(sum telemetry.ExperimentSessionSum) {
	split.hours += sum.Hours
	split.unmeasured += sum.Unmeasured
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
}

func (split *experimentSplit) addTool(class string, ms, starts uint64) {
	if split.tools == nil {
		split.tools = map[string]experimentToolRead{}
	}
	held := split.tools[class]
	split.tools[class] = experimentToolRead{Class: class, MS: held.MS + ms, Starts: held.Starts + starts}
}

func (split *experimentSplit) merge(other *experimentSplit) {
	split.hours += other.hours
	split.unmeasured += other.unmeasured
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
		split.addTool(class, tool.MS, tool.Starts)
	}
	split.usd += other.usd
	split.modelCalls += other.modelCalls
	split.unpriced += other.unpriced
	if other.published.After(split.published) {
		split.published = other.published
	}
}

type experimentGroup struct {
	split      experimentSplit
	sessions   int
	uncosted   int
	withoutRow int
	unpriced   int
	toolsOnly  int
	unmeasured int
}

func (group *experimentGroup) add(session *experimentSplit) {
	group.sessions++
	group.split.merge(session)
	toolsOnly := len(session.tools) > 0 && session.modelCalls == 0 && !session.calledBefore
	switch {
	case session.hours == 0:
		group.withoutRow++
	case session.unpriced > 0:
		group.unpriced++
	case toolsOnly:
		group.toolsOnly++
	}
	if session.hours == 0 || session.unpriced > 0 || toolsOnly {
		group.uncosted++
	}
	if session.hours == 0 || session.unmeasured > 0 {
		group.unmeasured++
	}
}

func experimentSplitUnknown(group *experimentGroup) *string {
	if group.sessions == 0 {
		return new("the store answered no session of these issues in the window")
	}
	var causes []string
	if group.withoutRow > 0 {
		causes = append(causes, fmt.Sprintf("%d of %d sessions have no hour row in the window", group.withoutRow, group.sessions))
	}
	if group.split.unmeasured > 0 {
		causes = append(causes, fmt.Sprintf("%d of %d hours carry an empty state list, which is no measured split",
			group.split.unmeasured, group.split.hours))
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
			fields.Field(index).Set(reflect.ValueOf(new(group.split.parts[field])))
		}
	}
	return parts, unknown
}

func experimentOpenMSOf(group *experimentGroup) (*uint64, *string) {
	switch {
	case group.sessions == 0:
		return nil, new("the store answered no session of these issues in the window")
	case group.withoutRow > 0:
		return nil, new(fmt.Sprintf("%d of %d sessions have no hour row in the window, which is unknown and not idle time",
			group.withoutRow, group.sessions))
	}
	return new(group.split.openMS), nil
}

func experimentToolsUnknownOf(group *experimentGroup) *string {
	if group.withoutRow == 0 {
		return nil
	}
	return new(fmt.Sprintf("%d of %d sessions have no hour row in the window, so their tool calls are in none of these tools",
		group.withoutRow, group.sessions))
}

func experimentUSDOf(group *experimentGroup) (*float64, *string) {
	if group.sessions == 0 {
		return nil, new("the store answered no session of these issues in the window")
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

// experimentNoPartMayInclude is every parts_may_include Dispatch sends: it runs no rule whose
// unread input could have taken a known part's seconds, so no part may include more.
func experimentNoPartMayInclude() []experimentPartMayIncludeRead {
	return []experimentPartMayIncludeRead{}
}

func experimentToolsOf(sum *experimentSplit) []experimentToolRead {
	tools := make([]experimentToolRead, 0, len(sum.tools))
	for _, class := range slices.Sorted(maps.Keys(sum.tools)) {
		tools = append(tools, sum.tools[class])
	}
	return tools
}

func experimentStatesOf(sum *experimentSplit) map[string]uint64 {
	states := make(map[string]uint64, len(sum.states))
	maps.Copy(states, sum.states)
	return states
}

type experimentSessionKey struct{ host, id string }

type experimentSums struct {
	total    experimentGroup
	roles    map[string]*experimentGroup
	sessions map[experimentSessionKey]*experimentSplit
	ties     map[experimentSessionKey]telemetry.ExperimentSessionTie
	order    []experimentSessionKey
	orphans  int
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
		sums.sessions[key] = &experimentSplit{calledBefore: read.calledBefore[key]}
		sums.order = append(sums.order, key)
	}
	for _, sum := range read.sums {
		session, held := sums.sessions[experimentSessionKey{host: sum.Host, id: sum.SessionID}]
		if !held {
			sums.orphans++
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

const experimentTopSessions = 8

func (sums *experimentSums) roleReads(sessions []experimentSessionRead) []experimentRoleRead {
	roles := make([]experimentRoleRead, 0, len(sums.roles))
	for _, name := range slices.Sorted(maps.Keys(sums.roles)) {
		group := sums.roles[name]
		parts, unknown := experimentPartsOf(group, experimentSplitUnknown(group))
		usd, usdUnknown := experimentUSDOf(group)
		roles = append(roles, experimentRoleRead{
			Role: name, Sessions: group.sessions, Parts: parts, PartsUnknown: unknown, PartsMayInclude: experimentNoPartMayInclude(),
			States: experimentStatesOf(&group.split), Tools: experimentToolsOf(&group.split),
			ToolsUnknown: experimentToolsUnknownOf(group), ToolsWorkUnknown: new(experimentToolWorkUnknown), USD: usd, USDUnknown: usdUnknown,
			ModelCalls: group.split.modelCalls, Unpriced: group.split.unpriced, Unmeasured: new(group.unmeasured),
			Top: experimentTopOf(sessions, name),
		})
	}
	return roles
}

func experimentTopOf(sessions []experimentSessionRead, role string) []experimentSessionRead {
	top := []experimentSessionRead{}
	for _, session := range sessions {
		if session.Role == role {
			top = append(top, session)
		}
	}
	slices.SortFunc(top, func(left, right experimentSessionRead) int {
		switch {
		case left.Parts.Work == nil && right.Parts.Work != nil:
			return 1
		case left.Parts.Work != nil && right.Parts.Work == nil:
			return -1
		case left.Parts.Work != nil && *left.Parts.Work != *right.Parts.Work:
			return cmp.Compare(*right.Parts.Work, *left.Parts.Work)
		}
		return cmp.Or(strings.Compare(left.SessionID, right.SessionID), strings.Compare(left.Host, right.Host))
	})
	return top[:min(len(top), experimentTopSessions)]
}

func (sums *experimentSums) sessionReads() []experimentSessionRead {
	reads := make([]experimentSessionRead, 0, len(sums.order))
	for _, key := range sums.order {
		tie, split := sums.ties[key], sums.sessions[key]
		one := &experimentGroup{}
		one.add(split)
		parts, unknown := experimentPartsOf(one, experimentSplitUnknown(one))
		openMS, openMSUnknown := experimentOpenMSOf(one)
		usd, usdUnknown := experimentUSDOf(one)
		reads = append(reads, experimentSessionRead{
			Host: tie.Host, SessionID: tie.SessionID, IssueKey: tie.IssueKey, Role: tie.WorkerRole,
			FoundBy: tie.FoundBy, StartedAt: tie.StartedAt, EndedAt: tie.EndedAt, TieVersion: tie.Version,
			Hours: split.hours, OpenMS: openMS, OpenMSUnknown: openMSUnknown, Parts: parts, PartsUnknown: unknown,
			PartsMayInclude: experimentNoPartMayInclude(), States: experimentStatesOf(split), Tools: experimentToolsOf(split),
			ToolsUnknown: experimentToolsUnknownOf(one), ToolsWorkUnknown: new(experimentToolWorkUnknown),
			USD: usd, USDUnknown: usdUnknown, ModelCalls: split.modelCalls, Unpriced: split.unpriced,
		})
	}
	return reads
}

func (sums *experimentSums) hosts() []string {
	hosts := map[string]struct{}{}
	for _, tie := range sums.ties {
		hosts[tie.Host] = struct{}{}
	}
	return nonNil(slices.Sorted(maps.Keys(hosts)))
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

func experimentSourceReads(status telemetryStatus, read experimentReading, sums *experimentSums,
	merges, grades, record experimentSourceRead, to, now time.Time,
) experimentSourcesRead {
	var hours experimentSourceRead
	switch {
	case status.State != telemetryConfigured:
		hours.Reason = status.Note
	case len(read.pages) == 0:
		hours = experimentSourceRead{ObservedAt: new(now), Reason: new("no session hours were read for the window")}
	default:
		published := sums.total.split.published
		hours = experimentSourceRead{
			ObservedAt: new(read.tiesAt), Version: experimentPublication(published), PublishedAt: experimentPublishedAt(published),
		}
		var reasons []string
		if sums.total.sessions == 0 {
			reasons = append(reasons, "no tied sessions were read, so there is no session-hour publication for the window")
		}
		if sums.total.withoutRow > 0 {
			reasons = append(reasons, fmt.Sprintf("%d of %d sessions have no hour the store has published in the window",
				sums.total.withoutRow, sums.total.sessions))
		}
		if lagging := sums.lagging(to, now); lagging > 0 {
			reasons = append(reasons, fmt.Sprintf("%d of %d sessions were last published before the end of their work in the window, "+
				"so their later work is in none of these numbers", lagging, sums.total.sessions))
		}
		if len(reasons) > 0 {
			hours.Reason = new(strings.Join(reasons, "; "))
		}
	}
	return experimentSourcesRead{Sessions: hours, Calls: hours, Merges: merges, Grades: grades, Record: record}
}

func (sums *experimentSums) lagging(to, now time.Time) int {
	lagging := 0
	for _, key := range sums.order {
		split := sums.sessions[key]
		if split.hours == 0 {
			continue
		}
		end := to
		if now.Before(end) {
			end = now
		}
		if ended := sums.ties[key].EndedAt; ended != nil && ended.Before(end) {
			end = *ended
		}
		if split.published.Before(end) {
			lagging++
		}
	}
	return lagging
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
	var read, others experimentReading
	var readErr error
	if s.telemetry != nil {
		read, readErr = s.readExperimentWindow(ctx, r, project,
			func(ctx context.Context, viewer model.Viewer) (experimentSelection, error) {
				keys, err := s.experimentLabelKeys(ctx, viewer, project, label)
				return experimentSelection{keys: keys}, err
			}, from, to)
		if readErr == nil {
			others, readErr = s.readExperimentWindow(ctx, r, project,
				func(ctx context.Context, viewer model.Viewer) (experimentSelection, error) {
					keys, err := s.experimentOtherKeys(ctx, viewer, project, label)
					return experimentSelection{keys: keys}, err
				}, from, to)
		}
	}
	if readErr != nil {
		read, others = experimentReading{}, experimentReading{}
	}
	status := telemetryStatusOf(s.telemetry, readErr)
	sums := experimentSumsOf(read)
	splitUnknown := experimentSplitUnknown(&sums.total)
	usd, usdUnknown := experimentUSDOf(&sums.total)
	openMS, openMSUnknown := experimentOpenMSOf(&sums.total)
	othersRead := experimentOthersOf(sums, others)
	total := experimentTotalRead{
		Sessions: new(sums.total.sessions), Hours: new(sums.total.split.hours), OpenMS: openMS, OpenMSUnknown: openMSUnknown,
		Unmeasured: new(sums.total.unmeasured), Tools: experimentToolsOf(&sums.total.split),
		ToolsUnknown: experimentToolsUnknownOf(&sums.total), ToolsWorkUnknown: new(experimentToolWorkUnknown),
		PartsMayInclude: experimentNoPartMayInclude(),
	}
	cost := experimentCostRead{
		USD: usd, USDUnknown: usdUnknown, ModelCalls: new(sums.total.split.modelCalls),
		Unpriced: new(sums.total.split.unpriced), Uncosted: new(sums.total.uncosted),
	}
	if status.State != telemetryConfigured {
		splitUnknown, cost.USDUnknown, total.OpenMSUnknown = status.Note, status.Note, status.Note
		total.Sessions, total.Hours, total.Unmeasured, total.Tools = nil, nil, nil, []experimentToolRead{}
		total.SessionsUnknown, total.HoursUnknown, total.ToolsUnknown = status.Note, status.Note, status.Note
		cost.ModelCalls, cost.Unpriced, cost.Uncosted, cost.CallsUnknown = nil, nil, nil, status.Note
		othersRead.Sessions, othersRead.SessionsUnknown = nil, status.Note
		othersRead.USD, othersRead.USDUnknown = nil, status.Note
		othersRead.Tools, othersRead.ToolsUnknown = []experimentToolRead{}, status.Note
	}
	total.Parts, total.PartsUnknown = experimentPartsOf(&sums.total, splitUnknown)
	sessions := sums.sessionReads()
	answer := experimentActivityRead{
		Experiment: new(id),
		Label:      label,
		Window:     experimentWindowRead{From: from, To: to},
		Issues:     experimentIssuesRead{Count: len(keys), Keys: keys},
		Telemetry:  status,
		Pages:      experimentPagesRead{Read: len(read.pages), SessionIDs: experimentPageIDs(read.pages)},
		Delivered:  delivered,
		Grades:     graded,
		Record:     record,
		Total:      total,
		Roles:      sums.roleReads(sessions),
		Cost:       cost,
		PerProof:   experimentPerProofOf(delivered, total.Parts.Work, splitUnknown, cost.USD, cost.USDUnknown),
		Others:     othersRead,
		Sources:    experimentSourceReads(status, read, sums, merges, grades, recordSource, to, s.clock().Now().UTC()),
		Notes:      experimentNotes(status, sums),
	}
	if slices.Contains(query.Include, experimentIncludeSessions) {
		answer.Sessions = &sessions
	}
	WriteJSON(w, http.StatusOK, answer)
}

func experimentOthersOf(sums *experimentSums, others experimentReading) experimentOthersRead {
	hosts := sums.hosts()
	read := experimentOthersRead{Hosts: hosts, Sessions: new(0), Tools: []experimentToolRead{}, ToolsWorkUnknown: new(experimentToolWorkUnknown)}
	if len(hosts) == 0 {
		read.USDUnknown = new("the experiment has no session in the window, so it has no host")
		return read
	}
	kept := experimentReading{}
	for _, tie := range others.ties {
		if slices.Contains(hosts, tie.Host) {
			kept.ties = append(kept.ties, tie)
		}
	}
	for _, sum := range others.sums {
		if slices.Contains(hosts, sum.Host) {
			kept.sums = append(kept.sums, sum)
		}
	}
	kept.calledBefore = others.calledBefore
	sideways := experimentSumsOf(kept)
	read.Sessions = new(sideways.total.sessions)
	read.USD, read.USDUnknown = experimentUSDOf(&sideways.total)
	read.Tools, read.ToolsUnknown = experimentToolsOf(&sideways.total.split), experimentToolsUnknownOf(&sideways.total)
	return read
}

func experimentNotes(status telemetryStatus, sums *experimentSums) []string {
	notes := []string{}
	if status.Note != nil {
		notes = append(notes, *status.Note)
	}
	if status.State != telemetryConfigured {
		return notes
	}
	if sums.total.sessions == 0 {
		notes = append(notes, "the store answered no session of these issues in the window")
	}
	if sums.total.withoutRow > 0 {
		notes = append(notes, fmt.Sprintf("%d of %d sessions have no hour in the window: "+
			"the store has built none, which is unknown and not idle time", sums.total.withoutRow, sums.total.sessions))
	}
	if sums.total.split.unmeasured > 0 {
		notes = append(notes, fmt.Sprintf("%d of %d hours carry an empty state list, which is no measured split, "+
			"so the time split reads unknown", sums.total.split.unmeasured, sums.total.split.hours))
	}
	if sums.orphans > 0 {
		notes = append(notes, fmt.Sprintf("%d sessions have hours and no tie of these issues, and count towards nothing", sums.orphans))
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
			}, from, to)
	}
	if readErr != nil {
		read = experimentReading{}
	}
	status := telemetryStatusOf(s.telemetry, readErr)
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
		row := experimentLabelRead{Label: label, Issues: len(keysOfLabel[label])}
		if id, named := experimentOfLabel(label); named {
			row.Experiment = new(id)
		}
		if status.State == telemetryConfigured {
			row.Sessions = new(len(sessionsOfLabel[label]))
		} else {
			row.SessionsUnknown = status.Note
		}
		rows = append(rows, row)
	}
	WriteJSON(w, http.StatusOK, experimentLabelsRead{
		page:      pageOf(rows, query.pageQuery),
		Window:    experimentWindowRead{From: from, To: to},
		Telemetry: status,
		Pages:     experimentPagesRead{Read: len(read.pages), SessionIDs: experimentPageIDs(read.pages)},
	})
}

func experimentPageIDs(pages []telemetry.ExperimentPage) []string {
	ids := make([]string, 0, len(pages))
	for _, page := range pages {
		ids = append(ids, page.FirstID)
	}
	return ids
}
