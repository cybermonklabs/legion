package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func (r *stepRecordsRig) asLegacyTranscript(token claim.Token, generation uint64) {
	r.t.Helper()
	ctx := context.Background()
	c, found, err := r.st.ReadClaim(ctx, token)
	if err != nil || !found {
		r.t.Fatalf("read historical claim: found %t, %v", found, err)
	}
	c.LaunchProfile, c.SessionRun.Profile = "legacy", "legacy"
	if _, err := r.st.PutClaim(ctx, c); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(ctx, "update claim_launches set role_profile = 'legacy' where claim = $1 and generation = $2", string(token), int64(generation)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *stepRecordsRig) plannerTakes() (*stepClaimant, uint64) {
	r.t.Helper()
	planner := r.worker(claim.RolePlanner)
	first := lastLaunch(r.t, r.rt, planner.token).Generation
	planner.take()
	return planner, first
}

func (r *stepRecordsRig) relaunchTakes(c *stepClaimant) {
	r.t.Helper()
	c.relaunched()
	c.take()
}

func (r *stepRecordsRig) launchCallOf(token claim.Token, generation uint64) fake.Call {
	r.t.Helper()
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token && call.Spec.Generation == generation {
			return call
		}
	}
	return fake.Call{}
}

func (r *stepRecordsRig) wantResumedOn(c *stepClaimant) uint64 {
	r.t.Helper()
	spec := lastLaunch(r.t, r.rt, c.token)
	if call := r.launchCallOf(c.token, spec.Generation); call.Method != "Resume" || spec.ResumeSessionFile != sessionFile(c.session) || spec.RoleProfile() != "rebuilt" {
		r.t.Fatalf("the relaunch of %s was a %s of file %q on %q; want a rebuilt Resume of %s",
			c.token, call.Method, spec.ResumeSessionFile, spec.RoleProfile(), sessionFile(c.session))
	}
	return spec.Generation
}

func (r *stepRecordsRig) awaitResumePast(token claim.Token, generation uint64) uint64 {
	r.t.Helper()
	var next uint64
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("a Resume of %s past generation %d", token, generation), func() bool {
		for _, call := range r.rt.Calls() {
			if call.Method == "Resume" && call.Spec.Claim == token && call.Spec.Generation > generation {
				next = call.Spec.Generation
				return true
			}
		}
		return false
	})
	return next
}

func (r *stepRecordsRig) awaitActualLaunch(token claim.Token, generation uint64) runtime.Locator {
	r.t.Helper()
	var loc runtime.Locator
	testwait.WithinPolling(r.t, stepRecordsWait, 20*time.Millisecond, fmt.Sprintf("the actual locator of %s/%d", token, generation), func() bool {
		c, found, err := r.st.ReadClaim(context.Background(), token)
		if err != nil {
			r.t.Fatal(err)
		}
		if !found || c.Generation != generation || c.Locator == nil {
			return false
		}
		loc = *c.Locator
		return true
	})
	return loc
}

func (r *stepRecordsRig) exitsAtOnce(c *stepClaimant, launch runtime.SpawnSpec) {
	r.t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	sh := dialCountingShim(r.t, address, launch.BootToken)
	sh.send(shimwire.ModelTotalsFinal{Totals: shimwire.Totals{Read: 1, SetModel: c.setModel, Counts: []shimwire.ModelCount{}}})
	testwait.WithinPolling(r.t, stepRecordsWait, 20*time.Millisecond, fmt.Sprintf("the row of %s's launch %d from its final totals", c.token, launch.Generation), func() bool {
		return slices.ContainsFunc(r.launchRows(c.token), func(row string) bool { return row == launchAt(launch.Generation, "rebuilt") })
	})
	_ = sh.conn.Close()
}

func (r *stepRecordsRig) asTheReleaseBefore(token claim.Token, generation uint64) {
	r.t.Helper()
	ctx := context.Background()
	read := record.LaunchRead{Totals: shimwire.Totals{Read: 1, SetModel: stepRecordsModel, Counts: []shimwire.ModelCount{}}, At: time.Now().UTC()}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from claim_launches where claim = $1`, string(token)); err != nil {
			return err
		}
		return r.records.KeepRead(ctx, tx, record.LaunchKey{Claim: token, Generation: generation}, read)
	}); err != nil {
		r.t.Fatalf("leave the launch of %s as the release before left it: %v", token, err)
	}
}

func launchAt(generation uint64, profile string) string {
	if profile == "" {
		profile = "-"
	}
	return strconv.FormatUint(generation, 10) + ":" + profile
}

func (r *stepRecordsRig) launchRows(token claim.Token) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select generation, coalesce(role_profile, '') from claim_launches where claim = $1 order by generation`, string(token))
	if err != nil {
		r.t.Fatalf("read the launch rows of %s: %v", token, err)
	}
	defer rows.Close()
	var launches []string
	for rows.Next() {
		var generation int64
		var profile string
		if err := rows.Scan(&generation, &profile); err != nil {
			r.t.Fatalf("read a launch row of %s: %v", token, err)
		}
		launches = append(launches, launchAt(uint64(generation), profile))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the launch rows of %s: %v", token, err)
	}
	return launches
}

func (r *stepRecordsRig) wantLaunchRows(token claim.Token, want ...string) {
	r.t.Helper()
	if got := r.launchRows(token); !slices.Equal(got, want) {
		r.t.Fatalf("the launch rows of %s are %v, want %v", token, got, want)
	}
}

type profileAnswers struct {
	operator, state, architect string
}

func (r *stepRecordsRig) wantProfileAnswers(when string, want profileAnswers) {
	r.t.Helper()
	var got profileAnswers
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, r.d.stateMeets(func(s api.State) bool {
		issue := s.Issues[r.key]
		got = profileAnswers{operator: r.d.claim(r.token(claim.RolePlanner)).LaunchProfile, state: issue.Workers[claim.RolePlanner].Claim.LaunchProfile}
		if issue.Architect != nil {
			got.architect = issue.Architect.LaunchProfile
		}
		return got == want
	})) {
		r.t.Fatalf("after %s the daemon answers the planner's launch profile %q on its claims route and %q on its state route, and the root architect's %q; want %q, %q and %q",
			when, got.operator, got.state, got.architect, want.operator, want.state, want.architect)
	}
}

type planningRun struct {
	attempt         int
	result, profile string
	calls           int64
	unknown         bool
}

func (r *stepRecordsRig) waitPlanningRuns(want ...planningRun) {
	r.t.Helper()
	r.waitSteps("the records of planning", func(read stepRecordsRead) error {
		var planning []stepRecordRead
		for _, got := range read.records() {
			if got.Kind == "step" && got.Step == 1 {
				planning = append(planning, got)
			}
		}
		if len(planning) != len(want) {
			return fmt.Errorf("the read holds %d records of planning, want %d", len(planning), len(want))
		}
		for _, w := range want {
			got := read.find("step", 1, w.attempt)
			switch {
			case got.ID == "":
				return fmt.Errorf("the read holds no record of planning attempt %d", w.attempt)
			case got.EndedAt == nil || got.Result != w.result || got.Profile != w.profile:
				return fmt.Errorf("planning attempt %d ended %v with result %q naming profile %q; want it ended %s naming %q",
					w.attempt, got.EndedAt, got.Result, got.Profile, w.result, w.profile)
			case w.unknown && got.Answers != nil:
				return fmt.Errorf("planning attempt %d names known answers %s after a launch with no final totals", w.attempt, answersText(got.Answers))
			case !w.unknown && !sameAnswers(got.Answers, answerList(answerOf(stepRecordsModel, w.calls))):
				return fmt.Errorf("planning attempt %d names the answers %s, want %d calls of %s", w.attempt, answersText(got.Answers), w.calls, stepRecordsModel)
			}
		}
		return nil
	})
}
