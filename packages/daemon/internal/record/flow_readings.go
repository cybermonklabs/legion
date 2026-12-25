package record

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const FlowDeliveryWindow = 24 * time.Hour

const flowVisible = `(r.began_at <= $2 and (r.ended_at is null or r.ended_at > $2)
	or r.delivered_at > $3 and r.delivered_at <= $2)`

func (s *Postgres) FlowRunsTx(ctx context.Context, tx pgx.Tx, project string, at time.Time) ([]FlowRun, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select r.id, r.issue, coalesce(i.repo,''), r.began_at, r.ended_at, r.delivered_at, r.delivery_repo
		from flow_runs r left join issues i on i.project=r.project and i.key=r.issue
		where r.project=$1 and `+flowVisible+` order by r.id`, project, at, at.Add(-FlowDeliveryWindow))
	if err != nil {
		return nil, fmt.Errorf("list %s's in-flight and delivered runs: %w", project, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FlowRun, error) {
		var run FlowRun
		err := row.Scan(&run.ID, &run.Issue, &run.Repo, &run.BeganAt, &run.EndedAt, &run.DeliveredAt, &run.DeliveryRepo)
		return run, err
	})
}

type FlowReading struct {
	Repo        string     `json:"repo"`
	InFlight    int        `json:"inFlight"`
	Delivered   int        `json:"delivered"`
	Reasons     []string   `json:"reasons"`
	TargetHours *string    `json:"targetHours"`
	Limit       *string    `json:"limit"`
	Holding     bool       `json:"holding"`
	Since       *time.Time `json:"since"`
	limitCount  int
}

func (r FlowReading) AtLimit() bool {
	return r.limitCount > 0 && r.InFlight >= r.limitCount
}

type FlowSnapshot struct {
	Runs     []FlowRun
	Readings []FlowReading
	names    map[string]string
}

func (s FlowSnapshot) Repository(repo string) string {
	if name, ok := s.names[strings.ToLower(repo)]; ok {
		return name
	}
	return repo
}

func (s FlowSnapshot) flowTargets(targets map[string]*big.Rat) map[string]*big.Rat {
	if len(s.names) == 0 || len(targets) == 0 {
		return targets
	}
	byCurrent := make(map[string]*big.Rat, len(targets))
	for repo, target := range targets {
		byCurrent[strings.ToLower(s.Repository(repo))] = target
	}
	return byCurrent
}

func (s FlowSnapshot) SetTargetHours(targets map[string]*big.Rat) map[string]*big.Rat {
	targets = s.flowTargets(targets)
	for i := range s.Readings {
		r := &s.Readings[i]
		if target := targets[strings.ToLower(r.Repo)]; target != nil {
			digits, _ := target.FloatPrec()
			r.TargetHours = new(target.FloatString(digits))
			limit, count := signals.FlowLimit(r.Delivered, target)
			r.Limit, r.limitCount = &limit, count
		}
	}
	return targets
}

func (s FlowSnapshot) NextAgeOut(targets map[string]*big.Rat, at time.Time) time.Time {
	var deadline time.Time
	for _, run := range s.Runs {
		if run.DeliveredAt == nil || run.DeliveryRepo == nil || targets[strings.ToLower(*run.DeliveryRepo)] == nil {
			continue
		}
		next := run.DeliveredAt.Add(FlowDeliveryWindow)
		if at.Before(next) && (deadline.IsZero() || next.Before(deadline)) {
			deadline = next
		}
	}
	return deadline
}

func (s *Postgres) FlowReadingsTx(ctx context.Context, tx pgx.Tx, project string, at time.Time, unknown map[string][]string) (FlowSnapshot, error) {
	runs, err := s.FlowRunsTx(ctx, tx, project, at)
	if err != nil {
		return FlowSnapshot{}, err
	}
	repos, err := FlowRepositoriesTx(ctx, tx, project, at)
	if err != nil {
		return FlowSnapshot{}, err
	}
	names, err := flowRepoNamesTx(ctx, tx, project)
	if err != nil {
		return FlowSnapshot{}, err
	}
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if _, known := names[key]; !known {
			if names == nil {
				names = make(map[string]string, len(repos))
			}
			names[key] = repo
		}
	}
	snapshot := FlowSnapshot{Runs: runs, names: names}
	current := snapshot.Repository
	counts := make(map[string]FlowReading, len(repos))
	for _, repo := range repos {
		name := current(repo)
		reading := counts[name]
		reading.Repo = name
		reading.Reasons = append(reading.Reasons, unknown[repo]...)
		counts[name] = reading
	}
	for i := range runs {
		run := &runs[i]
		run.Repo = current(run.Repo)
		if run.DeliveryRepo != nil {
			*run.DeliveryRepo = current(*run.DeliveryRepo)
		}
		if run.Repo != "" && !run.BeganAt.After(at) && (run.EndedAt == nil || run.EndedAt.After(at)) {
			repo := run.Repo
			reading := counts[repo]
			reading.Repo = repo
			reading.InFlight++
			counts[repo] = reading
		}
		if run.DeliveryRepo != nil && *run.DeliveryRepo != "" && run.DeliveredAt != nil &&
			run.DeliveredAt.After(at.Add(-FlowDeliveryWindow)) && !run.DeliveredAt.After(at) {
			repo := *run.DeliveryRepo
			reading := counts[repo]
			reading.Repo = repo
			reading.Delivered++
			counts[repo] = reading
		}
	}
	readings := make([]FlowReading, 0, len(counts))
	for _, repo := range slices.Sorted(maps.Keys(counts)) {
		reading := counts[repo]
		if reading.Reasons == nil {
			reading.Reasons = []string{}
		}
		slices.Sort(reading.Reasons)
		reading.Reasons = slices.Compact(reading.Reasons)
		readings = append(readings, reading)
	}
	snapshot.Readings = readings
	return snapshot, nil
}

func flowRepoNamesTx(ctx context.Context, tx pgx.Tx, project string) (map[string]string, error) {
	rows, err := tx.Query(ctx, `select old_repo, current_repo from flow_repo_renames where project=$1`, project)
	if err != nil {
		return nil, fmt.Errorf("read confirmed flow repository names of %s: %w", project, err)
	}
	defer rows.Close()
	var names map[string]string
	for rows.Next() {
		var old, current string
		if err := rows.Scan(&old, &current); err != nil {
			return nil, err
		}
		if names == nil {
			names = make(map[string]string)
		}
		names[old] = current
		names[strings.ToLower(current)] = current
	}
	return names, rows.Err()
}

func FlowRepositoriesTx(ctx context.Context, tx pgx.Tx, project string, at time.Time) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select repo from (
		select repo from issues where project=$1 and status <> all($4::text[]) and phase<>$5
		union select i.repo from issues i join flow_runs r on r.issue=i.key and r.project=i.project
		where i.project=$1 and r.began_at <= $2 and (r.ended_at is null or r.ended_at > $2)
		union select delivery_repo from flow_runs where project=$1 and delivered_at > $3 and delivered_at <= $2
		union select l.repo from flow_legacy_repos l join flow_boots b using(project)
		where l.project=$1 and b.first_boot_at <= $2 and $2 < b.first_boot_at + interval '24 hours'
	) repos where repo<>'' order by repo`, project, at, at.Add(-FlowDeliveryWindow), OutOfWorkflowStatuses, phase.Done)
	if err != nil {
		return nil, fmt.Errorf("read %s's flow repositories: %w", project, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type FlowIssueFact struct {
	Issue, Repo                            string
	Unseeded, ChangePending, OwnWriteMaybe bool
}

func FlowIssueFactsTx(ctx context.Context, tx pgx.Tx, project string, at time.Time) ([]FlowIssueFact, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select i.key, i.repo, u.issue is not null, i.repo_change_pending<>'',
		exists (select 1 from own_write_askers a where a.issue=i.key and a.requester<>'' and
			(a.landed_seq > i.last_dispatch_seq or coalesce(a.landed_seq,0)=0 and a.reading_seq >= i.last_dispatch_seq))
		from issues i left join flow_unseeded u on u.issue=i.key and u.project=i.project
		where i.project=$1 and (u.issue is not null or exists (select 1 from flow_runs r
			where r.issue=i.key and r.project=i.project and `+flowVisible+`))`, project, at, at.Add(-FlowDeliveryWindow))
	if err != nil {
		return nil, fmt.Errorf("read %s's potentially unknown flow runs: %w", project, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FlowIssueFact, error) {
		var fact FlowIssueFact
		err := row.Scan(&fact.Issue, &fact.Repo, &fact.Unseeded, &fact.ChangePending, &fact.OwnWriteMaybe)
		return fact, err
	})
}

func FlowLegacyRepositoriesTx(ctx context.Context, tx pgx.Tx, project string, at time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `select l.repo from flow_legacy_repos l join flow_boots b using(project)
		where l.project=$1 and b.first_boot_at <= $2 and $2 < b.first_boot_at + interval '24 hours'`, project, at)
	if err != nil {
		return nil, fmt.Errorf("read %s's legacy flow repositories: %w", project, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
