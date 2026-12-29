# The store audit

`packages/envoy/internal/storeaudit` runs the shipped listeners and Dispatch against a NATS hub of three servers with `ENVOY_STREAMS_OPERATOR_MADE=1`.
It shows that no process makes, changes or deletes a stream or a bucket, that each store a process needs has a maker, that a later store holds up no start, and that a process names a store it finds missing.
The rig sees each request in three ways: the servers' trace, JetStream's audit events and a subscriber of its own on the API's subjects.

## The processes

| Process | Its test at a merge | Its release check |
| --- | --- | --- |
| The webhook listener | `storeaudit_test_webhook_listener` | `TestReleaseCheckOfTheWebhookListener` |
| The listener beside Dispatch, with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` | `storeaudit_test_dispatch_listener` | `TestReleaseCheckOfTheListenerBesideDispatch` |
| The same listener without that setting | the same target | `TestReleaseCheckOfTheListenerBesideDispatchWithConsumerCalls` |
| Dispatch with the role `worker` | `storeaudit_test_dispatch_worker` | `TestReleaseCheckOfDispatchsWorker` |
| Dispatch with the roles `api,rooms` | `storeaudit_test_dispatch_api` | `TestReleaseCheckOfDispatchsAPI` |

Of the two tests of the listener beside Dispatch, a release needs the one whose setting is that of the container it runs in.
Once every deployment sets it, delete the process `dispatch-listener-consumer-calls`, its run and its test.

The tests of the rules start no process, so `go test` runs them anywhere:

```sh
go -C packages/envoy test ./internal/storeaudit -run '^TestA'
```

## At a merge

Each target starts two hubs.
On the full hub, which the three makers filled, the process must ask for at least its floor of stores and name none as missing.
On the start hub, which holds only the seven stores that a start may wait for, it must serve and do its work, also with a grant that names no other store.
The webhook listener also runs without `ENVOY_CI_EVENTS`, where it must stop and name the stream.

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot --shm 4Gi \
  --bazel //packages/envoy/internal/storeaudit:storeaudit_test_dispatch_worker
```

## The release check

The release check watches each start for 75 or 120 seconds, starts most processes twice, removes each store the process uses in a run of its own, and runs the process once with the variable unset, where it must make a store.
Those runs pass Bazel's cap for one test case, so the check runs with `go test` behind the build tag `storerelease`.

It runs the nats-server that production runs, not the one `go.mod` gives.
Store that binary under the launcher's inputs, and name its object, its generation and its SHA-256:

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot --shm 4Gi --mem 16Gi --out "$log" \
  --input "nats-server=$object#$generation@$sha256" \
  --sh 'chmod +x "$RT_INPUTS/nats-server" && STOREAUDIT_NATS_SERVER="$RT_INPUTS/nats-server" go -C packages/envoy test ./internal/storeaudit -tags storerelease -run "^TestReleaseCheckOfDispatchsWorker$" -timeout 900s -count 1 -v'
```

The test fails before it starts a server where `STOREAUDIT_NATS_SERVER` is unset.

## What it prints

- `storeaudit server` is the server's path, its SHA-256 and its build, as `go version -m` prints it.

- `storeaudit summary` holds sorted names alone: the stores the process asked for, the durables it subscribed to, and the unnamed stores of each run.
  Compare the summaries of two releases with `diff`.

- `storeaudit report` holds each run's record: the SHA-256 and the build tags of the program, its settings, its grant and where that came from, how the hub was filled, the stores it asked for, the durables it subscribed to, its events and connections, and the run's problems.

A store is unnamed where the process asked for it, the hub lacked it and no line said so.
The run passes, because a process may ask for a store it does not need.
So a person or an agent judges the first summary from the source, and a new unnamed store in a later one fails the check unless the source shows why the process does not need it.

## A release that has no audit

1. Make a commit on that release that adds only `packages/envoy/internal/storeaudit` and `packages/envoy/internal/testnats/processhub`, and the `-service-grants` flag of `calloutd` where the release lacks it.
   Where the deployment's broker runs another release, add its grants to `packages/envoy/internal/storeaudit/testdata/grants`, one file for each machine id: `gke.json`, `dispatch-listener.json` and `dispatch.json`.
   A process with no file there then fails its runs.

2. Show with `git diff --stat` that the commit changes no program.

3. Run the release checks at that commit.

4. Build each program at the release itself, in a checkout at the same path as the run's and with the command that `cmdtest.BuildCommand` runs, and compare its SHA-256 with the report's.
   The build has no `-trimpath`, so another path changes the hash.

`worker` runs on the build with the tag `testhooks` and with the four settings `DISPATCH_TEST_*`, which make its periods short enough to watch.
One full run and one run on the start hub use production's build with none of them.
So build Dispatch two times: with `go build`, and with `go build -tags testhooks`.

## What it does not cover

The check covers the release it runs at.
No run finds a later release that asks for a store nothing makes and prints nothing: only an alert on the hub's own answers does.
