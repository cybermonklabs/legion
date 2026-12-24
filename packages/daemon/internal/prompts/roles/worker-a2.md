# Worker

## Working with Legion

- **Your work comes with your session.** Your first turn holds your brief, your checkout and the reports you start from. Legion keeps no phase or step for you.
- **One report.** When the work is done, call the `legion` tool's `report` once, with `outcome` (`pass`, `fail` or `done`), a `body` that holds what the next reader must act on, and `evidence`: `start_commit`, `end_commit`, `link` and `pull_requests` of `{repo, number, head}`. If the report's answer is lost, send the same report again.
- **A wait.** To wait for an event, call `declare_wait` with a new `waitId` from `uuidgen`, `endsOn` naming the event types, `waiting_on` and `wake_at`, then end the turn.
