package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/activityhours"
	"github.com/sjawhar/envoy/internal/dispatch/activitystuck"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type activityQuery struct {
	routing.PageQuery `dispatch:"private"`
	Project           string     `query:"project" required:"true"`
	By                string     `query:"by" required:"true"`
	From              *time.Time `query:"from" required:"true"`
	To                *time.Time `query:"to" required:"true"`
	Root              string     `query:"root"`
	State             string     `query:"state"`
	View              string     `query:"view"`
	Label             []string   `query:"label"`
	Include           []string   `query:"include" enum:"numbers,sessions"`
	ChangeAt          *time.Time `query:"change_at"`
}

func (s *server) activityReaders() activity.ReaderTable {
	return activity.ReaderTable{
		{By: activity.ByIssue, State: activity.StateStuck}: activitystuck.Read,
		{By: activity.ByIssue, View: activity.ViewHours}:   activityhours.Reader(s.Deps.ActivityHours),
	}.WithExperiment(s.Deps.ActivityExperiments, s.Deps.ActivityExperimentReader)
}

const activitySupported = "by=issue with state=stuck or view=hours"

// activityServed says which requests this server reads: the readers by issue it holds, and
// by=experiment where the deployment's setting registered that reader.
func activityServed(readers activity.ReaderTable) string {
	if _, ok := readers[activity.Key{By: activity.ByExperiment}]; ok {
		return activitySupported + ", and by=experiment"
	}
	return activitySupported + " alone"
}

var experimentLabel = regexp.MustCompile(`^experiment:[a-z][a-z0-9-]{1,29}$`)

const comparisonMaxWindow = 168 * time.Hour

func experimentRequestOf(query activityQuery, window activity.Window) error {
	experiment := query.By == string(activity.ByExperiment)
	numbers := slices.Contains(query.Include, activity.IncludeNumbers)
	switch {
	case len(query.Label) > 0 && !experiment:
		return core.InputErrorf("label", apicode.InvalidInput, "label goes with by=experiment alone")
	case len(query.Include) > 0 && !experiment:
		return core.InputErrorf("include", apicode.InvalidInput, "include goes with by=experiment alone")
	case query.ChangeAt != nil && !experiment:
		return core.InputErrorf("change_at", apicode.InvalidInput, "change_at goes with by=experiment alone")
	case len(query.Label) > 2:
		return core.InputErrorf("label", apicode.InvalidInput, "label names at most two experiments, and this request names %d", len(query.Label))
	case len(query.Label) == 2 && query.Label[0] == query.Label[1]:
		return core.InputErrorf("label", apicode.InvalidInput, "label names two experiments, and they must differ")
	}
	for _, label := range query.Label {
		if !experimentLabel.MatchString(label) {
			return core.InputErrorf("label", apicode.InvalidInput,
				"label takes experiment: followed by an experiment ID (a lower-case letter, then 1 to 29 lower-case letters, digits or hyphens); %q is not one", label)
		}
	}
	switch {
	case numbers && len(query.Label) == 0:
		return core.InputErrorf("include", apicode.InvalidInput, "include=numbers goes with one or two label values")
	case query.ChangeAt != nil && (len(query.Label) != 1 || !numbers):
		return core.InputErrorf("change_at", apicode.InvalidInput, "change_at goes with one label and include=numbers")
	case query.ChangeAt != nil && !query.ChangeAt.Equal(window.From.Add(window.To.Sub(window.From)/2)):
		return core.InputErrorf("change_at", apicode.InvalidInput, "change_at must be the middle of the window, %s",
			window.From.Add(window.To.Sub(window.From)/2).UTC().Format(time.RFC3339Nano))
	case numbers && (len(query.Label) == 2 || query.ChangeAt != nil) && window.To.Sub(window.From) > comparisonMaxWindow:
		return core.InputErrorf("to", apicode.InvalidInput, "a comparison reads at most 168 hours, and this window is %s", window.To.Sub(window.From))
	case slices.Contains(query.Include, activity.IncludeSessions):
		return core.Errorf(apicode.NotFound, "no reader of include=sessions: this server reads include=numbers alone")
	}
	return nil
}

func activityRequestOf(query activityQuery) (activity.Request, error) {
	switch {
	case query.Project == "":
		return activity.Request{}, core.InputErrorf("project", apicode.InvalidInput,
			"project is required: the key of the project whose activity is read")
	case !core.ProjectKeyPattern.MatchString(query.Project):
		return activity.Request{}, core.InputErrorf("project", apicode.InvalidInput, "%s", core.ProjectKeyProblem("project", query.Project))
	case query.By == "":
		return activity.Request{}, core.InputErrorf("by", apicode.InvalidInput, "by is required: %s", activitySupported)
	case query.By != string(activity.ByIssue) && query.By != string(activity.ByExperiment):
		return activity.Request{}, core.InputErrorf("by", apicode.InvalidInput, "by takes issue or experiment; %q is neither", query.By)
	case query.State != "" && query.View != "":
		return activity.Request{}, core.InputErrorf("view", apicode.InvalidInput, "view and state each select the rows; name one of the two")
	case query.Root != "" && query.By != string(activity.ByIssue):
		return activity.Request{}, core.InputErrorf("root", apicode.InvalidInput, "root goes with by=issue alone")
	}
	window, err := activity.NewWindow(query.From, query.To)
	if refusal := (*activity.Refusal)(nil); errors.As(err, &refusal) {
		return activity.Request{}, core.InputErrorf(refusal.Member, apicode.InvalidInput, "%s", refusal.Text)
	} else if err != nil {
		return activity.Request{}, err
	}
	if err := experimentRequestOf(query, window); err != nil {
		return activity.Request{}, err
	}
	var changeAt *time.Time
	if query.ChangeAt != nil {
		changeAt = new(query.ChangeAt.UTC())
	}
	return activity.Request{
		Project:  query.Project,
		Window:   window,
		By:       activity.By(query.By),
		Root:     query.Root,
		State:    query.State,
		View:     query.View,
		Labels:   query.Label,
		Include:  query.Include,
		ChangeAt: changeAt,
		Limit:    query.Limit,
		Offset:   query.Offset,
	}, nil
}

// activityNoReader is the answer to a request whose by, state and view are each a value Dispatch
// knows and that together select no reader this server holds, such as by=experiment, which waits
// for the store's access proof. The reader is the thing the request names, and it is not here, so
// the answer is 404 and the server reads nothing.
func activityNoReader(request activity.Request, served string) error {
	return core.Errorf(apicode.NotFound,
		"no reader of by=%s with state=%q and view=%q: this server reads %s",
		request.By, request.State, request.View, served)
}

func activityRefusal(err error, request activity.Request) error {
	var label *activity.LabelNotFound
	switch {
	case errors.As(err, &label):
		return core.Errorf(apicode.NotFound, "no issue of project %s that you read carries the label %s", request.Project,
			strings.TrimSpace(label.Label))
	case errors.Is(err, activity.ErrOutOfReach):
		return core.ErrProjectNotFound()
	case errors.Is(err, activity.ErrRootNotFound):
		return core.IssueNotFoundV2(request.Root)
	}
	return err
}

func (s *server) readActivity(w http.ResponseWriter, r *http.Request) {
	request, err := activityRequestOf(core.V2Query[activityQuery](r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	readers := s.activityReaders()
	reader, ok := readers[activity.KeyOf(request)]
	if !ok {
		s.WriteHandlerError(w, r, activityNoReader(request, activityServed(readers)))
		return
	}
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		s.WriteHandlerError(w, r, core.ErrNoAdmittedCaller)
		return
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	db := s.StoreOf(ctx).Pool
	selector := activity.Selector{Root: request.Root}
	scope, err := activity.Resolve(ctx, db, viewer, request.Project, selector)
	if err != nil {
		s.WriteHandlerError(w, r, activityRefusal(err, request))
		return
	}
	recheck := func(ctx context.Context) (activity.Scope, error) {
		current, err := s.ViewerOf(ctx, caller)
		if err != nil {
			return activity.Scope{}, err
		}
		return activity.Resolve(ctx, db, current, request.Project, selector)
	}
	page, err := reader(ctx, activity.Read{
		Request: request,
		Scope:   scope,
		Recheck: recheck,
		DB:      db,
		Store:   s.Deps.ActivityStore,
		Content: s.Deps.ContentStore,
		Origins: s.Deps.Origins,
		Now:     time.Now().UTC(),
	})
	if err != nil {
		s.WriteHandlerError(w, r, activityRefusal(err, request))
		return
	}
	core.WriteJSON(w, http.StatusOK, page)
}
