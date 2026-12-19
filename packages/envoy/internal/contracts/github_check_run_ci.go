package contracts

var _ = declareMapper(mapperDecl{Event: "check_run", Actions: everyAction(), Map: observationMapper(mapCheckRunCI), Decode: decodeGithub[checkRunEvent]})

func mapCheckRunCI(d githubDelivery) ([]CIObservation, error) {
	e, err := typedGithub[checkRunEvent](d)
	if err != nil {
		return nil, err
	}
	c := e.CheckRun
	numbers, ok := d.ciPullRequests(c.PullRequests, c.CheckSuite.HeadBranch)
	if !ok {
		return nil, nil
	}
	o, r := e.Repository.names()
	obs, ok := GithubCIObservation(c, o, r, "")
	if !ok {
		return nil, nil
	}
	return fanCI(obs, numbers), nil
}
