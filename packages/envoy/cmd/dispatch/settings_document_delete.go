package main

const documentDeleteFileSetting = "DISPATCH_DOCUMENT_DELETE_FILE"

var _ = declareSettingGroup(settingGroup{
	Order: 118,
	Settings: []setting{
		{Name: documentDeleteFileSetting, Default: "unset: document delete is off", Required: "no",
			Description: "Path to a file containing `off`, `on`, or `project:<KEY>`. Dispatch reads the file on each delete, restore and document text read, so changing its contents needs no restart. An unreadable file or any other value leaves delete off. The `document_delete` field in `/healthz` shows `off`, `on`, `project`, or `invalid`."},
	},
})
