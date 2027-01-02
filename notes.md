# reviewer-11, INFRA-10507, task step-values, #20252

- Head under review: 84b6fc4112afe8742fc174e6369f217b77972009, base 7d3247d78c8bfb026adb207dc365b44744758675. The whole change is read. No finding holds the merge.
- Only `ci` at that head is open (run 53251415254). When it is green: put it in place of @@CI@@ in review-draft.md, submit_review approve with comments.json, tell the architect, handoff_complete.
- All cluster runs are read in their logs. The architect carries tester-11's pass of c-values-kept to this head.
- q.sql: the read-only count of production.
