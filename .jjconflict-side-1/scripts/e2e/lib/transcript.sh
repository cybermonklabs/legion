# shellcheck shell=bash
# A stage proof's transcript. Sourced by the entry script before its first output, never run.
#
# transcript_to FILE sends the calling shell's stdout and stderr to FILE as well as to whatever read
# stdout before, so every line of the run is kept whoever is reading. It opens FILE for append
# first, in the calling shell, and returns that open's failure, which names FILE, before it moves
# either stream: the tee opens FILE in a process of its own, whose failure no caller sees, so a run
# would otherwise go on to its PASS with no transcript of it.
#
# The tee shares the driver's process group. A signal to the group (Ctrl-C, a closed pane,
# timeout's TERM) would end it before cleanup writes, and cleanup's first write would then die of
# SIGPIPE, so tee ignores the signals a driver traps and outlives the driver's last line. It ignores
# SIGPIPE as well, so a reader that goes first (a supervised launcher's own tee, stopped with the
# run) costs tee that one output. Without it, a group TERM after the reader had gone would end a
# driver with a TERM trap before its EXIT trap ran: bash writes its Terminated notice for the
# interrupted command to the dead pipe first, even when cleanup itself writes nothing. The trap
# carries SIGPIPE rather than `tee -p`, because busybox tee rejects -p.
#
# GNU tee stops once every output has failed (coreutils 9.4 tee.c:280, :317), and never reopens one
# (:215). With the reader gone, one ENOSPC on the transcript would end it for good, and cleanup's
# commands would die on their next write. /dev/null is an output that never fails, so GNU tee keeps
# draining the driver's output. busybox tee keeps writing every output and reports errors only at
# EOF, so it picks the transcript up again once its disk has room.
#
# The tee must outlive the run's sweeps, which end every process that carries the run's mark
# (marked_processes, lib/process-tree.sh). The caller marks its run (export LEGION_E2E_RUN) after
# this call, so the tee, which takes the caller's environment as it stands now, carries no mark,
# whatever FILE and the caller's working directory are.
#
# transcript_close closes the calling shell's stdout and stderr and waits for the tee transcript_to
# started there to end, which it does at EOF, once it has written every line the shell wrote. A
# shell's exit waits for no process substitution, so a subshell that called transcript_to and then
# exits can leave its tee still writing its last lines, and its parent, whose own output goes to
# the same reader, can print its next line before them: the reader's last line is then the
# subshell's, not the parent's verdict. So a subshell whose parent prints after it calls
# transcript_close once it has written its last line, and exits; the shell has no stdout or stderr
# after the call. transcript_to keeps the tee's pid, the process substitution's $!, in
# transcript_pid for it. The wait ends with the tee and ignores the tee's status: it orders the
# shell's last lines before its parent's next one, and the run's PASS or FAIL line stays the
# verdict. A command the shell left running with either stream holds the tee open, and the wait
# with it, until that command ends. This holds for a shell that exits on its own: in one that a
# signal (TERM, INT or HUP) ended, bash no longer counts the tee as its child when the EXIT trap
# runs, so the wait returns at once with status 127, and the shell's last lines can still reach the
# reader after its parent's next one.
transcript_to() {
  : >>"$1" || return
  exec > >(trap '' HUP INT TERM PIPE && exec tee -a "$1" /dev/null) 2>&1
  transcript_pid=$!
}

transcript_close() {
  exec >&- 2>&-
  wait "$transcript_pid" || :
}
