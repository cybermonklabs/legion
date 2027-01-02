# The store audit

`packages/envoy/internal/storeaudit` runs the shipped listeners and Dispatch against a NATS hub of three servers with `ENVOY_STREAMS_OPERATOR_MADE=1`.
It shows that no process makes, changes or deletes a stream or a bucket, that each store a process needs has a maker, that a later store holds up no start, and that a process names a store it finds missing.
A store is a stream or a bucket.
The audit reads what the servers recorded and what each process printed, and none of our source code.

## The processes

| Process | Its target at a merge | Its release check |
| --- | --- | --- |
| The webhook listener | `storeaudit_test_webhook_listener`, `storeaudit_test_webhook_listener_start` | `TestReleaseCheckOfTheWebhookListener` |
| The listener beside Dispatch, with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` | `storeaudit_test_dispatch_listener` | `TestReleaseCheckOfTheListenerBesideDispatch` |
| The same listener without that setting | the same target | `TestReleaseCheckOfTheListenerBesideDispatchWithConsumerCalls` |
| Dispatch with the role `worker` | `storeaudit_test_dispatch_worker`, `storeaudit_test_dispatch_worker_start` | `TestReleaseCheckOfDispatchsWorker` |
| Dispatch with the roles `api,rooms` | `storeaudit_test_dispatch_api`, `storeaudit_test_dispatch_api_start` | `TestReleaseCheckOfDispatchsAPI` |

Each process signs in under an entry of its own kind, `dispatch-listener` for the listener beside Dispatch, and holds the grant that the auth service makes for that entry (`natsgrant.ListenerEntry`).

Of the two release checks of the listener beside Dispatch, a release needs the one whose setting is that of the container it runs in.
Once every deployment sets it, delete the process `dispatch-listener-consumer-calls`, its run and its test.

## At a merge

`ci` runs all seven targets when a change reaches the audit or any program that it starts, since the targets share the programs.
A target whose name ends in `_start` runs its process on the start hub, and the one without that ending on the full hub.
The target of the listener beside Dispatch does both.
Runs that share a hub go one after the other, since a hub answers the logins of one run at a time, so each run of the other targets has a hub of its own.

- **The full hub** holds what the three makers made: `envoy-infra buckets create`, the topology table and a start of the hub's session listener.
  There the process must ask for at least its floor of stores and name none as missing.
  The webhook listener also runs with `ENVOY_CI_EVENTS` taken from that hub, where it must make nothing, and must name the stream if it stops or does not serve.

- **The start hub** holds only the eight stores that may hold up a start, one of them `KV_envoy_listener`, for a listener's delivery lease.
  There the process must serve and do its work, also with a grant that names no other store but those of the role service (`natsgrant.RoleServiceStores`).
  A listener asks those whether the hub has a role service: it serves in full where the hub lacks them, and not where it may not ask.

Run one target on the build cluster, at a pushed commit:

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot --shm 4Gi \
  --bazel //packages/envoy/internal/storeaudit:storeaudit_test_dispatch_worker
```

The tests of the audit's own rules start no process, so `go test` runs them anywhere:

```sh
go -C packages/envoy test $(packages/envoy/scripts/nats-server-stamp.sh) ./internal/storeaudit -run '^TestA'
```

### When a target fails

| The failure says that the process | What to do |
| --- | --- |
| wrote a store | Open the store and make nothing while `ENVOY_STREAMS_OPERATOR_MADE=1` is set (`packages/envoy/ARCHITECTURE.md`). |
| named a store as missing on the full hub | Give the store a maker: a row of `topology.Declared()` makes it in production and on this hub. |
| never served, or failed a readiness read, on the start hub | Open the new store in a wait that does not hold up the start. Add no name to `startStores`: a new name there means that a release needs its store before it starts. |
| asked for fewer stores than its floor, had no subscriber on a durable, or did not log a message | Where the change meant that, change the value in `processes_test.go`. The message of a reconnect, `envoy nats reconnected`, is in `events_test.go`. |

The test prints the last lines of each server and of each start.
Bazel keeps every output whole in the target's `test.outputs` directory, which `ci` does not upload.

A new store that has a maker and holds up no start needs no change of the audit.

## The release check

Run it at the release that a deployment pins when it sets `ENVOY_STREAMS_OPERATOR_MADE=1`, and before a deployment gives a process [a value that the audit has not run](#a-new-value-of-a-setting).
Later pins do not wait for it.

It watches each start for 75 or 120 seconds and removes each store that the process uses in a run of its own.
Each process but Dispatch with the roles `api,rooms` also has a run with the variable unset, where it must make a store.
The audit lowers every store of the full hub to two copies before that run, and a listener with the variable unset raises them again at its start, so it may serve only after some seconds.
Where the stores have all their copies, it serves at once.
Those runs pass Bazel's cap for one test case, so the check runs with `go test` behind the build tag `storerelease`.

`worker` runs on the build with the tag `testhooks` and with the three settings `DISPATCH_TEST_*`, which make its periods short enough to watch.
One full run and one run on the start hub use production's build with none of them.
On the full hub, production's build must ask for no store that the other build did not ask for, since no run without one store would cover it.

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

3. Run each test in a Job of its own, at a pushed commit.
   The test fails before it starts a server where `STOREAUDIT_NATS_SERVER` is unset.

   ```sh
   "$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot --shm 4Gi --mem 16Gi --out "$log" \
     --input "nats-server=$object#$generation@$sha256" \
     --sh 'chmod +x "$RT_INPUTS/nats-server" && STOREAUDIT_NATS_SERVER="$RT_INPUTS/nats-server" go -C packages/envoy test $(packages/envoy/scripts/nats-server-stamp.sh) ./internal/storeaudit -tags storerelease,testhooks -run "^TestReleaseCheckOfDispatchsWorker$" -timeout 900s -count 1 -v'
   ```

4. Read the three lines that the test prints, each one JSON value after its title.

   - `storeaudit server` is the server's path, its SHA-256 and its build, as `go version -m` prints it.
     The SHA-256 must be the one of step 1.

   - `storeaudit summary` holds sorted names alone: the stores that the process asked for, the durables that it subscribed to, and the unnamed stores of each run.
     Its unnamed stores leave out the runs on the start hub, which lacks most stores on purpose.

   - `storeaudit report` holds each run's record: the SHA-256 and the build tags of the program, its settings, its grant and where that came from, how the hub was filled, the stores that it asked for, the durables that it subscribed to, its events and connections, and the run's problems.

   ```sh
   sed -n 's/.*storeaudit summary //p' "$log" | jq -S .
   ```

The check passes where the test ends in `--- PASS` and the process needs none of its unnamed stores, which a person judges.
Where the test fails, each fault of the process is a line of the test's output that names the run, and the report holds it under `problems`.
[The table for a merge](#when-a-target-fails) says what most of them ask for.
Some faults are not in that table.
Three of them need an explanation:

- Without one store, the process never served or stopped, and named the store in no line.

- Without one store, the process went on and named the store, and then did not ask for it or name it again.

- Production's build of `worker` asked for a store that the build with `testhooks` did not.
  Give `worker` the setting or the event in `processes_test.go` that makes the build with `testhooks` ask for it.

A store is unnamed where the process asked for it, the hub lacked it and no line said so.
That fails no run, because a process may ask for a store that it does not need.
Keep the summary with the result of the check, where the next one can find it.

- With no earlier summary of the same process, judge each unnamed store from the source, and write with the result why the process does not need it.

- With an earlier one, compare the two with `diff`, and judge only what is new.

A store that the process needs and does not name fails the check, though the test passes.

## A release that has no audit

1. On the release's commit `$release`, make a commit that adds `packages/envoy/internal/storeaudit` and `packages/envoy/internal/testnats/processhub` as they are on `main`.
   Where the release's `calloutd` (`packages/envoy/internal/testnats/cmd/calloutd`), the auth service of the test hub, has no `-service-grants` flag, add that too.
   Where the audit does not compile on the release, change only these directories.

2. Add the grants that the deployment's broker gives, since the broker can run another release than the process.
   They are one file for each machine id in `packages/envoy/internal/storeaudit/testdata/grants`, and the code of the broker's release prints them.
   In a checkout of the broker's release that holds the audit, by step 1 where it has none, and not that directory, run this from the root.
   It starts no server, so it needs no Job.

   ```sh
   mkdir -p "$grants"
   go -C packages/envoy test $(packages/envoy/scripts/nats-server-stamp.sh) ./internal/storeaudit -tags storerelease,testhooks -run '^TestPrintTheTreesGrants$' -count 1 -v |
     sed -n 's/.*storeaudit grant \([^ ]*\) /\1 /p' |
     while read -r machine grant; do printf '%s\n' "$grant" >"$grants/$machine.json"; done
   ```

   Then copy the files of `$grants` into the directory on the commit of step 1.
   Once the directory is there, a process with no file in it fails its runs.

3. Push the commit, and show with `git diff --stat "$release" "$commit"` that it changes nothing outside those directories, so the programs are the release's.

4. Run the release checks at that commit.

5. Show that the runs started the release's programs: build them at `$release` itself, and compare each SHA-256 with `program_sha256` in the report, by its `program_build_tags`.
   Build in a Job, because the hash holds the paths of the checkout and of Go.
   Where `$release` has no `packages/envoy/scripts/nats-server-stamp.sh`, its audit builds without the script's linker flag, and so do these lines: the error that names the missing script is expected there.

   ```sh
   "$LEGION_REMOTE_TEST" --ref "$release" --class build-nosandbox-spot --out "$hashes" \
     --sh 'cd packages/envoy &&
       go build -buildvcs=false $(scripts/nats-server-stamp.sh) -o "$RUNNER_TEMP/envoy-listener" ./cmd/listener &&
       go build -buildvcs=false $(scripts/nats-server-stamp.sh) -o "$RUNNER_TEMP/envoy-dispatch" ./cmd/dispatchd &&
       go build -buildvcs=false $(scripts/nats-server-stamp.sh) -o "$RUNNER_TEMP/envoy-dispatch-testhooks" -tags testhooks ./cmd/dispatchd &&
       sha256sum "$RUNNER_TEMP"/envoy-*'
   sed -n 's/.*storeaudit report //p' "$log" | jq -r '.runs[] | "\(.program_sha256) \(.program_build_tags)"' | sort -u
   ```

## A new value of a setting

Each process runs with the values of its `settings` in `packages/envoy/internal/storeaudit/processes_test.go`, a map of environment variables, so no run covers another value or a setting that the table lacks.
Before a deployment gives a process such a value:

1. On a scratch commit on the release that the deployment runs, write the value into the `settings` of the process, and push it.
   Where that release has no audit, follow [the section above](#a-release-that-has-no-audit) first.

2. Run that process's release check at that commit.

3. When the deployment takes the value, make the same change of the table on `main`.

## What no run shows

- A process that the table lacks, or a setting that a deployment has and the table lacks.

- A write at a place that no run reaches.
  The tests of `internal/bus` hold the gates there.

- A store that a later release asks for, that nothing makes and that no line names.
  Only an alert on the hub's own answers finds it.

- A difference between a row of the topology table and the settings of the code that owns the store.
  `envoy-infra topology check` against the deployment's hub shows it, with the `--set` that names the hub's servers.

- A store that the hub's session listener makes after it serves and that `bus.ListenerBuckets()` does not list.
  The full hub can lack it, since its fill waits for that list and for the listener to serve.

- At a merge, a store that nothing makes and that the process names in words of its own, or in no line.
  A merge test knows a missing store only by the message that `internal/bus` makes for it, so such a process passes.
  The release check lists that store as unnamed.

- At a merge, a fault that only a longer run shows, such as a process that never names one missing store.
