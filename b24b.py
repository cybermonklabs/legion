"""b24b.py <head> <fuzz texts> <kt run>: the text of #22224 with its results"""
import os, re, sys
S = os.environ['TMPDIR'] + '/st/'; H, N, KT = sys.argv[1:4]
s = open(S + 'body24.next.md').read()
LOOP = '20270102T100440Z-67c746375734-f3cb'
def row(start, new):
    global s
    a = s.index(start); b = s.index('\n', a) + 1; s = s[:a] + new + s[b:]
row('|`FuzzPlaceFindsWhatSplitReadsAtItsFirstTry`', f'''|`FuzzPlaceFindsWhatSplitReadsWithoutALimit`: for any text, the tries without a limit find the places that the Go parser gave|`@HEAD@`|16 minutes, {N} texts, no difference (run `{LOOP}`)|
|Random texts of up to ten pieces: blanks, line ends, marks and signs of Markdown, held to the same rule|`@HEAD@`, with the generator beside the test|9 minutes, 31,729,807 texts, no difference (the same run)|
''')
row('|`TestPlaceFindsTheBlocksABodyWasStoredWith`', f'''|`TestPlaceFindsTheBlocksABodyWasStoredWith`, with a definition over a long table, a byte order mark that stands alone, and code behind a lone carriage return 20,000 times in one text; `TestATextThatNoIndexReadIsOwedItsBlocks`|`@HEAD@`|passes (run `{KT}`)|
''')
row('|@SUITES@', f'''|The whole suites of `itemblocks` and `refs`, and the tests of blocks in `docs`, `api/tests/documents` and `api/tests/conversations`|`@HEAD@`|pass (run `{KT}`)|
|The whole suites of `docs`, `upkeep`, `embedqueue`, and of the API tests of conversations, documents, sight and search: 278 targets|`655ef94a5c7d87403da8618369b69a58ed09815f`|261 pass together (run `20270102T094303Z-655ef94a5c7d-4c54`). 16 ran out of time there and pass without the others (run `20270102T105614Z-655ef94a5c7d-34c1`). One, a test of a query plan that this change does not touch, fails the same way on main after a vacuum (dispatch://INFRA-7284/comment/9da7c533-5f9b-408f-aef4-427a5e174e62)|
''')
s = s.replace('@HEAD@', H); assert not re.search(r'@[A-Z]+@', s)
open(S + 'body24.now.md', 'w').write(s)
