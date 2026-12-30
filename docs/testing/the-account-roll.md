# The account roll

`packages/envoy/internal/accountroll` shows that programs can move to an account of their own while their streams stay where they are.
It starts three nats-server processes, the build that `packages/envoy/go.mod` names, with one `authorization` block.
All users then stand in the global account `$G`, which holds the streams.
The test restarts the servers one after the other with a second file.
In that file, `$G` exports the subjects of JetStream and of its streams, and the programs stand in an account `CLIENTS` that imports them.

No CI job runs it, since only a change of nats-server or of its file can change its result.
Run it on the build cluster before a pin of another nats-server, at a pushed commit:

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot --shm 4Gi \
  --bazel //packages/envoy/internal/accountroll:accountroll_live_test
```

## What it compares

Seven programs work through the whole roll, each on a connection of its own.
After each restart, the test waits until every program has done more work, so each works while some servers have the first file and some the second.

| Program | What the test compares |
| --- | --- |
| A writer of numbered messages, which repeats each one until it is acknowledged | Each acknowledged message is stored once, at the place that its acknowledgement says, and the numbers rise. |
| A pull durable and a push durable | Each stored message was given to each durable, and none was given as a new one twice. |
| Two updaters of one counter, each by the counter's revision | The counter holds the sum of the updates that succeeded. |
| A writer of 20 keys | No key holds an older revision than its last acknowledged put. |
| A watch of those keys | It gave the last put of each key, and no revision after a later one. |

At the end, the three servers must hold the same messages, and no stream may have another creation time than before the roll.

The test then plants each fault that it can find in a copy of the run's own record, and it deletes one stored message.
It fails where a planted fault is not named.
`judge_test.go` checks the same faults on a small record, needs no server and runs at each merge.

Last, a program asks for a durable that delivers to a subject of the bucket `ROLES`.
The server must refuse it with error 10081, since such a durable would write into a store without its owner's rights.

## When it fails

| The failure | What it means |
| --- | --- |
| `n1 exited before it logged "Server is ready"` | The server refused the second file. Its last lines give the reason: a server without support for `$G` in the `accounts` block stops here. |
| A line such as `message 7 was acknowledged at 7 and is not stored` | The roll lost or changed data. Do not deploy this server with such a file. |
| `planted in this run's record` | The test no longer finds that fault, so its other results prove nothing. |
| `a durable that delivers into another stream was answered` | The server lets a program write into a store through a durable's deliver subject. |
| A wait that gives up | The test names what it waited for. The errors that each program met are in the lines `failed N times on the way`. |

## What it does not show

- The three servers run on one machine with small stores, so it says nothing of the time that a roll takes elsewhere.

- Every restart is orderly: the server hands over its leaders and closes its clients first.
  A server that is killed in the middle of the roll is not covered.

- The second file reaches a server only by a restart, not by a reload.

- The users have no permissions, so the grants that a deployment gives are not checked.
