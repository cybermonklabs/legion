package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/files"
)

const largeFileStorageVariable = "DISPATCH_LARGE_FILE_STORAGE"

var _ = declareSettingGroup(settingGroup{
	Order: 10,
	Settings: []setting{
		{Name: "DATABASE_URL", Required: "yes",
			Description: "Postgres connection string. `migrate` migrates this database before a step-on server serves; a step-off server migrates it at boot. `config check` judges its form without connecting. `migrate wait`, `backfill-graph-store`, `rebuild-refs`, `redeliver-webhooks`, `census`, `versions`, `key-fill`, `backfill-files`, `lens-kind-add`, `stored-order`, `load-card-corpus`, `delivery-audit`, `project-owner`, `issue-records`, `merge-window-tail`, `ci-purge` and `ci-backfill` read it too. A `pool_max_conns` parameter is refused, and so is a URL holding an `@` after its user name and password, by the variable's name alone: write each `@` in a password, a user name or a query value as `%40`, and a `/` in a password as `%2F`; a database name holding an `@` is refused however it is written. So is a URL whose first `@` follows a password in its query: write a `?` in a user name or password as `%3F`." +
				" `DISPATCH_POOL_SIZE_SHARED` sets the shared pool's size, not a URL parameter; in a process whose roles include `worker`, the shared pool is that setting less the background index builds' six connections. See the operating limits at " +
				"https://cybermonklabs.github.io/legion/dispatch/reference/limits/."},
		{Name: "DISPATCH_CONNECTION_BUDGET", Required: "no", Integer: positiveInteger,
			Description: "The most connections to Postgres that the processes of a role entry may hold together, a positive integer; it needs `DISPATCH_CONNECTION_PROCESSES`, and is set with it. Before it opens any connection, the server multiplies those processes by the connection demand of its roles at its configured pool sizes (`store.ConnectionsFor`). It refuses to start when the product is above the budget, naming the budget, the processes, the connections of one process and the product; at or below it, it starts and logs one `dispatch: connection budget` line naming the four. With neither set nothing is checked, and the server logs `dispatch: no connection budget is set` once. Set without `DISPATCH_CONNECTION_PROCESSES`, or set to a value that is not a positive integer, it refuses startup; empty is unset."},
		{Name: "DISPATCH_CONNECTION_PROCESSES", Required: "no", Integer: positiveInteger,
			Description: "The most processes of the same role entry that can hold connections to Postgres at one time, a positive integer: during a rolling update, the new replicas, the surge pods and the old pods still in their grace period, and with `DISPATCH_MIGRATE_STEP=on`, in the entry that runs `api` or the single app, the `envoy-dispatch migrate` processes beside them. It needs `DISPATCH_CONNECTION_BUDGET`, and is set with it: the server refuses to start when these processes, at the demand of its roles and pool sizes, pass that budget. Set without `DISPATCH_CONNECTION_BUDGET`, or set to a value that is not a positive integer, it refuses startup; empty is unset."},
		{Name: "DISPATCH_MIGRATE_STEP", Default: "`off`", Required: "no",
			Description: "`on` starts the listener immediately and waits for `envoy-dispatch migrate` to complete this build's release prerequisites. The process registers before opening application routes. `off` runs migrations and release passes in the server before listening."},
		{Name: "DISPATCH_MIGRATE_END_LOGINS", Required: "no",
			Description: "The database logins whose sessions `envoy-dispatch migrate` may end, separated by commas, such as `example_reader`. Where a session of such a login holds a lock on the table that a migration waits for or was refused, `migrate` ends the session and logs its login, process, table and age. Name only a login that several readers share and that only reads. `migrate` refuses its own login and a login that owns a table, view or sequence. It logs a warning for a login that does not exist or that it lacks the right to end, and ends no session of it. Its own login needs `pg_signal_backend` and `pg_read_all_stats`. No other command and no server ends a session, also where the server migrates at its start. Empty or unset, `migrate` ends none."},
		{Name: "DISPATCH_RECIPIENTS_AT_COMMIT", Default: "`on`", Required: "no",
			Description: "`on` has each write record who its event reaches by a static route (the issue's route and claim, authors, followers) in the write's own transaction, so a route or a claim that changes later does not change who receives it. `off` has the outbox look the recipients up when it sends the event. The subcommands that write events read it too: `migrate` and `project-owner`."},
		{Name: "DISPATCH_NATIVE_REMOVAL_STEP", Required: "no",
			Description: "Stacks on an earlier envoy-infra still render it, `on` or `off`. This release accepts the setting and reads none of it: `config check` and `migrate` take any value, and the boot resolves what it resolves without it."},
		{Name: "DISPATCH_FILE_STORE_BUCKET", Required: "no",
			Description: "Bucket uploaded files (images, attachments) are stored in, keyed by their SHA-256. `gs://<bucket>` is a Google Cloud Storage bucket, reached with Application Default Credentials (on GKE the pod's Workload Identity principal), which needs `storage.objects.create` and `storage.objects.get` on it and nothing more; any other value is an S3 bucket's name, and the AWS SDK finds its region and credentials itself (`AWS_*`, the shared config files, the task role). `backfill-files` reads it too and opens the same store. Unset, every upload's bytes stay in Postgres, as before the bucket existed." +
				" Both Dispatch and `backfill-files` use the same store selection. The store keeps one object per " +
				"SHA-256 at `files/sha256/<hash>`. Document Markdown stays in PostgreSQL. Outside GKE, use " +
				"Application Default Credentials, for example through `GOOGLE_APPLICATION_CREDENTIALS` or gcloud. " +
				"`roles/storage.objectCreator` and `roles/storage.objectViewer` supply the Cloud Storage permissions. " +
				"Cloud Storage uses `cloud.google.com/go/storage` over the JSON API with the `devstorage.read_write` " +
				"scope. Dispatch builds the authenticated HTTP client and gives it to the library. It finds the " +
				"credential at boot and fetches its first token at the first request. A well-formed " +
				"`STORAGE_EMULATOR_HOST` does not redirect the store. A malformed value containing `://`, such as " +
				"`http://%`, refuses boot with the library's parse error. Reads retry after a 408, 429, 5xx or " +
				"broken connection: the metadata read before upload, health probe and read open each keep their " +
				"corresponding bounds below. A file body that breaks after its first byte resumes from the byte " +
				"it reached, with the same retries, for as long as the client's request lasts. An upload's write " +
				"runs once because the single-request write keeps no body copy to resend. A 403, 404 or 412 is " +
				"not retried. Leave `GO_STORAGE_DEV_OTEL_TRACING` unset: `true` makes the library read bucket " +
				"metadata for its traces, which the object-only grant does not allow. " +
				"For Cloud Storage, Dispatch reads object metadata before upload. It skips an existing object. It " +
				"otherwise sends CRC32C and MD5 and uses `ifGenerationMatch=0`. If another writer creates the object " +
				"first, Dispatch treats it as already stored. Dispatch never overwrites or deletes the object. A " +
				"`gs://` value must name a bucket without a path. On Fargate, grant the task role `s3:GetObject` and " +
				"`s3:PutObject` on `files/*` and `s3:ListBucket` on the bucket. Without `s3:ListBucket`, S3 reports a " +
				"missing object as a permission error and Dispatch reports a store failure. The AWS SDK must resolve " +
				"a region before Dispatch serves. Set `gs://` only after every running image supports Cloud Storage. " +
				"An older image can interpret it as an S3 bucket name. Dispatch checks for refusals with pooled reads " +
				"before it writes the object. The object write precedes the version row and does not hold the " +
				"transaction's connection or lock. " +
				fmt.Sprintf("Dispatch allows up to %g seconds for the object write. ", files.WriteTimeout.Seconds()) +
				"If the object write fails or reaches its deadline, Dispatch returns `502 FILE_STORE_UNAVAILABLE` without writing a version. An upload retains a database copy " +
				"while a registered live process has no bucket. Before setting a bucket, deploy a build that " +
				"registers each process. An unregistered process does not count. The version route serves bytes from " +
				"the row when present, or from the bucket otherwise. " +
				fmt.Sprintf("Dispatch allows up to %g seconds to open the object. ", files.OpenTimeout.Seconds()) +
				"It sets headers and `Content-Length` after it opens the object. It streams the bytes at the client's pace and verifies their hash. An unavailable " +
				"store returns 502. A missing object returns `500 FILE_MISSING`. Restore that object from bucket " +
				"version history if available. A row with no bytes and no configured store returns 503. A stream " +
				"error or hash mismatch aborts the response. `/healthz` reports `files` as null without a bucket. " +
				fmt.Sprintf("With a bucket it reports whether the bucket answers its probe within %g seconds. ", files.HealthTimeout.Seconds()) +
				"S3 uses `HeadBucket`. Cloud Storage " +
				"reads metadata for a key uploads never write. A missing key on an existing Cloud Storage bucket is " +
				"healthy. A missing bucket or denied permission fails the probe. The file store does not decide " +
				"overall health. Use `envoy-dispatch backfill-files` to move earlier uploads to the bucket. Use " +
				"`--restore` to put their bytes back in PostgreSQL."},
		{Name: largeFileStorageVariable, Required: "no",
			Description: "Where the deployment keeps a file larger than an upload may be (25 MiB): a place and, if the deployment wants, the command that puts a file there. " +
				"The refusal of such an upload, `413 CAP_EXCEEDED` on /api/v1 and `413 REQUEST_TOO_LARGE` on /api/v2, ends `put a larger file in <this value>, and link it from the issue`. " +
				fmt.Sprintf("At most %d bytes of UTF-8 text with no control character, so the refusal stays one line; a longer value, one that is not UTF-8, or one with a control character (a line break, a terminal escape) refuses the boot. ", largeFileStorageMaxBytes) +
				"Unset, the refusal tells the agent to split the file into parts of at most 25 MiB, or to keep it outside Dispatch and link it from the issue."},
	},
})
