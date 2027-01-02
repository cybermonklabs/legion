# The pages of INFRA-9354: where they stand

- **The merge to use:** `caf45d3f3b00a3d12f62051c422b10961c641e23`, on `legion/INFRA-9354.scratch-absence-pages-12`. Its parents are `409d0eb55b39` (the pages) and `f72898217c2a` (the server's head).
- **The pull request's text:** `absence-pages.body.md` on this branch. It is complete, apart from `PICTURE`: the address of `agents-unknown-joined-1440.png`.

|List|Commit|Run|What it holds|Result|
|---|---|---|---|---|
|`ap2m`|`4ef2423d4a99`|`20270102T072920Z-4ef2423d4a99-05fb`|153 unit tests, types, lint, checks|152 pass; the red type check is repaired in `409d0eb5`|
|`ap2n`|`4ef2423d4a99`|`20270102T073100Z-4ef2423d4a99-7a2d`|20 browser parts|20 pass|
|`ap2q`|`92f60707e9b0`|`20270102T080824Z-92f60707e9b0-c2e7`|21: what replays the recordings, lint, format, and the browser parts that count reads|21 pass|
|`pgsfix1` (the labels of `ap2s`)|`409d0eb55b39`|`20270102T091018Z-409d0eb55b39-c553`|4: the type check of the tests, the composer's tests, lint, format|4 pass|
|`pgsweb12` (`ap2m`, `ap2s` and `e2e_full_shard_3001`)|`caf45d3f3b00`|`20270102T092652Z-caf45d3f3b00-5bc3`|155|155 pass|
|the picture (`shot.sh`)|`caf45d3f3b00`|`20270102T093513Z-caf45d3f3b00-80a6`|the Agents page at 1440 and 390 wide|pass; both pictures are the same bytes as the two on this branch|
