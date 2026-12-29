package policygate

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// judgeWay is one setting of the model judge that a name is asked under.
type judgeWay struct {
	variant string // stands before "withheld " in the variant of a case, and is empty for the deployment's own setting
	judge   bool
}

// judgeWays is each setting of the judge that name is asked under, the deployment's own first. A name
// the judge can decide on either side is asked under both: with the judge on, its permit answers before
// a person's, so a lost person's permit would show only on the day the judge is turned off. It reads no
// more than the two sides' judge seconds, so another kind of credential can be asked by it too. The
// gate's controls ask one way, unless they are about the ways.
func judgeWays(in Inputs, snapshot *cedarpolicy.Snapshot, name string) []judgeWay {
	ways := []judgeWay{{judge: in.JudgeEnabled}}
	if in.controlCredential != "" && !in.controlJudgeWays {
		return ways
	}
	_, today := in.Set.JudgeSeconds(name)
	_, converted := snapshot.JudgeSeconds(name)
	if !converted && (!today || in.Set.Secrets[name].PersonApprovesEveryRelease()) {
		return ways
	}
	other := judgeWay{variant: "with a judge ", judge: true}
	if in.JudgeEnabled {
		other = judgeWay{variant: "without a judge "}
	}
	return append(ways, other)
}

// fieldAsIfOn is the variant of a question about the github_app field of a deployment that has it off.
const fieldAsIfOn = "as if the github_app field were on"

// oneSecond is the lifetime of a question about something no permit's lifetime bound reads.
var oneSecond = []decisionLifetime{{seconds: 1}}

// inProjects is r with each of projects in state, and given to r's session or not. r's other projects
// stay as they are, and r is not changed.
func inProjects(r policy.Requester, projects []string, state policy.ProjectState, given bool) policy.Requester {
	states := make(map[string]policy.ProjectState, len(r.ProjectStates)+len(projects))
	maps.Copy(states, r.ProjectStates)
	among := func(project string) bool { return slices.Contains(projects, project) }
	r.Projects = slices.DeleteFunc(slices.Clone(r.Projects), among)
	r.Named = slices.DeleteFunc(slices.Clone(r.Named), among)
	for _, project := range projects {
		states[project] = state
		if given {
			r.Projects, r.Named = append(r.Projects, project), append(r.Named, project)
		}
	}
	r.ProjectStates = states
	return r
}

// standsIn reports whether r already has each of projects in state, given to its session or not.
func standsIn(r policy.Requester, projects []string, state policy.ProjectState, given bool) bool {
	return !slices.ContainsFunc(projects, func(project string) bool {
		return r.ProjectStates[project] != state || slices.Contains(r.Projects, project) != given || slices.Contains(r.Named, project) != given
	})
}

// secretProjects is the project of a name on each side, each once, and nothing for a name in none.
func secretProjects(today, converted string) []string {
	projects := slices.DeleteFunc([]string{today, converted}, func(project string) bool { return project == "" })
	return slices.Compact(projects)
}

// appProjects is the project of every App that either side serves.
func appProjects(in Inputs, credentials []policyrev.CredentialRow) map[string]bool {
	projects := make(map[string]bool)
	for _, row := range credentials {
		// Nobody is served an unserved App, so no comparison reads its project's state.
		if _, unserved := in.Unserved[row.Name]; !unserved && row.Attributes.Project != "" {
			projects[row.Attributes.Project] = true
		}
	}
	for _, s := range in.Set.Secrets {
		if s.Profile != nil && policy.ActsAsGitHubApp(s.Type()) && s.Project != "" {
			projects[s.Project] = true
		}
	}
	return projects
}

// privateContext names a private project that is no App's, for a session that works on something
// private which has nothing to do with the name it asks for.
func privateContext(projects map[string]bool) string {
	return unusedPrincipal("policy-gate-private-context", projects)
}

// asked is one requester as a further question puts it, how the variant of that question starts, and the
// lifetimes it is asked for.
type asked struct {
	variant   string
	r         policy.Requester
	lifetimes []decisionLifetime
}

// furtherQuestions is r in every state that the project of a name can be in, and r as a session that
// names a private project of somebody else. A project can turn private or public after the conversion,
// and a session can name another project tomorrow. So a permit that lost its project condition, or its
// limit on such a session, is shown here though nothing about today's answer changed. A state that r is in
// already is left out: the plain question asks it. A session can be given the project or name another today, and
// a recorded one that is gets the plain question. So these two are asked for each of lifetimes, as that one is.
func furtherQuestions(r policy.Requester, projects []string, private string, lifetimes []decisionLifetime) []asked {
	var questions []asked
	if len(projects) != 0 {
		for _, q := range []struct {
			variant string
			state   policy.ProjectState
			given   bool
		}{
			{"in a private project it is not given ", policy.ProjectPrivate, false},
			{"in a private project it is given ", policy.ProjectPrivate, true},
			{"in a public project ", policy.ProjectPublic, false},
		} {
			if !standsIn(r, projects, q.state, q.given) {
				seconds := oneSecond
				if q.given {
					seconds = lifetimes
				}
				questions = append(questions, asked{q.variant, inProjects(r, projects, q.state, q.given), seconds})
			}
		}
	}
	other := r
	other.ProjectStates = make(map[string]policy.ProjectState, len(r.ProjectStates)+1)
	maps.Copy(other.ProjectStates, r.ProjectStates)
	other.ProjectStates[private] = policy.ProjectPrivate
	other.Named = append(slices.Clone(r.Named), private)
	return append(questions, asked{"while it names another private project ", other, lifetimes})
}
