# A test NATS cluster keeps its stores in memory

A Raft member writes its term and vote with `O_SYNC` before each vote it asks for or grants.
On a disk that other work keeps busy, each such write can take most of a second, and a cluster's start alone can use up a test's time.
So every cluster that `packages/envoy/internal/testnats` starts keeps its stores in `/dev/shm`, as files on a memory filesystem.

The cluster goes to the disk instead, under `TEST_TMPDIR`, where `/dev/shm` is no memory filesystem, has less than 16 MiB free (`memoryStoreRoom`), or refuses the lock described below.
The test's log says where the stores of each cluster are, and those of each single server that asks for memory, and it says why where they are on the disk.
A single server is on the disk unless its test starts it with one of these:

- `URLInMemory` or `StartGrantedInMemory`, which go to the disk in the same three cases as a cluster.
  They are for a test whose result depends on how soon its server answers a write, as the listener's tests of its lease do: on a busy disk that answer can take seconds, and the lease lapses.

- `StartOnMemoryFilesystem`, which fails the test where `/dev/shm` is no memory filesystem and goes to the disk in the other two cases.

## Room

The tests of one Job share `/dev/shm`, which is 64 MiB where nothing sets its size, with each other and with the ClickHouse services that keep their files there ([Bazel test services](bazel-test-services.md)).
The check at the start reserves nothing: clusters that start together see the same free room.
So a cluster may not outgrow the room that a start keeps free for others.
A test that passed otherwise fails when the stores of all its cluster's members together hold more than 16 MiB in memory at the stop.
A test that writes more starts one server, which keeps its store on the disk.

nats-server allows its streams a share of the free room where its store is, so in memory it would refuse a stream that declares more bytes than that.
So every test server starts with `LargeFileStoreLimit`, a fixed limit, where its configuration names none.
nats-server 2.10.29, which `//packages/envoy/scripts:forced_order_v2_10_29_test` runs, takes that limit from a configuration file only, so its clusters keep the share.

A server that finds no room stops the stream or turns its JetStream off, and its test waits for an answer that never comes.
For a member of a cluster in memory and for a single server there, the test then also fails with a line that names the server and what was free in `/dev/shm`; no other server is named.

## What a killed test leaves

A test that is killed runs no cleanup, and nothing else empties `/dev/shm`.
Each cluster in memory, and each single server there, has a directory of its own, `testnats-owned-*`, which is locked with `flock` by the process that made it, for as long as the process lives.
Before its first start in memory, a test process removes each such directory whose lock is free.
It never goes by a process id, because a sandbox has process ids of its own.
