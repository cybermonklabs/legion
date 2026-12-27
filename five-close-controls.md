# Five close controls broken by DEL-4

All five tests pass at the fork `d6730c03` and at native tip `acbff2a2`. All five fail the same assertions at approved DEL-4 `e432827a` and the merged tree. Evidence: `../fork-root-child-close.log`, `../base-root-child-close.log`, `../del4-root-child-close.log`, `../merge-daemon-packages.log`.

| Test | #14262 change and observed failure | Recommended resolution |
| --- | --- | --- |
| TestNativeVerifyingRootKeepsOrdinaryAdmissionAfterItsHistoryIsRead | Fork `admit.go:1304–1305` calls readmitRequest after the native TaskRootHistory proof. DEL-4 `admit.go:1365–1366` uses ordinary readmit and no longer opens that verifying root's next generation. Expected generation 4, actual 3. | Port history-covered native ordinary-root admission without GitHub merge_read. |
| TestNativeVerifyingRootKeepsVerifiedAndManualCloseDistinct | Fork `engine_dispatch.go:127–137` calls personClosedPast on manual close of verifying/next-change; DEL-4 deletes that call and helper `close_wait.go:1452–1488`. Its manual-close note and CloseDefectsByPerson are lost. Expected manual notice and closed person's request, actual no notice/open request. | Port native manual reason cleanup and notice, without old close-wait/GitHub observation. |
| TestAPendingReportKeepsTheTesterLiveBetweenLooks | DEL-4 ports childCheckRig's GitHub merged fact to takeMergeOf in check_test.go:70, but leaves closeChild's ordinary issue.closed event at :75–76. Fixture now closes all roles instead of preserving its active check. | Port fixture to native actual verified Dispatch close while preserving checker-between-looks behavior. |
| TestAPassOrFailOfAChildsCheckClosesItAndDeletesItsSandbox | Same fixture; expected tester's issue_close only at check completion; actual six role closures already queued. | Preserve original asserted liveness/suspension requirement through native setup and real close. |
| TestADoneChildSetDoneAgainKeepsItsChecks | Same ordinary child close fixture and manual replay path. Expected one planner issue_close from the second close, actual two; all roles were closed early. | Native same-close replay must remain once-only; port/reconcile old ordinary-close fixture with explicit disposition. |

These are behavior carry choices; the coordinator has been sent both old and new source and recommendations. No behavior fix for these five has yet been written. Mechanical live result event fixture/vocabulary merge corrections are independent and pass focused tests.
