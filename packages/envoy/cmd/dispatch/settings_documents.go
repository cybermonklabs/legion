package main

var _ = declareSettingGroup(settingGroup{
	Order: 720,
	Settings: []setting{
		{Name: "DISPATCH_SPEC_ROOTS", Default: "no document is judged for the form of The Spec", Required: "no",
			Description: "Issue keys of the roots of The Spec, separated by commas. Dispatch judges the spec and Verification documents under each root, and the root's terms.md. It refuses an approval request or an approval when one of their texts breaks the form of The Spec. `backfill-block-ids` and `backfill-anchor-blocks` read it too: a settlement they run carries an approval only through the same form gate."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1310,
	Settings: []setting{
		{Name: "DISPATCH_TEST_CREATE_STAGED", Required: "no",
			Description: "Set to `1` so a test process creates each element its manifest stages for the next version. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
