- **Outcome:** A comment or a message that nobody edits keeps its blocks and their links, also when a later release of Dispatch divides the same text into other blocks.
- **Why:** INFRA-8402 moves the server from its parser in Go to the editor's. The two divide some texts differently, for example a table directly under a paragraph. Without this change, such a comment would list no blocks after the move, and then get new ones with new ids. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The routes that list the blocks of a comment or a message find them by the hashes that the server stored with them. They read no Markdown.
  - The job that writes the search windows does the same. It no longer orders a new index only because the parser changed.
  - An item that owes an index, or whose text is not the one that was indexed, reads as before.
  - A reader who may not see a project still gets the status comments without its issues.
  - Questions need no change: their blocks are their own fields (`AskParts`), not Markdown.
- **Proven by:** the runs under "Verification".
- **Not proven:**
  - The move to the editor's parser is not in this change. The test stands in for it: it stores the blocks as the editor divides the text.
  - Finding the blocks has a limit on its work, for texts with very many link definitions. A text that reaches the limit before its first block is found lists no blocks. Today it lists them. 20,000 definitions of one line each, above the first block, stay within the limit.

## Verification

|What|Commit|Result|
|---|---|---|
|`TestAnItemKeepsTheBlocksItWasStoredWith`: a comment and a message through the routes and the window job|`213506d674e50a567e55efc670a020c0cc9d626b`|passes|
|The same test, with the text divided again in place of the stored hashes|`6dfc4eab7d4c6600aaf7141aa5f548425e9b4fe3`, a control|fails for both: no blocks listed, no windows written|
|`itemblocks_test`, with 20,000 link definitions above the first block|`99f47a292d6273d388ce646c075b115c3364f224`|passes. The version before the limit did not finish that row in 12 seconds|
|119 test targets: `itemblocks`, `refs`, `docs`, the route tests `asks`, `conversations`, `issuestate` and `roundtrips`, and `//:gazelle_test`|`99f47a292d6273d388ce646c075b115c3364f224`|all pass|
|The rest of the suite `documents_test`|`99f47a292d6273d388ce646c075b115c3364f224`|passes. Only the test of the first row failed there, by a fault of its own that `213506d6` repairs|

`213506d6` changes only that one test file after `99f47a29`.

`FuzzPlaceFindsWhatSplitReads` holds, for any text, that the stored hashes give the same places as the parser that made them. It found no fault in about 14,000 texts at the last version of the search, and in about 134,000 at the version before the limit.
