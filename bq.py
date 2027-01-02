"""bq.py <head> <run> <result of the whole suites>: the text of #23517"""
import os, sys
S = os.environ['TMPDIR'] + '/st/'; H, R, ALL = sys.argv[1:4]
s = open(S + 'bodyq.md').read()
def sub(a, b):
    global s
    assert s.count(a) == 1, (s.count(a), a); s = s.replace(a, b)
sub('such as `foo\\_bar` or `\\[x]`, can be quoted', 'such as `foo\\_bar`, `\\[x]` or a line that ends in the backslash of a hard line break, can be quoted')
sub('a backslash directly before an ASCII punctuation mark.', 'a backslash directly before an ASCII punctuation mark or before a line end.')
a = s.index('Run `@RUN@`')
s = s[:a] + f'''Run `{R}` at `{H}`, in `packages/envoy` with `-tags testhooks`:

| What | Result |
|---|---|
| The new tests with the new condition taken out of `find.go` | fail as meant: the eight new rows of `TestFindQuoteStripsInlineMarkdownFromQuote`, `TestFindQuoteWithBackslashesCountsEachPlace` and `TestFindQuoteMissWithBackslashesRanksBlocksByTheTextItReads` in `pmdoc`, and the edits of `docs`. The printed output ends at the third of the four edits; the fourth one, and the comment, which answers `404 TARGET_NOT_FOUND`, are in run `20270102T115631Z-8da8e76e1999-2453`, at the commit before this one |
| The tests of `pmdoc` with only the two line ends taken out of the condition | fail as meant: the two rows with a hard line break |
| The same tests with the whole change | pass |
| `go vet` of the three changed packages | clean |
| All tests of `pmdoc`, of `docs` and of `api/tests/documents`, `conversations`, `asks` and `artifacts` | {ALL} |

In the run at the commit before this one, `docs` reached the run's limit of 50 minutes and failed there. Its output is cut at 40 lines; each failure that it prints names that deadline. At this head the same suite ends after 33 minutes and passes.

`TestFindQuoteTakesTheBackslashesOfTheTextBeforeThoseOfMarkdown` and the row "backslash before a letter" hold what stays as it was, so they pass without the change too.

Checks: `dispatch results --issue INFRA-8402` at `{H}`.
'''
open(S + 'bodyq.now.md', 'w').write(s)
