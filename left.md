# The pages of INFRA-9354: where they stand

- **The merge to use:** `92f60707e9b0d8dcbfcc80646d856ebc6cadfc21`, on `legion/INFRA-9354.scratch-absence-pages-10`. Its parents are `e59dc7ec` and `3a5ce03c`.
- **The pull request's text:** `absence-pages.body.md` on this branch. `UNIT`, `BROWSER`, `REPLAY` and `READS` in it each wait for a result. `PICTURE` waits for the address of `agents-unknown-joined-1440.png`.

Three runs had no result when this note was written:

|List|Commit|Run|What it holds|
|---|---|---|---|
|`ap2m`|`4ef2423d4a99`|`20270102T072920Z-4ef2423d4a99-05fb`|153 unit tests, types, lint, checks|
|`ap2n`|`4ef2423d4a99`|`20270102T073100Z-4ef2423d4a99-7a2d`|20 browser parts|
|`ap2q`|`92f60707e9b0`|started at 07:49 UTC|21: what replays the recordings, lint, and the browser parts that count reads|

`4ef2423d4a99` has the same files as the merge, apart from the five recordings.
