#!/usr/bin/env bash
# Tests for `dispatch-browser-run-reads.sh`, the two reads dispatch-browser.yaml's merge job
# makes of its own run: the jobs of this attempt, which the merge job's readings name legs from,
# and the line that says a blob download could not be completed.
#
# Each case writes the jobs a stand-in `gh` serves one page per request, and which requests it
# refuses, then runs the real script with the stand-in first on PATH and reads the file it wrote,
# the arguments the stand-in recorded and the lines the script printed.
# The stand-in also follows `--paginate`, so the reverted whole-list read can be driven by the
# same cases. The ladder's waits are the case's own, `retry_seconds` seconds for the first and
# twice that for the second, which `fixture` resets to
# 0. A stand-in `sleep` records each wait the ladder asks for through the `sleep` on PATH, and
# the cases read those records, not how long the drive took: two cases set the knob to 1 and read
# the waits 1 s and 2 s, or 1 s. The control runs the drive of a gh answering at once under
# strace and holds it to none of the calls TIMED_WAITS lists, the census of the kernel's calls
# that wait out a time their caller gives them, arm a clock their caller sets, or wait for a
# signal or a lock (a futex, an fcntl or an ioctl counted only where it waits, leases or sets a
# terminal's attributes or a timed break). A `sleep` by any path, a `read -t`, a timed futex or
# futex_wait, semtimedop, mq_timedreceive, io_uring, a timerfd, alarm and pause, flock, a lock
# wait by fcntl, any setsockopt (SO_RCVTIMEO, SO_LINGER and the rest) and a terminal's VTIME set
# by any of its setters each make one. The waits the comment above TIMED_WAITS names as not
# seen - a `timeout N cmd` wait, which makes only the calls the drive's own `timeout` bounds
# make, a blocking call a timer_create timer or a process outside the drive's tree ends, a timer
# the kernel keeps itself (TCP's SYN and retransmission timers), and a busy loop in user space -
# make none.
#
# NO CASE REACHES THE NETWORK: every case is files, a stand-in gh, a stand-in `timeout` that
# four cases opt into call by call and that otherwise execs the real one, a stand-in `sleep` that
# records and returns, and the script.
#
# Run from anywhere: .github/scripts/dispatch-browser-run-reads.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
# The fixtures are built in command substitutions, and bash does not carry errexit into one on
# its own: without this, a page that failed to build is read anyway and the case reports on
# whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
read_script="$script_dir/dispatch-browser-run-reads.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

run_attempt=4
# The id of the job that calls dispatch-browser.yaml, which every `jobs` drive passes: only the
# jobs named `<caller> / <job>`, or `<outer> / <caller> / <job>` under one outer job's name, are
# that lane's.
caller=dispatch-browser

mkdir -p "$work/bin" "$work/calls"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
# The stand-in. It records the whole argument list of every call, one file per call, so a case
# can hold the route to the attempt endpoint, and answers from the files the case wrote: it
# refuses its first \`refuse\` calls with \`stderr\` on its own stderr and prints \`page.json\`
# for the calls after those. A case whose attempts are refused for different reasons writes
# \`stderr.<n>\` for the n-th call, counting from 0, and that file answers in place of
# \`stderr\` for that call alone.
#
# A case that writes \`kill-wrapper.<n>\` asks the timeout stand-in to kill its direct parent,
# the browser bash wrapper, only after joining the real timeout/helper subtree. This stages a
# missing wrapper status after gh has finished, not an arbitrary mid-gh death. Ordinary timeout
# calls exec. The kill counter counts timeout calls from 0, one per page request.
# The script's stderr/status files count attempts from 1. Gh stderr fixtures still count gh
# calls from 0, so a timeout answered without gh moves only that numbering.
# A failed kill emits the explicit staging diagnostic and exits 70.
#
# \`gh api rate_limit\`, which gh-read.sh's wait reads a spent budget's reset from, is answered
# apart: it prints \`reset\` (what gh's \`--jq\` would print, the reset of a budget at 0, or 0) and
# is recorded under \`rate-calls\`, not \`calls\`, so it neither counts as an attempt nor moves the
# per-call files above.
#
# A case that writes run-jobs.json supplies the full attempt; otherwise page.json supplies
# one page. Each request is recorded by page number. refuse-every refuses every nth request,
# and refuse-page refuses that page until refuse-page-times refusals have been made.
# Without the latter file that page is always refused. A page that would hold more than 50 of
# run-jobs.json's jobs is refused with \`gh: Server Error (HTTP 502)\` on every call, as GitHub
# refused each page of 100 of the 122 jobs of run 46179591750 in the merge jobs of its attempts
# 2, 3 and 4. --paginate follows pages internally, stopping at the first refusal, as gh does.
set -euo pipefail
if [ "\${1:-}" = api ] && [ "\${2:-}" = rate_limit ]; then
  n=\$(find "$work/rate-calls" -maxdepth 1 -type f | wc -l)
  printf '%s\n' "\$*" > "$work/rate-calls/call.\$n"
  cat "$work/reset"
  exit 0
fi
calls=\$(find "$work/calls" -maxdepth 1 -type f | wc -l)
printf '%s\n' "\$*" > "$work/calls/call.\$calls"
if [ "\$((calls + 1))" -le "\$(cat "$work/refuse")" ]; then
  if [ -f "$work/stderr.\$calls" ]; then
    cat "$work/stderr.\$calls" >&2
  else
    cat "$work/stderr" >&2
  fi
  exit 1
fi
paginate=false
slurp=false
for arg in "\$@"; do
  case \$arg in --paginate) paginate=true ;; --slurp) slurp=true ;; esac
done
route=\${@: -1}
per_page=\${route##*per_page=}
per_page=\${per_page%%&*}
page=1
[[ \$route != *'&page='* ]] || page=\${route##*&page=}
answered=""
while :; do
  request=\$(find "$work/requests" -maxdepth 1 -type f | wc -l)
  printf '%s\n' "\$page" > "$work/requests/request.\$request"
  refused=false
  if [ -f "$work/refuse-every" ] && [ \$(((request + 1) % \$(cat "$work/refuse-every"))) -eq 0 ]; then
    refused=true
  fi
  if [ -f "$work/refuse-page" ] && [ "\$page" -eq "\$(cat "$work/refuse-page")" ]; then
    seen=\$(cat "$work/page-refusals")
    if [ ! -f "$work/refuse-page-times" ] || [ "\$seen" -lt "\$(cat "$work/refuse-page-times")" ]; then
      printf '%s\n' "\$((seen + 1))" > "$work/page-refusals"
      refused=true
    fi
  fi
  if [ "\$refused" = true ]; then
    echo "gh: Server Error (HTTP 502)" >&2
    exit 1
  fi
  if [ -f "$work/run-jobs.json" ]; then
    if [ "\$per_page" -gt 50 ] && [ "\$(jq length "$work/run-jobs.json")" -gt 50 ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    fi
    answer=\$(jq -c --argjson per "\$per_page" --argjson page "\$page" '
      {total_count: length, jobs: .[(\$page - 1) * \$per:\$page * \$per]}' "$work/run-jobs.json")
  else
    answer=\$(cat "$work/page.json")
  fi
  answered+="\$answer"$'\n'
  if [ "\$paginate" = false ] || [ \$((page * per_page)) -ge "\$(jq .total_count <<<"\$answer")" ]; then
    break
  fi
  page=\$((page + 1))
done
if [ "\$slurp" = true ]; then jq -s . <<<"\$answered"; else printf '%s' "\$answered"; fi
GH
chmod +x "$work/bin/gh"

# The real `timeout`, resolved before the stand-in below can shadow it: the stand-in execs it
# for every call no case asked it to stand in for. A host without `timeout` on PATH is refused
# here by name, because `type -P` answering nothing under `set -euo pipefail` ends this file at
# this line with no output at all - which tells such a host less than the failing cases naming
# `timeout: command not found` that it got before the stand-in existed.
real_timeout=$(type -P timeout) ||
  { echo "dispatch-browser-run-reads.test.sh needs timeout (GNU coreutils) on PATH" >&2
    exit 1; }

# The control's tracer, refused by name where there is none, in the shape of the guards above.
# GitHub's ubuntu-24.04-arm image, on which ci.yaml's test job runs this file, carries strace:
# that job's log read on 2026-11-21 (image version 20261116.188.1) holds `strace is already the
# newest version (6.8-0ubuntu2)`. So no step installs it, and an image without it fails here.
real_strace=$(type -P strace) ||
  { echo "dispatch-browser-run-reads.test.sh needs strace on PATH for its negative control" >&2
    exit 1; }
# The system calls the control's trace lists. They are the census of the kernel's x86_64, arm64
# and i386 syscall tables (torvalds/linux master c44104f3642d, read on 2026-11-21) for calls that
# wait out a time their caller gives them, arm a clock their caller sets, or wait for a signal or
# a lock, in three groups, with every other such call named below as unlisted and why.
#
# Calls that take a timeout of their own: nanosleep, clock_nanosleep, select (and i386's old
# select), _newselect (i386), pselect6, poll, ppoll, epoll_wait, epoll_pwait, epoll_pwait2,
# rt_sigtimedwait, futex, futex_wait (kernel 6.7), futex_waitv, semtimedop, mq_timedreceive,
# mq_timedsend, recvmmsg, io_getevents, io_pgetevents and io_uring_enter, with the i386 ABI's
# *_time64 names for the ones that have them. A sleep binary and bash's sleep builtin make
# clock_nanosleep or nanosleep, `read -t` makes pselect6, a thread or a helper waiting on a futex
# with a timeout makes futex. arm64 has no select, poll, epoll_wait, alarm or pause: on GitHub's
# ubuntu-24.04-arm runner (kernel 7.0.0-1017-azure, strace 6.8, 2026-11-21) glibc's alarm made
# setitimer and its pause made ppoll, and io_uring was allowed (io_uring_disabled 0): a 1 s
# io_uring_enter waited and ended ETIME there.
#
# Calls that arm a clock a later call waits out: timerfd_settime (a read of the timerfd waits),
# setitimer and alarm, sched_setattr (under SCHED_DEADLINE, sched_yield sleeps to the next
# period), io_uring_setup and io_uring_register, so that every use of io_uring, whose timeouts
# are its own (IORING_OP_TIMEOUT, a cancel with a timeout), is counted, and every setsockopt. Of
# socket(7) and tcp(7)'s options these set a time a later call waits out: SO_RCVTIMEO and
# SO_SNDTIMEO (recv, send, accept, connect), SO_LINGER (close and shutdown wait up to l_linger
# seconds for unsent data), SO_BUSY_POLL (a blocking recv, poll or epoll_wait busy-polls that
# many microseconds), TCP_USER_TIMEOUT (unacknowledged data ends the connection after that
# long), TCP_KEEPIDLE and TCP_KEEPINTVL (a silent peer ends a waiting recv after them),
# TCP_DEFER_ACCEPT (accept waits up to that long for data), TCP_LINGER2 and TCP_SYNCNT (the
# kernel's own FIN_WAIT2 and SYN timers). The drive makes no setsockopt at all, so the list
# counts every one rather than name the options one by one; i386 sets them through socketcall,
# whose subcall strace names setsockopt. Of the file and terminal options, every request that
# sets a terminal's attributes sets VTIME, which a later read of the terminal waits out: TCSETS,
# TCSETSW and TCSETSF (termios, as tcsetattr makes them), TCSETS2, TCSETSW2 and TCSETSF2
# (termios2), TCSETA, TCSETAW and TCSETAF (the legacy termio) and TCSETX, TCSETXW and TCSETXF
# (termiox) are the setters x86_64's and arm64's ioctl lists hold, the BSD TIOCSETP and TIOCSETN
# being absent from both. TCSBRKP and TCSBRK send a break that lasts a given number of
# deciseconds, or a fixed quarter second, and the call waits it out; TIOCSSERIAL sets a serial
# port's closing_wait, which a later close waits out. fcntl's F_SETLEASE makes another process's
# open or truncate of the file wait up to fs.lease-break-time for the holder. All of these are
# counted.
#
# Calls that wait for a signal or a lock and that the drive at this file's head makes none of:
# pause, flock, and fcntl or fcntl64 with F_SETLKW or F_OFD_SETLKW.
#
# Not listed, with why:
# - timer_create, timer_settime, rt_sigsuspend, sigsuspend (i386), wait4, waitid and waitpid
#   (i386): the drive's own `timeout` bounds arm their clock with timer_settime and wait in
#   rt_sigsuspend and wait4 (2, 2 and 40 of them traced at this head on 2026-11-21), so a
#   `timeout N cmd` wrapping a blocking command, or any blocking call a timer_create timer's
#   signal ends, makes only calls the drive makes too, and is not seen.
# - read, readv, pread64, preadv, preadv2, write and its kin, recvfrom, recvmsg, accept, accept4,
#   connect, sendto, sendmsg, sendmmsg, sendfile, splice, tee, vmsplice, msgrcv, msgsnd, semop,
#   getrandom and ptrace: they wait on a pipe, a socket, a device, a queue or another process,
#   and their caller gives them no time to wait out, and the drive makes reads and writes all the
#   time. Such a call can still wait out a timer the kernel keeps itself: a blocking connect to a
#   loopback listener whose accept queue is full waits out TCP's SYN retransmission timeout (1 s
#   at first), and a send waits out TCP's retransmission timer. Those kernel-internal timers are
#   a class no list of calls can see. In 3 traced runs on 2026-11-21 the drive made 8 connect
#   calls per run, all AF_UNIX to the absent nscd socket, non-blocking, none a TCP connect.
#   Another process in the drive's tree is traced under -f; one outside it, such as a network
#   peer, is not seen.
# - close and shutdown: they wait out SO_LINGER's time, and the setsockopt that set it is
#   counted; the drive closes files all the time.
# - restart_syscall: it resumes an interrupted wait, whose first call is already traced.
# - sched_yield and rseq_slice_yield: they give up the CPU and wait out no clock (sched_yield's
#   SCHED_DEADLINE case is sched_setattr's, above).
# - clock_gettime, clock_getres, gettimeofday, time, times, getitimer, timer_gettime,
#   timerfd_gettime, sched_rr_get_interval, clock_settime, clock_adjtime, adjtimex,
#   settimeofday, stime, utime, utimes, utimensat and futimesat, and their 64 and _time64 forms:
#   they read or set a clock or a file's times and wait for nothing.
# - prctl with PR_SET_TIMERSLACK lengthens a timed wait that is counted already; setrlimit and
#   prlimit64 with RLIMIT_CPU or RLIMIT_RTTIME signal after CPU time is used, which ends only a
#   busy loop (below). The drive's prlimit64 calls read RLIMIT_STACK, RLIMIT_NPROC and
#   RLIMIT_NOFILE.
# - A device's own ioctl requests that carry a timeout (SG_IO, USBDEVFS_BULK, I2C_TIMEOUT,
#   TIOCSRS485's delays and the like): no list can name every driver's requests. The drive's
#   ioctl calls are TCGETS, TIOCGPGRP and TIOCGWINSZ, and none of them sets a time.
# - i386's ipc and socketcall multiplexers need no names of their own: strace names their
#   subcalls (semtimedop, setsockopt), and the list matches those, as a 32-bit helper traced on
#   2026-11-21 showed.
# - A busy loop in user space, which spins on the clock with no system call. io_uring with
#   SQPOLL polled from user space is one, after an io_uring_setup the list counts.
#
# A regex, so strace matches only the calls the host's architectures have. What the trace
# establishes is that the drive made none of these calls, counted as timed_waits counts them, and
# no more. Every unlisted case named above can still wait unseen: a blocking call a timer_create
# timer's signal ends, which its caller gave a time through timer_settime, a `timeout N cmd`, a
# process outside the traced tree, a device's own timed ioctl request and a busy loop; so can a
# timer the kernel keeps itself (TCP's SYN and retransmission timers and the like). No check here
# reads elapsed time to make up for those.
TIMED_WAITS='/^(nanosleep|clock_nanosleep(_time64)?|select|_newselect|pselect6(_time64)?|poll|ppoll(_time64)?|epoll_wait|epoll_pwait|epoll_pwait2|rt_sigtimedwait(_time64)?|futex(_time64|_waitv|_wait)?|semtimedop(_time64)?|mq_timedreceive(_time64)?|mq_timedsend(_time64)?|recvmmsg(_time64)?|io_getevents|io_pgetevents(_time64)?|io_uring_setup|io_uring_enter|io_uring_register|timerfd_settime(64)?|setitimer|alarm|sched_setattr|setsockopt|pause|flock|fcntl(64)?|ioctl)$'

# timed_waits <trace>: the calls of a strace log the control counts, one per line. A call begins
# a line `<pid> <name>(`, where strace pads a short pid with spaces (`4     futex(`, as in a fresh
# PID namespace or on a runner whose pids are short), so the separator is any run of blanks; one
# another process's call interrupted goes on in a `<... name resumed>` line, which is no new call
# and is passed over. A futex, futex_time64, futex_wait or futex_waitv call counts only where its
# timeout argument is a struct, `{tv_sec=`: a lock's FUTEX_WAIT has NULL there and FUTEX_WAKE has
# no timeout at all. An fcntl or fcntl64 counts only where it is F_SETLKW (F_SETLKW64 on i386),
# F_OFD_SETLKW or F_SETLEASE, and an ioctl only where it is one of the terminal requests above
# (TCSET followed by S, A or X, TCSBRK, TCSBRKP or TIOCSSERIAL). Every call of the other names
# counts. The drive at this file's head makes none that counts: traced on 2026-11-21, in each of
# 3 runs it made 0 of every listed call but futex, fcntl and ioctl, 27 futex(FUTEX_WAKE_PRIVATE)
# calls, none of them timed, 51 fcntl calls (F_GETFD, F_SETFD, F_DUPFD, F_DUPFD_CLOEXEC and
# F_GETFL), none of them a lock wait or a lease, and 26 ioctl calls (TCGETS, TIOCGPGRP and
# TIOCGWINSZ), none of them a setter. A `/usr/bin/sleep 1` after gh answered made
# clock_nanosleep, a `read -t 1` on a FIFO pselect6, and a 1 s FUTEX_WAIT_PRIVATE futex with
# `{tv_sec=1, tv_nsec=0}`.
timed_waits() {
  { grep -E '^[0-9]+[[:space:]]+[a-z_0-9]+\(' "$1" || true; } |
    { grep -Ev '^[0-9]+[[:space:]]+(futex(_time64|_waitv|_wait)?|fcntl(64)?|ioctl)\(' || true; }
  grep -E '^[0-9]+[[:space:]]+futex(_time64|_waitv|_wait)?\(.*\{tv_sec=' "$1" || true
  grep -E '^[0-9]+[[:space:]]+fcntl(64)?\([^,]*, F_((OFD_)?SETLKW|SETLEASE)' "$1" || true
  grep -E '^[0-9]+[[:space:]]+ioctl\([^,]*, (TCSET[SAX]|TCSBRK|TIOCSSERIAL)' "$1" || true
}

# The stand-in `timeout`, beside the stand-in `gh` and opted into per call. It records the
# whole argument list of every call it is given but gh-read.sh's own rate_limit read (the last
# paragraph here), one file per call, whether or not it stands in for that call, so
# `timeout_calls` and `timeout_args` read the bound and the command that was wrapped in every
# drive in this file.
#
# Standing in is what is opt-in, and the reason is not the recording: a stand-in every case
# used would still catch a dropped bound through `timeout_calls`. It is that a call it stands
# in for exits at once without running gh - with 124, which is what the real timeout exits
# when its bound fires, or with whatever status the case asked for instead - and every other
# case in this file needs gh's answer: the page it writes, the stderr of the calls it refuses,
# the arguments it records.
#
# A case asks for call `<n>` to be stood in for by writing `$work/stub-timeout.<n>`, counting
# from 0. The stand-in is called once per page request; in the single-page cases below that
# is once per attempt, whether it stands in, joins a kill branch, or execs.
# An empty file is the bound firing, which is 124, and a file holding a status is answered with
# that status instead, which is how the case about an attempt exiting 127 is staged.
#
# The stand-in gh's `stderr.<n>` counts from 0 too and counts something else - gh's own calls,
# which hold no call for an attempt this stand-in answered itself. So `stderr.<n>` names gh's
# own n-th call rather than attempt n + 1, and in a case that mixes the two the two
# numberings drift apart. `fixture` removes those files again, and a call no file was written
# for runs the real timeout this execs, so that attempt's gh is bounded as the script asked.
#
# gh-read.sh's own rate_limit read is not a jobs request. An unread refusal can trigger that
# probe; this stand-in supplies no SDK headers. It goes to the real timeout unrecorded, and
# the stand-in gh answers it apart.
cat > "$work/bin/timeout" <<TIMEOUT
#!/usr/bin/env bash
set -euo pipefail
if [ "\${2:-} \${3:-} \${4:-}" = "gh api rate_limit" ]; then
  exec $real_timeout "\$@"
fi
calls=\$(find "$work/timeout-calls" -maxdepth 1 -type f | wc -l)
printf '%s\n' "\$*" > "$work/timeout-calls/call.\$calls"
if [ -f "$work/kill-wrapper.\$calls" ]; then
  wrapper=\$PPID
  status=0
  $real_timeout "\$@" &
  child=\$!
  wait "\$child" || status=\$?
  if ! kill -9 "\$wrapper"; then
    echo "dispatch-browser-run-reads.test.sh could not stage a killed wrapper: the kill of" \
      "the wrapper this stand-in was run by failed, so what follows is this harness failing" \
      "and not the script" >&2
    exit 70
  fi
  exit "\$status"
fi
if [ ! -f "$work/stub-timeout.\$calls" ]; then
  exec $real_timeout "\$@"
fi
answered=\$(cat "$work/stub-timeout.\$calls")
exit "\${answered:-124}"
TIMEOUT
chmod +x "$work/bin/timeout"

# The stand-in `sleep`, which the ladder in gh-read.sh calls between attempts. It records the
# seconds of each call, one file per call, and returns at once: what the cases read is the wait
# the ladder asked for, not how long it took, so no case waits it out. The cases about the waits
# read these records and not the drive's wall-clock time, which a loaded host stretches. Two
# checks here held a drive to at most 1 s of SECONDS: measured 2026-11-21 on a shared 288-CPU dev
# box, one of them failed in an unforced run with nothing wrong in the script, and with each `cat`
# delayed both did.
cat > "$work/bin/sleep" <<SLEEP
#!/usr/bin/env bash
set -euo pipefail
calls=\$(find "$work/sleep-calls" -maxdepth 1 -type f | wc -l)
printf '%s\n' "\$*" > "$work/sleep-calls/call.\$calls"
SLEEP
chmod +x "$work/bin/sleep"

# The stand-in for the runner's per-job process, which gh-read.sh reads the job's start off: bash
# under the name Runner.Worker (drive_limited runs the script under it).
ln -s "$(type -P bash)" "$work/bin/Runner.Worker"

# page <id>|<name>|<conclusion>...: the one page the stand-in answers each page request with,
# its `total_count` the number of jobs given. `run_attempt` is in each job because the jobs API
# puts it there; nothing in the script reads it any more, which is what the entries this writes
# are held against.
page() {
  jq -n '{total_count: ($ARGS.positional | length),
    jobs: [$ARGS.positional[] | split("|")
      | {id: (.[0] | tonumber), name: .[1],
         conclusion: (if .[2] == "null" then null else .[2] end), run_attempt: 2}]}' \
    --args "$@" > "$work/page.json"
}

# happy_page: one attempt of a run of this lane, as the jobs API names it. A called workflow's
# job is named `<the caller's job> / <this job>`, with its matrix leg in brackets after it, and
# the caller's own jobs are in the same list: `lint` and `dispatch-multiprocess`, which no
# caller's prefix names. The fixture also holds both callers' jobs under the same job names
# to prove the read keeps them apart, including caller names that share a prefix.
happy_page() {
  page "10|dispatch-browser / binaries|success" \
    "11|dispatch-browser / shard-share (1)|success" \
    "12|dispatch-browser / shard-share (2)|failure" \
    "13|dispatch-browser / alone-share (webkit-alone)|success" \
    "14|dispatch-browser / multiprocess|skipped" \
    "15|dispatch-browser / merge|null" \
    "16|lint|success" \
    "17|dispatch-multiprocess|success" \
    "18|dispatch-browser / visual|failure" \
    "21|dispatch-browser / dashboard|failure" \
    "19|dispatch-browser-pr / shard-share (1)|failure" \
    "20|dispatch-browser-pr / merge|null"
}

# outer_page: one attempt of a run in which ci.yaml is itself a called workflow, as the jobs API
# named run 46163941895's when the approval job of the Large PR lanes workflow called ci.yaml, so
# every job of the run was named under `approval / `, ci.yaml's own as `approval / <job>` or
# `approval / <job> / <its job>` and this workflow's as `approval / <caller> / <job>`. Beside this
# lane's jobs it holds sibling callers' legs and the pull-request lane's ask-card job under the
# same outer name. Those jobs hold the filter to the caller's whole segment even when another
# caller's name starts with this lane's.
# One leg has two outer names, deeper than the filter reads, as a separate isolation control.
outer_page() {
  page "30|approval / dispatch-browser / binaries|success" \
    "31|approval / dispatch-browser / shard-share (1)|success" \
    "32|approval / dispatch-browser / shard-share (2)|failure" \
    "33|approval / dispatch-browser / alone-share (webkit-alone)|success" \
    "34|approval / dispatch-browser / multiprocess|success" \
    "35|approval / dispatch-browser / embedder|success" \
    "36|approval / dispatch-browser / visual|failure" \
    "37|approval / dispatch-browser / merge|null" \
    "38|approval / changes|success" \
    "39|approval / dispatch-multiprocess / dispatch-multiprocess|success" \
    "40|approval / dispatch-browser-pr / shard-share (1)|failure" \
    "41|approval / dispatch-browser-pr / merge|null" \
    "46|approval / dispatch-browser-pr / ask-card|failure" \
    "42|approval / dispatch-references / shard-share (1)|failure" \
    "43|approval / dispatch-references / merge|null" \
    "44|approval / ci-ok|null" \
    "45|approval / nightly / dispatch-browser / shard-share (3)|failure"
}

# fixture <refused calls> [<stderr of a refused call>]: a fresh call log and no out-file, a
# stand-in that refuses that many calls and then answers, and the happy page for the answer. It
# also puts the ladder's wait back to 0, so a case that does not ask for one waits not at all
# and the three that do set `retry_seconds` themselves after calling it. Any per-call `stderr.<n>`
# an earlier case wrote goes with it, so one case's faults never answer another's call, and so
# do the stand-in `timeout`'s per-call `stub-timeout.<n>` and `kill-wrapper.<n>` files and its own
# call log, and the stand-in `sleep`'s call log, and the job list, the request log and the page
# refusals a case wrote for the stand-in, so a later case is answered from its own pages.
fixture() {
  rm -rf "$work/calls" "$work/out.json" "$work/timeout-calls" "$work/sleep-calls" "$work/rate-calls" "$work/requests"
  rm -f "$work"/stderr.* "$work"/stub-timeout.* "$work"/kill-wrapper.* "$work/run-jobs.json" \
    "$work/refuse-every" "$work/refuse-page" "$work/refuse-page-times"
  mkdir -p "$work/calls" "$work/timeout-calls" "$work/sleep-calls" "$work/rate-calls" "$work/requests"
  printf '0\n' > "$work/page-refusals"
  printf '%s\n' "${1:-0}" > "$work/refuse"
  printf '%s\n' "${2:-HTTP 502}" > "$work/stderr"
  printf '0\n' > "$work/reset"
  retry_seconds=0
  happy_page
}

# drive <argument>...: the real script with the stand-in first on PATH. Sets `out` to its
# combined output and `status` to its exit code. Not a subshell, so both survive the call.
drive() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GITHUB_RUN_ATTEMPT=$run_attempt GH_RETRY_SECONDS=$retry_seconds "$read_script" "$@" 2>&1)
  status=$?
  set -e
}

# drive_limited [NAME=value...] -- <argument>...: drive, under a stand-in for the runner's
# per-job process (bash under the name Runner.Worker, which gh-read.sh reads the job's start
# off), with the NAME=value pairs set and JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES unset
# unless a pair sets them, so a case decides the limit gh-read.sh's wait is held to.
drive_limited() {
  local -a assignments=()
  while [ "$1" != -- ]; do
    assignments+=("$1")
    shift
  done
  shift
  set +e
  out=$(env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES PATH="$work/bin:$PATH" GH_TOKEN=t \
    GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GITHUB_RUN_ATTEMPT=$run_attempt \
    GH_RETRY_SECONDS=$retry_seconds "${assignments[@]}" \
    "$work/bin/Runner.Worker" -c '"$@"; exit $?' worker "$read_script" "$@" 2>&1)
  status=$?
  set -e
}
rate_calls() { find "$work/rate-calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

calls() { find "$work/calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
args() { cat "$work/calls/call.0"; }
requested_pages() {
  local n=0 pages=""
  while [ -f "$work/requests/request.$n" ]; do
    pages+="${pages:+ }$(cat "$work/requests/request.$n")"
    n=$((n + 1))
  done
  echo "$pages"
}
timeout_calls() { find "$work/timeout-calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
timeout_args() { cat "$work/timeout-calls/call.0"; }
timeout_bounds() {
  local n=0 bound
  while [ -f "$work/timeout-calls/call.$n" ]; do
    read -r bound _ < "$work/timeout-calls/call.$n"
    printf '%s\n' "$bound"
    n=$((n + 1))
  done
}
entries() { jq -r 'length' "$work/out.json"; }
job_records() { jq -cS 'sort_by(.id)' "$work/out.json"; }
field() { jq -r --argjson id "$1" ".[] | select(.id == \$id) | $2" "$work/out.json"; }
errors() { grep -c '::error::' <<<"$out" || true; }
error_line() { grep '::error::' <<<"$out" || true; }
wrote_out_file() { [ -e "$work/out.json" ] && echo yes || echo no; }
# sleeps: the arguments of each call the ladder made to the stand-in `sleep`, in order and joined
# by `|`, so one call given two arguments (`1 2`) reads apart from two calls; nothing where it made
# none.
sleeps() {
  local n=0 waits=""
  while [ -f "$work/sleep-calls/call.$n" ]; do
    waits="$waits${waits:+|}$(cat "$work/sleep-calls/call.$n")"
    n=$((n + 1))
  done
  echo "$waits"
}

echo "case: this attempt's jobs become the four fields the readings consume"
fixture 0
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reports exactly this lane's eight job ids, each once" \
  "$(is "$(jq -c 'map(.id) | sort' "$work/out.json")" '[10,11,12,13,14,15,18,21]')"
check "each entry holds the four fields and no other" \
  "$(is "$(jq -r '.[0] | keys | join(",")' "$work/out.json")" "conclusion,id,leg,name")"
check "a shard job's id, name and conclusion travel unchanged" \
  "$(is "$(field 12 '"\(.id) \(.name) \(.conclusion)"')" '12 dispatch-browser / shard-share (2) failure')"
check "the alone job's too" \
  "$(is "$(field 13 '"\(.id) \(.name) \(.conclusion)"')" \
    '13 dispatch-browser / alone-share (webkit-alone) success')"
check "the first shard leg reads shard-1" "$(is "$(field 11 .leg)" shard-1)"
check "the second reads shard-2" "$(is "$(field 12 .leg)" shard-2)"
check "the alone leg reads alone-webkit-alone" "$(is "$(field 13 .leg)" alone-webkit-alone)"
check "the multiprocess leg reads multiprocess" "$(is "$(field 14 .leg)" multiprocess)"
check "and keeps its conclusion" "$(is "$(field 14 .conclusion)" skipped)"
check "the merge job carries a null leg" "$(is "$(field 15 .leg)" null)"
check "and its conclusion, which is null while it runs" "$(is "$(field 15 .conclusion)" null)"
check "the visual leg reads visual" "$(is "$(field 18 .leg)" visual)"
check "and keeps its conclusion, so reading three can name it when it is red" \
  "$(is "$(field 18 .conclusion)" failure)"
check "the binaries job is kept, with a null leg" "$(is "$(field 10 .leg)" null)"
check "and keeps its conclusion, so reading three can name a build that failed" \
  "$(is "$(field 10 .conclusion)" success)"
check "a failed dashboard producer is reported by name, not as a browser leg" \
  "$(is "$(field 21 '"\(.name) \(.conclusion) \(.leg)"')" 'dispatch-browser / dashboard failure null')"
check "the caller's own jobs are dropped" \
  "$(is "$(jq -r '[.[] | select(.id == 16 or .id == 17)] | length' "$work/out.json")" 0)"
check "and so are the other caller's" \
  "$(is "$(jq -r '[.[] | select(.id == 19 or .id == 20)] | length' "$work/out.json")" 0)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
immediate_jobs=$(job_records)

echo "case: the route is this run's attempt endpoint"
# The same drive: what the stand-in recorded is what the script asked GitHub for.
check "names this run's attempt" "$(contains "$(args)" "/attempts/$run_attempt/jobs")"
check "under this repository and run" "$(contains "$(args)" 'repos/o/r/actions/runs/41/')"
check "thirty to a page" "$(contains "$(args)" 'jobs?per_page=30')"
check "and holds no filter=all" "$(is "$(contains "$(args)" 'filter=all')" false)"
check "reads page one without gh following or slurping later pages" \
  "$(is "$(args)" 'api repos/o/r/actions/runs/41/attempts/4/jobs?per_page=30&page=1')"

echo "case: every job of the full lane that runs rows gets a leg"
fixture 0
page "1|$caller / binaries|success" \
  "2|$caller / dashboard|success" \
  "3|$caller / shard-share (1)|success" \
  "4|$caller / shard-share (2)|success" \
  "5|$caller / shard-share (3)|success" \
  "6|$caller / shard-share (4)|success" \
  "7|$caller / shard-share (5)|success" \
  "8|$caller / shard-share (6)|success" \
  "9|$caller / alone-share (chromium-alone)|success" \
  "10|$caller / alone-share (firefox-alone)|success" \
  "11|$caller / alone-share (webkit-alone)|success" \
  "12|$caller / alone-share (chromium-bus)|success" \
  "13|$caller / visual|success" \
  "14|$caller / embedder|success" \
  "15|$caller / multiprocess|success" \
  "16|$caller / merge|null"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reads all 16 jobs" "$(is "$(entries)" 16)"
check "six shard, four alone, visual, embedder and multiprocess jobs have 13 legs" \
  "$(is "$(jq '[.[] | select(.leg != null)] | length' "$work/out.json")" 13)"
check "only binaries, dashboard and merge have no leg, and each leg has its own name" \
  "$(is "$(jq -c 'sort_by(.id) | map(.leg)' "$work/out.json")" \
    '[null,null,"shard-1","shard-2","shard-3","shard-4","shard-5","shard-6","alone-chromium-alone","alone-firefox-alone","alone-webkit-alone","alone-chromium-bus","visual","embedder","multiprocess",null]')"

echo "case: an attempt of more jobs than a page: thirty to a page, and every page read"
# Run 46179591750, a pull request labelled full-ci, had 122 jobs to an attempt, and GitHub
# answered each read of them at 100 to a page with HTTP 502 in the merge jobs of attempts 2, 3
# and 4, so the merge job failed with every browser row passed. The stand-in pages this
# attempt's 122 jobs as GitHub does and refuses a page of more than 50 of them, so a read at 100
# to a page fails here as it failed there, and a read of the first page alone misses the lane's
# jobs on the pages after it: the lane's five are on pages 1 to 5 of 30.
fixture 0
jq -n '[range(1; 123) as $n | {id: $n, name: "ci job \($n)", conclusion: "success", run_attempt: 2}]
  | .[0].name = "dispatch-browser / binaries"
  | .[44].name = "dispatch-browser / shard-share (1)"
  | .[74] += {name: "dispatch-browser / shard-share (2)", conclusion: "failure"}
  | .[104].name = "dispatch-browser / alone-share (webkit-alone)"
  | .[121] += {name: "dispatch-browser / merge", conclusion: null}' > "$work/run-jobs.json"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reads all five pages, each once" "$(is "$(requested_pages)" '1 2 3 4 5')"
check "each page request gets only what remains of the attempt's thirty seconds" \
  "$(timeout_bounds | jq -s '. as $bounds | length == 5 and .[0] == 30 and all(range(1; length); . as $n | $bounds[$n] > 0 and $bounds[$n] < $bounds[$n - 1])')"
check "at thirty to a page" "$(contains "$(args)" 'jobs?per_page=30')"
check "writes the lane's five jobs, from the first page to the fifth, and no other" \
  "$(is "$(jq -r '[.[].id] | join(" ")' "$work/out.json")" '1 45 75 105 122')"
check "the shard leg on page 3 keeps its leg and its conclusion" \
  "$(is "$(field 75 '"\(.leg) \(.conclusion)"')" 'shard-2 failure')"
check "the alone leg on page 4 keeps its leg" "$(is "$(field 105 .leg)" alone-webkit-alone)"
check "and the merge job on page 5 is in it" "$(is "$(field 122 .name)" 'dispatch-browser / merge')"
check "prints no ::error:: line" "$(is "$(errors)" 0)"

echo "case: every third page request is refused, but answered pages survive the ladder"
fixture 0
jq -n '[range(1; 123) | {id: ., name: "dispatch-browser / binaries", conclusion: "success"}]' > "$work/run-jobs.json"
printf '3\n' > "$work/refuse-every"
drive jobs "$work/out.json" "$caller"
check "every-third-request control: the complete list succeeds" "$(is "$status" 0)"
check "every-third-request control: no successful page is fetched again" \
  "$(is "$(requested_pages)" '1 2 3 3 4 5 5')"
check "every-third-request control: every job arrives exactly once" \
  "$(is "$(jq -c 'map(.id)' "$work/out.json" 2>/dev/null || true)" "$(jq -c 'map(.id)' "$work/run-jobs.json")")"
check "every-third-request control: no refused-read error" "$(is "$(errors)" 0)"

echo "case: page three is refused on every try"
fixture 0
jq -n '[range(1; 123) | {id: ., name: "dispatch-browser / binaries", conclusion: "success"}]' > "$work/run-jobs.json"
printf '3\n' > "$work/refuse-page"
drive jobs "$work/out.json" "$caller"
check "a persistently refused page fails closed without an output file" \
  "$(is "$status:$(wrote_out_file)" '1:no')"
check "only the unread page is retried" "$(is "$(requested_pages)" '1 2 3 3 3')"
check "the refusal line still names attempt three and the same endpoint" \
  "$(is "$(error_line)" "::error::this run's jobs could not be read, so the legs this lane owed are unknown: of GET repos/o/r/actions/runs/41/attempts/4/jobs?per_page=30, attempt 3, which decided the failure, answered HTTP 502; the ladder made 3 attempts, all on run attempt 4. This error is a failed read of the jobs API, not a failed browser row. Re-running this job reads the list again.")"

echo "case: pages before a once-refused page are requested once"
fixture 0
jq -n '[range(1; 91) | {id: ., name: "dispatch-browser / binaries", conclusion: "success"}]' > "$work/run-jobs.json"
printf '3\n' > "$work/refuse-page"
printf '1\n' > "$work/refuse-page-times"
drive jobs "$work/out.json" "$caller"
check "the next attempt completes the list" "$(is "$status" 0)"
check "pages one and two are kept, page three retried, and no empty fourth page read" \
  "$(is "$(requested_pages)" '1 2 3 3')"
check "all ninety jobs arrive exactly once" \
  "$(is "$(jq -c 'map(.id)' "$work/out.json" 2>/dev/null || true)" "$(jq -c 'map(.id)' "$work/run-jobs.json")")"

echo "case: the other caller's merge job reads its own jobs alone"
# This fixture holds both caller names together. The pull-request caller's merge job must
# read its own legs and none of the full caller's, or it would name that caller's red leg
# as its own. The shared prefix does not make them the same caller.
fixture 0
drive jobs "$work/out.json" dispatch-browser-pr
check "exits 0" "$(is "$status" 0)"
check "writes that caller's two jobs and no other" "$(is "$(entries)" 2)"
check "its shard leg reads shard-1" "$(is "$(field 19 .leg)" shard-1)"
check "with its own conclusion" "$(is "$(field 19 .conclusion)" failure)"
check "and the full lane's shard-share (1) is not in it" "$(is "$(jq -r '[.[] | select(.id == 11)] | length' "$work/out.json")" 0)"

echo "case: under an outer job's name, the caller's legs are found, each with its leg"
# Run 46163941895's merge job, job 141044122226, failed on 2026-11-28 and took ci-ok with it,
# because the filter held each name to start with `<caller> / ` and every leg of that run started
# `approval / `: reading one found no shard or alone leg. The leg is read after the caller's
# segment, so it is the one the same job gets without the outer name.
fixture 0
outer_page
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "writes every job of this workflow under the outer name and no other" "$(is "$(entries)" 8)"
check "a shard job's id, name and conclusion travel unchanged" \
  "$(is "$(field 32 '"\(.id) \(.name) \(.conclusion)"')" \
    '32 approval / dispatch-browser / shard-share (2) failure')"
check "the first shard leg reads shard-1" "$(is "$(field 31 .leg)" shard-1)"
check "the second reads shard-2" "$(is "$(field 32 .leg)" shard-2)"
check "the alone leg reads alone-webkit-alone" "$(is "$(field 33 .leg)" alone-webkit-alone)"
check "the binaries job is kept, with a null leg" "$(is "$(field 30 .leg)" null)"
check "the multiprocess leg reads multiprocess" "$(is "$(field 34 .leg)" multiprocess)"
check "the embedder leg reads embedder" "$(is "$(field 35 .leg)" embedder)"
check "the visual job keeps its leg and its conclusion" \
  "$(is "$(field 36 '"\(.leg) \(.conclusion)"')" 'visual failure')"
check "the merge job is kept, with a null leg" "$(is "$(field 37 .leg)" null)"
check "ci.yaml's own jobs under the outer name are dropped" \
  "$(is "$(jq -r '[.[] | select(.id == 38 or .id == 39 or .id == 44)] | length' "$work/out.json")" 0)"
check "and so are the other two callers' jobs under the same outer name" \
  "$(is "$(jq -r '[.[] | select((.id >= 40 and .id <= 43) or .id == 46)] | length' "$work/out.json")" 0)"
check "and a leg named under two outer names" \
  "$(is "$(jq -r '[.[] | select(.id == 45)] | length' "$work/out.json")" 0)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"

echo "case: under the same outer name, the other caller's merge job reads its own jobs alone"
# The other side of the same page: dispatch-browser-pr's legs are found under `approval / ` too,
# and none of the full lane's, whose segment `dispatch-browser` only starts that caller's id.
fixture 0
outer_page
drive jobs "$work/out.json" dispatch-browser-pr
check "exits 0" "$(is "$status" 0)"
check "writes that caller's three jobs and no other" "$(is "$(entries)" 3)"
check "its shard leg reads shard-1" "$(is "$(field 40 .leg)" shard-1)"
check "its merge job carries a null leg" "$(is "$(field 41 .leg)" null)"
check "its ask-card job is kept, with a null leg and its conclusion" \
  "$(is "$(field 46 '"\(.leg) \(.conclusion)"')" 'null failure')"
check "and the full lane's shard-share (1) is not in it" \
  "$(is "$(jq -r '[.[] | select(.id == 31)] | length' "$work/out.json")" 0)"

echo "case: a project name holding a digit, a capital and a space is one leg"
# The capture takes any project that holds no `)`. It read `[a-z-]*` once, which silently
# dropped a project named with a digit or a capital, and a leg absent from reading one's list
# is a leg whose missing blob nothing reports.
fixture 0
page "21|dispatch-browser / alone-share (Edge 2 alone)|success"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reads one leg, not three" "$(is "$(entries)" 1)"
check "holding the project whole" "$(is "$(field 21 .leg)" 'alone-Edge 2 alone')"

echo "case: a project name holding a caller separator stays one normalized artifact key"
fixture 0
page "21|dispatch-browser / alone-share (Edge / 2 alone)|success"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reads one leg" "$(is "$(entries)" 1)"
check "holding the project whole" "$(is "$(field 21 .leg)" 'alone-Edge / 2 alone')"

echo "case: retired names, extra suffixes and sibling caller segments are not this lane's jobs"
fixture 0
page "1|dispatch-browser / shard (1)|failure" \
  "2|dispatch-browser / alone (webkit-alone)|failure" \
  "3|dispatch-browser / shard-share (1) extra|failure" \
  "4|dispatch-browser / alone-share (webkit-alone) extra|failure" \
  "5|dispatch-browser / shard-share (one)|failure" \
  "6|dispatch-browser / merge-references|failure" \
  "7|dispatch-browser / visual (1)|failure" \
  "8|dispatch-browser-sibling / shard-share (1)|failure" \
  "9|approval / dispatch-browser-pr / alone-share (webkit-alone)|failure" \
  "10|approval / nightly / dispatch-browser / shard-share (1)|failure" \
  "11|dispatch-browser / shard-share (1) / merge|failure" \
  "12|dispatch-browser / shard-share (1)|success"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "keeps only the exact renamed suffix under the exact caller" \
  "$(is "$(jq -c 'map(.id)' "$work/out.json")" '[12]')"
check "the artifact key stays shard-1" "$(is "$(field 12 .leg)" shard-1)"

echo "case: every attempt refused with HTTP 502"
fixture 3 "HTTP 502"
retry_seconds=1
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the endpoint it read" \
  "$(contains "$(error_line)" 'GET repos/o/r/actions/runs/41/attempts/4/jobs?per_page=30')"
check "the status gh last printed" "$(contains "$(error_line)" 'HTTP 502')"
check "the ladder's attempts and this run attempt" \
  "$(contains "$(error_line)" '3 attempts, all on run attempt 4')"
check "and that this error is a failed read and not a failed row" \
  "$(contains "$(error_line)" 'This error is a failed read of the jobs API, not a failed browser row\. Re-running this job reads the list again\.$')"
check "nor that no row failed, which this job did not read" \
  "$(is "$(contains "$(error_line)" 'no row of the suite failed')" false)"
check "every attempt's gh output still reaches the log" \
  "$(is "$(grep -c '^HTTP 502$' <<<"$out" || true)" 3)"
check "and the ladder waited 1 s and then 2 s" "$(is "$(sleeps)" "1|2")"

echo "case: a refusal gh printed no HTTP status for"
# A resolution failure prints no status line, and a line that named one anyway would send a
# reader looking for a 502 that never happened.
fixture 3 "could not resolve host: api.github.com"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "which names the exit status and says gh printed none" \
  "$(contains "$(error_line)" 'exited 1, printing no HTTP status')"
check "and names no status of its own" \
  "$(is "$(contains "$(error_line)" 'HTTP [0-9][0-9][0-9]')" false)"
check "while gh's own words reach the log" \
  "$(contains "$out" '^could not resolve host: api.github.com$')"

echo "case: an earlier attempt answered a status and the last attempt did not"
# The ladder's three attempts need not fail for one reason: during the 2026-11-08 incident the
# jobs API answered 502 and GitHub's hosts were also refusing connections, and a refused
# connection prints no status at all. The line reports the attempt that decided the failure,
# which is the last one, so it must not hand that attempt a status an earlier attempt
# answered: a reader sent to GitHub's API health by a 502 that did not decide the failure is
# exactly the mis-reading this lane's messages exist to end.
fixture 3 "error connecting to api.github.com"
printf '%s\n' 'gh: Server Error (HTTP 502)' > "$work/stderr.0"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "does not hand the deciding attempt a status only an earlier one answered" \
  "$(is "$(contains "$(error_line)" 'decided the failure, answered HTTP 502')" false)"
check "says that attempt exited with no status of its own" \
  "$(contains "$(error_line)" 'decided the failure, exited 1, printing no HTTP status')"
check "and names the earlier attempt that was answered one, with its own attempt number" \
  "$(contains "$(error_line)" 'where attempt 1 answered HTTP 502')"
check "while every attempt's own words still reach the log" \
  "$(contains "$out" '^gh: Server Error (HTTP 502)$')"
check "the later attempts' too" \
  "$(is "$(grep -c '^error connecting to api.github.com$' <<<"$out" || true)" 2)"

echo "case: an attempt the 30 s bound ended is reported as a timeout and not as a bare refusal"
# The stand-in answers 124 at once without gh, so this case costs none of the 90 s a hanging gh
# under the real bound would. These count/argument checks fail if the production bound is
# dropped (the stand-in is never called) or changed (the recorded bound is no longer 30).
# The gh here would answer, so the bound is the only thing that can fail this drive.
# The killed-wrapper cases opt into the same timeout boundary, where the stand-in joins the
# real helper before killing its captured direct parent.
#
# All three calls are asked for, so every attempt ends at the bound and the line has one thing
# to say about all three. That is why this case alone holds nothing about which attempt the
# line read: with every attempt the same, a script reading `status.1`, or reading a 124 on any
# attempt as the deciding one, answers the same words. The cases after this one are where
# the attempts differ.
fixture 0
touch "$work/stub-timeout.0" "$work/stub-timeout.1" "$work/stub-timeout.2"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "with thirty seconds for the first request" \
  "$(jq -n --arg bound "$(cut -d' ' -f1 <<<"$(timeout_args)")" '$bound | tonumber | . == 30')"
check "and gh as the command it wraps" "$(is "$(cut -d' ' -f2 <<<"$(timeout_args)")" gh)"
check "which is this run's attempt read itself" \
  "$(contains "$(timeout_args)" '^[0-9.]* gh api repos/o/r/actions/runs/41/attempts/4/jobs?per_page=30&page=1$')"
check "so no gh call is made outside the bound" "$(is "$(calls)" 0)"
check "and the ladder's two waits are this case's 0 s" "$(is "$(sleeps)" "0|0")"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the bound that ended the attempt that decided the failure" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, stopped at its 30 s bound')"
check "and not the words an exit with no status of its own gets" \
  "$(is "$(contains "$(error_line)" 'printing no HTTP status')" false)"
check "and says nothing of the earlier attempts, which ended the same way" \
  "$(is "$(contains "$(error_line)" 'where attempt')" false)"

echo "case: the bound ended the first two attempts and the third answered a status"
# What the line reports is what the attempt that decided the failure did, and that attempt is
# the last one the ladder made. Here the first two calls are bounded and gh answers the third
# with HTTP 502, so a script that read the deciding attempt's words from `status.1`, or that
# took a 124 on any attempt as the one that decided, would call this read a timeout it was
# not. Both mutations were made of a scratch copy of the script on 2026-11-08: the copy
# reading `status.1` fails 8 checks and the copy taking a 124 on any attempt as the deciding
# one fails 3, all of them in this case. With this case and the one after it taken out of the
# file, measured the same day, the second copy fails nothing that is left, while the first is
# still caught in two later cases, failing 4 checks: two in the 127 case and two in the first
# killed-wrapper case.
fixture 3 "HTTP 502"
touch "$work/stub-timeout.0" "$work/stub-timeout.1"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "and gh runs only on the attempt the bound did not end" "$(is "$(calls)" 1)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the status the deciding attempt was answered" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, answered HTTP 502')"
check "and not saying that attempt stopped at the bound" \
  "$(is "$(contains "$(error_line)" 'decided the failure, stopped at its 30 s bound')" false)"
check "while the two that did stop at it are named, each with its own attempt number" \
  "$(contains "$(error_line)" \
    'where attempt 1 stopped at its 30 s bound and attempt 2 stopped at its 30 s bound')"

echo "case: the first two attempts answered a status and the bound ended the third"
# The reverse, and a shape the bound exists for rather than one this lane has measured: the
# jobs API answering 502 while a later attempt is left hanging until the bound ends it. The
# 2026-11-08 incident was not that shape - its three attempts failed on 502s in 17, 19 and 18
# seconds, which the script's own comment reads as answered rather than left hanging. The
# attempt the bound ended is the one that decided the failure, so the line must not hand it the
# status the earlier two were answered, and must still say what those two did, since they did
# something else.
fixture 3 "HTTP 502"
touch "$work/stub-timeout.2"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "and gh runs on the two the bound did not end" "$(is "$(calls)" 2)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the bound for the attempt that decided the failure" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, stopped at its 30 s bound')"
check "and not handing that attempt the status only the earlier two were answered" \
  "$(is "$(contains "$(error_line)" 'decided the failure, answered HTTP 502')" false)"
check "while those two are named with it, each with its own attempt number" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"

echo "case: the deciding attempt exited a status that is neither 1 nor 124"
# The third branch names the status it read rather than calling the attempt refused, and the
# statuses that are not 1 are the reason: `timeout` exits 127 where it could not run gh at all
# (`timeout: failed to run command 'gh'`) and the attempt exits 137 for a gh that was killed,
# and nothing refused anything in either. Every other case that reaches that branch exits 1,
# so without this one a script printing a fixed `exited 1, printing no HTTP status` passes the
# whole file: measured 2026-11-08, that copy fails 2 checks, both in this case, and with this
# case taken out of the file it fails none, which is what the file as it stands fails without
# this case too. The stand-in timeout answers with the status the case wrote in its file, 127
# here, and with 124 where a case wrote no status at all.
fixture 3 "HTTP 502"
printf '%s\n' 127 > "$work/stub-timeout.2"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "and gh runs on the two the stand-in did not answer for" "$(is "$(calls)" 2)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the status the deciding attempt exited" \
  "$(contains "$(error_line)" 'decided the failure, exited 127, printing no HTTP status')"
check "and not the 1 that the attempts gh refused exited" \
  "$(is "$(contains "$(error_line)" 'decided the failure, exited 1,')" false)"
check "nor the bound, which no call in this drive was answered with" \
  "$(is "$(contains "$(error_line)" 'stopped at its 30 s bound')" false)"
check "while the two that were answered a status are named with their own numbers" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"

echo "case: an attempt whose wrapper was killed leaves no exit status on record"
# The timeout stand-in waits for gh/helper completion, then kills its captured direct parent
# before the wrapper can record status. The quiet third gh writes an empty stderr file.
# This holds the missing-status description, not arbitrary death while gh is still running.
#
# The kill is held as well: the timeout stand-in captures its direct parent from `$PPID` in
# `wrapper`, waits for its real timeout/helper child, then calls `kill -9 "$wrapper"`.
# If that kill fails, the stand-in prints a staging diagnostic and exits 70. The wrapper then
# records that status, so the missing-status and staging checks fail.
#
# The attempt is still counted, because the wrapper counts it before it runs gh, so the line
# says three attempts and names the two that answered.
fixture 3 "HTTP 502"
: > "$work/stderr.2"
touch "$work/kill-wrapper.2"
drive jobs "$work/out.json" "$caller"
check "the harness staged the kill" \
  "$(is "$(contains "$out" 'could not stage a killed wrapper')" false)"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "says the deciding attempt left no exit status on record and printed no HTTP status" \
  "$(contains "$(error_line)" \
    'attempt 3, which decided the failure, left no exit status on record, printing no HTTP status')"
check "and names no exit status for it, there being none to name" \
  "$(is "$(contains "$(error_line)" 'decided the failure, exited')" false)"
check "nor hands it a status an earlier attempt was answered" \
  "$(is "$(contains "$(error_line)" 'decided the failure, answered HTTP 502')" false)"
check "while the two that were answered are named, each with its own attempt number" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"
check "and the attempt the wrapper never finished is still counted" \
  "$(contains "$(error_line)" 'the ladder made 3 attempts')"

echo "case: a killed wrapper whose gh had printed a status before it died"
# The other half of that shape. The wrapper dies with no `status.<n>` written either way, but
# here gh had already put `HTTP 503` on the stderr the redirection made, so that attempt is
# described from its own stderr and the fourth branch is not what it gets. This case is what
# holds the order of those two reads: measured 2026-11-08, a copy of describe_attempt asking
# whether the status file is missing before it greps the stderr calls this attempt one that
# left no exit status on record, and fails 2 checks, both in this case.
#
# The order is held only while the kill reaches the wrapper. A kill that failed leaves the
# `HTTP 503` in `stderr.3` and a 70 in `status.3`, and the line still reads `answered HTTP
# 503`, so this case holds the staging twice over: that the stand-in printed none of its own
# words, and that nothing echoed `stderr.3` to the log, which the wrapper does after gh
# returns and a killed wrapper never reaches.
fixture 3 "HTTP 502"
printf '%s\n' 'gh: Server Error (HTTP 503)' > "$work/stderr.2"
touch "$work/kill-wrapper.2"
drive jobs "$work/out.json" "$caller"
check "the harness staged the kill" \
  "$(is "$(contains "$out" 'could not stage a killed wrapper')" false)"
check "and the killed wrapper never echoed the stderr its gh had written" \
  "$(is "$(grep -c '^gh: Server Error (HTTP 503)$' <<<"$out" || true)" 0)"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "reads the deciding attempt from the stderr its gh had written" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, answered HTTP 503')"
check "rather than from the status file nothing wrote" \
  "$(is "$(contains "$(error_line)" 'decided the failure, left no exit status')" false)"
check "while the two earlier attempts keep the status they were answered" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"
check "and the attempt the wrapper never finished is still counted" \
  "$(contains "$(error_line)" 'the ladder made 3 attempts')"

for capture in api-404 pages-json-404-slurp; do
  echo "case: permanent browser read emits one failure with no output ($capture)"
  fixture 1
  # Route-pairing variant: unchanged captured SDK bytes answer the counted consumer command.
  # A second command would receive happy_page.
  cp "$script_dir/testdata/gh-read/$capture.stderr" "$work/stderr.0"
  drive jobs "$work/out.json" "$caller"
  check "reader normalizes its result to 1" "$(is "$status" 1)"
  check "one command and no budget probe or pause" "$(is "$(calls)|$(rate_calls)|$(sleeps)" '1|0|')"
  check "no output file" "$(is "$(wrote_out_file)" no)"
  check "one contextual error" "$(is "$(errors)" 1)"
  check "failure context names this attempt's jobs route" "$(contains "$(error_line)" 'of GET repos/o/r/actions/runs/41/attempts/4/jobs?per_page=30, attempt 1')"
done

echo "case: refused once, answered on the second attempt"
fixture 1
retry_seconds=1
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "tried twice" "$(is "$(calls)" 2)"
check "the retry returns the same job records as an immediate answer" \
  "$(is "$(job_records)" "$immediate_jobs")"
check "with its legs" "$(is "$(field 13 .leg)" alone-webkit-alone)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
check "and waited the ladder's first second" "$(is "$(sleeps)" 1)"

echo "case: the negative control, a gh that answers at once"
# The two cases above read the waits the ladder asked of `sleep`, and this one holds that a gh
# answering at once makes the drive make none of the calls TIMED_WAITS lists, as timed_waits
# counts them. A wait the stand-in does not record - a sleep binary by its absolute path,
# `read -t`, a timed futex or futex_wait, semtimedop, mq_timedreceive, io_uring_enter with a
# timeout, a timerfd, alarm and pause, flock, an F_OFD_SETLKW lock wait, SO_RCVTIMEO, a close that
# waits out SO_LINGER, a terminal read that waits out a VTIME set by TCSETS, TCSETA or TCSETS2,
# any of them after the answer, of any length - makes one, so the drive runs under strace and
# timed_waits must find none. The waits the comment above TIMED_WAITS names as not seen pass. The
# knob is 100000 and the real `timeout 120` still bounds the drive, so a wait the size of the
# knob also ends it with 124.
fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
  GITHUB_RUN_ATTEMPT=$run_attempt GH_RETRY_SECONDS=100000 "$real_strace" -f -qq -e signal=none \
  -e trace="$TIMED_WAITS" -o "$work/waits" "$real_timeout" 120 "$read_script" jobs "$work/out.json" "$caller" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "calls gh once" "$(is "$(calls)" 1)"
check "and asks sleep for no wait" "$(is "$(sleeps)" "")"
waits=$(timed_waits "$work/waits")
check "and makes none of the calls the trace lists" "$(is "$(grep -c . <<<"$waits" || true)" 0)"
[ -z "$waits" ] || sed 's/^/    traced: /' <<<"$waits"

echo "case: timed_waits reads a trace line whatever the padding of its pid and the ABI's names"
# The parser of the control's trace, on lines in the shape strace 6.8 writes. The pid-4 and pid-5
# lines were written in a fresh PID namespace on this file's x86_64 box, where strace pads a
# one-digit pid with blanks (`4     futex(`), the *_time64, _newselect, i386 multiplexer and
# fcntl64 F_SETLKW64 and F_SETFD ones by a 32-bit helper; the pid-2149, 2156, 2164, 2178, 2224,
# 2229, 2234 and 2239 ones on GitHub's ubuntu-24.04-arm runner; the seven-digit ones on the x86_64
# box outside a namespace; all on 2026-11-21. The others are those lines with the pid re-padded or
# under the name i386 gives the call (fcntl64 with F_SETLKW), or a lock's NULL-timeout wait, a
# wake, a setsockopt of another option and a resumed call built in the same shape. Each `yes`
# line counts, each `no` line does not.
while IFS='|' read -r want line; do
  printf '%s\n' "$line" > "$work/trace-line"
  got=no
  [ -z "$(timed_waits "$work/trace-line")" ] || got=yes
  check "$want: $line" "$(is "$got" "$want")"
done <<'TRACE'
yes|4     futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|3278182 futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|4     futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0} <unfinished ...>
yes|5     clock_nanosleep(CLOCK_REALTIME, 0, {tv_sec=0, tv_nsec=10000000}, 0x7ffeea4c2ac0) = 0
yes|3662081 clock_nanosleep(CLOCK_REALTIME, 0, {tv_sec=1, tv_nsec=0}, 0x7fff1f4bea20) = 0
yes|27    pselect6(1, [0], NULL, NULL, {tv_sec=0, tv_nsec=999984000}, {sigmask=[CHLD], sigsetsize=8}) = 0 (Timeout)
yes|4     futex_waitv([{val=0, uaddr=0x7fff242ac83c, flags=FUTEX2_SIZE_U32|FUTEX2_PRIVATE}], 1, 0, {tv_sec=1403474, tv_nsec=902920133}, CLOCK_MONOTONIC) = -1 ETIMEDOUT (Connection timed out)
yes|4     clock_nanosleep_time64(CLOCK_MONOTONIC, 0, {tv_sec=0, tv_nsec=10000000}, NULL) = 0
yes|4     pselect6_time64(0, NULL, NULL, NULL, {tv_sec=0, tv_nsec=10000000}, NULL) = 0 (Timeout)
yes|4     ppoll_time64(NULL, 0, {tv_sec=0, tv_nsec=0}, NULL, 8) = 0 (Timeout)
yes|4     rt_sigtimedwait_time64([USR1], NULL, {tv_sec=0, tv_nsec=0}, 8) = -1 EAGAIN (Resource temporarily unavailable)
yes|4     futex_time64(0x804b010, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|3250631 futex_time64(0x804b010, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|4     _newselect(0, NULL, NULL, NULL, {tv_sec=0, tv_usec=10000}) = 0 (Timeout)
yes|4     semtimedop(21, [{sem_num=0, sem_op=-1, sem_flg=0}], 1, {tv_sec=1, tv_nsec=0}) = -1 EAGAIN (Resource temporarily unavailable)
yes|4     mq_timedreceive(3, 0x7ffe9d83f428, 8, NULL, {tv_sec=1795260801, tv_nsec=515330836}) = -1 ETIMEDOUT (Connection timed out)
yes|4     timerfd_settime(3, 0, {it_interval={tv_sec=0, tv_nsec=0}, it_value={tv_sec=1, tv_nsec=0}}, NULL) = 0
yes|4     alarm(1)                          = 0
yes|4     pause()                           = ? ERESTARTNOHAND (To be restarted if no handler)
yes|4     flock(4, LOCK_EX)                 = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|4     setsockopt(3, SOL_SOCKET, SO_RCVTIMEO_OLD, "\1\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0", 16) = 0
yes|4     setsockopt(3, SOL_SOCKET, SO_RCVTIMEO_OLD, "\1\0\0\0\0\0\0\0", 8) = 0
yes|4     semtimedop(47, [{sem_num=0, sem_op=-1, sem_flg=0}], 1, {tv_sec=0, tv_nsec=10000000}) = -1 EAGAIN (Resource temporarily unavailable)
yes|4     io_uring_enter(3, 0, 1, IORING_ENTER_GETEVENTS|IORING_ENTER_EXT_ARG, 0x7ffd7597e5e0, 24) = -1 ETIME (Timer expired)
yes|2224  io_uring_enter(3, 0, 1, IORING_ENTER_GETEVENTS|IORING_ENTER_EXT_ARG, 0xffffeaa74640, 24) = -1 ETIME (Timer expired)
yes|4     futex_wait(0x7ffd40f58180, 0, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, {tv_sec=1414019, tv_nsec=781690059}, CLOCK_MONOTONIC) = -1 ETIMEDOUT (Connection timed out)
yes|2229  futex_wait(0xffffcd665e70, 0, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, {tv_sec=774, tv_nsec=700571771}, CLOCK_MONOTONIC) = -1 ETIMEDOUT (Connection timed out)
yes|4     fcntl(4, F_OFD_SETLKW, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|2239  fcntl(4, F_OFD_SETLKW, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|4     fcntl64(4, F_SETLKW, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|4     sched_setattr(0, {size=56, sched_policy=SCHED_DEADLINE, sched_flags=0, sched_nice=0, sched_priority=0, sched_runtime=10000000, sched_deadline=1000000000, sched_period=1000000000, sched_util_min=0, sched_util_max=0}, 0) = -1 EPERM (Operation not permitted)
yes|4     setsockopt(4, SOL_SOCKET, SO_LINGER, {l_onoff=1, l_linger=1}, 8) = 0
yes|4     setsockopt(3, SOL_TCP, TCP_USER_TIMEOUT, [1000], 4) = 0
yes|4     setsockopt(3, SOL_SOCKET, SO_BUSY_POLL, [1000], 4) = 0
yes|4     setsockopt(3, SOL_SOCKET, SO_RCVBUF, [1024], 4) = 0
yes|4     ioctl(4, TCSETS, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ECHOE|ECHOK|ECHOCTL|ECHOKE, ...}) = 0
yes|4     ioctl(4, TCSETA, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|4     ioctl(4, TCSETAW, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|4     ioctl(4, TCSETS2, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|4     ioctl(4, TCSBRKP, 10)             = 0
yes|4     ioctl(4, TIOCSSERIAL)             = -1 ENOTTY (Inappropriate ioctl for device)
yes|2178  ioctl(4, TCSETA, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|2156  ioctl(4, TCSETAW, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|2149  ioctl(4, TCSETS2, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|2164  ioctl(4, TCSBRKP, 10)             = 0
yes|4     fcntl64(3, F_SETLKW64, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = 0
yes|4     fcntl(3, F_SETLEASE, F_RDLCK)     = 0
no|4     futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 2, NULL) = 0
no|2256817 futex(0x76abf580572c, FUTEX_WAKE_PRIVATE, 2147483647) = 0
no|4     futex(0x76abf580572c, FUTEX_WAKE_PRIVATE, 2147483647) = 0
no|4     futex_time64(0x804b010, FUTEX_WAIT_PRIVATE, 2, NULL) = 0
no|4     futex_time64(0x804b010, FUTEX_WAKE_PRIVATE, 2147483647) = 0
no|4     ioctl(4, TCGETS, {c_iflag=ICRNL|IXON, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|OPOST|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ISIG|ICANON|ECHO|ECHOE|ECHOK|IEXTEN|ECHOCTL|ECHOKE, ...}) = 0
no|4     ioctl(3, TIOCGPTN, [19])          = 0
no|4     ioctl(4, TCGETA, {c_iflag=ICRNL|IXON, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|OPOST|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ISIG|ICANON|ECHO|ECHOE|ECHOK|IEXTEN|ECHOCTL|ECHOKE, ...}) = 0
no|4     ioctl(4, TCGETS2, {c_iflag=ICRNL|IXON, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|OPOST|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ISIG|ICANON|ECHO|ECHOE|ECHOK|IEXTEN|ECHOCTL|ECHOKE, ...}) = 0
no|4     fcntl64(4, F_SETFD, FD_CLOEXEC)   = 0
no|4     futex_wait(0x7ffe02ed1ba0, 1, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, NULL, CLOCK_MONOTONIC) = -1 EAGAIN (Resource temporarily unavailable)
no|2234  futex_wait(0xffffc227b690, 1, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, NULL, CLOCK_MONOTONIC) = -1 EAGAIN (Resource temporarily unavailable)
no|4     fcntl(3, F_OFD_SETLK, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = 0
no|4     fcntl(0, F_SETFD, FD_CLOEXEC)     = 0
no|4     <... futex resumed>) = -1 ETIMEDOUT (Connection timed out)
no|3662081 <... clock_nanosleep resumed>0x7fff1f4bea20) = 0
TRACE

# RATE_LIMITED: the jobs read refused for the repository's spent API budget, as run 44995550797's
# merge job was at 07:10:31Z on 2026-11-22 (`gh: API rate limit exceeded for installation (HTTP
# 403)`), where main's ladder made its three attempts in seconds and decided the read failed. The
# read goes through gh_read and so through gh-read.sh's gh_wait_reset. The stand-in prints no
# SDK headers, so the helper reads the spent budget and its reset from `gh api rate_limit`,
# not from gh's words, and waits when the reset falls at least 30 s before the job's limit.
# The stand-in `sleep` records the wait and returns at once, so no case waits it out.
rate_limited="gh: API rate limit exceeded for installation (HTTP 403)"

echo "case: RATE_LIMITED, the reset before the job's limit: the read waits for it and answers"
fixture 1 "$rate_limited"
reset=$(($(date +%s) + 20))
echo "$reset" > "$work/reset"
drive_limited JOB_TIMEOUT_MINUTES=10 -- jobs "$work/out.json" "$caller"
wait_asked=$(sleeps)
check "exits 0" "$(is "$status" 0)"
check "reads the reset from the rate_limit route once" "$(is "$(rate_calls)" 1)"
check "calls the jobs route twice: refused, then answered" "$(is "$(calls)" 2)"
check "the read after the rate reset returns the same job records as an immediate answer" \
  "$(is "$(job_records)" "$immediate_jobs")"
check "logs the wait, naming the reset and the job's limit" \
  "$(contains "$out" "^::warning::the API budget is spent until $(utc "$reset"); waiting [0-9]* s for it, within this job's limit at ")"
check "asks sleep once, for the seconds to a second past the reset" \
  "$([[ $wait_asked =~ ^[0-9]+$ ]] && [ "$wait_asked" -ge 15 ] && [ "$wait_asked" -le 21 ] && echo true || echo false)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"

echo "case: RATE_LIMITED, the reset past the job's limit: the read fails by name at once"
fixture 3 "$rate_limited"
echo "$(($(date +%s) + 3600))" > "$work/reset"
drive_limited JOB_TIMEOUT_MINUTES=10 -- jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "calls the jobs route once: no ladder after a wait past the limit" "$(is "$(calls)" 1)"
check "asks sleep for nothing" "$(is "$(sleeps)" '')"
check "names the reset and the job's limit it falls past" \
  "$(contains "$out" "^::error::the API budget is spent until .*, past this job's limit at ")"
check "and the read's own line names the attempt that decided it" \
  "$(contains "$out" "attempt 1, which decided the failure, answered HTTP 403")"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"

echo "case: RATE_LIMITED, no limit set: no wait, and the ladder still makes its three attempts"
fixture 3 "$rate_limited"
echo "$(($(date +%s) + 3600))" > "$work/reset"
drive_limited -- jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "after the ladder's three attempts" "$(is "$(calls)" 3)"
check "each naming the limit it lacks" \
  "$(is "$(grep -c 'names no time limit to wait within' <<<"$out")" 3)"
check "asks sleep only for the ladder's two waits" "$(is "$(sleeps)" '0|0')"

echo "case: blobs-refused names the download step that failed and nothing beyond it"
# What this job knows of a refused blob download is which step failed and on which attempt.
# It does not know what the download action called: with no `github-token` the action lists
# over the internal Twirp `ListArtifacts` and GETs a signed blob-storage URL, which job
# 128735037875 of #2983 shows as `Redirecting to blob download url:
# https://<storage account>.blob.core.windows.net/actions-results/...` before its five-retry
# error (read 2026-11-08), and a digest mismatch fails the same step with no retry at all.
# So the line names no route and no retry count, and the drive gives the mode neither the
# repository nor the run id, which it no longer reads.
fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GITHUB_REPOSITORY='' GITHUB_RUN_ID='' \
  GITHUB_RUN_ATTEMPT=$run_attempt "$read_script" blobs-refused 2>&1)
status=$?
set -e
check "exits 0, since the download step already failed the job" "$(is "$status" 0)"
check "makes no request, so it needs no GH_TOKEN" "$(is "$(calls)" 0)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the step that failed" \
  "$(contains "$(error_line)" "the step .Download every leg's blob report. failed")"
check "the run attempt it failed on" "$(contains "$(error_line)" 'on run attempt 4')"
check "and that step's own error line as where the reason is" \
  "$(contains "$(error_line)" "that step's own error line in this job's log")"
check "and that this error is a failed read and not a failed row" \
  "$(contains "$(error_line)" "This error is a failed read of the run's artifacts, not a failed browser row\.$")"
check "nor that no row failed, which this job did not read" \
  "$(is "$(contains "$(error_line)" 'no row of the suite failed')" false)"
check "while naming no GET route at all" "$(is "$(contains "$(error_line)" 'GET ')" false)"
check "no retry count this job cannot see" \
  "$(is "$(contains "$(error_line)" 'retr')" false)"
check "and nothing about what a re-run would find on the run" \
  "$(is "$(contains "$(error_line)" 're-run')" false)"

echo "case: an environment variable the step did not set"
fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
  GITHUB_RUN_ATTEMPT='' "$read_script" jobs "$work/out.json" "$caller" 2>&1)
status=$?
set -e
check "fails the step" "$(is "$status" 1)"
check "names the variable" \
  "$(contains "$out" 'dispatch-browser-run-reads.sh needs GITHUB_RUN_ATTEMPT in its environment')"
check "makes no request" "$(is "$(calls)" 0)"
check "and writes no out-file" "$(is "$(wrote_out_file)" no)"

fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN='' GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
  GITHUB_RUN_ATTEMPT=$run_attempt "$read_script" jobs "$work/out.json" "$caller" 2>&1)
status=$?
set -e
check "a jobs read without a token is refused by name too" "$(is "$status" 1)"
check "naming it" \
  "$(contains "$out" 'dispatch-browser-run-reads.sh needs GH_TOKEN in its environment')"
check "and makes no request" "$(is "$(calls)" 0)"

echo "case: a mode this script does not have"
fixture 0
drive rows "$work/out.json"
check "fails the step" "$(is "$status" 1)"
check "names what it was given" "$(contains "$out" 'It was given: rows')"
check "and what it takes" \
  "$(contains "$out" 'dispatch-browser-run-reads.sh jobs <out-file> <job>')"
check "makes no request" "$(is "$(calls)" 0)"

fixture 0
drive jobs
check "a jobs call naming no out-file fails too" "$(is "$status" 1)"
check "naming what it was given" "$(contains "$out" 'It was given: jobs$')"
check "and makes no request" "$(is "$(calls)" 0)"

fixture 0
drive jobs "$work/out.json"
check "a jobs call naming no caller fails too" "$(is "$status" 1)"
check "naming what it was given" "$(contains "$out" "It was given: jobs $work/out.json\$")"
check "and makes no request" "$(is "$(calls)" 0)"
check "and writes no out-file" "$(is "$(wrote_out_file)" no)"

summary "dispatch-browser-run-reads.sh reads this run's attempt"
