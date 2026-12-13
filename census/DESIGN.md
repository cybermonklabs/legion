# Superseded: this was the first design of the census, through Dispatch's API

The census is `scripts/dispatch/reading-change-census.ts` on `legion/LINUX-3830.census`, and its route is one read of Dispatch's database, as the header of that script and this branch's README ("The census's seeded run with every reader", "The census's correction patch") say.
Spec v5's R6 and Verification v4's c-census hold that a run through the API is incomplete.
The text below is kept as the record of the first design only; do not run the census from it.

---

# Census of the stored texts whose reading the correction changes: design

This is a design only. Nothing here has run against production, and no production command is in it.
It answers: which stored texts does each Dispatch reader read otherwise once the indented-code correction is in, and how many in each place a text is stored.
It runs before the merge, at the candidate head, and again after the deploy, for what the old build stored in between.

## What a reading can change in

A stored text can read otherwise only where a line opens a list item after indented code that its reader held open: an empty item, an item numbered other than a lone `1`, or an item whose marker line opens such an item (`- -`, `- 2.`).

A document's live tree is not Markdown, and the correction changes no tree.
Its rendering holds no indented code, since the renderer writes every code block fenced (`codeBlockFence`), so a reading of a rendering does not change.
The census still reads every rendering it fetches, as a control: a rendering that reads otherwise is a defect of that claim.

## The corpus

The stored texts, fetched through Dispatch's API with the pod's own Dispatch token, one request at a time, by the fetch that `scripts/dispatch/display-read-census.ts` already holds (INFRA-172's recipe, `docs/solutions/envoy/a-change-to-how-dispatch-reads-stored-markdown-censuses-every-stored-version-and-rewrites-the-hits-before-the-merge-INFRA-172.md`):

- each project's issues from one unpaged `GET /api/v1/issues?project=<KEY>`;
- every version of every document from `GET /api/v1/artifacts/{id}/versions/{n}`, never `/text`, with whether it is the latest or an approved version;
- every comment body, issue message body, ask question, option label and description, answer text, resolution reason, approval reason and architecture component prose that the census tool's groups name.

The fetch retries a network failure, a 5xx, a 408 and a 429, appends each unit as one JSONL line under `$TMPDIR`, and resumes from that file.
The corpus holds production text: it stays under `$TMPDIR`, is never committed or staged in a shared bucket, and is deleted once the result is recorded.
A LINUX pod has no Dispatch database login (the deployment's reference of reads, "Dispatch's database"), so the API is this design's route.
An INFRA agent's database snapshot is the other route: it writes the same JSONL shape, one line per text, `{group, issue, item, version, latest, approved, markdown}`, and everything after the fetch reads only that file.
Whether the pod's token reads every project's texts is untested; the first run records each refused request and its answer, and a refused project is a missing grant to report, not a project to skip.

## The readers, old and new

The census runs each reader of stored Markdown twice over every text, once at the old build and once at the candidate head, and compares the two outcomes text by text.
It reuses the readers' own harnesses and never reimplements a reader.

Before #8766, the readers are:

| Reader | Old and new outcome |
| --- | --- |
| Go's write parse (`pmdoc.ParseForWrite`, which `Parse` shares) | the tree without block ids, or the refusal's words |
| Go's display read, `ReadForDisplay` in `DisplayLatest`, `DisplayVersion` and `DisplayBody` | the display tree without block ids |
| Go's question blocks (`pmdoc.QuestionBlocks`) | the ordered ask ids and `copied_from` |
| Go's block index (`itemblocks.Split`) | the ordered tuples of type, position and text hash |
| contracts' `readAskBlocks`, as `typedBlockOpeners` reads a document | the ordered ask openers |
| the headless engine, editing and read-only | the tree without block ids |

Go's outcomes come from one test-only dump in pmdoc, built in each of the two trees, beside `TestDifferentialDump` (`differential_test.go`), which already dumps the display reads.
The engine's come from `gen/differential.ts` in each tree's install.
contracts' from a script that imports each tree's `dispatch-block-reader.ts`, as `shapes/ask-probe.ts` does.

After #8766 there is one reader, the engine, in the browser and in Go through V8, and its outcomes come from that pull request's own harness; the contracts reader is gone.
#8766 deletes `display-read-census.ts`, `differential_test.go` and `gen/differential.ts`, so a census before that merge runs from a checkout that holds them.

## The classes

Each text falls in one class, by its outcomes:

- **unchanged**: every reader's outcome is the same at both builds.
- **corrected**: some outcome changes, and at the new build Go's trees equal the engine's and Go's ask ids equal contracts'.
- **refused now**: the new Go write parse refuses a text the old one read. Before #8766 this class must be empty (R2 of the draft spec: no text the server reads at the base is refused because of the correction); `generated-indented-code-g22-g1471-round6` is the corpus's own member of it at the reference.
- **asks change**: the ordered ask ids change. Document settlement can open each new ask, so each is listed with its issue.
- **index changes**: the block-index tuples change; the row says whether only a type changed or a cut moved.
- **readers disagree**: at the new build two readers that must agree do not. This class must be empty.

A text can hold more than one of the last four marks; the counts give each.

## The result

Counts by group, by class, and for document versions by latest, approved and past; the list of item ids and versions in every class but unchanged.
The result holds ids, hashes and counts, never stored text.
It is written once to the deployment's result storage, under this issue's prefix, with a write that refuses to replace an object; its generation and SHA-256 are read back, and its location is recorded on the issue, not in this repository.

## Where it runs

The fetch is a wait on the network and runs in the pod.
The Go and contracts readers read the corpus in the pod, in runs of under three minutes each, since the corpus may not leave the pod.
The engine over every text is heavier; whether it runs in the pod in bounded batches, or in a build Job outside the pod that reads a corpus staged under a prefix with its own access and deletion, is a decision for the spec, as is what the census does with a hit.

## Its own checks

- The corpus fixtures as a seeded corpus: the census finds exactly the 7 documents the reference moves, `generated-indented-code-g22-g1471-round6` in "refused now", and nothing in the other 221.
- The shapes and asks of `shapes/` as texts of each group, with their outcomes known from `shapes/`.
- The old build run against itself: every text unchanged.
