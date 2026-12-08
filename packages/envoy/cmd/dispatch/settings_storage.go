package main

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareSettingGroup(settingGroup{
	Order: 10,
	Settings: []setting{
		{Name: "DATABASE_URL", Required: "yes",
			Description: "Postgres connection string. The server migrates the database before serving; `backfill-block-ids`, `backfill-anchor-blocks`, `backfill-graph-store`, `rebuild-refs`, `redeliver-webhooks`, `census`, `versions`, `backfill-files`, `keyword-versions-restore`, `stored-order`, `delivery-audit`, `project-owner` and `merge-window-tail` read it too. A `pool_max_conns` parameter is refused, and so is a URL holding an `@` after its user name and password, by the variable's name alone: write each `@` in a password, a user name or a query value as `%40`, and a `/` in a password as `%2F`; a database name holding an `@` is refused however it is written."},
		{Name: "DISPATCH_CONNECTION_BUDGET", Required: "no",
			Description: "The most connections to Postgres that every server process of the deployment may hold together, a positive integer; it needs `DISPATCH_CONNECTION_PROCESSES`, and is set with it. Before it opens any connection, the server multiplies those processes by the most connections one process opens (`store.ConnectionsPerProcess`, " + strconv.Itoa(store.ConnectionsPerProcess) + " in this build) and refuses to start when the product is above the budget, naming the budget, the processes, the connections of one process and the product; at or below it, it starts and logs one `dispatch: connection budget` line naming the four. With neither set nothing is checked, and the server logs `dispatch: no connection budget is set` once. Set without `DISPATCH_CONNECTION_PROCESSES`, or set to a value that is not a positive integer, it refuses startup; empty is unset."},
		{Name: "DISPATCH_CONNECTION_PROCESSES", Required: "no",
			Description: "The most server processes of the deployment that can hold connections to Postgres at one time, a positive integer: during a rolling update, the new replicas, the surge pods and the old pods still in their grace period. It needs `DISPATCH_CONNECTION_BUDGET`, and is set with it: the server refuses to start when these processes, at `store.ConnectionsPerProcess` connections each, pass that budget. Set without `DISPATCH_CONNECTION_BUDGET`, or set to a value that is not a positive integer, it refuses startup; empty is unset."},
		{Name: "DISPATCH_FILE_STORE_BUCKET", Required: "no",
			Description: "Bucket uploaded files (images, attachments) are stored in, keyed by their SHA-256. `gs://<bucket>` is a Google Cloud Storage bucket, reached with Application Default Credentials (on GKE the pod's Workload Identity principal), which needs `storage.objects.create` and `storage.objects.get` on it and nothing more; any other value is an S3 bucket's name, and the AWS SDK finds its region and credentials itself (`AWS_*`, the shared config files, the task role). `backfill-files` reads it too and opens the same store. Unset, every upload's bytes stay in Postgres, as before the bucket existed."},
	},
})
