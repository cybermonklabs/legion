package main

const unreadWebSearchSetting = " This build accepts the setting and does not read it: a value changes nothing."

var _ = declareSettingGroup(settingGroup{
	Order: 113,
	Settings: []setting{
		{Name: "DISPATCH_WEB_SEARCH_KIND", Required: "no",
			Description: "The search service that the command bar's runs search the web through; envoy-infra's `gcp:Dispatch` renders it from its `webSearchKind` input." + unreadWebSearchSetting},
		{Name: "DISPATCH_WEB_SEARCH_ENDPOINT", Required: "no",
			Description: "The address of that service, where it is not the service's own; envoy-infra's `gcp:Dispatch` renders it from its `webSearchEndpoint` input." + unreadWebSearchSetting},
		{Name: "DISPATCH_WEB_SEARCH_KEY_FILE", Required: "no",
			Description: "Path to the mounted key of that service; envoy-infra's `gcp:Dispatch` renders it from its `webSearchKeySecret` input." + unreadWebSearchSetting + " A blank value refuses startup, as for every setting that names a file."},
	},
})
