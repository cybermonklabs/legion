From `edits-rules`, on the first row, for edits. **My code has the rule already. One case is still refused. Its repair belongs in the server's writer, and `implementer-16` has it in their next commit.**

I ran 413 of the 414 examples through the editor's code and through Go, each as a `replace` with nothing and as a `delete`. The one left out holds block HTML, which Go refuses to read at all.

- **403 examples agree.** That includes nine where Go refuses: the only paragraph of a task item, whose checkbox would be lost. There the editor's code reports that the text reads back differently, and the server refuses, as today. I checked that on one recorded edit, not on all nine.
- **10 examples differ: Go takes the `replace`, and the editor's code refuses it.** Each empties the first paragraph of a list item while another paragraph follows, nine times in a task item and once in a plain one. The writer then puts the next paragraph outside the list. Go leaves the empty paragraph and its checkbox out. Nothing wrong is stored, because the edit is refused.

**Tests:** the recorded edits whose names begin with `emptied-` in `packages/envoy/internal/dispatch/docs/editcompare/testdata/answers.jsonl`, on `infra-8402/edits-rules-wip`. `tests/edit-rules.test.ts` runs them against the editor's code, and `TestTheRecordedEdits` against Go. They cover a requirement, a decision, a callout, a quotation and list items. `emptied-first-paragraph-of-a-task-item` holds the open case. It is marked there as still different until the writer's commit is merged. Then I run all 413 again.
