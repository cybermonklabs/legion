- **Outcome:** An excerpt that Dispatch stores beside a reference is cut by the same code that reads the documents. A write for which that code gives no answer stores nothing and says so, so no stored excerpt depends on which code happened to be free.
- **Why:** INFRA-8402 gives the server one reading of Markdown, the editor's. The index of a comment, a message and a question asked Go's parser directly where a link or a piece of code stands at the cut. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The index of a comment, a message and a question cuts the excerpts of its blocks with the process's codec. The write asks before its transaction opens, and the index of a text that is owed asks before it takes its lock.
  - A write without an answer stores nothing and answers 503 `DOC_SERVICE_UNAVAILABLE`, which its routes name already.
  - The index of a document takes the codec too where its caller gives one. Until then it cuts as today.
  - With the Go code, which every process runs until the move, each excerpt is stored as today.
- **Proven by:** the runs under "Verification".
- **Not proven:** the editor's code itself is not in this change. A stand-in takes its place in the tests.

One limit, only with the editor's code: a request for an approval still asks inside its transaction.

This pull request stands on #@P6@. Read `@BASE@..@HEAD@` for its own commits.

## Verification

|What|Commit|Result|
|---|---|---|
|`refs_test`, with the tests of the stored excerpts|`@HEAD@`|@R@|
|The suites @SUITES@|`@HEAD@`|@R@|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.
