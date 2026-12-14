# Evidence for LINUX-3830: the indented-code reader correction

This branch holds evidence only. No pull request merges it.
`MANIFEST.sha256` lists the SHA-256 of every other file on the branch.
Where a build Job outside the pod stored its files, this page gives the run's id and its archive's SHA-256; the issue records where each archive is stored.

## Revisions

| Name | Commit | What it is |
| --- | --- | --- |
| baseline | `1df7a8a205d2fee021c983d5a5c1ba62ce06adec` | The base that `testdata/attribute-encodings.json` names. It has no capture harness. |
| initial capture | `fd2f88d038625863ba8a71a986ac6b0d04e30e33` | The merge of #6923, which added the harness and the committed capture. The harness is unchanged from here to `49c6a355`. |
| researched main | `49c6a355c8d3758573cd917e23fd7599fdb0198b` | `main` when this work started. |
| corrected reference | `e7542214d8e016adf2cc1cac7cdd6d0e3ce81f08`, the head of branch `legion/LINUX-3830.reference` | The baseline plus the correction and nothing else, in three commits: `c601b26d` adds micromark pull request 273's hunk and removes the indented-code arm from pmdoc's `interruptsOpenBlock`, the scanner's copy and contracts' copy; `bec83a58` keeps an item open after an empty item nested in it, in the same three Go and TypeScript readers; `e7542214` commits the fixtures its own `gen.ts` writes. Never merged. |
| confined reference | `380300521e7f24762564cf188773949d70c06fd7`, the head of branch `legion/LINUX-3830.reference-confined` | `c601b26d`, then `67aadcb5`, which keeps an item open after an empty item nested in it only where the empty item's list opened past indented code (a list the baseline read as a paragraph) or lies inside one, in the same three readers, then `38030052`, its own fixtures. Never merged. |
| #8766's head | `a5ff59b6a1cfb27b9401fd0f2d91444bc6087168` | The pull request that moves Go's Markdown reading onto the editor's engine running in V8. |

Upstream micromark pull request 273 is open, not merged; its head is `c5f53bb67b27ad809cadd1f871cb96f9b73dca5b`.

## The micromark patches

`patches/rebuild.sh` downloads `micromark-4.0.2.tgz` from the npm registry, checks its SHA-256 (`ddbea34c618d8b869600f2fdde7398526c40f6caf511fc6393877796459a7e66`), applies a patch to it, and diffs the result against the tarball with `git diff --full-index`; given `patches/pr273-change.diff`, pull request 273's change to the patched `lib/` and `dev/lib/initialize/document.js`, it applies that on top and diffs again.

- `patches/rebuild.baseline+273.txt`: the rebuild of the baseline's patch is byte for byte that patch, and with the change it is byte for byte the reference's patch, `patches/micromark@4.0.2.reference.patch` (SHA-256 `06402c0127043fafb72cef77b6a552e34a66643b744d4b09f00da44d3467a166`).
- `patches/rebuild.switch-a5ff59b6+273.txt`: #8766's patch, written by another tool, does not rebuild byte for byte, though its files are what it writes; with the change it gives `patches/micromark@4.0.2.switch-a5ff59b6+273.patch`.
- Each run prints the two `document.js` digests it builds. Every Job below records the files its install wrote, and each is one of these.

`bun.lock` records a patch by its path alone, so no tree's lockfile changes.

## The capture route at a base without the harness

The committed capture says: "Run this command in a git-archive copy of the base commit."
`capture/run-capture.sh` does that: it archives a revision's `packages/envoy`, `go.work` and the daemon's module files, copies in the harness (`attribute_encodings_test.go`) and `testdata/browser-attributes.json` from named revisions, runs the documented command, and writes the capture to a separate file.
Every other input (`testdata/corpus`, `testdata/corpus-display`, `testdata/fixtures.json`) is the archived revision's own unless a `fixtures.json` is named.
Each `.run.txt` beside an output records the commits, the patch, the SHA-256 of each copied input and of the output.
`capture/compare.py` compares two captures row by row.

| Output | Code | Harness | browser-attributes.json | fixtures.json |
| --- | --- | --- | --- | --- |
| `outputs/base-1df7a8a2.inputs-fd2f88d0.json` | baseline | initial capture | initial capture | baseline's |
| `outputs/base-1df7a8a2.inputs-49c6a355.json` | baseline | initial capture | researched main | baseline's |
| `outputs/ref-e7542214.json` | corrected reference | initial capture | researched main | reference's own |
| `outputs/base-1df7a8a2.reference-fixtures.json` | baseline | initial capture | researched main | `generator/reference.fixtures.json`, the reference's |
| `outputs/ref-38030052.json` | confined reference | initial capture | researched main | reference's own |
| `outputs/base-1df7a8a2+bec83a58.json` | baseline with `patches/bec83a58-go-readers.diff` (`RUN_CAPTURE_PATCH`) | initial capture | researched main | baseline's |

Two runs of each of the first two gave the same bytes.

### Results

- `outputs/compare.committed-at-fd2f88d0.vs.base-1df7a8a2.inputs-fd2f88d0.txt`: 448 of the 450 rows are the committed capture's exactly.
  The two that differ, `level-zero` and `level-negative-zero`, are the rows whose `captured_at` names a later revision (`head of INFRA-7440 after 54786d0b`).
  `order-negative-zero`, recaptured at `7481eb71`, holds the baseline's value.
  The 209 corpus files, the 9 corpus-display files and the 209 `fixtures.json` updates that the committed capture names are the baseline's own files, digest for digest.
- `outputs/compare.committed-at-49c6a355.vs.base-1df7a8a2.inputs-49c6a355.txt`: the same 448 rows, the `browser-attributes.json` row `table-colwidth` that #8501 changed included, so that row too is the baseline's reading.
- `outputs/compare.base-1df7a8a2.inputs-49c6a355.vs.ref-e7542214.txt`: the corrected reference moves 14 rows: 7 `corpus` rows and the 7 `fixtures.json` rows of the same documents.
- `outputs/compare.ref-e7542214.vs.ref-38030052.txt` and `outputs/compare.base-1df7a8a2.inputs-49c6a355.vs.ref-38030052.txt`: the confined reference gives every row as the corrected reference does, and so moves the same 14.
- `outputs/compare.base-1df7a8a2.inputs-49c6a355.vs.base-1df7a8a2.reference-fixtures.txt` and `outputs/compare.base-1df7a8a2.reference-fixtures.vs.ref-e7542214.txt`: the baseline's code decodes the 7 new updates field for field as the reference's code does; the two differ only in the 7 `corpus` rows, which the baseline parses with the old rule.

- `outputs/recapture.7b7c2aaa.level-zero.json` and `outputs/recapture.7481eb71.order-negative-zero.json` (`capture/run-recapture.sh`, each `.run.txt` beside it): each recorded recapture command, run at its own commit on the baseline reproduction, gives its rows field for field as the committed capture holds them, and changes no other row.
  "head of INFRA-7440 after 54786d0b" is `7b7c2aaa84f31e335993a16fc4e2535994cc7c28`, the commit after `54786d0b` in #6923; its own harness ran, and it writes the older single `recapture_command` field. `7481eb71e2e7a1bd40abfb4206768ac29d90e9aa` is a `main` commit with no harness, so the route copies in `fd2f88d0`'s.
  `level-zero` and `level-negative-zero` differ from the baseline's values, and `order-negative-zero` holds the baseline's value, as the committed capture says.

The 7 documents:

- `empty-items-in-a-quote-after-indented-code`
- `generated-indented-code-g21-g7991-round6`
- `generated-indented-code-g22-g1471-round6`
- `lists-after-code-after-a-list`
- `lists-after-code-after-a-quote`
- `lists-opening-in-a-container-after-code`
- `tab-indented-list-markers`

`rows.tsv` maps each of the 14 rows to its document, the SHA-256 of its corpus input, of its baseline browser update and of its corrected browser update (the same at the reference and at `main`), the commit its corrected value is recorded at, its identity in LINUX-3461's checks (the corpus input path and the fixture name, which `c-engine-parity` keys its rows by), and its row in #8766's capture at `a5ff59b6`, where all 14 stay baseline rows.

## The corrected engine's fixtures

Build Jobs ran `bun install --frozen-lockfile` and `gen/gen.ts` in each tree; `generator/` keeps their files.

- Run `20261213T095424Z-c601b26d1e08-c7a8` (archive SHA-256 `9c09c97d42cf6a6b88f0cfd5b0777e029eff577bb5362f8198fdd3361d35c40a`; `generator/ref-c601b26d.job-SHA256SUMS`): at the baseline, `gen.ts --check` finds its committed fixtures up to date (209 documents, 43 splice cases); with the reference's patch it finds them stale and writes `generator/reference.fixtures.json`, in which exactly the 7 documents' rows change (`pm_json`, `yjs_update_v1_b64`, `rendered_by_milkdown`, `reading`); `splices.json` and `typed-fence-lines.json` do not.
- Run `20261213T103407Z-e7542214d8e0-b7a6` (archive SHA-256 `e2e519f3452437d0bb409d4ec049afcc71b2b1f3f2b0598dcce94177efa78828`; `generator/ref-e7542214.*`): at the reference's head, `gen.ts --check` finds the committed fixtures up to date, so they are its own; `generator/reference.fixtures.json` is byte for byte that commit's `testdata/fixtures.json`. contracts' `dispatch-block-ref.test.ts` passes there (148 tests).
- Run `20261213T100202Z-49c6a355c8d3-ec80` (archive SHA-256 `b5803aedcfe2fff206dde11ee6aaeef455fea0385cf6c957e008e71379e5b856`; `generator/main-49c6a355/`): at `main` with the reference's patch, the same 7 of 228 rows change, and none of the 19 corpus files `main` has beyond the baseline. Each of the 7 new updates is byte for byte the reference's. `gen.ts` answered `main`'s 5488 engine questions again and left `engine-answers.json` unchanged.

## Go's parse against the corrected engine

`parity/run-parity.sh` runs `TestParseMatchesMilkdownForFixtures`, `TestRenderParseRoundTrip` and `TestQuestionBlocksReadTheAskBlocksPmdocReads` in a git-archive copy of a revision, and records the commit, its tree, the `fixtures.json` digest and the command beside the output:

- `parity/1df7a8a2.own-fixtures.txt`: the baseline with its own fixtures passes.
- `parity/1df7a8a2.reference-fixtures.txt`: the baseline with the reference's fixtures fails all 7 documents (`Parse() differs from Milkdown`). The old rule fails the corrected engine's readings.
- `parity/c601b26d.reference-fixtures.txt`: with only the indented-code arm removed, 6 of the 7 pass, and `generated-indented-code-g22-g1471-round6` fails: Go refuses it (`outside Proof schema: an empty list item followed by a blank line inside another list item, where goldmark ends the outer item and the browser editor does not`, `list_spacing.go`, `emptyItemEndsOuterItem`), where the baseline reads it.
- `parity/e7542214.own-fixtures.txt` and `parity/38030052.own-fixtures.txt`: each reference's head with its own fixtures passes every document.
- `parity/main-corrected.corrected-fixtures.txt`: `main` with the confined reference's Go changes (`harness/run/main-correction.diff`) and its corrected fixtures passes every one of the 228 documents, and `TestBrowserListSpacingRefusesWhatItCannotRead`, `TestParseForWriteRefusesADocumentItsRenderingReadsBackOtherwise` and `TestParseWrittenAsReplacementMakesNoRefusalALiveDocumentRelaxes` pass; only `TestParseOpensAnItemAfterIndentedCodeWhereTheContainerOpenedEarlier` fails, on its 4 rows of the old rule.
- `pmdoc-tests/main+38030052-go.failures.txt` (run `20261213T110231Z-49c6a355c8d3-509a`, archive SHA-256 `ff1fac521d76955307e0b3ef30d97a3a0f4534ef067b756d4c8db9e122772a51`): `main`'s whole pmdoc package with the confined reference's Go change (`pmdoc-tests/main+38030052-go.diff`, line for line `harness/run/main-correction.diff` but for its `index` lines, which abbreviate the same blob ids), the corrected fixtures and the recapture. Three tests fail: the old rule's 4 rows of `TestParseOpensAnItemAfterIndentedCodeWhereTheContainerOpenedEarlier`, `TestRendererVersionGoldenHoldsTheCorpus`, whose golden the parser change moves, and the 7 rows of `TestUpdateFromEmptyEqualsAuthoredByBrowser` whose questions `main`'s `engine-answers.json` does not answer yet. Every other test of the package passes. The same run found the confined reference's own fixtures up to date (`generator/ref-38030052.gen-check.log`) and contracts' `dispatch-block-ref.test.ts` passing there (`generator/ref-38030052.contracts-block-ref-test.log`).
- `pmdoc-tests/main+e7542214-go.failures.txt` (run `20261213T105501Z-49c6a355c8d3-06c1`, archive SHA-256 `9d3d36c28b2c11be24b12a1acc2efab7fdc62cd54a4bc473c621273cde8523c2`): `main`'s whole pmdoc package with the corrected reference's general change instead, skipping `TestParseForWriteRefusesADocumentItsRenderingReadsBackOtherwise`, whose failure there dereferences a nil error. Besides the old rule's 4 rows, `TestRendererVersionGoldenHoldsTheCorpus` and the 7 `TestUpdateFromEmptyEqualsAuthoredByBrowser` rows that need new engine answers, the general change fails all 14 cases of `TestBrowserListSpacingRefusesWhatItCannotRead` and 2 of `TestParseWrittenAsReplacementMakesNoRefusalALiveDocumentRelaxes`: it lifts refusals the baseline gives where no indented code stands.

## Why the reference keeps an item open after an empty item nested in it

Goldmark marks an empty list item followed by a blank line in one flag of the whole parse (`emptyListItemWithBlankLines`, goldmark v1.8.6 `parser/list.go`), so a list nested in an item sets it and the outer list closes at the next line too.
pmdoc refuses the result where the browser editor's parser keeps that line in the outer item (`emptyItemEndsOuterItem`).
`shapes/shapes.json` holds that shape, an item whose marker line opens an empty item, then a blank line, then text at the outer item's content column, in 13 placements (at the top, in a quote opened on that line or a line before, in a bullet item, an ordered item, an ordered item's quote, a footnote definition, a typed block, a typed block in a quote, after fenced code, with and without indented code before it), the same shape after indented code with no blank line, and the whole of `generated-indented-code-g22-g1471-round6`.
`shapes/zz_shapes_probe_test.go` prints Go's `Parse` of each, run by `shapes/run-probe.sh` in a git-archive copy of a revision (`shapes/go.<revision>.parse.txt`, each opening with its inputs and command), and `shapes/engine-shapes-probe.ts` the headless engine's, in one outline form:

- `shapes/go.1df7a8a2.parse.txt` and `shapes/go.49c6a355.parse.txt`: the baseline's and `main`'s Go refuse the shape wherever indented code does not hold the old rule (no code, fenced code, a quote opened a line before), and read `-` as a paragraph after indented code.
- `shapes/runs/engine-parse.1df7a8a205d2fee021c983d5a5c1ba62ce06adec.txt` (run `20261213T100743Z-c601b26d1e08-ec32`, archive SHA-256 `2e8253952ad6345960fa4a29898245c4e303706ea289fdfba66bfd19a0918085`): the baseline's engine reads every shape without indented code as an item holding an empty item and the text.
  So the baseline already has this disagreement: Go refuses what the engine reads.
- `shapes/go.c601b26d.parse.txt`: with only the indented-code arm removed, Go refuses the shape in every placement and the document; it reads the shape with no blank line.
- `shapes/go.38030052.parse.txt`: the confined reference's Go reads the 9 placements after indented code, the shape with no blank line and the document byte for byte as the corrected engine does, and refuses the 4 shapes where no indented code stands, byte for byte as the baseline's Go does.
- `shapes/go.e7542214.parse.txt`: the corrected reference's Go reads every shape byte for byte as the corrected engine does (`shapes/runs/engine-parse.c601b26d1e08922bd904d8163aa4c53bba0059b9.txt`; the engine depends on the micromark patch alone, which `c601b26d` and `e7542214` share).
- `shapes/go.1df7a8a2+bec83a58.parse.txt` and `outputs/compare.base-1df7a8a2.inputs-49c6a355.vs.base-1df7a8a2+bec83a58.txt`: with `bec83a58`'s Go change applied to the baseline and no correction, every shape reads byte for byte as the baseline's engine reads it, and no row of the attribute-encoding capture changes.
- At #8766's head (run `20261213T101439Z-a5ff59b6a1cf-0928`, archive SHA-256 `6ec39cef2ccff9677e11f8a411efbd3ca1cb8df5d439c95470cf178d5ea8cd53`; `shapes/runs/switch/`), built with the pinned clang of `.github/actions/install-llvm` and its own engine bundle, Go's `Parse` through V8 reads every shape and the document byte for byte as the headless engine does, with #8766's patch (as the baseline's engine) and with pull request 273's change added (as the corrected engine).
  A first attempt, run `20261213T100807Z-a5ff59b6a1cf-7db1`, built v8go with the image's gcc, which refuses `-stdlib=libc++`, and read nothing.

## Ask blocks after indented code

`shapes/asks.json` holds ask blocks opened by an item numbered `2.` after indented code, with and without a blank line, in a quote and in an item's quote, and controls: after a paragraph, after fenced code, numbered `1.`, and a bullet. Two more hold an ask four columns in, in an outer item after an empty item nested in it and a blank line: after indented code (`j`) and with no code (`k`).
`TestZZAskProbe` prints Go's `QuestionBlocks` (`shapes/go.<revision>.asks.txt`) and `shapes/ask-probe.ts` contracts' `readAskBlocks` as `typedBlockOpeners` reads a document (`shapes/ts.<revision>.asks.txt`):

- At the baseline, both find no ask in the four indented-code cases, and the controls' asks after fenced code, numbered `1.` and as a bullet.
- At `c601b26d` and at both references' heads, both find the ask in each of the four cases; the controls are unchanged, and after a paragraph `2.` still opens nothing.
- `j`: the baseline finds it (it reads the nested `-` as a paragraph), `c601b26d` loses it (the outer list closes, and the ask's line becomes indented code), and both references find it.
- `k`: the baseline, `main` and the confined reference find none; the corrected reference's general change finds it.
- At each revision the two readers agree on every case.

## The corrected-reference recapture

The committed harness recaptures only `in-memory-ygo` rows.
`harness/attribute_encodings_test.go` (its change from `main`'s in `harness/attribute_encodings_test.go.diff`) adds one class, `corrected-reference`: `PMDOC_CAPTURE_CLASS=corrected-reference` with `PMDOC_CAPTURE_ROWS` naming rows `source:name` recaptures those rows of any source but `in-memory-ygo` at the revision `PMDOC_CAPTURE_BASE` names, records `captured_at`, `reason`, `class` and the row's new `input_sha256`, and appends its own command to `recapture_commands`.
The comparison then requires such a row to carry the class, a `captured_at`, and a command of that class naming it; an ordinary recapture is unchanged.

- `harness/run/attribute-encodings.corrected-recapture.json`: the 14 rows recaptured at the confined reference's head `38030052`, in a copy of it with its own fixtures and `main`'s committed capture.
  Every other row is byte for byte `main`'s committed capture, and one command is added. The reason is provisional: the approved spec's block replaces it.
- `harness/run/compare.main-corrected.txt`: at `main` with the confined reference's Go changes, the corrected engine's fixtures and that capture, `TestEveryAttributeEncodingIsTheBases` passes.
- `harness/run/compare.main-old-rule.txt`: at `main` with the old rule, it fails the 7 corpus rows.
- `harness/run/control.no-corrected-command.txt` and `harness/run/control.class-removed.txt`: without the class's command, or without the rows' class, it fails the 14 rows (`no recapture command names this row`).

## The engine answers

`answers/confined/` is one build Job (run `20261213T111032Z-49c6a355c8d3-bf49`, archive SHA-256 `1cef1ddfb4d1431de390ef892c6dd712129a9191ac7a3ce0222afc90159aaa93`) that applied the confined reference's whole correction to `main` (`answers/confined/correction.diff`: the micromark patch, both Go readers and contracts' reader), put in this branch's harness and the recapture at `38030052`, installed, and ran `bash gen/engine-answers.sh` with no `--run`:

- `engine-answers.log`: the outputs stopped changing after round 3, and the script ended with "the tests failed against the final fixtures".
- `go-test-3.failures.txt`: in the final round two tests fail, and nothing else: the old rule's 4 rows of `TestParseOpensAnItemAfterIndentedCodeWhereTheContainerOpenedEarlier`, and `TestRendererVersionGoldenHoldsTheCorpus`, whose golden the parser change moves. `TestUpdateFromEmptyEqualsAuthoredByBrowser`, `TestEveryAttributeEncodingIsTheBases` and `TestParseMatchesMilkdownForFixtures` pass.
- `engine-answers.delta.json`: against `main`'s `engine-answers.json`, 7 `decode` answers are replaced by 7 new ones, one for each corrected tree's Go-authored update; no other answer changes, and the delta is the arm-only run's, answer for answer. The final `fixtures.json` is byte for byte `generator/main-49c6a355/corrected-fixtures.json`.


`answers/arm-only/` is one build Job (run `20261213T101508Z-49c6a355c8d3-c48a`, archive SHA-256 `886bdad11f9d520a98fc37c007cc9cc629664e42f11dbac2eed1dac819d4932b`) that applied `c601b26d`'s change, the indented-code arm alone, to `main`, put in this branch's harness and a recapture at `c601b26d`, and ran `bash gen/engine-answers.sh` with no `--run`:

- the outputs stopped changing after round 3, and the script ended with "the tests failed against the final fixtures";
- `engine-answers.delta.json`: against `main`'s `engine-answers.json`, 7 `decode` answers are replaced by 7 new ones, one for each corrected tree's Go-authored update; no other answer changes;
- `go-test-3.failures.txt`: besides `TestParseOpensAnItemAfterIndentedCodeWhereTheContainerOpenedEarlier`'s 4 rows of the old rule, every failure is a test over the whole corpus whose only failure message is Go's refusal at `emptyItemEndsOuterItem`.

## Bun's shared cache, 09:50:12Z

My first probe of the hunk installed micromark 4.0.2 into a scratch directory of this pod with Bun's default hardlink backend at 09:50:12.643Z, which created the pod's cache entry for that package.
Copying the corrected `lib/` and `dev/lib/initialize/document.js` over that scratch tree at 09:50:12.788Z wrote through the hardlinks into the cache entry, so a later `bun install` in this pod would have installed the corrected file as micromark 4.0.2.
At 10:03Z the entry and the scratch tree were deleted; a fresh install with `--backend=copyfile` gave files byte for byte the npm tarball's (`lib/` SHA-256 `a27b0a34fe26d7000ed4e5dfbde302a3dd01eb01d20aaa74c2033694b7b9cac8`, `dev/lib/` `a21a34ddda07cd33f5c0333fadfca0b5da8b41e07e07d208a21fa37b6e337718`).
No file on this branch came from a Bun run in this pod after 09:50:12Z: every Bun run here ran in a build Job with its own cache, and each Job's `*micromark*.txt` shows its trees installing the build its patch makes (`patches/rebuild.*.txt`). So nothing was run again.

## One snapshot under the Dispatch database read command

`census/snapshot-probe.sh` runs psql the way the deployment's read command for Dispatch's database runs it (`--single-transaction -c 'SET TRANSACTION READ ONLY' -f -`), on a scratch database of the pod's PostgreSQL 18.7, while a second session commits a row between the reader's statements.
`census/snapshot-probe.out.txt` is its output:

- The documented command runs at `read committed`: its second statement sees the row that its first did not.
- One statement sees one snapshot: a statement that reads the table after the commit still does not see the row.
- A cursor declared before the commit and fetched after it does not see the row.
- With `-c 'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY'`, or the startup option `default_transaction_isolation`, the second statement does not see the row, and an insert is refused as in a read-only transaction.
- `statement_timeout` applies to each statement: under a 1.5 s timeout, two statements of 1 s each pass in one 2 s transaction, and one statement of 2 s is cancelled.

## Client stand-ins (c-clients)

`clients/standins.sh <repo> <package>@<version>...` groups published client builds by the code that reads asks, carries text and marks, and encodes edits: each build's tag commit, the SHA-256 of its published `dist/dispatch.js`, the tree ids at that commit of `packages/contracts/src`, `packages/envoy-client/src` and `packages/pi-envoy/extensions` (AskGate's sources), and, with `STANDINS_MODULES=<dir>`, the SHA-256 of each contracts and envoy-client module inside the bundle.
`clients/sample/` is its run on `pi-envoy@22.0.0` and `claude-envoy@7.0.0`, both tagged at `main` `49c6a355`: their bundles differ (each host bundles with its own build, which keeps other unused exports), while every ask-reading module (`dispatch-block-reader.ts`, `dispatch-block-ref.ts`, `askgate-new-asks.ts`, `typed-block-opener.ts`, `text-asks.ts`, `decision-blocks.ts`) has one hash in both.
The builds to group come from the deployment's inventory (`daemon-release-gate.sh --clients`, `legacy-subjects-gate.sh`), which an INFRA agent reads.

`clients/standins-all.py <out-dir>` does the same for every version of `@sjawhar/pi-envoy` and `@sjawhar/claude-envoy` on the npm registry, from the published tarballs alone. It hashes each module of `contracts/src`, `envoy-client/src` and pi-envoy's `extensions/` in `dist/dispatch.js` and in pi-envoy's `dist/envoy.js`, which bundles AskGate; Bun writes some modules in two parts, and each part is hashed in order (`clients/sample/` kept only the last part of such a module, which no ask-reading module is). Each build gets three keys: `asks` (the six ask-reading modules, "absent" for one a build does not hold), `askgate` (AskGate's modules and `askgate-new-asks.ts`) and `sources` (every contracts and envoy-client module of the `dispatch` command).
`clients/all/` is its run in a build Job at 15:43Z on 2026-12-13: 1,219 builds (645 pi-envoy, 574 claude-envoy), none failed, in 18 `asks` groups, 38 `askgate` groups and 534 `sources` groups (`builds.tsv`, `groups.tsv`, `SHA256SUMS`).
`clients/intervals.py` prints each group as the version interval of each package (`asks-intervals.tsv`, `askgate-intervals.tsv`); it exits 1 where a group recurs after another, and it exits 0 for both: every group is one interval of each package's builds in publish order.
Every `asks` group published since 2026-11-02 holds builds of both packages, so one build of an interval can stand in for the rest of it; the per-build module tables are in the Job's archive, named in the Dispatch comment that names this commit.

## The census's seeded run with every reader

`census/seeded-bff7cf02/` is the run of `reading-change-census.ts --seeded` at `legion/LINUX-3830.census` `bff7cf02` in a build Job, with the Go readers, the browser engine and contracts' ask reader in both trees, and the correction patch made from `1df7a8a2..38030052` (SHA-256 `d163798d…`, in `status.txt`).
Each tree installed its own micromark (`micromark.txt`): the base tree the baseline's build (`c9c750de…`, one `codeIndented`), the corrected tree the corrected build (`4b0eff59…`, three).
`seeded.json` gives the seed file's counts in every class, the two live bounds and one unknown (rooms' unstored updates), complete, and each reader's changed texts: Go display 16, parse 16, write 4, the engine 16 editing and 16 read-only, contracts' ask reader 2.
The one-reader control (`control.json`, no patch) reads nothing otherwise and fails on 46 counts (`control.err`).
The Job's storage identity is in the Dispatch comment that names this commit.

## The census's correction patch

`census/correction.patch` is the patch the census applies to a tree of the base to make its corrected tree, SHA-256 `8d8bdfe08a128f0a1a64ea101a10a393d5319cee826374e8229c09990198dd4d`.
It is the change of the four reader files from the capture baseline to the confined reference, written with full object ids so that every clone writes the same bytes:

    git diff --full-index --no-color --no-ext-diff --no-renames \
      1df7a8a205d2fee021c983d5a5c1ba62ce06adec 380300521e7f24762564cf188773949d70c06fd7 -- \
      patches/micromark@4.0.2.patch \
      packages/envoy/internal/dispatch/pmdoc/empty_item_guard.go \
      packages/envoy/internal/dispatch/pmdoc/question_blocks.go \
      packages/contracts/src/dispatch-block-reader.ts

A plain `git diff` writes each `index` line with object ids abbreviated to a length that depends on how many objects the clone holds, so its bytes differ between clones: `census/seeded-bff7cf02/correction.patch` (SHA-256 `d163798d…`), which that run made in the build Job's shallow clone, differs from this file only in those three `index` lines.
Both apply to `main` `49c6a355` and give the same four files: `dispatch-block-reader.ts` `ba5b1fc6…`, `empty_item_guard.go` `d575e04c…`, `question_blocks.go` `7a5931dc…`, `patches/micromark@4.0.2.patch` `06402c01…`.

`census/seeded-8d328ad1/` is the same seeded run at `legion/LINUX-3830.census` `8d328ad1`, the commit for the production run, which adds tabs' unsent edits to the unknown exposure. Its Job made the correction patch with the `--full-index` command in its own shallow clone and got `8d8bdfe0…` (`status.txt`), the bytes of `census/correction.patch`. The counts, bounds and per-reader changes are those of `seeded-bff7cf02`, the unknown exposure lists rooms' unstored updates and tabs' unsent edits, all 53 unit tests and `tsc` pass, and the one-reader control fails on 46 counts.

## The correction at `main` `11a11906`

`main` moved 26 commits past `49c6a355`, among them #8655 (LINUX-3425, `8d26bf9c`), which changes both Markdown writers, adds 8 corpus files and lets a recapture name a row of any source.
None of the four reader files changed, so `census/correction.patch` applies as it is.

`head-11a11906/job/` is one build Job at `11a11906` that applied `census/correction.patch` (`correction.sha256`): `gen.ts --check` passes before the patch (236 documents, 10170 answers); with it, the generator changes the same 7 of 236 fixtures and none of the 8 new files (`corrected-fixtures.json`), leaves `engine-answers.json` unchanged (`corrected-status.txt`), and `TestParseMatchesMilkdownForFixtures` passes, while `TestEveryAttributeEncodingIsTheBases` fails on exactly the 14 rows (`corrected-go.failures.txt`). The 7 new browser updates are byte for byte the corrected values' (`input_sha256` of `harness/run/attribute-encodings.corrected-recapture.json`).

Each changed row at a commit, against the corrected value recorded at the confined reference `38030052` (`compare.<commit>.txt`, rows in `rows.<commit>.json`), in an export of the commit with `census/correction.patch`'s Go and contracts files applied (`git apply --include='packages/envoy/*'`):

- `11a11906`, with `corrected-fixtures.json` and `main`'s own recapture of the 14 rows by name (`PMDOC_CAPTURE_ROWS`, reason `comparison-only`, into a copy of the capture): 10 rows are equal; the corpus and the `fixtures.json` rows of `generated-indented-code-g22-g1471-round6` and `lists-opening-in-a-container-after-code` differ in `markdown` alone.
- `8d26bf9c` (#8655), the same recapture of those 2 corpus rows: both differ in `markdown` alone.
- `497e31d8`, the parent of #8655, whose harness recaptures only in-memory rows, by a full capture (`PMDOC_CAPTURE_ENCODINGS` with no rows): all 7 corpus rows are equal.

So the only change of a corrected row past the corrected value is the Markdown that Go writes for 2 trees, and #8655 makes it: the corrected trees (`full_json`, `token`, `token_block_spans`) are unchanged. For those 4 rows, c-evidence (5) needs LINUX-3425's requirement named.

## The product's corrected capture rows

The product branch `legion/LINUX-3830` records the corrected rows in `testdata/attribute-encodings.json` with `main`'s own recapture and one class field (commit `b47d8ee7`), as decided in [the plan decision on the two points](dispatch://LINUX-3830/comment/fcb603a0-7dc1-4f95-90e8-9d2f08591c69).
`product-recapture/run-recapture.sh <repo> <out-dir>` reproduces both steps, each in a git-archive copy of its commit with the product's harness (`harness.b47d8ee7.attribute_encodings_test.go`) copied in:

- Step A records the 14 rows at the confined reference `380300521e7f` with `PMDOC_CAPTURE_CLASS=corrected-reference`, starting from `main` `9e78cb99`'s committed capture: `step-a.38030052.json`.
  Each of the 14 rows equals, input digest and fields, the row the evidence's own route recorded (`harness/run/attribute-encodings.corrected-recapture.json`); every other row is `main`'s.
- Step B recaptures 4 of them at `ed41df93275b`, the product's first commit, whose diff from its `main` parent is the correction alone: the corpus and `fixtures.json` rows of `generated-indented-code-g22-g1471-round6` and `lists-opening-in-a-container-after-code`, as an ordinary recapture whose reason names LINUX-3425's requirement on the Markdown writers and links that decision: `step-b.ed41df93.json`, the bytes the product commits.

`product-recapture/compare.txt` holds, for each of the 14 rows of the committed capture, its class, its recorded commit, and the fields that differ from step A: none for the 10 class rows, and `markdown` alone for the 4 rows of step B.
Those 4 rows keep their step-A values in `step-a.38030052.json`. The requirement that makes their `markdown` differ is LINUX-3425's on the Markdown writers, the change is #8655, and the evidence is the bisect above: equal at `497e31d8`, `markdown` different at `8d26bf9c`.
Two runs of the script gave the same bytes.

At that recorded pre-switch product head, `TestEveryAttributeEncodingIsTheBases` passes on that capture, and fails on three controls: a class row whose class is removed, the class's recapture command removed, and a class row whose `captured_at` is removed.

## The census at the post-switch reader pair

`census-9828ae9e-bd820770/` preserves the failing seeded run `20261214T043000Z-9828ae9e0bda-ab70`.
Its launch and corrected reader are `9828ae9e0bdac3e41ee31aaa328295352b876ea6`; its base reader is `bd820770ac4475b2a67483b2efa509722a8e97ec`.
It exited 1: the launch checkout seeded historical block indexes and live trees through its corrected readers.
The unchanged expectations then found no removed/reworded reply instead of one, no actual live document instead of one, and one bounded live document instead of two.
Its complete-source flag is not a seeded pass.

`census-fix-8443166b/` records the repair run `20261214T050753Z-9828ae9e0bda-73f3`, at launch `9828ae9e` plus the input overlay whose SHA-256 is `b831f027216822f219fcd50032ad2e965b63f5687a03cb8772b2ab8970779206`.
It compares the same base/corrected reader pair and exits 0 with every frozen seed expectation unchanged: reply 1, actual live document 1, live bound 2, and complete source coverage.
The selected base now supplies the seed's derived state; an absent named reply target fails rather than becoming an empty reference.
The manifest retains expected and actual counts, unknown exposure, archive identities and the related unchecked-lookup failing control.
All seven after-blobs of that run's generated patch equal the seven blobs committed and pushed at source `8443166bacb002abb3f6103cb5410c693c9e14f0`.
That includes the census harness's module claim and generated lint boundaries.
The same run passes API generation, script typecheck, the module inventory's repository subtest and bounded Gazelle; Gazelle writes no further BUILD change.

The verified recipe uses source `8443166b` with base reader `bd820770` and corrected reader `9828ae9e`, not an unobserved reader pair.
It is an isolated seeded proof, not a production census, an exact-new-head CI pass or a rollout approval.
The storage links stay on the issue.

## Actual browser attachments at the candidate

`browser-9828ae9e/comparison.json` pins the two downloaded browser artifacts and each compared file.
For the five deep-document failures, the unedited Markdown, edited Markdown and both JSON read-backs are byte-identical between the retained predecessor-associated attempt and the candidate: twenty concrete file pairs.
No browser scenario is rerun for this comparison, and no suite pass follows from it.
The record keeps the earlier browser attempt's executed-merge uncertainty separate from its workflow head.
