- **Outcome:** A comment or a message that nobody edits keeps its blocks and their links, also when a later release of Dispatch divides the same text into other blocks.
- **Why:** INFRA-8402 moves the server from its parser in Go to the editor's. The two divide some texts differently, for example a table directly under a paragraph. Without this change, such a comment would list no blocks after the move, and its next index would replace its blocks with new ones under new ids. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The routes that list the blocks of a comment or a message find them by the hashes that the server stored with them. They read no Markdown.
  - The job that writes the search windows does the same. It no longer orders a new index only because the parser changed. It orders one where the stored text is not the text that was indexed.
  - An index of a text that did not change, for example after a change of the reference rules, keeps the blocks and the ids that the server stored. Only a new or an edited text is divided.
  - An item that owes an index, or whose text is not the one that was indexed, reads as before.
  - Questions need no change: their blocks are their own fields (`AskParts`), not Markdown.
- **Proven by:** the runs under "Verification".
- **Not proven:** the move to the editor's parser is not in this change. The tests stand in for it: they store the blocks as the editor divides the text.

Finding the blocks has a limit on its work, and it holds only for texts that the editor divided, so for none that is stored today: for every text that the Go parser divides, the first try finds the blocks, or the second one where the text starts with a byte order mark, and these tries have no limit. The limit counts the size of the text and its lines. It leaves out a long text, by either, that starts with link definitions, where many lines of them stand above the first block: about 170 lines of ordinary length are never too many, and with paragraphs of 30,000 characters 74 lines can be. The lines under the first definition are tried in turn, one without `]:` and one with it. So definitions on single lines, such as `[1]: /u`, cost nothing, however many they are. Only when tens of lines of the same kind as the first line of the block stand above it (addresses on lines of their own, or `]:` in the block's first line too) do the tries run out. Such a text is divided again at its next index, and its blocks get new ids where the parser then divides it otherwise.

This pull request takes the commits of #22732 in.

## Verification

Each row names its commit. What changed between two of them is in `itemblocks/place.go` and `refs/item_blocks.go` (`git diff 2f89709f1c2e..@HEAD@`). After `655ef94a5c7d` only `itemblocks/place.go` and its test changed: a block of code can start on a line of blanks that ends in a lone carriage return.

|What|Commit|Result|
|---|---|---|
|`TestACommentKeepsTheBlocksItWasStoredWith`: a comment through the writer of its windows, an index for another question of its document and an index for another grammar, each time read through the route|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|passes|
|`TestACopiedMessageKeepsTheBlocksItWasStoredWith`: a message that the migrate step stores as a comment|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|passes|
|The test before main stored a message as a comment (`TestAnItemKeepsTheBlocksItWasStoredWith`), with the three files of `refs` as they were|`f2a231f8d17a0cf4184ab1fdd2b55f46ee2a8827`, a control|fails as meant: after the second index the blocks `b1` and `b3` are gone ("want those it was stored with")|
|The same test, with the text divided again in place of the stored hashes|`6dfc4eab7d4c6600aaf7141aa5f548425e9b4fe3`, a control|fails as meant: no blocks listed, no windows written|
|`FuzzPlaceFindsWhatSplitReadsAtItsFirstTry`: for any text, the first try finds the places that the Go parser gave|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|2 minutes, 1,012,072 texts, no difference (run `20270102T083644Z-2f89709f1c2e-a6bc`)|
|`TestPlaceFindsTheBlocksABodyWasStoredWith`, with a definition over a long table, and a byte order mark that stands alone; `TestATextThatNoIndexReadIsOwedItsBlocks`|`@HEAD@`|@RF@|
|The same tests with the code of `053fd35fd13a`|`52b5bbdc8a2f5eb724225954fa370f76d1b88710`, a control|fails as meant: four rows of the first test (run `20270102T093536Z-52b5bbdc8a2f-f346`) and the second one (`20270102T095025Z-52b5bbdc8a2f-a0ad`)|
|@SUITES@|`@HEAD@`|@R@|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.

No changelog fragment: no one sees a difference before the move.
