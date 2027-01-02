import os
S=os.environ['TMPDIR']+'/st/'
s=open(S+'body24.final.md').read()
a=s.index('Finding the blocks has a limit'); b=s.index('This pull request takes the commits')
s=s[:a]+'''Finding the blocks has a limit on its work, and it holds only for texts that the editor divided, so for none that is stored today: for every text that the Go parser divides, the first try finds the blocks, or the second one where the text starts with a byte order mark, and these tries have no limit. The limit counts the size of the text and its lines. It leaves out a long text, by either, that starts with link definitions, where many lines of them stand above the first block: about 170 lines of ordinary length are never too many, and with paragraphs of 30,000 characters 74 lines can be. The lines under the first definition are tried in turn, one without `]:` and one with it. So definitions on single lines, such as `[1]: /u`, cost nothing, however many they are. Only when tens of lines of the same kind as the first line of the block stand above it (addresses on lines of their own, or `]:` in the block's first line too) do the tries run out. Such a text is divided again at its next index, and its blocks get new ids where the parser then divides it otherwise.

'''+s[b:]
s=s.replace('''  - The job that writes the search windows does the same. It no longer orders a new index only because the parser changed.
''','''  - The job that writes the search windows does the same. It no longer orders a new index only because the parser changed. It orders one where the stored text is not the text that was indexed.
''')
a=s.index('The results are of `2f89709f1c2e'); b=s.index('|What|Commit|Result|')
s=s[:a]+'''Each row names its commit. What changed between two of them is in `itemblocks/place.go` and `refs/item_blocks.go` (`git diff 2f89709f1c2e..@HEAD@`). After `655ef94a5c7d` only `itemblocks/place.go` and its test changed: a block of code can start on a line of blanks that ends in a lone carriage return.

'''+s[b:]
a=s.index('|`docs_test`, `refs_test`'); b=s.index('Checks: `dispatch')
s=s[:a]+'''|`TestPlaceFindsTheBlocksABodyWasStoredWith`, with a definition over a long table, and a byte order mark that stands alone; `TestATextThatNoIndexReadIsOwedItsBlocks`|`@HEAD@`|@RF@|
|The same tests with the code of `053fd35fd13a`|`52b5bbdc8a2f5eb724225954fa370f76d1b88710`, a control|fails as meant: four rows of the first test (run `20270102T093536Z-52b5bbdc8a2f-f346`) and the second one (`20270102T095025Z-52b5bbdc8a2f-a0ad`)|
|@SUITES@|`@HEAD@`|@R@|

'''+s[b:].replace('053fd35fd13aabe020a398c0a491bed83d570ea1','@HEAD@')
open(S+'body24.next.md','w').write(s)
