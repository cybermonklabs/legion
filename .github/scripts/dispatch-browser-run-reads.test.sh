#!/usr/bin/env bash
# Tests the retry waits without comparing elapsed wall-clock time.
# A stand-in sleep records the ladder's waits; the immediate-answer control is traced.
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
# Record each call and refuse the first calls the fixture names, then return its page.
# \`gh api rate_limit\` is recorded under \`rate-calls\`, not \`calls\`, so it counts as no attempt.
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
  cat "$work/stderr" >&2
  exit 1
fi
cat "$work/page.json"
GH
chmod +x "$work/bin/gh"

# Resolve timeout before the immediate-answer control starts.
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

# page <id>|<name>|<conclusion>...: the page the stand-in answers with. `--slurp` collects the
# pages into one array, so the answer is an array of page objects and each holds a `jobs` array.
# `run_attempt` is in each job because the jobs API puts it there; nothing in the script reads
# it any more, which is what the entries this writes are held against.
page() {
  jq -n '[{total_count: ($ARGS.positional | length),
    jobs: [$ARGS.positional[] | split("|")
      | {id: (.[0] | tonumber), name: .[1],
         conclusion: (if .[2] == "null" then null else .[2] end), run_attempt: 2}]}]' \
    --args "$@" > "$work/page.json"
}

# happy_page: one attempt's jobs, shared by the retry and immediate-answer drives.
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

# fixture <refused calls> [<stderr>]: reset the call and wait records and restore the same page.
fixture() {
  rm -rf "$work/calls" "$work/out.json" "$work/sleep-calls" "$work/rate-calls"
  mkdir -p "$work/calls" "$work/sleep-calls" "$work/rate-calls"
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

calls() { find "$work/calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
rate_calls() { find "$work/rate-calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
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

echo "case: the negative control, a gh that answers at once"
# The retry cases below read the waits the ladder asked of `sleep`, and this one holds that a gh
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

immediate_jobs=$(job_records)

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

for capture in api-404 pages-json-404-slurp; do
  echo "case: permanent browser read emits one failure with no output ($capture)"
  fixture 1
  # Route-pairing variant: unchanged captured SDK bytes answer the counted consumer command.
  # A second command would receive happy_page.
  cp "$script_dir/testdata/gh-read/$capture.stderr" "$work/stderr"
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

summary "dispatch-browser-run-reads.sh reads this run's attempt"
