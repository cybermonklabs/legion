package api

// 20261220072323 joined-steps-default: plans join steps, and the default steps join the tester and
// the reviewer. This reverses what 20261206090929 joined-step-reports said about refusals and the
// default: public plan registration (`POST /legion/v1/plans/register`) and `default_steps` loading no
// longer refuse a join of any roles, nor two joined steps that name one key, and a project that
// names no `default_steps` runs `planner implementer tester+reviewer acceptance:owner`, which the
// settings answer shows. A run with no plan rows keeps today's line, one step at a time.
//
// The workflow core runs a join as one group. Each step starts at its own place on one head; one
// whose agent another step or task holds waits for it in the agent queue at its own place, and two
// joined steps that name one key are one agent, which runs them in turn. The task moves once, when
// each step has reported on that head: on past the join where each passed, or back once to the
// earliest step a failed report names, carrying every step's report. A report of another head runs
// that step again. The move ends every step's run, so a step's report sent again after it is
// refused as any report of no run is. No request or answer shape changes, no refusal is added, and
// the entry adds no served table row. An older plugin sends the same per-role completions and reads
// the unchanged state and refusal shapes. No API floor changes.
const joinedStepsDefaultContract = 20261220072323

func init() {
	registerEntry(contractEntry{id: joinedStepsDefaultContract, slug: "joined-steps-default"})
}
