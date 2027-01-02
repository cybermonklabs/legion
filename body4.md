- **Outcome:** Whether an issue key, a `#block` or a question's id in a comment, a question or a message is a reference or only stands in code is decided by the same code that reads the documents. So the move of Dispatch's server to the editor's code reaches the reference index of these texts too.
- **Why:** INFRA-8402 gives the server one reading of Markdown, the editor's. The reference index asked Go's parser directly where a text holds code, and which questions a stored version of a document has. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The index of a comment, a message and a question asks the process's `doctext.Codec` for the code of a text. It asks only where a bare key or `#id` in that text leads somewhere: an address is indexed in code too, so no answer about code changes it.
  - The questions of a stored version come from the codec. The memory of them holds, for each answer, which code gave it.
  - The index of a document can read its text with the codec too: which references stand in code, and which in the `answer` or `selected` value of a question's opening line. No caller gives it the codec yet. The task that moves the stored versions does (`reading-stored`).
  - A write reads its text before its transaction opens. A write without an answer stores nothing and answers 503 `DOC_SERVICE_UNAVAILABLE`.
- **Proven by:** the runs under "Verification".
- **Not proven:** the editor's code itself is not in this change. The tests put a stand-in in its place. Production runs the Go code until the move, and with it every answer stays what it was.

Three limits, each only with the editor's code:

- The questions of a version that no one asked for yet are read while the read holds its database connection, and once for each version inside a write.
- `rebuild-refs`, the command, reads with Go and marks each row as owing an index, so the server indexes it again with its own code.
- `one_source_seed.go`, which fills a test store, stays on Go.

This pull request stands on #@P3@. Read `@BASE@..@HEAD@` for its own commits.

## Contract change census

The `/api/v2` routes that rewrite a question (`PUT /asks/{id}/rewrite`, `POST /asks/{id}/rewrites`, `POST /asks/{id}/instructed-rewrites`) name `503 DOC_SERVICE_UNAVAILABLE` among their refusals. No process answers it there before the move. The readers and what they do with it stand in #@P3@.

## Verification

|What|Commit|Result|
|---|---|---|
|`TestABareReferenceStandsInCodeWhereTheCodecSaysSo`: a stand-in that finds no code makes a reference of a key in backticks, in a new and in an edited text|`@HEAD@`|@R@|
|`TestADocumentHoldsTheReferencesOutsideTheAnswersThatTheCodecFinds`: an answer that the codec finds drops the reference in it, no answer keeps both, and a codec that cannot answer gives an error and no reference|`@HEAD@`|@R@|
|The suites @SUITES@|`@HEAD@`|@R@|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.
