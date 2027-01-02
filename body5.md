- **Outcome:** The Inbox cuts the lines it shows with the same code that reads the documents, so no link is cut in half after the move of Dispatch's server to the editor's code. A person waits at most 150 ms for it, and sees a line cut by its length alone where no answer came.
- **Why:** INFRA-8402 gives the server one reading of Markdown, the editor's. The Inbox asked Go's parser directly where a link or a piece of code stands at the place of the cut. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - `doctext.Display` reads the texts that are only shown. At most two of its calls run at one time, so an edit or an upload always finds the other instances of the editor's code free. Its answers are kept in memory.
  - The Inbox page and the list of replies cut the lines of all their rows in one call.
  - With the Go code, which every process runs until the move, each line is cut as today, and no limit applies.
- **Proven by:** the runs under "Verification".
- **Not proven:** the editor's code is not in this change. The tests put a stand-in in its place, and only the measurement calls it. The measurement does not count the lines that were cut by their length because an answer took longer than 150 ms.

This pull request stands on #@P4@. Read `@BASE@..@HEAD@` for its own commits.

## Verification

|What|Commit|Result|
|---|---|---|
|`TestTheInboxCutsItsLinesWithTheCodecInOneCall`: the Inbox page and the list of replies, without an answer, with one and with a kept one|`@HEAD@`|@R@|
|`TestHeadsCutsWhatHeadRefsCutsWhereTheReadersAgree`|`@HEAD@`|@R@|
|The Inbox of 100 rows, each line cut at a link and no answer kept, 200 reads: 95 of 100 reads end within 203 ms with the editor's code in V8 (two calls, which take 145 ms of it), and within 42 ms with the Go code. With every answer kept: 64 ms and 30 ms|`aa3df846e46c4da5f46a26de2e275e3f0540dab0`, a branch of its own with the editor's code|the test passes, its label is red because one test may take 60 seconds and the 800 reads take 129 (run `20270102T110022Z-aa3df846e46c-501e`)|
|The suites @SUITES@|`@HEAD@`|@R@|

Checks: `dispatch results --issue INFRA-8402` at `@HEAD@`.
