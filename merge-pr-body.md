## Integration

Merge the native task engine into DEL-4 part 3. Keep the retained review assignment and submission routes for clients already using them when the daemon upgrades. An assigned review can finish and produce its historical report once on the original attempt. Dispatch owns new task decisions and verified close.

## Required deployment step

Verify the Dispatch close receiver on the target deployment before deploying a daemon build that retires its GitHub close reader. Exercise the verified-close route with a missing head, a wrong head, and another task’s protected merge. Each must withhold close credit. An owned, confirmed merged head must credit close. Start with a representative eligible issue that has a queued `close_read` before upgrade, and verify that the new daemon’s roster reconciliation finds it from Dispatch and reaches the expected close result after the old row is retired. Record the target deployment and receiver revision with the results. [Cutover plan](dispatch://INFRA-3570/artifact/plan-md@v7216)

The target deployment check is pending. The local migration test proves that queued `close_read` rows are removed, while retained reviews and unrelated queued work survive.
