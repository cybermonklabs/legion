# The pages of INFRA-9354: where they stand

- **The merge to use:** `409d0eb55b39a990920b7ae227c423206993b6e4`, on `legion/INFRA-9354.scratch-absence-pages-11`. Its parents are `e59dc7ec` and `3a5ce03c`.
- **Do not use `92f60707` or `119b240b`:** the type check of the tests fails on both.
- **The pull request's text:** `absence-pages.body.md` on this branch. `REPAIR`, `REPLAY` and `READS` in it each wait for a result. `PICTURE` waits for the address of `agents-unknown-joined-1440.png`.

|List|Commit|Run|What it holds|Result|
|---|---|---|---|---|
|`ap2m`|`4ef2423d4a99`|`20270102T072920Z-4ef2423d4a99-05fb`|153 unit tests, types, lint, checks|152 pass; the red type check is repaired in `409d0eb5`|
|`ap2n`|`4ef2423d4a99`|`20270102T073100Z-4ef2423d4a99-7a2d`|20 browser parts|20 pass|
|`ap2q`|`92f60707e9b0`|`20270102T080824Z-92f60707e9b0-c2e7`|21: what replays the recordings, lint, and the browser parts that count reads|none when this note was written|
|`ap2s`|`409d0eb55b39`|started again at 08:31 UTC; the first start was stopped in its setup, before any test ran|4: the type check of the tests, the composer's tests, lint, format|none when this note was written|

`409d0eb5` differs from `4ef2423d` only in the five recordings and in one line of `MentionComposer.test.tsx`.
