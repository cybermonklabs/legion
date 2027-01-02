- **Outcome:** The code that reads a document can now also say where code, links, questions and answers stand in any text. So the readers of comments, questions, messages and stored versions can ask it, in place of Go's parser.
- **Why:** INFRA-8402 gives the server one reading of Markdown, the editor's. Four readers need to know where something stands in a text, and not its blocks: which references stand in code, where an excerpt may be cut, which questions a version has, and which words are a person's answer. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - `doctext.Codec` has one more method, `Places`. For each text it answers the places of the code, the links, the questions and the answers, and the first block that waits on a person.
  - The Go code answers it with the readers that it has today, and the table of small texts (#22218) holds that answer.
  - The stand-in codec of the tests takes an answer of its own for it.
  - No program calls `Places` yet, so nothing that a user meets changes. The pull requests that follow move the readers to it one by one.
- **Proven by:** the runs under "Verification".
- **Not proven:** the editor's code does not answer `Places` in this change. Its side is `packages/proof-editor`'s, in a pull request of its own, and the same table holds it.

## Verification

|What|Commit|Result|
|---|---|---|
|`TestTheGoCopyFindsThePlacesOfTheSmallTexts`: each row of the table of small texts, read through `Places`|`@HEAD@`|@R@|
|`TestFrontMatterAndAMarkStandAtTheStartAlone`: front matter and a byte order mark count at the start of a whole text, and not in a piece of one|`@HEAD@`|@R@|
|`itemblocks_test`, `text_test`, `mentions_test`, `pmdoc_test`, `doctext_test`|`@HEAD@`|@R@|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.
