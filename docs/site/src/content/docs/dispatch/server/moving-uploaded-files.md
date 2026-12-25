---
title: Moving uploaded files to the bucket
---
## Moving uploaded files to the bucket

With `DISPATCH_FILE_STORE_BUCKET` set, new uploads go to the bucket;
the files uploaded before it stay in their rows until `backfill-files` moves them, oldest first, one row at a time:
it writes the object under the row's hash (a write the bucket verifies, S3 against that hash and Cloud Storage against its CRC32C and MD5, and the store refuses before any call when the bytes do not hash to it), reads it back and checks it, and only then clears the row's bytes, in one statement that clears only a row still holding them.
A row it cannot move (a store failure, bytes that do not hash to the row's hash, a row with no hash) is printed as `FAILED version <id>` and passed over, so one bad row holds up no other;
the run exits 1 when any row failed, and can be run again at any time, since each row is done or untouched and the server serves a row until its bytes are cleared.
Two writing passes at once (`backfill-files` and `--restore`, in any pairing) are refused by an advisory lock (`another backfill-files pass holds the lock; wait for it to finish`).
`--verify-only` reads back every cleared row against its hash, moves nothing, takes no lock (it runs beside either pass, reading only what that pass has finished), and exits 1 naming each row whose object is missing or wrong.

While a live server process has no bucket (a process without `DISPATCH_FILE_STORE_BUCKET`, or one of a build that writes a `server_processes` row with no `file_store`), that process serves a file only from its row.
So an upload to a process with a bucket keeps its bytes in its row as well as in the bucket, and the move refuses before it touches a row, with exit 1 and a line that names each such process by its instance id, its build and when it started.
`--verify-only` and `--restore` take no bytes out of a row and run beside such a process.
A release that rolls the bucket out, or that runs beside a build before it that writes a `server_processes` row, therefore serves every upload from every process;
run `backfill-files` once every process has the bucket.
A build that writes no `server_processes` row (every release before migration `0135_server_processes`) is not seen by either check, so set the bucket no sooner than the release after the first one that carries [this two-build rule](/legion/dispatch/server/processes/#two-builds-at-once), and only after every process of the earlier release is gone.

`--restore` is the rollback, at any point before or after the clear:
it reads every cleared row's object back, verified against the row's hash, and writes the bytes into the row again, so a server with the setting unset, or an image from before the store existed, serves every file from its row.
The objects stay in the bucket, and a later `backfill-files` moves the rows out once more.
Turning the store off takes a restore before the release that unsets the setting:
a server without it serves a row still holding bytes and answers `503 FILE_STORE_UNAVAILABLE` on `/api/v1` and `503 FILE_STORE_UNCONFIGURED` on `/api/v2` for every row written while the bucket was set, an upload's as much as a cleared one's;
and an image from before the store serves a cleared row as an empty `200` under the file's own `ETag`, which a browser then caches.
While that release rolls, the processes that still have the bucket keep each new upload's bytes in its row too, since each new process registers that it has none.
Restore first, then roll the release out, and run `backfill-files --restore` again once every process without the bucket has registered:
a process with the bucket keeps an upload's bytes in its row only while a live process has none, and a new process counts only once it has registered, so an upload made in the window before then keeps its bytes in the bucket alone, and a process without the bucket answers `503 FILE_STORE_UNAVAILABLE` for that file until the second restore writes the bytes into its row.

```bash
envoy-dispatch backfill-files                 # move every row still holding bytes; prints each one and a total; exit 1 if any failed
envoy-dispatch backfill-files --verify-only   # read back every moved row; exit 1 naming any that fails
envoy-dispatch backfill-files --restore       # the rollback: write every moved row's bytes back from the bucket
```

It needs `DATABASE_URL` and `DISPATCH_FILE_STORE_BUCKET`, which it opens as the server does (`gs://<bucket>` or an S3 bucket's name, with the same credentials and grant), refuses a bucket whose health probe fails (the one `/healthz` runs) before touching a row, and reads nothing else of the server's configuration.
Clearing a row's bytes leaves dead tuples behind:
the table shrinks on disk only after `VACUUM FULL` or `pg_repack`, while the nightly dump shrinks at once; measure the dump, or vacuum first.

To run a local server against a bucket of your own, point the SDK at an S3-compatible server with `AWS_ENDPOINT_URL_S3=http://127.0.0.1:<port>` (an IP literal:
with `localhost` the SDK addresses the bucket as a subdomain, which does not resolve), `AWS_REGION`, static `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, and `AWS_EC2_METADATA_DISABLED=true`.
The Go tests start one (`internal/tests3`, SeaweedFS in a container, since MinIO's image left Docker Hub) and create the bucket with an anonymous `PUT /<bucket>`.

