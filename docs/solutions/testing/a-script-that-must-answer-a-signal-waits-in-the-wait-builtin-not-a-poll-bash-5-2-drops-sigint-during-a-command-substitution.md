---
title: "A script that must answer a signal waits in the `wait` builtin, not in a poll: bash 5.2 drops a SIGINT sent to the shell alone while it waits for a command substitution"
module: .github/scripts
problem_type: test_failure
component: ci
symptoms:
  - "A lifecycle test sends SIGINT to a bash script with `trap 'exit 130' INT` while it polls, and about 1 run in 80 under load the script goes on polling until the test's watchdog ends it with 124"
  - "Now and then the same script ends with 2 and prints `interrupt trap: line 2: unexpected EOF while looking for matching` and a closing parenthesis"
  - "TERM and HUP cases of the same test pass; only INT flakes"
root_cause: race_condition
resolution_type: code_fix
severity: medium
date: 2026-12-16
tags:
  - bash
  - signals
  - sigint
  - trap
  - command-substitution
  - wait-builtin
  - flaky-test
retire_when: "A bash release acts on a SIGINT it recorded while it waited for a command substitution's process: its jobs.c waitchld no longer skips such a child with `if (job == NO_JOB) continue;` (bash 5.3 still does), and the demo below prints the trap."
---

# A script that must answer a signal waits in the `wait` builtin, not in a poll

## Problem

The browser shard target (`.github/scripts/dispatch-browser-shard-suite.sh`) waited for its file
store with `while [ -n "$(proc_start "$readiness")" ] && …; do sleep 0.1; done` and traps
`INT` with `exit 130`. Its test sends `kill -INT` to the target's pid alone during that poll. In CI
the case failed once ("keeps the signal status", run 49654483468). Under load on a dev box, 24 runs
at once beside `stress-ng --cpu 96`, main's script failed 13 of 1000 runs in one loop (11 waited for
the test's 50 s watchdog, 124; 2 ended with 2) and 20 of 1000 in another (all 124).

## Root cause

Four bash 5.2 behaviours, each read in its source and each shown by a run:

1. **A SIGINT that reaches the shell alone while it waits for a command is held for that command.**
   `wait_for` (jobs.c) swaps in `wait_sigint_handler`, which only records the signal; the trap runs
   when the command's job ends (`set_job_status_and_cleanup`). A command substitution has no job
   (`waitchld`: `if (job == NO_JOB) continue;`), so a SIGINT that lands after the substitution's
   output has closed, while bash waits for its process, is dropped. A SIGINT that lands just after
   bash has recorded a command's end is dropped too. TERM and HUP take the ordinary trap path and are
   kept. Demo: a shell with `trap 'echo trapped; exit 130' INT` running `: "$(exec >&-; sleep 1)"`
   ignores `kill -INT` 5 of 5 times; with `$(sleep 1)`, `sleep 1` or `wait` it runs the trap.
2. **A pending trap can run while bash parses a command substitution's text again.** Each expansion
   of `"$(…)"` re-parses it (`extract_command_subst` -> `xparse_dolparen`, which sets the parser to
   look for `)`), and `parse_command` (eval.c) runs pending traps first. The trap's own text then
   fails to parse ("unexpected EOF while looking for matching …"), and a non-interactive shell exits 2.
3. **Reading the next line of a script forgets a background job that a signal ended** (jobs.c
   `notify_of_job_status`, then `cleanup_dead_jobs`). A later `wait -n -p v "$a" "$b"` prints
   "no such job" for it and waits for the other alone. A normal exit is kept.
4. **A trapped signal that interrupts `wait` as a child exits can lose that child's exit**: `waitchld`
   leaves at `CHECK_WAIT_INTR` after `waitpid` reaped the child and before it records the status.
   Bash then lists the child as running, and a bare `wait "$pid"` blocks until every other child of
   the shell ends. A group signal (Bazel's timeout) ends such children at the same moment.
   `packages/envoy/scripts/dev-stack.sh`'s `running_child` was written after the same loss.

## Solution

- Close every window, not only the long wait: run the script's body as a bash process of its own
  that the top level only waits for (`wait -n -p` in a loop), with the traps that decide the status
  on the top level. A signal there sends the body TERM, which bash never holds for a command, and
  the top level ends with that signal's status once the body has cleaned up. The top level stops
  waiting once the kernel no longer names it the body's parent, so a lost body exit cannot hold it.
  A start-up command substitution the body runs was the next window: held open across a SIGINT,
  the previous form of the script dropped it, started readiness and ended 0.
- Wait for the event and for the deadline in `wait -n -p`, with the deadline a process of its own
  (`sleep 180 &`). A trapped signal ends the `wait` builtin at once, and a trap already pending when
  it starts ends it too (bash's wait.def, `first_pending_trap`). Refuse bash older than 5.1, which
  has no `-p`.
- Launch the jobs and run the `wait -n` in one `{ … }` compound command, which bash reads whole, so
  behaviour 3 cannot drop a job before the wait.
- In cleanup, signal and wait for a child only while `/proc/PID/stat` still names this shell its
  parent, read in the shell itself (no command substitution), so a lost exit (behaviour 4) neither
  blocks the cleanup nor signals a pid another process took. Forced with a `waitpid` wrapper
  preloaded into the target that raises SIGTERM just after the bound was reaped: the guarded
  cleanup ended 143 in 3 s with its record kept; a bare `wait` hung until the watchdog killed it.

## Prevention

- A test of a signal must put the signal where the race needs it. The suite's BASH_ENV seam
  (`wrapper-sleep.sh` in `dispatch-browser-shard-suite.test.sh`) holds a command substitution of the
  target's body open, its output closed, until the test has signalled, and marks the hold only once
  the body's `/proc` state is `S`. An earlier form of the seam held the readiness poll so: main's
  script failed that INT case 20 of 20 runs, the readiness fix 0 of 20.
- Any bash script that traps INT and then runs foreground commands can drop a SIGINT sent to it
  alone during one of them. Keep such commands out of the shell whose traps decide the outcome.
