# The store audit

`packages/envoy/internal/storeaudit` runs the shipped listeners and Dispatch against a NATS hub of three servers with `ENVOY_STREAMS_OPERATOR_MADE=1`.
It shows that no process makes, changes or deletes a stream or a bucket, that each store a process needs has a maker, that a later store holds up no start, and that a process names a store it finds missing.
A store is a stream or a bucket.
The audit reads what the servers recorded and what each process printed, and none of our source code.

## The processes

| Process | Its target at a merge | Its release check |
| --- | --- | --- |
| The webhook listener | `storeaudit_test_webhook_listener` | `TestReleaseCheckOfTheWebhookListener` |
| The listener beside Dispatch, with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` | `storeaudit_test_dispatch_listener` | `TestReleaseCheckOfTheListenerBesideDispatch` |
| The same listener without that setting | the same target | `TestReleaseCheckOfTheListenerBesideDispatchWithConsumerCalls` |
| Dispatch with the role `worker` | `storeaudit_test_dispatch_worker` | `TestReleaseCheckOfDispatchsWorker` |
| Dispatch with the roles `api,rooms` | `storeaudit_test_dispatch_api` | `TestReleaseCheckOfDispatchsAPI` |

Of the two release checks of the listener beside Dispatch, a release needs the one whose setting is that of the container it runs in.
Once every deployment sets it, delete the process `dispatch-listener-consumer-calls`, its run and its test.

## At a merge

`ci` runs a target when a change reaches its program or the audit.
Each target starts two hubs.

- **The full hub** holds what the three makers made: `envoy-infra buckets create`, the topology table and a start of the hub's session listener.
  There the process must ask for at least its floor of stores and name none as missing.

- **The start hub** holds only the seven stores that may hold up a start.
  There the process must serve and do its work, also with a grant that names no other store.
  The webhook listener also runs without `ENVOY_CI_EVENTS`, where it must stop and name the stream.

Run one target on the build cluster, at a pushed commit:

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot --shm 4Gi \
  --bazel //packages/envoy/internal/storeaudit:storeaudit_test_dispatch_worker
```

The tests of the audit's own rules start no process, so `go test` runs them anywhere:

```sh
go -C packages/envoy test ./internal/storeaudit -run '^TestA'
```

### When a target fails

| The failure says that the process | What to do |
| --- | --- |
| wrote a store | Open the store and make nothing while `ENVOY_STREAMS_OPERATOR_MADE=1` is set (`packages/envoy/ARCHITECTURE.md`). |
| named a store as missing on the full hub | Give the store a maker: a row of `topology.Declared()` makes it in production and on this hub. |
| never served, or failed a readiness read, on the start hub | Open the new store in a wait that does not hold up the start. Add no name to `startStores`: a new name there means that a release needs its store before it starts. |
| asked for fewer stores than its floor, had no subscriber on a durable, or did not log a message | Where the change meant that, change the value in `processes_test.go`. |

A new store that has a maker and holds up no start needs no change of the audit.

## The release check

Run it at the release that a deployment pins when it sets `ENVOY_STREAMS_OPERATOR_MADE=1`, and before a deployment gives a process [a value that the audit has not run](#a-new-value-of-a-setting).
Later pins do not wait for it.

It watches each start for 75 or 120 seconds, starts most processes twice, removes each store that the process uses in a run of its own, and runs the process once with the variable unset, where it must make a store.
Those runs pass Bazel's cap for one test case, so the check runs with `go test` behind the build tag `storerelease`.

1. Take the nats-server that the deployment's hub runs out of its image.
   The one that `go.mod` gives is another build, and the version number does not show the difference.

   ```sh
   crane export --platform linux/amd64 "$image" - | tar -x -C "$dir" --strip-components=3 usr/local/bin/nats-server
   sha256sum "$dir/nats-server"
   ```

2. Store it under the inputs of the launcher, and read the object's generation.
   `"$LEGION_REMOTE_TEST" --help` names their place under `--input`.

   ```sh
   gcloud storage cp --if-generation-match=0 "$dir/nats-server" "gs://<bucket>/in/$object"
   gcloud storage objects describe "gs://<bucket>/in/$object" --format='value(generation)'
   ```

3. Run each test in a Job of its own.
   The test fails before it starts a server where `STOREAUDIT_NATS_SERVER` is unset.

   ```sh
   "$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot --shm 4Gi --mem 16Gi --out "$log" \
     --input "nats-server=$object#$generation@$sha256" \
     --sh 'chmod +x "$RT_INPUTS/nats-server" && STOREAUDIT_NATS_SERVER="$RT_INPUTS/nats-server" go -C packages/envoy test ./internal/storeaudit -tags storerelease -run "^TestReleaseCheckOfDispatchsWorker$" -timeout 900s -count 1 -v'
   ```

4. Read the three lines that the test prints, each one JSON value after its title.

   - `storeaudit server` is the server's path, its SHA-256 and its build, as `go version -m` prints it.

   - `storeaudit summary` holds sorted names alone: the stores that the process asked for, the durables that it subscribed to, and the unnamed stores of each run.

   - `storeaudit report` holds each run's record: the SHA-256 and the build tags of the program, its settings, its grant and where that came from, how the hub was filled, the stores that it asked for, the durables that it subscribed to, its events and connections, and the run's problems.

   ```sh
   sed -n 's/.*storeaudit summary //p' "$log" | jq -S .
   ```

A store is unnamed where the process asked for it, the hub lacked it and no line said so.
The run passes, because a process may ask for a store that it does not need.
So the reviewer of the first check judges each unnamed store from the source.
Where the check runs again, compare the two summaries with `diff`: a new unnamed store fails the check, unless the result says from the source why the process does not need it.

## A release that has no audit

1. Make a commit on that release that adds only `packages/envoy/internal/storeaudit` and `packages/envoy/internal/testnats/processhub`.
   Where the release's `calloutd` (`packages/envoy/internal/testnats/cmd/calloutd`) has no `-service-grants` flag, add that too.

2. Add the grants that the deployment's broker gives, since the broker can run another release: one file for each machine id in `packages/envoy/internal/storeaudit/testdata/grants`.
   At a commit on the broker's release that holds the audit and no such directory, print them:

   ```sh
   go -C packages/envoy test ./internal/storeaudit -tags storerelease -run '^TestPrintTheTreesGrants$' -count 1 -v |
     sed -n 's/.*storeaudit grant \([^ ]*\) /\1 /p' |
     while read -r machine grant; do printf '%s\n' "$grant" >"$grants/$machine.json"; done
   ```

   Once the directory is there, a process with no file in it fails its runs.

3. Show with `git diff --stat` that the commit changes no program.

4. Run the release checks at that commit.

5. Show that the runs started the release's programs.
   In a checkout of the release at the path that the run's log gives, since the build has no `-trimpath` and another path changes the hash, run these in `packages/envoy` and compare each SHA-256 with the report's:

   ```sh
   go build -buildvcs=false -o "$dir/envoy-listener" ./cmd/listener
   go build -buildvcs=false -o "$dir/envoy-dispatch" ./cmd/dispatch
   go build -buildvcs=false -o "$dir/envoy-dispatch-testhooks" -tags testhooks ./cmd/dispatch
   ```

`worker` runs on the build with the tag `testhooks` and with the four settings `DISPATCH_TEST_*`, which make its periods short enough to watch.
One full run and one run on the start hub use production's build with none of them.

## A new value of a setting

Each process runs with the values of its `settings` in `processes_test.go`, so no run covers another value or a setting that the table lacks.
Before a deployment gives a process such a value:

1. On a scratch commit on the release that the deployment runs, write the value into the `settings` of the process.

2. Run that process's release check at that commit.

3. When the deployment takes the value, make the same change of the table on `main`.

## What no run shows

- A process that the table lacks, or a setting that a deployment has and the table lacks.

- A write at a place that no run reaches.
  The tests of `internal/bus` hold the gates there.

- A store that a later release asks for, that nothing makes and that no line names.
  Only an alert on the hub's own answers finds it.

- A difference between a row of the topology table and the settings of the code that owns the store.
  `envoy-infra topology check` against the deployment's hub shows it.

- At a merge, a fault that only a longer run shows, such as a process that never names one missing store.
