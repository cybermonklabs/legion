# The histories of a root run in full by hand

`rootHistories` in `packages/daemon/internal/daemon/linked_root_rig_test.go` lists what can happen to the root of a tree: parks, closes, `todo`s, links and stops.
The tests `TestAHistoryWithALink...` read such a history in nine orders, each with and without a parent link, and expect the same end.
The tests `Test...RootEndsAsShownWhenAReadOfItsOnlyListingIsNotAnsweredOnce` let each read of Dispatch fail once.

In full they need more time than a test group of CI has, so CI runs a history only in the orders that its `reads` field names.
Each of those rows fails when one condition of the daemon is taken out, or stands for a history that showed a fault.

- After a change to how the daemon reads the events or the listing of a root, run every row on the build cluster:

  ```
  LEGION_TEST_EVERY_HISTORY=1 go -C packages/daemon test ./internal/daemon -timeout 60m -run '^(TestAHistoryWithALink|Test(AFree|ALinked|ABound)RootEndsAsShown)'
  ```

- Where a row fails that CI does not run, add its order to the `reads` of that history together with the repair.
