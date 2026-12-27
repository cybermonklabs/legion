# A test NATS cluster keeps its stores in memory

A Raft member writes its term and vote with `O_SYNC` before each vote it asks for or grants.
On a disk that other work keeps busy, each such write can take most of a second, and a cluster's start alone can use up a test's time.
So every cluster that `packages/envoy/internal/testnats` starts keeps its stores in `/dev/shm`, as files on a memory filesystem.

The cluster goes to the disk instead, under `TEST_TMPDIR`, where `/dev/shm` is no memory filesystem, has less than 16 MiB free (`memoryStoreRoom`), or refuses the lock described below.
The test's log says for each cluster where its stores are and, on the disk, why.
`StartClusterOnMemoryFilesystem` and `StartOnMemoryFilesystem` fail the test in those cases.

## Room

The tests of one Job share `/dev/shm`, which is 64 MiB where nothing sets its size, with each other and with the ClickHouse services that keep their files there ([Bazel test services](bazel-test-services.md)).
The check at the start reserves nothing: clusters that start together see the same free room.
So a cluster may not outgrow the room that a start keeps free for others.
A test that passed otherwise fails when the stores of all its cluster's members together hold more than 16 MiB in memory at the stop.

- Start a cluster that writes more, or whose test is about the disk, with `testnats.StartClusterOnDisk`.

- Keep at least one cluster test on `StartClusterOnDisk`: production's clusters keep their stores on a disk, and no other test runs that path.

nats-server allows its streams a share of the free room where its store is, so in memory it would refuse a stream that declares more bytes than that.
So every test server starts with `LargeFileStoreLimit`, a fixed limit, where its configuration names none.

A server that finds no room turns its JetStream off, and its test waits for an answer that never comes.
The test then also fails with a line that names the server and what is free in `/dev/shm`.

## What a killed test leaves

A test that is killed runs no cleanup, and nothing else empties `/dev/shm`.
Each cluster's directory there, `testnats-owned-*`, is locked with `flock` by the process that made it, for as long as the process lives.
Before its first cluster in memory, a test process removes each such directory whose lock is free.
It never goes by a process id, because a sandbox has process ids of its own.
