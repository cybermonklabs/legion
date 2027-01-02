package api

import (
	"context"
	"errors"
	"net/http"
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
	return activity.Request{
		Project: query.Project,
		Window:  window,
		By:      activity.By(query.By),
		Root:    query.Root,
		State:   query.State,
		View:    query.View,
		Limit:   query.Limit,
		Offset:  query.Offset,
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
	switch {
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
