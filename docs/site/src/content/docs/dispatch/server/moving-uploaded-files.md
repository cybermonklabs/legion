---
title: Moving uploaded files to the bucket
---
## Moving uploaded files to the bucket

A `backfill-files` run exits 1 when any row failed, and can be run again at any time, since each row is done or untouched and the server serves a row until its bytes are cleared.

A release that rolls the bucket out, or that runs beside a build before it that writes a `server_processes` row, serves every upload from every process;
run `backfill-files` once every process has the bucket.

`--restore` is the rollback, at any point before or after the clear:
it reads every cleared row's object back, verified against the row's hash, and writes the bytes into the row again, so a server with `DISPATCH_FILE_STORE_BUCKET` unset, or an image from before the store existed, serves every file from its row.
The objects stay in the bucket, and a later `backfill-files` moves the rows out once more.
Turning the store off takes a restore before the release that unsets the setting.
An image from before the store serves a cleared row as an empty `200` under the file's own `ETag`, which a browser then caches.
Restore first, then roll the release out.

```bash
envoy-dispatch backfill-files                 # move every row still holding bytes; prints each one and a total; exit 1 if any failed
envoy-dispatch backfill-files --verify-only   # read back every moved row; exit 1 naming any that fails
envoy-dispatch backfill-files --restore       # the rollback: write every moved row's bytes back from the bucket
```

It needs `DATABASE_URL` and `DISPATCH_FILE_STORE_BUCKET`, which it opens as the server does (`gs://<bucket>` or an S3 bucket's name, with the same credentials and grant), refuses a bucket whose health probe fails (the one `/healthz` runs) before touching a row, and reads nothing else of the server's configuration.
Clearing a row's bytes leaves dead tuples behind:
the table shrinks on disk only after `VACUUM FULL` or `pg_repack`, while the nightly dump shrinks at once; measure the dump, or vacuum first.

To run a local server against a bucket of your own, point the SDK at an S3-compatible server with `AWS_ENDPOINT_URL_S3=http://<host>:<port>`, `AWS_REGION`, static `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, and `AWS_EC2_METADATA_DISABLED=true`.

