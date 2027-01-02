- **Outcome:** Words copied from a document's Markdown with their backslashes, such as `foo\_bar`, `\[x]` or a line that ends in the backslash of a hard line break, can be quoted in an edit, a comment, a suggestion or a question.
- **Why:** A document is stored as Markdown, so `foo_bar` can stand there as `foo\_bar`. Dispatch answered that such a quote is not in the document. The search already read a quote as Markdown when nothing matched it as written, but it used that reading only when the quote held bold, italic, code, a link or a character reference. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The reading as Markdown also counts when the quote holds a backslash directly before an ASCII punctuation mark or before a line end.
  - It stays the last step: words that hold the backslash themselves, for example in code, are found first, as today.
  - Several places answer as today, and `occurrence` picks one.
  - When nothing matches, the nearest blocks are looked for by the words that the quote stands for.
- **Proven by:** the runs under "Verification".
- **Not proven:** nothing known.

Each route reaches this through one function, `pmdoc.FindQuote` or the finder behind it: edits through `resolveEditQuote` (`docs/edits.go`), marks of comments, suggestions and questions through `markQuoteInTxn` (`docs/marks.go`). The anchors that are stored are looked for as plain text, so nothing changes for them. No help text or refusal became false: they say that a quote matches the text as rendered and that inline Markdown is tolerated.

The editor's code gets the same condition in its own pull request of INFRA-8402 (`packages/proof-editor/src/edit-rules/quotes.ts`), so that both searches answer alike.

## Verification

Run `20270102T124842Z-7368aa9079ca-6068` at `7368aa9079ca6d8c25b3bfad316fbf9b7a88add4`, in `packages/envoy` with `-tags testhooks`:

| What | Result |
|---|---|
| The new tests with the new condition taken out of `find.go` | fail as meant: the eight new rows of `TestFindQuoteStripsInlineMarkdownFromQuote`, `TestFindQuoteWithBackslashesCountsEachPlace` and `TestFindQuoteMissWithBackslashesRanksBlocksByTheTextItReads` in `pmdoc`, and the edits of `docs`. The printed output ends at the third of the four edits; the fourth one, and the comment, which answers `404 TARGET_NOT_FOUND`, are in run `20270102T115631Z-8da8e76e1999-2453`, at the commit before this one |
| The tests of `pmdoc` with only the two line ends taken out of the condition | fail as meant: the two rows with a hard line break |
| The same tests with the whole change | pass |
| `go vet` of the three changed packages | clean |
| All tests of `pmdoc`, of `docs` and of `api/tests/documents`, `conversations`, `asks` and `artifacts` | `docs` passes; the API tests and `pmdoc` still run, and their result follows here |

In the run at the commit before this one, `docs` reached the run's limit of 50 minutes and failed there. Its output is cut at 40 lines; each failure that it prints names that deadline. At this head the same suite ends after 33 minutes and passes.

`TestFindQuoteTakesTheBackslashesOfTheTextBeforeThoseOfMarkdown` and the row "backslash before a letter" hold what stays as it was, so they pass without the change too.

Checks: `dispatch results --issue INFRA-8402` at `7368aa9079ca6d8c25b3bfad316fbf9b7a88add4`.
