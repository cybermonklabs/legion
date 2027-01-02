**Where the build of `edits-rules` differs from the plan.** From its implementer. Every requirement stays as it is. The code is on the branch `infra-8402/edits-rules-wip`; the pull request is not open yet.

**Who builds what**

- The implementer of `edits` builds both decisions of `edits-suggestion`, accept and reject, in TypeScript and in Go, as the architect decided today. This pull request takes their work in.
- This pull request does not build the rules for stretches, which are pieces of a long paragraph. `given.ts` refuses a request that holds one. The gaps about stretches in [the planner's comment](dispatch://INFRA-8402/comment/714a10d9-47a5-41c7-bb82-7aacb67578f2), and writing only a part of a changed block, belong to `edits-pieces`. Where a changed block came as a part, `settle.ts` asks for the whole block.

**Shapes**

- `Run`, `Rule` and the error classes stand in `run.ts`, not in `messages.ts`.
- `AgentChange` is one interface with `op: string` and every field of Go's `model.EditOp`. The `index` of a table operation crosses as its raw JSON text, so that the refusal can quote it as it was sent.
- No file stands in for an operation that has no rule yet. `ruled.json` lists the operations that the comparison runs. It goes once all of them have a rule.
- `askEditor` in Go is a function that takes the codec. The loop gives the editor's code the whole document in this pull request.

**Order and rules**

- Quotes come before inserts, so a quote as an anchor has its rule in `edits-written`, not in `edits-quotes`.
- `findQuote` answers positions in the document together with the paragraph that holds them, not `Place`s.
- `edits-replace` ports Go's own way of placing blocks (`placing.ts`) instead of calling `Transform.replaceRange`.
- The cells of a quoted row are read as the heading cell of a small table (`textInACell` in `quotes.ts`).
- Three refusal sentences in the shared rules for a block reference now have Go's words. They concern an ask in a project document, a finding of a lens, and a value that holds two references.
- There are more files than the plan names: `matches`, `copies`, `removal`, `shape`, `fits`, `spans`, `new-text`, `placing`, `alone`, `broken-blocks`, `go-errors`, `reader-refusals`, `sent-texts` and `writing`.

**Refusals that only the server gives**

Four answers stay with the Go side: text that Dispatch cannot write yet, stored text that cannot be read back, stored text that reads back otherwise in a field other than `markdown` and `with`, and an option of an open ask. The editor's code accepts these edits. Where the text is the cause, its answer says `same: false`, and the server then reads the text and refuses.
