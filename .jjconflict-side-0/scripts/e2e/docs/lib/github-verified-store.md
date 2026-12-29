# lib/github-verified-store.sh

The S3 file store of [`dispatch-github-verified.sh`](../dispatch-github-verified.md): its ports, its start and its readiness, as the CI browser image's `shard` job runs them (`packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh`).
Sourced by that driver alone, once it sets `dgv_root`; the functions read `dgv_work`, `dgv_store_dir` and `dgv_filer_collection` (`dispatch-e2e-objects`, the filer's own collection), which the driver sets later, only when its steps run them.

It defines the store's eight ports (`dgv_s3_port` 15092 to `dgv_volume_grpc_port` 15099, and all eight as `dgv_store_ports`) and three functions the driver exports to its steps:

- `file_store_endpoint` prints the S3 endpoint, `http://127.0.0.1:15092`, the ordinary profile's `DISPATCH_E2E_FILE_STORE_ENDPOINT`;

- `file_store_start` starts `weed server` with the `shard` job's command on the eight ports and with `-filer.collection`, its log at `$dgv_store_dir/weed.log`, and keeps its pid;

- `file_store_ready` runs the driver's own `packages/dispatch/e2e/tools/dispatch-browser-wait-for-store.sh` as the `shard` job calls it: under `bash`, the store's pid and its collections as its two arguments (the filer's own, then the bucket, which the ordinary profile's one stack writes into), the checkout as `GITHUB_WORKSPACE`, the endpoint and bucket, and the master and filer ports as `SEAWEED_*_PORT`.

`weed server` can neither serve on a socket the run holds nor report a port 0 bind, so its ports are fixed, held by no other proof, and below a gVisor pod's ephemeral range (16000–65535).
The driver checks them with `given_ports_problem` ([`lib/port-range.sh`](port-range.md)).
Left to its defaults it binds 18333, 9333, 8888, 8080 and their gRPC ports at +10000, all inside that range.
