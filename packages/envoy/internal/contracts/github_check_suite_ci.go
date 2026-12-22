package contracts

import (
	"log"
	"strings"
)

type checkSuiteEvent struct {
	GithubEventFields
	CheckSuite GithubCheckSuite `json:"check_suite"`
}

var _ = declareMapper(mapperDecl{Event: "check_suite", Actions: everyAction(), Map: observationMapper(mapCheckSuiteCI), Decode: decodeGithub[checkSuiteEvent]})

func mapCheckSuiteCI(d githubDelivery) ([]CIObservation, error) {
	e, err := typedGithub[checkSuiteEvent](d)
	if err != nil {
		return nil, err
	}
	s := e.CheckSuite
	numbers := ciNumbers(s.PullRequests, s.HeadBranch)
	if (len(numbers) == 0) != d.Unattributed {
		return nil, nil
	}
	o, r := e.Repository.names()
	obs, ok := GithubSuiteObservation(s, o, r, "")
	if !ok {
		return nil, nil
	}
	if VerdictAppsOwnSuite(obs, d.VerdictAppID) {
		log.Printf("ci: left out the verdict App's own check suite suite=%s app_id=%s action=%s repo=%s/%s sha=%s pr=%s", obs.SuiteID, obs.AppID, e.Action, o, r, obs.SHA, strings.Join(numbers, ","))
		return nil, nil
	}
	if e.Action == "requested" || e.Action == "rerequested" {
		return nil, nil
	}
	if !GithubSuiteCanHold(obs.AppID) {
		log.Printf("ci: left out a check suite whose App cannot hold a head suite=%s app_id=%s action=%s repo=%s/%s sha=%s pr=%s", obs.SuiteID, obs.AppID, e.Action, o, r, obs.SHA, strings.Join(numbers, ","))
		return nil, nil
	}
	return fanCI(obs, numbers), nil
}
