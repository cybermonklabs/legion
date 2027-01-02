# What this work is

Dispatch issue INFRA-8402, plan task `edits-rules`, repository `cybermonklabs/legion`.
An agent edits a document with operations (`model.EditOp`: insert, replace, delete, move, retype, delete_row, delete_column).
Today Go code in `packages/envoy/internal/dispatch/{docs,pmdoc}` computes each edit ("the Go copy").
We write the same rules in TypeScript on ProseMirror, in `packages/proof-editor/src/edit-rules/`, and a loop in Go that asks them behind a switch that is off.
**The TypeScript gives exactly the answers and refusals of the Go copy.** Where the page's editor and the Go copy differ, the Go copy wins. Every refusal keeps its words, character for character.

# Read first

- `/legion/scratch/tmp/edits-rules-notes/plan.md`, with `sed -n A,Bp plan.md | fold -s -w 700`: lines 257-536 (constraints, message shapes, rule-to-file table, signatures), then the block that your task names.
- `/legion/scratch/tmp/edits-rules-notes/edits-refusals-md.txt`: each refusal, its message, the Go line that gives it, whether the editor's side or Go gives it, and a shortest edit.
- The checkout's `AGENTS.md`, `packages/proof-editor/AGENTS.md` and `ARCHITECTURE.md` (section on the edit rules), or `packages/envoy/AGENTS.md` and `ARCHITECTURE.md` for Go.
- Skills: `skill://test-driven-development`, `skill://legion-fast-feedback`.

# How the TypeScript side works (written already, read it whole: about 1,250 lines)

- `messages.ts`: the shapes that cross to Go. Every refusal kind has its shape there.
- `run.ts`: `Run` holds the document while the changes of one edit run one after another. `run.doc` is the current document, `run.start` the first one. A rule is `Rule<C> = (run, change) => Step`; it ends with `run.step(nextDoc, deleted?)`, which compares the two documents by node identity and answers the puts. So keep the same node objects for what did not change.
  Refuse with `throw new EditRefused(refusal)` or `invalidOp(field, reason, cause?)`. Where something was not given, `throw new Lacking(need)`; never guess. `run.block(id)` finds a block. `run.freshId()` gives an id. `run.guard` and `run.read` are set by a rule as soon as it knows them, before it returns or throws, so that a refusal carries them too. `run.whole` says that the whole document was given. `run.seatsAt(pos)` is defined only for a holder of which Go gave parts.
- `settle.ts`: after the last change, writes each changed block with `writeRuns` and takes spacing and alignment from the reading back. No rule does that itself.
- `tables.ts` is an example of a finished rule. `quoted.ts` is Go's `%q`.
- `run.text` (`src/server-text.ts`) gives `readPieces`, `writeRuns`, `countsOf` and `editor`. They are the only reader and the only writer. Add no second one and no setting.

# Rules for the code

- Nothing reachable from `src/edit-rules/` imports Yjs, `@milkdown/core` or a Milkdown preset (`@milkdown/kit/utils` counts as one). Use `@milkdown/prose/*`. If a rule of the page already does what you need, call it; if it sits in a file with such an import, move its pure part to a free file that both import. Copy none.
- Build a change as a ProseMirror `Transform` where the editor does. Where a standing block can already break its content rule, copy nodes without a content check (`node.copy(...)`) and judge as Go does.
- `lib` is ES2022: no `toSpliced`, `toReversed`, `findLast`. TypeScript is strict, no `any`.
- Comments in code: none, except what `tools/uncomment` keeps (Go doc comments on exported names, tool directives such as `biome-ignore`). No prose JSDoc in TypeScript, no history, no Dispatch issue key in code or docs. A comment never restates the code or narrates the change. Names carry the meaning.
- The repository is public: generated or invented texts only.
- No function that nothing uses (knip and deadcode refuse it). No second copy of a rule.
- Spaces: Go's `unicode.IsSpace` is `/\p{White_Space}/u`, not `\s`.
- Go counts text in UTF-16 units where ProseMirror does. Runes are code points: `[...text]`.

# The pod

It is shared by about 15 roles, with about 4 GiB free and slow disks.
Run no `bun`, `go build`, `go test`, `go vet`, `biome`, `tsgo` or Bazel in the pod, also not for one test: the pod's memory guard kills them. Tests run in the serving Job: write "ready" with your checkout and the kinds to the implementer, who pushes, and read the answer with `/legion/scratch/tmp/er-tools/seen.sh <commit>`.
Tool output cuts lines at 768 bytes. No `find /`. Never touch another role's files.
If your assignment needs CI status, read the assigned head's checks once. Report running checks as running. Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep` around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.
