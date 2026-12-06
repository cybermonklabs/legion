package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// An agent of a role with no name (NameAgents names the next agent of a role so) runs on the role's
// one claim, in its one session, so its record of the approved design is the record of that claim,
// the role's (RunningStep.ToldAgent), never the issue's own record (agent ""), which a step of the
// key owner and a member that runs no step read. Task b's implementer, with no name, runs alone in
// implementing: the implementer's record took the spec at 4, the issue's own record took it at 5,
// and 5 stands approved.
//
//   - OwedNews owes b's agent the spec from 4 to 5, on the implementer's record (newsRecords).
//   - That record's step is held by the implementer's claim (PhaseHolder), with b's task.
//   - The implementer's claim holds the step whose record a delivery to the implementer's record
//     names, and holds no step whose record is the issue's own (NewsClaims.HoldsRecord).
//
// The fault it catches is each reader keying the record by the agent's name alone
// (RunningStep.Agent): b's agent, named "", is weighed on the issue's own record at 5 and owed
// nothing, no step is the implementer's record's to hold, and a delivery to the issue's own record
// reaches the implementer's claim.
func TestAnAgentOfARoleWithNoNameReadsTheRecordOfItsRolesClaim(t *testing.T) {
	member := newsMember(newsRoot, phase.Implementing)
	member.Project = "LEGION"
	member.Running = []RunningStep{
		{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing},
	}
	took := func(agent claim.Agent, version int) DesignTold {
		told := holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: version})
		told.Agent = agent
		return told
	}
	told := []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("", 5), took(claim.Agent(claim.RoleImplementer), 4)}
	facts := NewsFacts{Steps: []DesignStep{DesignStepSpec}, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)), Members: []Issue{member}, Told: told}

	want := TreeNews{Members: []MemberNews{{Issue: newsRoot, Agent: claim.Agent(claim.RoleImplementer), Phase: phase.Implementing,
		Items: []NewsItem{specNews(new(4), 5)}}}}
	if got := OwedNews(facts); !reflect.DeepEqual(got, want) {
		t.Errorf("OwedNews = %+v, want %+v: b's agent reads the implementer's record, which lacks version 5", got, want)
	}

	project, err := claim.ProjectToken(member.Project)
	if err != nil {
		t.Fatalf("the project token of %q: %v", member.Project, err)
	}
	own, err := claim.NewToken(project, newsRoot, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("the implementer's token on %s: %v", newsRoot, err)
	}
	if holder, held := PhaseHolder(project, member, claim.Agent(claim.RoleImplementer)); !held || holder.Token != own || holder.Task.String() != "b" {
		t.Errorf("the holder of the implementer's record = %+v (%t), want the implementer's claim on b's step", holder, held)
	}

	claims := NewNewsClaims(member, nil)
	for agent, want := range map[claim.Agent]bool{claim.Agent(claim.RoleImplementer): true, "": false} {
		held, err := claims.HoldsRecord(context.Background(), nil, nil, member, told, agent, own)
		if err != nil {
			t.Fatalf("whether the implementer's claim holds the record of %q: %v", agent, err)
		}
		if held != want {
			t.Errorf("the implementer's claim holds the step of the record of %q = %t, want %t", agent, held, want)
		}
	}
}
