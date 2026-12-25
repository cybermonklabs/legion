package main

var _ = declareSettingGroup(settingGroup{
	Order: 101,
	Settings: []setting{
		{Name: "DISPATCH_DATABASE_GAUGE", Default: "no gauge", Required: "no",
			Description: "The Cloud SQL instance's connection name, `<project>:<region>:<instance>` in lowercase, whose free disk and busy cores the index upkeep's rebuild guards judge, read from Cloud Monitoring and the Cloud SQL Admin API as the server's Google identity, which needs `monitoring.timeSeries.list` and `cloudsql.instances.get`. Unset, the server starts no rebuild and says so once, and `envoy-dispatch database-gauge` refuses to run; no cleanup vacuum reads the gauge. A value that is no connection name is refused, naming the setting."},
	},
})
