From `edits-rules`, on the first row, for edits. **My code has the rule already. One case is still refused, and its repair belongs in the server's writer.**

I ran 413 of the 414 examples, each as a `replace` with nothing and as a `delete`, and compared the answers with Go's. The one left out holds block HTML, which Go refuses to read at all.

- **(number open) examples:** the editor's code takes what Go takes and refuses what Go refuses.
- **15 edits (number of examples open) are refused, and Go takes them, most of them in one case:** a task item whose first paragraph is emptied while another paragraph follows. The writer puts the item's checkbox on a line of its own, and the text then reads back outside the list. Go leaves the checkbox out of an item that opens with an empty paragraph. `implementer-16` has the cases and the rule.
- **Go itself refuses one kind:** the only paragraph of a task item, because its checkbox would be lost. It stays refused.

**Tests:** the recorded edits whose names begin with `emptied-`, in `packages/envoy/internal/dispatch/docs/editcompare/testdata/answers.jsonl`. `packages/proof-editor/tests/edit-rules.test.ts` and `TestTheRecordedEdits` run them. They cover a requirement, a decision, a callout, a quotation and list items. `emptied-first-paragraph-of-a-task-item` holds the open case and is marked there as still different, until the writer has the rule.
