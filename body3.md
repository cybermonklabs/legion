- **Outcome:** A comment, a question or a message is divided into blocks, and checked before it is stored, by the same code that reads the documents. So the move of Dispatch's server to the editor's code reaches these texts too.
- **Why:** INFRA-8402 gives the server one reading of Markdown, the editor's. The division of a comment into blocks and the check "a comment holds no question block" called the parser in Go directly. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - `itemblocks.Split` and `itemblocks.Check` ask the process's `doctext.Codec`, through `doctext.Texts`. That keeps its answers, so a write reads its text before its transaction opens and gets the same answer inside it from memory. The API and the documents share this one memory, so a question that the API read is known to the ledger of the documents too.
  - A write whose text nothing can read in time stores nothing. It answers 503 `DOC_SERVICE_UNAVAILABLE`, so the client can send it again.
  - A new or edited comment with a table directly under a paragraph gets two blocks, the paragraph and the table, where it got one. This is how the editor divides it.
  - A comment that starts with a byte order mark is read as every reader is shown it, without the mark. `<mark># Heading` is a heading, not a paragraph, and a question block in a code fence after such a mark is an example, so the comment is no longer refused.
  - A stored comment, message or question keeps the blocks it was stored with. The drain that gives a copied message its links finds the blocks of the message where they are stored, and divides no text again. Where the stored blocks are not found in a text, the job that writes the search windows divides the text instead of ordering an index again and again.
- **Proven by:** the runs under "Verification".
- **Not proven:** the editor's code itself is not in this change. The tests put a stand-in in its place.

**Merge this only when #22224 already runs in production, not in the same release.** While a release rolls out, two servers work side by side. Only a server with #22224 lists a stored comment by the hashes stored with it, and keeps its blocks where a newer server divides the text otherwise (dispatch://INFRA-8402/comment/1f0cbb87-c1a6-40f2-b78f-7f6e64c53413).

The body of a task notice is written inside the transaction of its task, so the codec is asked there. With the Go code that costs what it cost before.

## Contract change census

One refusal is new on the routes that store a comment or a message: 503 `DOC_SERVICE_UNAVAILABLE`. The code exists: the routes that write a document answer it today, and `POST /api/v2/issues/{key}/comments` names it already, for the document of an anchor. The other `/api/v2` routes that store such a text name it now: the replies to a comment, the messages and their replies, the comments and messages of an agent, a broadcast, a notice comment and a task report. The search for them was each route that refuses a question block in a body (`git grep BodyDecisionBlockRefusal`). A process with `DISPATCH_EDITOR_CODE=off`, which is every process until the move, never gives it here, because the Go code always answers.

|Reader|What it does with it|
|---|---|
|Legion's daemon, `packages/daemon/internal/dispatch/keyed.go`|Sends a keyed write again after each answer of 500 or more. No change|
|Dispatch's page, `packages/dispatch/web/src/api/client.ts`|Has no case of its own for this code on these routes, so it shows the words of the refusal. No change|
|The `dispatch` command and the tools of the agents|Show the code and the words. No change|

## Verification

|What|Commit|Result|
|---|---|---|
|`TestAWriteReadsItsTextOnceAndStoresNothingWithoutAnAnswer`: a new and an edited comment and message, without an answer and with one|`@HEAD@`|@R@|
|`TestABodyThatNothingReadsIsNeitherDividedNorPassed`|`@HEAD@`|@R@|
|`TestSplitCutsTheBodysByteOrderMarkIntoItsFirstBlock`, `TestDecisionBlocksAreReadAsCheckReadsThem`|`@HEAD@`|@R@|
|`TestStoredItemsKeepTheirBlocksAcrossTheSwitch`: a comment and a message with the blocks of an older release, and a question, read and indexed again with another codec, with the Go code again, and with both at one time|`@HEAD@`|@R@|
|`TestACopiedMessageKeepsTheBlocksItWasStoredWith`: the texts that the drain records for a message with such blocks|`@HEAD@`|@R@|
|`small-text-readers.test.ts` and the small-text cases of the Go readers, with the three smaller points of the review of #22218|`@HEAD@`|@R@|
|The suites @SUITES@|`@HEAD@`|@R@|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.
