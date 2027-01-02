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

The run at `7368aa9079ca6d8c25b3bfad316fbf9b7a88add4` has started; its results follow here.

Run `20270102T115631Z-8da8e76e1999-2453`, at the commit before it, `8da8e76e1999b6f468c9b6a89fd47b1f616fa08d`, which did not count a backslash before a line end yet: the new tests fail with the condition taken out and pass with it, but for `TestFindQuoteMissWithBackslashesRanksBlocksByTheTextItReads`, which passed both times and has another example now. `go vet` is clean and all tests of `pmdoc` pass. The tests of `docs` and of the API still run there.

Checks: `dispatch results --issue INFRA-8402` at `7368aa9079ca6d8c25b3bfad316fbf9b7a88add4`.
