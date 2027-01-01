package main

const (
	podViewProjectSetting        = "DISPATCH_POD_VIEW_PROJECT"
	podViewLocationsSetting      = "DISPATCH_POD_VIEW_LOCATIONS"
	podViewEvictionsSetting      = "DISPATCH_POD_VIEW_EVICTIONS"
	podViewOOMKillsSetting       = "DISPATCH_POD_VIEW_OOM_KILLS"
	podViewDiskVolumeSetting     = "DISPATCH_POD_VIEW_DISK_VOLUME"
	podViewGuestDiskUsedSetting  = "DISPATCH_POD_VIEW_GUEST_DISK_USED"
	podViewGuestDiskTotalSetting = "DISPATCH_POD_VIEW_GUEST_DISK_TOTAL"
	podViewSpendTableSetting     = "DISPATCH_POD_VIEW_SPEND_TABLE"
	podViewCallsTableSetting     = "DISPATCH_POD_VIEW_CALLS_TABLE"
)

var _ = declareSettingGroup(settingGroup{
	Order: 101,
	Settings: []setting{
		{Name: podViewProjectSetting, Default: "none: Dispatch reads no pods", Required: "no",
			Description: "The Google Cloud project whose Managed Service for Prometheus holds the Kubernetes series of the pods agents' sessions run in. " +
				"Set, `GET /api/v1/agents/pods` answers for each visible roster session whose exact id the protected `pod-owner-metrics` collector records on a Sandbox. " +
				"Its state, CPU, memory and claims' disk come from Kubernetes metrics, and a raw block claim's use from the pod's guest where `DISPATCH_POD_VIEW_GUEST_DISK_USED` names its metric, read with Application Default Credentials (on GKE the pod's Workload Identity principal), which needs `monitoring.timeSeries.list` on the project. " +
				"`DISPATCH_SIGNIN_DOMAIN` identifies the domain in which matching owner labels on the Sandbox and pod can name a person when Dispatch has no recorded owner. " +
				"Unset, the pod routes return an empty page. The other `DISPATCH_POD_VIEW_*` settings are read only beside it."},
		{Name: podViewLocationsSetting, Default: "none: Dispatch reads no pod", Required: "no",
			Description: "A comma list of the locations to read, each `cluster/namespace`, such as `example-cluster/example-sessions`. The protected Sandbox record and the pod metrics must name the same pod in the same configured pair. " +
				"Unset beside `DISPATCH_POD_VIEW_PROJECT`, the route reads no pods and returns `503 POD_VIEW_UNAVAILABLE` for a request that names a visible roster session."},
		{Name: podViewEvictionsSetting, Default: "none: no pod reads as evicted", Required: "no",
			Description: "A comma list of Prometheus counters of pod evictions in the project, with `cluster_name` and either `pod` and `namespace` or the Kubernetes resource labels `pod_name` and `namespace_name`. A pod with a count in the last hour reads as evicted."},
		{Name: podViewOOMKillsSetting, Default: "none: no pod reads as killed for memory", Required: "no",
			Description: "A Prometheus counter in the project of the containers the kernel killed for memory, labelled `container_id` with each container's runtime id and `cluster_name` with its cluster, such as a log-based metric over containerd's TaskOOM lines. A pod one of whose containers, as `kube_pod_container_info` names them, has a count in the last hour reads as killed for memory."},
		{Name: podViewDiskVolumeSetting, Default: "none: a pod's disk is the sum of its claims", Required: "no",
			Description: "The name of the pod volume whose claim the view shows as a pod's disk, such as the session's working directory's, whether the claim outlives the pod or is ephemeral. Unset, a pod's disk and its limit are the sums over every volume of the pod that the kubelet names a claim of, each known only where the kubelet gives it of every such claim; a claim the kubelet names in neither reading is in neither sum. " +
				"The kubelet reads a raw block claim's use as 0, since it sees only the device and not the filesystem the pod's guest mounts on it, so the view takes the kubelet's 0 for a claim as no reading: it shows the use of such a claim, and of a sum holding one, as not measured (null) unless `DISPATCH_POD_VIEW_GUEST_DISK_USED` gives it."},
		{Name: podViewGuestDiskUsedSetting, Default: "none: a raw block claim's use is not measured", Required: "no",
			Description: "A log-based distribution metric in the project, sampled once a minute, of the used bytes of the filesystem of the volume `DISPATCH_POD_VIEW_DISK_VOLUME` names, as the pod's own guest reads it, such as a microVM guest that mounts its raw block claim itself, with the pod's Kubernetes resource labels `pod_name`, `namespace_name` and `cluster_name` and the pod's uid in `uid`. " +
				"Where that volume has one claim, the kubelet reads its use as 0, and kube-state-metrics names one uid for the pod, the latest minute's `_sum` over its `_count` for that uid, of the minutes that count a line in the five to the last whole minute, is the pod's disk use, as the kubelet's figures are its latest; otherwise the kubelet's figures stand, a use it reads as 0 not measured (null). " +
				"A failed read of it, or one that has not answered in ten seconds, leaves the use not measured and is logged. Read only beside `DISPATCH_POD_VIEW_DISK_VOLUME`."},
		{Name: podViewGuestDiskTotalSetting, Default: "none: a pod's disk limit is its claim's size", Required: "no",
			Description: "The same as `DISPATCH_POD_VIEW_GUEST_DISK_USED` for the total bytes of that filesystem: where the guest's used bytes are the pod's disk use and this metric has a reading of the same uid, its latest is the pod's disk limit in place of the claim's size. Without that reading, including where its read fails or is slow, the limit is the claim's size, or null where the kubelet gives none. Read only beside `DISPATCH_POD_VIEW_DISK_VOLUME` and `DISPATCH_POD_VIEW_GUEST_DISK_USED`."},
		{Name: podViewSpendTableSetting, Default: "none: the view shows no spend", Required: "no",
			Description: "The BigQuery table or view of model spend, `project.dataset.table`, with a `root_session_id` and a `usd` column: a session's spend is the sum of its rows' `usd`, and 0 where it has none. " +
				"Dispatch reads it in the background, at most once an hour, for every session the view named in the last day, as a query job of the table's own project, the first part of its name: it needs `bigquery.jobs.create` there and `bigquery.tables.getData` on the table and every table it reads."},
		{Name: podViewCallsTableSetting, Default: "none: the view shows no last turn", Required: "no",
			Description: "The BigQuery table of the model gateway's calls, `project.dataset.table`, with a `session_id` and an `event_time` column and partitioned by `event_time`: a session's last turn is its newest call of the last seven days. " +
				"Dispatch reads it in the background, at most every five minutes, with the access `DISPATCH_POD_VIEW_SPEND_TABLE` names."},
	},
})
