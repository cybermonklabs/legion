package contracts

type mergeGroupEvent struct {
	GithubEventFields
	Reason     string `json:"reason"`
	MergeGroup struct {
		HeadSHA string `json:"head_sha"`
		HeadRef string `json:"head_ref"`
		BaseSHA string `json:"base_sha"`
		BaseRef string `json:"base_ref"`
	} `json:"merge_group"`
}

var _ = declareMapper(mapperDecl{Event: "merge_group", Actions: theseActions("checks_requested", "destroyed"), Map: envelopeMapper(mapMergeGroup), Decode: decodeGithub[mergeGroupEvent], Kinds: []string{"merge_group"}})

func mapMergeGroup(d githubDelivery) ([]Envelope, error) {
	e, err := typedGithub[mergeGroupEvent](d)
	if err != nil {
		return nil, err
	}
	if e.Action != "checks_requested" && e.Action != "destroyed" {
		return nil, nil
	}
	g, r := e.MergeGroup, e.Repository
	o, name := r.names()
	data := map[string]string{"kind": "merge_group", "action": e.Action, "repo": r.fullName(), "head_sha": g.HeadSHA, "head_ref": g.HeadRef, "base_sha": g.BaseSHA, "base_ref": g.BaseRef, "reason": e.Reason}
	return []Envelope{githubItem(d, GithubSubject(o, name, "merge_group"), "merge_group "+e.Action, data)}, nil
}
