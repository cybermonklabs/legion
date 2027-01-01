package legion

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type daemonLeaseInput struct {
	Project string `path:"key"`
}

type daemonLeaseResponse struct {
	LastCheckInAt  *time.Time `json:"last_check_in_at,omitempty"`
	LeaseUntil     *time.Time `json:"lease_until,omitempty"`
	LeaseCheckedAt *time.Time `json:"lease_checked_at,omitempty"`
}

type daemonLeaseOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         daemonLeaseResponse
}

var readDaemonLease = routing.Declare(routing.NewSet(core.ModuleAPI, routing.Policy{}), routing.Operation[daemonLeaseInput, daemonLeaseOutput]{
	Huma: huma.Operation{
		Method: http.MethodGet, Path: "/projects/{key}/legion/daemon-lease",
		Description: "Read the project's last accepted Legion daemon check-in, its lease expiry, and the server time of this read. " +
			"Returns an empty object before the first check-in. A missing or hidden project returns 404 PROJECT_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, ProjectOf: routing.ProjectPathProject, OnRequestPool: true,
		Resource: "daemon-lease", Kind: routing.KindSingleton, Read: core.ReadNoHistory,
		Refusals: []apicode.Refusal{pathProjectMalformedRefusal, core.ProjectMissingRefusal},
	},
	Answers: routing.AnswerForm{
		Headers: map[string]string{"Cache-Control": "Prevent reuse of the server time in the answer."},
		NoETag:  "Each answer carries a fresh server time.",
	},
})

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	binding := routing.Bind(readDaemonLease, (&Server{Server: s}).getDaemonLease, routing.Hooks{})
	facts := binding.Facts()
	policy := facts.Policy
	return core.RouteRow{
		Method: facts.Ref.Method, Pattern: facts.Ref.Path, Description: facts.Huma.Description,
		Caller: policy.Caller, Versions: policy.Versions, Sight: policy.Sight, ProjectOf: policy.ProjectOf,
		OnRequestPool: policy.OnRequestPool, Resource: policy.Resource, Kind: policy.Kind, Read: policy.Read,
		Refusals: policy.Refusals,
		Shape: core.RouteShape{
			Status: facts.Answers.Status, Response: facts.Answers.Response, Headers: facts.Answers.Headers, NoETag: facts.Answers.NoETag,
		},
		Handler: humaconfig.RouteHandler(binding, func(r *http.Request) *routing.Request {
			return humaserve.NewRequest(s, r)
		}),
	}
})

func (s *Server) getDaemonLease(ctx context.Context, input *daemonLeaseInput) (*daemonLeaseOutput, error) {
	key := strings.TrimSpace(input.Project)
	if !core.ProjectKeyPattern.MatchString(key) {
		return nil, apicode.Refuse(apicode.InvalidProject, "%s", core.ProjectKeyProblem("project", key))
	}
	answer := &daemonLeaseOutput{CacheControl: "no-store"}
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `select l.last_check_in_at, l.lease_until,
			case when l.project is not null then clock_timestamp() end
			from projects p left join legion_daemon_check_ins l on l.project = p.key
			where p.key = $1 and `+access.ProjectClause("p.key", "$2"), key, access.VisibilityArgument(viewer)).
			Scan(&answer.Body.LastCheckInAt, &answer.Body.LeaseUntil, &answer.Body.LeaseCheckedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return core.ErrProjectNotFound()
		}
		if err != nil {
			return fmt.Errorf("read the project daemon lease: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}
