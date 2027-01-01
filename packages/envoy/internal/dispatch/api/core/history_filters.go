package core

type MyHistoryQuery struct {
	Limit        int      `query:"limit"`
	Offset       int      `query:"offset"`
	Project      []string `query:"project"`
	Root         string   `query:"root"`
	ThroughToken string   `query:"through_token"`
	Since        string   `query:"since"`
	Until        string   `query:"until"`
	AsOf         string   `query:"as_of"`
}
