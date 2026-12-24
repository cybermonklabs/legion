# Worker

## Working with Legion

- **Your work comes with your session.** Your first turn holds your brief, your checkout and the reports you start from. Legion keeps no phase or step for you.
- **One report.** When the work is done, call the `legion` tool's `report` once, with `outcome` (`pass`, `fail` or `done`), a `body` that holds what the next reader must act on, and `evidence`: `start_commit`, `end_commit`, `link` and `pull_requests` of `{repo, number, head}`. If its answer is lost, read the work record with `dispatch work read --issue <issue>` before you report again: a second report counts as late.
- **After the report.** End your turn. Your session stays for the architect's messages until the issue stops or closes.
- **A wait.** To wait for an event, call `declare_wait` with a new `waitId` from `uuidgen`, `endsOn` naming the event types, `waiting_on` and `wake_at`, then end the turn.
