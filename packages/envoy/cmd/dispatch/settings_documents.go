package main

var _ = declareSettingGroup(settingGroup{
	Order: 92,
	Settings: []setting{
		{Name: "DISPATCH_CREATE_INDEX_DEFERRAL", Default: "`off`", Required: "no",
			Description: "`on` defers an issue create's index of its new spec: the create writes the spec's typed nodes (each decision, reading and ask, and each requirement, check and plan task with its `part_of` and `serves`) in its own transaction, records the rest of the spec's block index, references and block graph as a debt in `document_block_versions` (`create_owed_at`), and wakes the block-index reconciliation with `dispatch_block_index_owed` at its commit, which pays the debt after it and appends `artifact.references_indexed`. `off`, or unset, writes the spec's whole block index, references and block graph in the create's own transaction, as a version write writes its own, records no debt and sends no wake; `issue.created` then names the spec's new edges and stamps them. Read once at boot and logged once (`dispatch: the create's index deferral`, `setting=DISPATCH_CREATE_INDEX_DEFERRAL value=on` or `off`); any other value refuses startup. It gates the deferral alone: an edit of a spec whose create still owes its index, a write that names a block of such a spec, and the reconciliation's wake pay a debt wherever one stands, whatever this process's setting, so a debt a process with it on left is paid by one with it off."},
	},
})
