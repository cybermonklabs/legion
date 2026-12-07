# Notes for the dispatch-browser targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from dispatch-browser.
A value's own arithmetic stays beside the value.

## dispatch-browser/multiprocess

### Why the multiprocess leg fetches main's history and the release tags

The two-builds rows of the multiprocess leg serve B the previous release's dashboard, and where that pair lacks a witness either way they walk the release tags for a retention pair (`packages/dispatch/e2e/tools/retention-pair.ts`), which reads `origin/main`, the `legion-envoy-v*` tags and the history that joins them to HEAD.
The checkout takes one commit, so `.github/scripts/dispatch-browser-multiprocess-suite.sh` first runs `.github/scripts/fetch-main-history.sh`, which fetches main and the release tags with their history but no file contents, three attempts of 30 s each.
The repository is public, so the fetch needs no token.
The walk's result depends on the tags as well as on the target's inputs, so a release tagged after a cached pass is read only when the target runs again; a pair with witnesses both ways builds and reads nothing of it.

## dispatch-browser/shard

### The file store the shard job starts, and the flags it needs

A shard leg starts the file store its stacks upload through: the server runs with `DISPATCH_FILE_STORE_BUCKET` set (`e2e/run-server.sh` reads `DISPATCH_E2E_FILE_STORE_ENDPOINT`), so every upload and download the dashboard makes goes through the store, as production's does.
The store is the browser image's `weed`, copied out of this repository's SeaweedFS image (`.github/docker/browser.Dockerfile#weed`), started in the background by the shard suite on 127.0.0.1:18333, with its data directory and its log under the test's `$TEST_TMPDIR`, and stopped by the suite's trap.

The three flags after `-dir` are the image's, which its entrypoint adds to every `server` it runs and which copying the binary out left behind: `-volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024`.
`-volume.max=0` is the one that bites: without it a volume server takes 8 volumes and no more, and every bucket after the first is refused with `topo failed to pick 1 from 0 node candidates`, which failed ten upload rows of run 42409479235, one bucket being made per stack.

The two flags after those, `-master.raftHashicorp -master.raftBootstrap`, make a one-node master leader within about a second of its start, where weed's default raft elects itself after about 19 s (run 45048924209's shard 4).
Neither changes what the store keeps or serves: the data directory is new in every run.

Whoever moves the seaweedfs row of `.github/ci-images.yaml` to a new version reads that image's /entrypoint.sh again and reconciles the three image flags with its `server` case: `crane export ghcr.io/cybermonklabs/legion/ci@<the row's digest> - | tar -xO entrypoint.sh`.

### Why the store's readiness wait writes, reads and deletes an object

The shard suite runs `.github/scripts/dispatch-browser-wait-for-store.sh` once the store has started, under `timeout 180`.
An anonymous PUT makes the bucket, as each stack makes its own with the same request (`e2e/harness-pool.ts`), and then an object is written, read back and deleted, because a bucket PUT is answered by the filer alone and says nothing about the volume server the objects land in: run 42404500479's job 128499619657 passed a wait with a bucket and then failed ten upload rows nineteen minutes later.

One collection is grown before anything is written, so that no write the run makes grows a collection: `packages/envoy/internal/tests3/one-collection.sh` says why a write must not, and it is the one implementation of the rule, which the Go tests' SeaweedFS container (`tests3.Start`) runs too.
The wait script runs its `prepare` once the S3 port answers and before the first write, and its `check` after the readiness object.

Every request to the store has a bound, and every wait ends by its seconds: each request goes through the script's `s3`, under curl's `--max-time` of 10 s, where the store answered every request of CI run 44425048628's four shard legs within 0.29 s.
The S3 port's wait has 2 minutes: over 77 starts the port opened 16.0 to 23.0 s after the master's start but once, 66.2 s (run 44755108072's shard 1), and 66.2 s plus 15 per cent rounds up to 2 minutes, which is also the rule's floor.
The suite's 3 minutes hold that wait and the 24 s the script takes once the store answers.
`packages/envoy/internal/tests3/storesteps_test.go` holds the suite's two store lines to their timeouts and to running as statements of their own under `set -euo pipefail`, the wait script to `set -eu` and to running the prepare and the check of one-collection.sh each as a line of its own, and the S3 port's wait to the Go tests' bound for the same start.

### Why the file store is checked again after the browser step

After its Playwright run the shard suite runs the check of one-collection.sh again over the whole run, under `timeout 120`: no write of the suite grew storage, and the one collection is still the store's only one.
It runs after a failed run as after a green one, after the leg's record is kept, since a write that grew storage is what a failed upload row then needs said by name; a failed check fails the leg.
