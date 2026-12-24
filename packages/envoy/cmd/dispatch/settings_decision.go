package main

var _ = declareSettingGroup(settingGroup{
	Order: 112,
	Settings: []setting{
		{Name: "DISPATCH_DECISION_MODEL", Required: "no",
			Description: "The measured System One model Dispatch uses for typed command-bar decisions. If unset or absent from the committed measurement, Dispatch starts without a decision model."},
		{Name: "DISPATCH_DECISION_MODEL_ENDPOINT", Required: "when `DISPATCH_DECISION_MODEL_TOKEN_FILE` is set and not refused or open other than through a refused setting of the same group",
			Description: "The absolute HTTPS base URL for System One. Dispatch appends `/v1/systemone`. The URL must not contain credentials, a query or a fragment."},
		{Name: "DISPATCH_DECISION_MODEL_TOKEN_FILE", Required: "when `DISPATCH_DECISION_MODEL_ENDPOINT` is set and not refused or open other than through a refused setting of the same group",
			Description: "Path to the mounted decision provider bearer. Dispatch reads the file on each call; the worker does not receive it."},
	},
})
