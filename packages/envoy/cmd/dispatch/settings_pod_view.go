package main

const (
	podViewProjectSetting    = "DISPATCH_POD_VIEW_PROJECT"
	podViewLocationsSetting  = "DISPATCH_POD_VIEW_LOCATIONS"
	podViewEvictionsSetting  = "DISPATCH_POD_VIEW_EVICTIONS"
	podViewOOMKillsSetting   = "DISPATCH_POD_VIEW_OOM_KILLS"
	podViewDiskVolumeSetting = "DISPATCH_POD_VIEW_DISK_VOLUME"
	podViewSpendTableSetting = "DISPATCH_POD_VIEW_SPEND_TABLE"
	podViewCallsTableSetting = "DISPATCH_POD_VIEW_CALLS_TABLE"
)

var _ = declareSettingGroup(settingGroup{
	Order: 97,
	Settings: []setting{
		{Name: podViewProjectSetting, Default: "none: Dispatch reads no pods", Required: "no",
			Description: "The Google Cloud project whose Managed Service for Prometheus holds the Kubernetes series of the pods agents' sessions run in. " +
				"Set, `GET /api/v1/agents/pods` answers for each visible roster session whose exact id the protected `pod-owner-metrics` collector records on a Sandbox. " +
				"Its state, CPU, memory and claims' disk come from Kubernetes metrics, read with Application Default Credentials (on GKE the pod's Workload Identity principal), which needs `monitoring.timeSeries.list` on the project. " +
				"`DISPATCH_SIGNIN_DOMAIN` identifies the domain in which matching owner labels on the Sandbox and pod can name a person when Dispatch has no recorded owner. " +
				"Unset, that route answers `503 POD_VIEW_UNAVAILABLE`. The other `DISPATCH_POD_VIEW_*` settings are read only beside it."},
		{Name: podViewLocationsSetting, Default: "none: Dispatch reads no pod", Required: "no",
			Description: "A comma list of the locations to read, each `cluster/namespace`, such as `example-cluster/example-sessions`. The protected Sandbox record and the pod metrics must name the same pod in the same configured pair. " +
				"Unset beside `DISPATCH_POD_VIEW_PROJECT`, the route reads no pods and returns `503 POD_VIEW_UNAVAILABLE` for a request that names a visible roster session."},
		{Name: podViewEvictionsSetting, Default: "none: no pod reads as evicted", Required: "no",
			Description: "A comma list of Prometheus counters of pod evictions in the project, with `cluster_name` and either `pod` and `namespace` or the Kubernetes resource labels `pod_name` and `namespace_name`. A pod with a count in the last hour reads as evicted."},
		{Name: podViewOOMKillsSetting, Default: "none: no pod reads as killed for memory", Required: "no",
			Description: "A Prometheus counter in the project of the containers the kernel killed for memory, labelled `container_id` with each container's runtime id and `cluster_name` with its cluster, such as a log-based metric over containerd's TaskOOM lines. A pod one of whose containers, as `kube_pod_container_info` names them, has a count in the last hour reads as killed for memory."},
		{Name: podViewDiskVolumeSetting, Default: "none: a pod's disk is the sum of its claims", Required: "no",
			Description: "The name of the pod volume whose claim the view shows as a pod's disk, such as the session's working directory's, whether the claim outlives the pod or is ephemeral. Unset, a pod's disk and its limit are the sums over every volume of the pod that the kubelet names a claim of."},
		{Name: podViewSpendTableSetting, Default: "none: the view shows no spend", Required: "no",
			Description: "The BigQuery table or view of model spend, `project.dataset.table`, with a `root_session_id` and a `usd` column: a session's spend is the sum of its rows' `usd`, and 0 where it has none. " +
				"Dispatch reads it in the background, at most once an hour, for every session the view named in the last day, as a query job of the table's own project, the first part of its name: it needs `bigquery.jobs.create` there and `bigquery.tables.getData` on the table and every table it reads."},
		{Name: podViewCallsTableSetting, Default: "none: the view shows no last turn", Required: "no",
			Description: "The BigQuery table of the model gateway's calls, `project.dataset.table`, with a `session_id` and an `event_time` column and partitioned by `event_time`: a session's last turn is its newest call of the last seven days. " +
				"Dispatch reads it in the background, at most every five minutes, with the access `DISPATCH_POD_VIEW_SPEND_TABLE` names."},
	},
})
