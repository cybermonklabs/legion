package main

var _ = declareSettingGroup(settingGroup{
	Order: 122,
	Settings: []setting{
		{Name: "DISPATCH_DEV_EMBEDDER", Required: "no",
			Description: "Set to `1` on a local harness to embed meaning search's text by hashing its words, in the process and calling no model service, so searching by meaning works with no AWS or Azure account. Its vectors say only how many words two texts share, and the identity it records (`dev:…`) keeps them apart from a model's. Refused without `DISPATCH_DEV_SIGNIN=1`, and refused alongside `DISPATCH_EMBEDDER` and the `DISPATCH_AZURE_*` settings."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 131,
	Settings: []setting{
		{Name: "DISPATCH_TEST_EMBEDDER_OFF", Required: "no",
			Description: "Set to `1` so the server builds no embedder whatever `DISPATCH_EMBEDDER` and the AWS SDK's own variables would have built: meaning search answers keyword-only and says so, and the embedding queue does nothing, for an end-to-end test process whose AWS variables address a file store rather than a model service. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 145,
	Settings: []setting{
		{Name: "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT", Required: "no",
			Description: "How long a test process's fill of the search coverage counts may run before it is a failed fill, in place of the bound a deployment runs it under; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_FILL_BACKOFF", Default: "`10s`", Required: "no",
			Description: "The first bound of a test process's wait after a failed fill or recount of the search coverage counts, in place of the ten seconds a deployment draws its first retry within; each later bound still doubles, up to ten minutes, and each wait is still a random moment inside its bound. A positive Go duration of at most `10s`, so a test shortens the wait and never lengthens it, for an end-to-end test that waits out a failed fill. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", Default: "`10s`", Required: "no",
			Description: "The statement_timeout of a test process's `GET /api/v1/search/coverage` read, in place of the 10 seconds a deployment holds it to; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_FILL_FAILURES", Required: "no",
			Description: "How many of a test process's fills of the search coverage counts fail before their first statement, each logged and tried again as a failed fill is; a whole number of 1 or more, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
