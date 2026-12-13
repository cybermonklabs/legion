package main

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_LEGION_STATE_TOKEN_DIR", Default: "none: a whole read of a Legion daemon presents no credential, which a daemon of daemon API contract entry 20261130025255 on refuses", Required: "when a project's Legion daemon setting names a daemon that requires a credential of its state reads",
			Description: "Directory holding, for each project whose Legion daemon Dispatch reads, the read-only bearer that daemon's `state_token_file` holds, in a file named by the project's key (`<dir>/<KEY>`). A whole read of the daemon's `GET /legion/v1/state?view=observed` presents it as its bearer. Each read reads its project's file; a project with no file is read with no credential, and a file that cannot be read or holds nothing fails that read, naming this setting and the project. In the cluster it is a Secret Manager mount whose files are the project keys, written when the pod starts: the `envoy-infra` component's cluster turns on no Secret Manager rotation, so after a token rotation restart the project's daemon and then Dispatch."},
	},
})
