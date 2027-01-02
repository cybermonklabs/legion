package wirekit

type LegionOutageRecord struct {
	Project string `json:"project"`
	Item    int64  `json:"item"`
	Issue   string `json:"issue"`
	Ended   bool   `json:"ended"`
}

type OutageRecovery struct {
	Answer      LegionOutageRecord `json:"answer"`
	Disposition string             `json:"effect_disposition,omitempty"`
}
