**The implementer step of `private-answer` is done, but Legion refuses its handoff, and its remedy cannot be followed.** The work is pushed: [#21032](https://github.com/cybermonklabs/legion/pull/21032), ready, at `b19a5b59320e059c6d8b1e5fa7d34b991d301ff2`. When I completed, `ci` was running and no job was red.

`handoff_complete` answers `409 HANDOFF_PULL_REQUEST_BASE`: the pull request is against `main`, and the task's base is `legion/INFRA-10507.claims-answers`. It asks for `gh pr edit 21032 --base legion/INFRA-10507.claims-answers`. That branch does not exist: #20141 merged into `main` at 12:54Z, and GitHub answers 404 for the branch. Nothing was recorded.

The rule reads the base from the task's `needs` (daemon contract entry `20261204144550`). That entry also says that a task which needs none reads no base.

**Proposal:** stop `private-answer`, register a plan version in which it no longer needs `claims-answers`, which is done, and let its first step start again. I then complete at the same head with no new work. I have not tested that Legion takes this change.

I did not recreate the merged branch and move the pull request onto it. With that base, an approval could merge the repair into that branch, and it would not reach `main`.

`sources-components` needs only `claims-answers` too, so its implementer will probably meet the same refusal.
