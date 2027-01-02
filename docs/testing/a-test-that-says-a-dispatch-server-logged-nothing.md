# A test that says a Dispatch server logged nothing

A serving Dispatch process writes its log through a queue.
So a line that it has logged can reach the test after an answer, a database row or another process's line that came later.
A test of `packages/envoy/cmd/dispatchd` that says a line is absent, or that counts lines, first makes sure that each earlier line has arrived.
Without that, the test can pass although the line is on its way.

It does one of these:

- It calls `awaitLinesQueuedSoFar` (`log_catch_up_test.go`), which makes the process log a line of the test's own and waits for that line.
  The queue keeps its order, so each line that it took before that one is then in the test's output.
  A full queue drops a line, and the server counts it in `envoy_dispatch_diagnostic_lines_total` with the outcome `dropped`.
  The process must be ready and have the `api` role, since it logs the line for a `POST /api/csp-reports`.
  Access lines, the event log and the GitHub rate reading do not go through this queue, so this proves nothing about them.

- It waits for a line that the same process logs after the one in question.

- It stops the process and reads the log after the exit.

A test that expects a line waits for it with `awaitLoggedLine`.

Around the start of a stop, two lines can change places: a stop moves the log to a second queue, and each queue keeps only its own order.
