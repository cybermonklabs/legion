- **Outcome:** A list that names comments, questions and messages, such as "Referenced by" or the page of a person, cuts each name with the same code that reads the documents. So no link is cut in half in a name after the move of Dispatch's server to the editor's code.
- **Why:** INFRA-8402 gives the server one reading of Markdown, the editor's. These lists asked Go's parser directly where a link or a piece of code stands at the place of the cut. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The edges of a node, the references of an issue and of a document, the targets of references, the page of a person, a search record and the answer to an id prefix that names several items each cut all their names in one call of `doctext.Display`.
  - A page of "Referenced by" cuts the names of its own rows alone, and no longer those of every row that it counts.
  - An answer that cuts its names while its database snapshot is open says so (`InSnapshot`). Only such an answer waits for the editor's code with a connection in its hands, for at most 150 ms.
  - With the Go code, which every process runs until the move, each name is cut as today.
- **Proven by:** the runs under "Verification".
- **Not proven:** the editor's code itself is not in this change. A stand-in takes its place in the tests.

This pull request stands on #@P5@. Read `@BASE@..@HEAD@` for its own commits.

## Verification

|What|Commit|Result|
|---|---|---|
|`TestEachReadThatNamesItemsCutsTheNamesWithTheCodecInOneCall`: six of these reads, each with one call and with the answer of the codec|`@HEAD@`|@R@|
|The suites @SUITES@|`@HEAD@`|@R@|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.
