---
title: Moving uploaded files to the bucket
---
## Moving uploaded files to the bucket

A `backfill-files` run exits 1 when any row fails, and can be rerun after fixing the failure because completed rows stay done and untouched rows still serve from the database.
The bucket checks each write before it stores the object, S3 against the row's SHA-256 ([AWS's upload integrity rule](https://docs.aws.amazon.com/AmazonS3/latest/userguide/checking-object-integrity-upload.html)) and Cloud Storage against a CRC32C and an MD5, so a write that the bucket took holds the row's bytes.
`--verify-only` takes no lock and changes no file's row, so it can run beside a move or a restore, but it checks only the rows that were already moved when it started; like every `backfill-files` run, it first applies every pending migration but the deferred index builds.

Run `backfill-files` only after every server process has the bucket, because a bucketless process serves bytes from database rows.
While a live bucketless process is registered, a bucket-enabled process also keeps new uploads in their rows.

To turn the bucket off without an upload gap, stop every server process and run `backfill-files --restore` with the bucket still configured for the command.
Require restore to succeed before starting servers with `DISPATCH_FILE_STORE_BUCKET` unset.
A restore followed by a live rollout is not enough: an upload after the pass but before the first bucketless process registers can exist only in the bucket.
A later `backfill-files` does not need the objects that a restore leaves in the bucket: it uploads each absent object from the row's bytes.

```bash
envoy-dispatch backfill-files                 # move every row still holding bytes; prints each one and a total; exit 1 if any failed
envoy-dispatch backfill-files --verify-only   # read back every moved row; exit 1 naming any that fails
envoy-dispatch backfill-files --restore       # the rollback: write every moved row's bytes back from the bucket
```

Use the server's `DATABASE_URL`, `DISPATCH_FILE_STORE_BUCKET` and bucket credentials for these commands.
Clearing a row's bytes leaves dead tuples behind:
the table shrinks on disk only after `VACUUM FULL` or `pg_repack`, while the nightly dump shrinks at once; measure the dump, or vacuum first.

To run a local server against a bucket of your own, point the SDK at an S3-compatible server with `AWS_ENDPOINT_URL_S3=http://<host>:<port>`, `AWS_REGION`, static `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, and `AWS_EC2_METADATA_DISABLED=true`.

