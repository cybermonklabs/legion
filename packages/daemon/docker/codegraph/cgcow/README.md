# Shared CodeGraph index pages

The `cgcow` SQLite virtual filesystem reads unchanged pages from a sealed CodeGraph index and writes changed pages to a sparse container for the checkout. The worker's `codegraph` launcher loads `preload.cjs` before Node opens any index, and Node loads it again in each worker thread. The preload loads `cgcow.so` and gives a pointer its database's size in Node's `stat` calls. The extension sends ordinary SQLite files to the unix virtual filesystem.

## Files in the index directory

- `codegraph.db` is a 4,096-byte pointer. Its `CGCOW-POINTER-1\n` magic is followed by the container's name and generation ID. The pointer has mode `0600`.
- `codegraph.db.cgcow-<id>` is the checkout's sparse container. It has a header, a bitmap and 4,096-byte slots for changed blocks. The virtual filesystem reads unset blocks from the base up to the saved base limit. It reads zeros for unset blocks beyond that limit. The container has mode `0600`.
- The container's `-wal`, `-shm` and `-journal` files belong to SQLite. The pointer's `codegraph.db-wal` is a sparse size mirror for CodeGraph's write-ahead log valve and watchdog. It refreshes at WAL sync and truncation. Unsynced writes refresh it after 1 MiB of growth or on the first write in a new second. Main-file writes update the pointer's modification time during checkpoints, including when WAL size stays steady.
- `<container>.base` is a hard link to the base when the base and the checkout share a filesystem. The extension finds it beside the container, including after a directory rename. If the filesystems differ, the header records the absolute store path instead. Keep that base in the store for as long as the container refers to it.

The little-endian container header starts with `CGCOW-CONTAINER1` and version `2`. Logical size, base limit in blocks and base size start at byte offsets 40, 48 and 56. The two 32-byte base sample hashes start at 64 and 96. The path field starts at 176 and is empty for hard-link references. The slot at 4016 is reserved. Inode number and modification time in seconds and nanoseconds start at 4024. The bitmap starts at 4096 and occupies 2 MiB. Page slots start at 2,162,688. The bitmap and slots address up to 64 GiB of logical data.

On the disk-backed gVisor `build-scratch` 9p mount, a checkout of a 64 MiB SQLite base consumed 8 KiB at attach and 20 KiB total after one row update, measured by the change in `statvfs` free space. The 2 MiB bitmap stayed sparse. The pointer and container's combined apparent length and reported `st_blocks * 512` were both 2,166,784 bytes at attach and 2,174,976 bytes after the update.

## Attach and inspect

`cgcow_attach(checkout_path, base_path)` expects a base in SQLite `DELETE` journal mode with no `-wal` or `-journal` file. It returns the container name, logical size, base path and base reference type. The caller holds CodeGraph's write and full-build locks. Attach serializes publication in the index directory and recovers any hot journal or nonempty WAL on the previous plain database before publishing the pointer.

`cgcow_info(checkout_path)` reports `plain` or `cow` mode. For cow files it includes the logical size, container bytes reported by `st_blocks * 512`, count of changed blocks and the real WAL size.

Stock CodeGraph reads the database size with `fs.statSync` of `codegraph.db` for its status DB size, its WAL valve limits and its resolver pool size. `preload.cjs` wraps `fs.statSync`, `fs.stat` and `fs.promises.stat`: for a pointer they report the logical size in the container header (offset 40), as for a full copy. Only a regular file of exactly 4,096 bytes costs a 16-byte read. A read error, a missing container or an invalid name gives the unchanged stats. A process that loads `cgcow.so` without the preload sees the 4 KiB pointer, and its WAL valve uses the 256 MiB soft limit.

A full stock rebuild can replace the pointer with a plain SQLite file. The next writable open reaps obsolete generations while preserving generations with live handles. Old handles can still read their generation. SQLite returns a read-only error when a write transaction first attempts to write to a retired generation's WAL. A transaction whose first WAL write preceded retirement can finish in its old generation. Exclusive locking mode checks ownership on every WAL write. The last handle to a retired generation removes it and its base link.

## Refusals and limits

- A SQLite without cgcow refuses the pointer with `file is not a database`. Use the worker's `codegraph` launcher to open it.
- Opening `codegraph.db.cgcow-<id>` with SQLite that has not loaded cgcow can destroy the container. In particular, a plain `PRAGMA wal_checkpoint(TRUNCATE)` can apply its WAL over the physical container header. Use the worker launcher or run Node with `NODE_OPTIONS=--require=/opt/codegraph/libexec/cgcow/preload.cjs`. pi-codegraph `0ae8ee0` and later flush a container's WAL only with cgcow loaded. The worker image moves to it with the change that enables the layer.
- cgcow refuses invalid pointers, missing or unsupported containers, and missing or changed bases. Base checks cover file size, inode, modification time and SHA-256 hashes of the first and last 4,096 bytes. The checks accept a device number change on remount. Reattach from the sealed base if the container has an unsupported header version.
- An in-place edit outside the sampled bytes can escape detection if it preserves the base size and the exact recorded nanosecond modification time. Changing a store base's modification time with `touch` or copying a hard-link-backed index directory with `cp -a` makes cgcow refuse to open the checkout with `base identity or modification time changed`.

Build from this directory with `sh build.sh OUTPUT_DIRECTORY`. From the repository root, run `bazel test //packages/daemon/docker/codegraph/cgcow:cgcow_test`.
