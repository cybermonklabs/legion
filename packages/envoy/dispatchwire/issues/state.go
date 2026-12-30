package issues

type StateInput struct {
	State           string  `json:"state" closedset:"issue_status" required:"true"`
	Reason          *string `json:"reason"`
	ExpectedSeq     *int64  `json:"expected_sequence"`
	IncludeChildren bool    `json:"include_children,omitempty"`
	UnlinkChildren  bool    `json:"unlink_children,omitempty"`
	IncludeParent   bool    `json:"include_parent,omitempty"`
	DryRun          bool    `json:"dry_run,omitempty"`
	Actor           *Actor  `json:"actor"`
}

type Actor struct {
	Kind    string       `json:"kind"`
	ID      string       `json:"id"`
	Origin  *ActorOrigin `json:"origin,omitempty"`
	Owner   *string      `json:"owner,omitempty"`
	Service *string      `json:"service,omitempty"`
	Project *string      `json:"project,omitempty"`
	Act     *ActorAct    `json:"act,omitempty"`
	Proven  bool         `json:"proven,omitempty"`
}

type ActorOrigin struct {
	Host         string `json:"host,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Tmux         string `json:"tmux,omitempty"`
	Pane         string `json:"pane,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

type ActorAct struct {
	Session       string   `json:"session,omitempty"`
	SessionProven bool     `json:"session_proven,omitempty"`
	TokenID       string   `json:"token_id,omitempty"`
	TokenName     string   `json:"token_name,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	Run           string   `json:"run,omitempty"`
}
