# Acceptance before emission at the engine switch

The questions (LINUX-3830's architect): can a build A, made from the engine switch M plus the
smallest change, accept on write both the tight form and the blank-line form of a list item that
holds a sublist ending in an empty item and then another block, with and without code before it,
while every writer of A writes exactly as M? What does A store and serve for each input, and what
does M do with text a build that writes the blank-line form stored?

Inputs: branch `legion/LINUX-3830.switch-probe` of cybermonklabs/legion, parent
`be3e4ee2ad784ec87b9102a951642f9792a5b95f` (#8766's head). The script
`packages/proof-editor/tests/zz-write-probe.sh` runs, in one checkout, one after another:

- `M`: the switch as it stands (its own micromark patch, no Go change).
- `A-keep` and `A-agree`: M with `packages/proof-editor/tests/zz-accept.patch`, which changes Go
  alone. The engine bundle, and so the server's writer, the headless writer and the live editor,
  is M's: each run's `status.txt` gives `engine.js` sha256 `8c7389b13b34036e…` for M and for A.
- `M-hunk`, `A1-keep`, `A1-agree`: the same with micromark's pull request 273 added to the
  micromark patch (the corrected reader; the writer is still M's).

The Go change (`zz-accept.patch`, run `fbe9d840`) excuses a write whose rendering reads back
otherwise only in the spread of a list or list item the writer cannot carry: an item holding a
list that ends in an empty item with another block after it, a list holding such an item, or a
list that ends in an empty item (in a quote, a blank line after that item spreads that list). It
excuses it in the three checks a write meets: a whole-document write (`ParseWritten`), an insert
(`RefuseMisreadWrite`), and the judgment of the text an edit stores (`RefuseMisreadStored`). In
mode `keep` the write stores the tree as written; in mode `agree` a whole-document write takes the
spread its rendering reads back with (`AgreeWithReadBack`, which M's list-item inserts already
apply). The run `5d8465f2` had a narrower predicate that missed the list that ends in the empty
item, so it still refused the typed block in a quote; `fbe9d840` is the result.

Texts (`zz-write-probe-texts.json`, 57 and the corpus document
`generated-indented-code-g22-g1471-round6.md`): R1's 9 placements after indented code; the same
shapes with no code (`*-nocode`); `written-with-blank*`; and for each of the 9 shapes, M's
rendering of the corrected tree (`tight-*`), the same with a blank line after the empty item
(`blank-*`, the form the A2 writer repair would write), and both without the fenced code
(`tight-nofence-*`, `blank-nofence-*`).

For each text the Go probe reports: `shape` (spread lists and items marked `[s]`), `render` and
`readsBack`; `write` (the whole-document write's refusal), and where it accepts, `writeStores`
(the tree stored in Yjs), `writeStoresText` (the rendering stored as the version text),
`writeTextReadsAs` and `writeTreeMatchesText`; `insert` (a document-level insert into a document
holding one paragraph); `storedByWriter` (the stored-text judgment of an unrelated edit, a
paragraph appended, to a document holding the text's tree whose stored text is the text itself,
as a build that wrote that text stored it); `storedByThisBuild` (the same, with this build's own
rendering as the stored text, as this build's settlement of a live document stores it).

## Results (run `fbe9d840`)

| | whole write refused | insert refused | edit after the text was stored, refused | edit after this build's rendering was stored, refused |
| --- | --- | --- | --- | --- |
| M | 23 | 23 | 23 | 0 |
| A-keep, A-agree | 0 | 0 | 0 | 0 |
| M-hunk | 30 | 30 | 30 | 0 |
| A1-keep, A1-agree | 0 | 0 | 0 | 0 |

- M refuses every blank-line form but the two in a quote (`blank-quote`, `blank-ordered-item-quote`
  and their no-fence forms, which M's own quote spacing writes and reads back), and every
  author-written form of the shape with no code (`*-nocode` but `quote-nocode`). It refuses as
  well an unrelated edit to a document whose stored text is such a form (`storedByWriter`); it
  accepts that edit where the stored text is its own tight rendering and the tree keeps the
  spread (`storedByThisBuild`, excused as a stale spread kept on an unchanged item).
- A accepts every text in every check. On every text M accepts, A stores the same tree and the
  same text as M (block ids aside). For a blank-line form, `A-keep` stores the tree with the
  spread (`list_item[s]`, or the sublist's `bullet_list[s]` in a typed block in a quote) and M's
  tight text, whose reading is the tree without the spread (`writeTreeMatchesText` false);
  `A-agree` stores the tree without the spread, equal to its text.
- With the corrected reader and no Go change (`M-hunk`), the 7 placements that read as the
  corrected tree are refused too (30 = 23 + 7); with the Go change (`A1-*`) none is refused.
- The Bun probe (`bun-M.jsonl`, `bun-A1.jsonl`): the headless writer writes every blank-line text
  in its tight form (the `tight-*` text, block ids aside), and a save and reload in the live
  editor drops the spread but in the two quote shapes, at M and at A1. The typed-block rows show
  `liveWritesAsHeadless` false because each writer mints its own block id for the callout.

Each run directory holds the archive's `out/` files (`SHA256SUMS` lists them). The runner's pod
logs name the deployment's storage and cluster; they stay beside the archives in the deployment's
storage, linked from LINUX-3830's Dispatch comment that names this commit.

- `run-5d8465f2/`: Job `l3830-accept-probe`, run `20261213T185818Z-5d8465f26f71-2945`, archive
  sha256 `4229bf815d0b7250f5468634a17aecfa7ca75df93226b777845c8c1712e3ba55`, pod log
  `080a740bf65f42f0e3e98fc0514cda765ada25d8cde0144948aa87c9e1288be3`.
- `run-fbe9d840/`: Job `l3830-accept-probe2`, run `20261213T190546Z-fbe9d8400372-60ce`, archive
  sha256 `4bc62f873ae812f2bff951d9257b6cd9cd336472fc2ff10bb1383ac2b908f078`, pod log
  `2c700331ba48800bc2c0c6d486a3a80610b2b8e8e353f337bdb784829dc537bd`.

## Two quote shapes, and the inline-content spelling check (run `da4d27b4`, and `main`)

`run-da4d27b4/` (Job `l3830-accept-probe3`, run `20261213T191734Z-da4d27b45509-8bf7`, archive sha256
`a67314d4cbb6b4dac8fc3c48f65d9acb9e7d93e152d4fa03a9147d1784b89465`, pod log
`253d38352797b66cd624c0d126e06693b84adefbb3bd4b362a78231a773fd27e`) is the same probe with two
more texts: `code-quote-opened-earlier` (`    code`, `>`, `> - -`, `>`, `>   text`, from
`shapes/shapes.json`) and `ordered-item-quote-nocode` (`1. a`, a blank line, `   > - -`, `   >`,
`   >   text`). At M, and with micromark's pull request 273 (`M-hunk`), both read back as the tree
they were read as: the whole-document write, the insert and both stored-text judgments accept
them, and the headless writer and the live editor's save and reload keep their trees. Neither holds
a spread the writers drop: in a quote the blank line after the empty item spreads nothing.

The same run, and `client-main-9e78cb99/` (script `client-main-9e78cb99.sh`, Job `l3830-client-main`,
run `20261213T192232Z-9e78cb990a2e-b0f0`, archive sha256
`7c7e3b549ca7e641036311abea746a0cb1b524c26f6575aae1969ed3accdef0a`, pod log
`2ce51b3eddde48954bd406a3699445c5a892436c8054100ba019b0e77274d5f6`), record what `dispatch
artifact` does with inline content: Dispatch's round trip (`docs.ReplacementRendering` for an
existing document, `docs.SeedRendering` for a new one) and the client's `storedUpload`
(`stored-spelling.ts`) over its answer (`roundtrip-*.jsonl`, `client-*.jsonl`). For the 29
blank-line and code-free forms of the shape: at `main` the round trip refuses all 29; at M it
refuses 23, and the client refuses the 6 quote forms as a text Dispatch stores under another
spelling; with the acceptance-only change (`A-keep`, `A1-keep`) the round trip accepts all 29 and
the client refuses all 29, since Dispatch stores the tight spelling. `dispatch doc-edit` runs no
such check (`docEditCommand` in `documents.ts` has none).
