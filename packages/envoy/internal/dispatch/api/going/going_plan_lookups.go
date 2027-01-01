package going

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type PlanBackend struct {
	server        *core.Server
	person        model.Actor
	Q             core.Queryer `json:"-" dispatch:"private"`
	viewer        model.Viewer
	visibility    []byte
	Writer        core.IssueWriter  `json:"-" dispatch:"private"`
	Lookups       goingplan.Lookups `json:"-" dispatch:"private"`
	issues        map[string]model.Issue
	Run           string `json:"-" dispatch:"private"`
	mentions      []string
	mentionsKnown bool
	ticked        []string
	tickedKnown   bool
	landingsOf    string
	landings      []goingplan.Landing
}

func (s *Server) GoingPlanBackend(ctx context.Context, q core.Queryer, person model.Actor) (*PlanBackend, error) {
	credential := person.Credential
	if credential == nil || credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly {
		return nil, goingplan.Refusal{Reason: "the run credential does not permit changes"}
	}
	return s.GoingPlanReader(ctx, q, person)
}

func (s *Server) GoingPlanReader(ctx context.Context, q core.Queryer, person model.Actor) (*PlanBackend, error) {
	credential := person.Credential
	viewer, err := access.Resolve(ctx, q, person)
	if err != nil {
		return nil, err
	}
	b := &PlanBackend{server: s.Server, person: person, Q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer),
		Writer: core.IssueWriter{Actor: person, Credential: credential}, issues: make(map[string]model.Issue)}
	b.Lookups = goingplan.Lookups{Person: goingplan.Holder{Kind: person.Kind, ID: person.ID},
		Read: b.read, Catalogue: &s.GoingAPI, Get: b.Get, Was: b.callWas}
	return b, nil
}

func (s *Server) ReleasedGoingPlan(ctx context.Context, caller model.Actor, plan *goingplan.Plan) (*goingplan.Plan, error) {
	reader, err := s.GoingPlanReader(ctx, s.Deps.Store.Pool, caller)
	if err != nil {
		return nil, err
	}
	return reader.Released(ctx, plan)
}

// Released is plan as its reader may read it now (ReleaseForAPI, TellForAPI), or nil when the reader may not read it.
func (b *PlanBackend) Released(ctx context.Context, plan *goingplan.Plan) (*goingplan.Plan, error) {
	err := b.ReleaseForAPI(ctx, plan)
	if err == nil {
		err = b.TellForAPI(ctx, plan)
	}
	var refused goingplan.Refusal
	switch {
	case errors.As(err, &refused):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return plan, nil
}

// Landings is what each row of run's plans did (goingplan.Landings), read once for this reader.
func (b *PlanBackend) Landings(ctx context.Context, run string) ([]goingplan.Landing, error) {
	if b.landingsOf == run {
		return b.landings, nil
	}
	landings, err := goingplan.Landings(ctx, b.Q, run)
	if err != nil {
		return nil, err
	}
	b.landingsOf, b.landings = run, landings
	return landings, nil
}

// HidesNoWords is whether this reader sees every row (access.SeesEveryRow), so that no word of a run can name what it
// may not see and a read of the run asks no word to hide. What a run was made from may still be deleted since, which
// ListedRunSights says for this reader too. A restricted member sees only the projects that name it, also while every
// project is public, so its reads still hide.
func (b *PlanBackend) HidesNoWords() bool {
	return access.SeesEveryRow(b.viewer)
}

func (s *Server) RefusedGoingPlans(ctx context.Context, caller model.Actor, runs []string) (map[string]bool, error) {
	refused := make(map[string]bool, len(runs))
	for _, run := range runs {
		plan, err := goingplan.PlanOf(ctx, s.Deps.Store.Pool, run, model.CanonicalLogin(caller.ID))
		if err == nil && plan != nil {
			plan, err = s.ReleasedGoingPlan(ctx, caller, plan)
		}
		if err != nil {
			return nil, err
		}
		refused[run] = plan == nil
	}
	return refused, nil
}

func (b *PlanBackend) Get(ctx context.Context, target string) (int, json.RawMessage, string, error) {
	answer := Of(b.server).ServeAgentRead(ctx, core.ResolvedCaller{Actor: b.person, Human: b.person.Credential == core.PersonCredential}, target)
	if answer.Cut {
		return 0, nil, "", fmt.Errorf("the read of a change's target ran past %d bytes", agentwire.CallBodyLimit)
	}
	return answer.Status, answer.Body, answer.ETag, nil
}

func (b *PlanBackend) Authorize(ctx context.Context, change agentwire.PlanChange, earlier []goingplan.Row) error {
	if !goingplan.IsCall(change.Tool) {
		return goingplan.Refusal{Reason: "the operation has no plan authority check"}
	}
	call, err := goingapi.ParseCall(change.Arguments)
	if err != nil {
		return err
	}
	key, ofIssue := strings.CutPrefix(call.Path, "/api/v2/issues/")
	if call.Method != http.MethodPatch || !ofIssue || key == "" || strings.Contains(key, "/") || b.Writer.Credential.Holds(model.ScopeP0) {
		return nil
	}
	return b.authorizeP0Patch(ctx, key, call.Body, earlier)
}

func (b *PlanBackend) authorizeP0Patch(ctx context.Context, key string, body map[string]any, earlier []goingplan.Row) error {
	issue, err := b.IssueForAPI(ctx, key)
	if err != nil {
		return err
	}
	write := core.P0Write{}
	if write.Priority, write.NamesPriority, err = callPriority(body); err != nil {
		return err
	}
	var named any
	named, write.NamesParent = body["parent"]
	if parent, _ := named.(string); parent == "" {
		if write.NamesParent, err = issuekit.MovesSeenParent(ctx, b.Q, issue.Key, nil, write.NamesParent); err != nil {
			return err
		}
	} else {
		above, err := b.priorityParent(ctx, parent, earlier)
		if err != nil {
			return err
		}
		if above != "" {
			write.Parent = &above
		}
	}
	if !core.IsPriorityZero(write.Priority) && !write.MovesOrClears() {
		return nil
	}
	move, err := issuekit.ReadPriorityMove(ctx, b.Q, issue.Key, write)
	if err != nil {
		return err
	}
	_, err = issuekit.DecidePatchP0(ctx, b.Q, b.Writer, issue.Project, issue.Key, write, issue.Priority, move)
	return goingPlanPermission(err)
}

func (b *PlanBackend) priorityParent(ctx context.Context, parent string, earlier []goingplan.Row) (string, error) {
	for _, row := range earlier {
		if parent != fmt.Sprintf("$%d", row.Number) {
			continue
		}
		call, err := goingapi.ParseCall(row.Arguments)
		if err != nil {
			return "", err
		}
		priority, named, err := callPriority(call.Body)
		if err != nil {
			return "", err
		}
		if named && priority != nil {
			if core.IsPriorityZero(priority) {
				return "", goingplan.Refusal{Reason: "moving under a new priority-zero issue needs the p0 scope"}
			}
			return "", nil
		}
		above, _ := call.Body["parent"].(string)
		if above == "" {
			return "", nil
		}
		return b.priorityParent(ctx, above, earlier[:row.Number])
	}
	return parent, nil
}

func callPriority(body map[string]any) (*int, bool, error) {
	value, named := body["priority"]
	if !named || value == nil {
		return nil, named, nil
	}
	number, ok := value.(json.Number)
	if !ok {
		return nil, true, goingplan.Refusal{Reason: "priority must be a whole number or null"}
	}
	priority, err := strconv.Atoi(number.String())
	if err != nil {
		return nil, true, goingplan.Refusal{Reason: "priority must be a whole number or null"}
	}
	return &priority, true, nil
}

func goingPlanPermission(err error) error {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) {
		return goingplan.Refusal{Reason: refusal.Error()}
	}
	return err
}

func (b *PlanBackend) Observe(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	shown, err := goingplan.Observe(ctx, b.Lookups, goingplan.Row{Tool: change.Tool, Arguments: change.Arguments, Needs: change.Needs})
	if err != nil {
		return shown, err
	}
	if shown.Keeps == "" {
		err = b.sayCallBeside(ctx, change, &shown)
		return shown, err
	}
	if err := shown.FilterRelationships(ctx, b.VisibleIssues); err != nil {
		return goingplan.Observation{}, err
	}
	err = b.sayBeside(ctx, &shown)
	return shown, err
}

func (b *PlanBackend) ReleaseForAPI(ctx context.Context, plan *goingplan.Plan) error {
	for i := range plan.Rows {
		if err := b.ReleaseRow(ctx, &plan.Rows[i]); err != nil {
			return err
		}
	}
	return nil
}

func (b *PlanBackend) ReleaseRow(ctx context.Context, row *goingplan.Row) error {
	if EarlierPlanRow(*row) {
		return b.releaseEarlierRow(ctx, row)
	}
	if err := b.CheckRowTarget(ctx, *row); err != nil {
		return err
	}
	return row.FilterRelationships(ctx, b.VisibleIssues)
}

// CheckRowTarget refuses a row whose target the backend's person no longer sees, as ReleaseRow does, and leaves what
// the row shows as it is.
func (b *PlanBackend) CheckRowTarget(ctx context.Context, row goingplan.Row) error {
	stop := core.AuthTimeOf(ctx).Span()
	err := goingplan.CheckVisibility(ctx, b.Lookups, row)
	stop()
	var refused goingplan.Refusal
	if errors.As(err, &refused) {
		return PlanTargetRefusal()
	}
	return err
}

func PlanTargetRefusal() goingplan.Refusal {
	return goingplan.Refusal{Reason: "the target does not exist or is not available to this person"}
}

func (b *PlanBackend) read(ctx context.Context, kind, ref string) (json.RawMessage, error) {
	switch kind {
	case "issue":
		issue, err := b.IssueForAPI(ctx, ref)
		if err != nil {
			return nil, err
		}
		return json.Marshal(issue)
	case "project":
		key, err := b.project(ctx, ref)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Key string `json:"key"`
		}{key})
	default:
		return nil, fmt.Errorf("unknown plan lookup %q", kind)
	}
}

func (b *PlanBackend) project(ctx context.Context, ref string) (string, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var key string
	err := b.Q.QueryRow(ctx, `select p.key from projects p where p.key = $1 and `+access.ProjectClause("p.key", "$2"),
		strings.ToUpper(strings.TrimSpace(ref)), b.visibility).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", PlanTargetRefusal()
	}
	return key, err
}

func (b *PlanBackend) VisibleIssues(ctx context.Context, keys []string) (map[string]bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := b.Q.Query(ctx, `select candidate.key from unnest($1::text[]) as candidate(key) where `+
		access.IssueProjectClause("candidate.key", "$2"), keys, b.visibility)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	visible := make(map[string]bool, len(keys))
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		visible[key] = true
	}
	return visible, rows.Err()
}

var goingPlanIssueRow = issuekit.IssueRowCTEsStart + `select $1::text as key),
		` + issuekit.IssueAdvancesTerms + `,
		` + core.IssueComponentsTerms + issuekit.IssueRowCTEsEnd + issueRowLiveColumns + issuekit.IssueProgressColumnsUnread +
	issuekit.IssueRowColumnsAfterProgress + `, ` + issuekit.IssueRowLinksColumn + issuekit.IssueRowFrom + issuekit.IssueRowJoins +
	`i.key = $1 and ` + access.IssueProjectClause("i.key", "$2") + "\n\t"

func (b *PlanBackend) IssueForAPI(ctx context.Context, ref string) (model.Issue, error) {
	if issue, ok := b.issues[ref]; ok {
		return issue, nil
	}
	if named, ok := text.ParseRef(ref, b.server.Deps.Origins); ok && named.Kind == "issue" {
		ref = named.IssueKey
	}
	keys, err := issuekit.IssueRefKeysOn(ctx, b.Q, ref)
	if err != nil {
		return model.Issue{}, goingPlanPermission(err)
	}
	var issue model.Issue
	for _, key := range keys {
		var links []byte
		next, _, err := issuekit.ScanIssueRow(b.Q.QueryRow(ctx, goingPlanIssueRow, key, b.visibility), &links)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return model.Issue{}, err
		}
		if issue.Key != "" {
			return model.Issue{}, goingplan.Refusal{Reason: "the reference names more than one available issue"}
		}
		if err := json.Unmarshal(links, &next.ExternalLinks); err != nil {
			return model.Issue{}, err
		}
		issue = next
	}
	if issue.Key == "" {
		return model.Issue{}, PlanTargetRefusal()
	}
	b.issues[ref], b.issues[issue.Key] = issue, issue
	return issue, nil
}
