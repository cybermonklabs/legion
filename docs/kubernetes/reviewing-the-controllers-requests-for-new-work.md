# Reviewing the controller's requests for new work

`legion reopened-report` reads, for each issue the controller reopened, what happened between the request and the end of the change it started.
It reads Dispatch alone, with the Dispatch credential of the operator-side `controller.yaml`, as `legion controller start` reads it, and it writes nothing.

```sh
legion reopened-report --config <controller.yaml> --issue <KEY> --issue <KEY>
```

A row starts at the accepted `todo` of the request, and ends where `close-wait.md` says the change merged or ended with no pull request.
A move of the issue to `done` after the last version of `close-wait.md` that names the change open also ends the row with no pull request, unless the daemon set that `done` back.
Each row is in one category:

- `checks_written`: an actor other than the daemon added or changed a check block of the Verification document within the row.

- `request_withdrawn`: the owner withdrew the request before the change ended.

- `instruction_not_followed`: the change ended with neither of those.
  A version that only removed check blocks, or touched none, is no coverage.

- `pending`: the change is still open.

- `not_assessable`: an event, a version or the evidence could not be read.

Each line is a name, the issue and its values: `row`, `start`, `change`, `end`, `version`, `withdrawal` and `unread`.
Then a `total` line gives each category's count and issues, and `assessed` counts the ended rows that could be read.
A value that the command could not read is `UNKNOWN`, never 0.
The command cannot use the file where its path does not resolve, the loader refuses it, it names no `dispatch_url`, or it names no Dispatch credential the command can use.
Then it reads nothing, the error goes to stderr, and the report is a line `unknown config`, a `total` line of each category with the count `UNKNOWN`, and `assessed UNKNOWN`.
The command exits 1 where it cannot use the file or a row could not be read (`not_assessable`), and 2 on a usage error.
The controller's review of the rows judges whether the checks cover the request: the command decides nothing more.
