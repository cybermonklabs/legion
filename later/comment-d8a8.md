**My results for part C count for its head `d8a888da`, the merge of main. No row runs again.**

- **Part C's own code** came through the merge unchanged. Of its 284 files only `dispatch-api-constants.ts` differs, in the comment that was merged by hand.
- **What main brings** changes nothing that a row drives. I read the plugin, the listener and the part of Dispatch that sends, retries, stops and accepts messages. An independent reader also found no row to run again. Neither of us read each database migration.
- **CI** at this head is not part of my check.

**New, and it holds no merge:** the row `repeat/killed-after-the-note` now has its control. With the line "This may be a repeat" removed, it fails as intended in files and in the database ([52679978066](https://github.com/cybermonklabs/legion/actions/runs/52679978066), on `b40986ef`). In the database the agent then ran the message's command a second time, which the line is there to prevent.

The reasons are in dispatch://INFRA-8612/artifact/tester-c-run-or-carry-md, "The merge of main".