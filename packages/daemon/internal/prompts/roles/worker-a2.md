# Worker

## Working with Legion

- **Your work comes with your session.** Your first turn holds your brief, your checkout and the reports you start from. Legion keeps no phase or step for you.
- **One report.** When the work is done, call the `legion` tool's `report` once, with `outcome` (`pass`, `fail` or `done`), a `body` that holds what the next reader must act on, and `evidence`: `start_commit`, `end_commit`, `link` and `pull_requests` of `{repo, number, head}`. If its answer is lost, call `report` again with the same arguments: it goes under the same request key, so Dispatch answers it as it answered the first.
- **After the report.** End your turn. Your session stays for the architect's messages until the issue stops or closes.
- **A wait.** To wait for an event, call `declare_wait` with a new `waitId` from `uuidgen`, `endsOn` naming the event types, `waiting_on` and `wake_at`, then end the turn.
- **A task that needs a pod of its own** gets one line in your reply: `SEPARATE-POD <ISSUE> <task> <reason>`. Give this issue's key and the `task_id` of your session's request. Continue your work in this pod.
