package main

import (
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
)

type answeredQuestions struct {
	Total     int
	InLargest int
}

func (a answeredQuestions) check(profile string) error {
	switch {
	case a == (answeredQuestions{}):
		return nil
	case a.Total <= 0 || a.InLargest <= 0:
		return errors.New("give --answered-questions and --answered-in-largest together, each more than 0")
	case a.InLargest > a.Total:
		return fmt.Errorf("--answered-in-largest %d is more than --answered-questions %d", a.InLargest, a.Total)
	case profile != "":
		return errors.New("--answered-questions and --answered-in-largest count the questions of the default corpus alone; leave out --profile")
	}
	return nil
}

func (r *seedRun) planAnsweredQuestions(want answeredQuestions) error {
	largest := r.plan.projects[0]
	var held answeredQuestions
	count := func(ask askPlan) {
		held.Total++
		if r.itemProject(ask.Issue, ask.Document) == largest.Key {
			held.InLargest++
		}
	}
	for _, ask := range r.plan.asks {
		if ask.State == asks.StateAnswered {
			count(ask)
		}
	}
	for _, planned := range r.planDeliveries() {
		if planned.eventType == "ask.answered" {
			count(r.plan.asks[planned.item])
		}
	}
	inLargest, elsewhere := want.InLargest-held.InLargest, (want.Total-want.InLargest)-(held.Total-held.InLargest)
	others := len(r.plan.issues) - largest.Issues
	switch {
	case inLargest < 0 || elsewhere < 0:
		return fmt.Errorf("the corpus alone answers %d questions, %d of them in the largest project, so it cannot hold %d and %d: ask for more, or lower --scale",
			held.Total, held.InLargest, want.Total, want.InLargest)
	case elsewhere > 0 && others == 0:
		return fmt.Errorf("the corpus has no issue outside %s for %d more answered questions: raise --scale", largest.Key, elsewhere)
	}
	total := inLargest + elsewhere
	for nth := range total {
		issue := largest.FirstIssue + nth%largest.Issues
		if nth >= inLargest {
			issue = largest.Issues + (nth-inLargest)%others
		}
		r.plan.asks = append(r.plan.asks, askPlan{
			ID: uuidFor("answered question", nth), Issue: issue, Document: -1, BlockDoc: -1,
			Options: nth % 4, State: asks.StateAnswered, CreatedAt: timeAt(nth, total),
			Follower: r.plan.sessions[nth%len(r.plan.sessions)],
		})
	}
	return nil
}
