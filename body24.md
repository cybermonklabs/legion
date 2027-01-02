- **Outcome:** A comment or a message that nobody edits keeps its blocks and their links, also when a later release of Dispatch divides the same text into other blocks.
- **Why:** INFRA-8402 moves the server from its parser in Go to the editor's. The two divide some texts differently, for example a table directly under a paragraph. Without this change, such a comment would list no blocks after the move, and its next index would replace its blocks with new ones under new ids. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The routes that list the blocks of a comment or a message find them by the hashes that the server stored with them. They read no Markdown.
  - The job that writes the search windows does the same. It no longer orders a new index only because the parser changed.
  - An index of a text that did not change, for example after a change of the reference rules, keeps the blocks and the ids that the server stored. Only a new or an edited text is divided.
  - An item that owes an index, or whose text is not the one that was indexed, reads as before.
  - Questions need no change: their blocks are their own fields (`AskParts`), not Markdown.
- **Proven by:** the runs under "Verification".
- **Not proven:** the move to the editor's parser is not in this change. The tests stand in for it: they store the blocks as the editor divides the text.

Finding the blocks has a limit on its work, for a text with very many link definitions above its first block. That limit holds only for texts that the editor divided, so for none that is stored today: for every text that the Go parser divides, the first try finds the blocks, and that try has no limit.

This pull request takes the commits of #22732 in.

## Verification

|What|Commit|Result|
|---|---|---|
|`TestACommentKeepsTheBlocksItWasStoredWith`: a comment through the writer of its windows, an index for another question of its document and an index for another grammar, each time read through the route|`@HEAD@`|passes|
|`TestACopiedMessageKeepsTheBlocksItWasStoredWith`: a message that the migrate step stores as a comment|`@HEAD@`|passes|
|The test before main stored a message as a comment (`TestAnItemKeepsTheBlocksItWasStoredWith`), with the three files of `refs` as they were|`f2a231f8d17a0cf4184ab1fdd2b55f46ee2a8827`, a control|fails as meant: after the second index the blocks `b1` and `b3` are gone ("want those it was stored with")|
|The same test, with the text divided again in place of the stored hashes|`6dfc4eab7d4c6600aaf7141aa5f548425e9b4fe3`, a control|fails as meant: no blocks listed, no windows written|
|`FuzzPlaceFindsWhatSplitReadsAtItsFirstTry`: for any text, the first try finds the places that the Go parser gave|`@HEAD@`|@FUZZ@|
|The suites `itemblocks_test`, `refs_test`, `docs_test`, `documents_test`, `conversations_test`, `deadcode_test` and `//:gazelle_test`|`@HEAD@`|all pass|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.

No changelog fragment: no one sees a difference before the move.
