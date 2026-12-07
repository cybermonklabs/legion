#!/usr/bin/env bash
# The fault rig of the download-retry, download-retry-images, download-retry-images-apk and
# download-retry-images-worker jobs of ci-job-download-retry.yaml (the Envoy, held-port, `browser`
# and `browser-apt` runs in the second, Envoy's and held-port's alpinelinux.org runs as one matrix
# in the third, and the worker image's runs as one matrix in the fourth): it starts
# .github/scripts/ci-fault-proxy.py in front of one step, reads the proxy's log after that step,
# and prints and checks what the retry did (dispatch://INFRA-1545, T7). Five verbs:
#
#   start <name> --mode <recover|stall> [--hosts <csv>] [--recover-after <s>] [--per-host-window]
#         [--coalesce-outage-gap <s>] [--bind <address>] [--attempt-log]
#       Starts a proxy of its own for the step that follows, waits for its port, and writes
#       `proxy`, `port`, `started` and `attempt_log` to $GITHUB_OUTPUT, so the step names the proxy
#       in its own `env:` and nowhere else. One proxy per step and not one per job, because a
#       recovery window is counted from the proxy's first moment: a second step under the first
#       step's proxy would run after the window closed and prove nothing. --per-host-window is
#       passed to the proxy as it is: each faulted host then gets a window of its own from its own
#       first request (ci-fault-proxy.py's header), which a sites run that faults one host needs.
#       --coalesce-outage-gap <s> is passed on as it is too, with --probe-host naming the probe's
#       host (`probe` below): the first request of a listed host opens an outage, the hosts first
#       reached while it is open join it, and a host first reached less than <s> seconds after it
#       ended is passed on. That is what an image build needs, since one retried call reaches its
#       later hosts only after its first ones recover. The gap goes into the state file, where
#       `report` reads it. The two flags are refused together, by name, and the second needs a
#       --hosts list.
#       --attempt-log names a file under this rig's state directory as `attempt_log`, empty
#       without the flag, for the site's step to pass on as CI_RETRY_ATTEMPT_LOG: the retry helpers
#       append a line there for each attempt they make (.github/scripts/ci-retry.sh's header), and
#       `report` reads from it which attempt passed.
#
#   report <name> --what <phrase> --outcome <the step's outcome> --attempts <n> --floor <s>
#          --budget <s> [--faulted <host>] [--build-log <file>]
#       Reads that proxy's log and says, in lines a person reading the run can count, which site
#       it was, how many attempts reached the proxy, the offset of each from the first, the
#       seconds between the first attempt and the last, the requests it passed on counted by
#       host, the requests it faulted counted by host with the second each host's first request
#       came after the proxy started, and the step's own elapsed seconds against its budget.
#       --faulted names the one host a run faults, and the site's own refused requests for it are
#       counted apart; a proxy started with --attempt-log has the site's attempt lines printed.
#       A proxy started with --coalesce-outage-gap has each outage it opened printed, and one line
#       for each host it decided on: the host, the second of its first request, the outage it
#       joined or `not faulted: after outage <N>, within <G> s`, and its faulted requests. A build
#       log, --build-log or else `build`'s own $state_dir/<name>.build.log where it exists, has
#       each retried call that failed an attempt printed with its RUN and the last attempt it
#       reached, read from the `retry: <what>: attempt <k> of <n> failed` lines the Dockerfiles'
#       inline retry() prints, and each RUN's count of `curl: (N)` lines. Then it checks what the
#       mode promises (below) and stops the proxy. The two counts by host and the hosts' decisions
#       are checked against nothing.
#
#   build <name|none> --file <Dockerfile> --tag <tag> [--build-arg K=V]... [--secret <spec>]...
#       `docker buildx build` of one committed Dockerfile, the file itself and never a copy of it,
#       with <name>'s proxy passed in as the build's http_proxy and https_proxy build arguments,
#       and `none` for a build that gets no proxy. Each inline retry() of the four Dockerfiles
#       prints `retry: <what>: attempt <k> of 5 failed` on stderr for each attempt that fails
#       (.github/scripts/check-download-retry.sh's CANONICAL, the one text the gate's rule 3 holds
#       every definition to), and those lines are what `report` reads. BuildKit's plain progress
#       goes to the job log and to $state_dir/<name>.build.log both, and the verb ends with
#       docker's own exit status.
#       The build is here, in a script, rather than in the job's `run:` because
#       .github/scripts/check-image-trigger-paths.sh refuses any image build it can read in a
#       run step and cannot be told otherwise, and docker/build-push-action — the one form it
#       reads — would then hold this job's trigger paths to everything the four builds read,
#       which is the wide filter the narrow gating exists to avoid. Nothing here pushes or logs in
#       to a registry. A faulted build exports nothing (`--output type=cacheonly`); the `none`
#       build alone is `--load`ed into the runner's own daemon, and the runner is discarded.
#       worker-image.yaml, browser-image.yaml and ci.yaml's envoy-smoke job are where these images
#       are built for real, through that action, and their triggers are what
#       check-image-trigger-paths.sh proves.
#
#   probe <name>
#       Two requests through that proxy, made before the site's own fetch and printed as the
#       pair they read: one to a host the fault names, which must be refused, and one to a host
#       off that list, which must be answered. Each is checked twice over — what the client read
#       (the HTTP status and the seconds it took) and whether the proxy logged a line for it at
#       all — and the verb fails the step, naming which of the two readings was wrong, when the
#       pair reads the other way round.
#
#       It exists because a bypass passes a fault drive in about no time while proving nothing.
#       A pod of this build carries `NO_PROXY=*` and `no_proxy=*`, which every client honouring
#       either one reads as "no host goes through the proxy": the site then fetches from the
#       real host, succeeds, and the report sees a step that never met the fault. The probe is
#       made the way the site makes its own fetch, with http_proxy and https_proxy and nothing
#       else, so whatever bypasses the site bypasses the probe — and a bypassed request leaves
#       no line in the proxy's log, which is the reading that catches it whatever caused it.
#       Both jobs clear the bypass for every step of the job (ci.yaml, "Clear the proxy bypass
#       this runner image may carry"); this verb is what proves the clearing worked, per site.
#
#       The faulted target is the first host of that proxy's own `--hosts`, so the probe reads
#       the fault the site will meet and not some other one; under --per-host-window and
#       --coalesce-outage-gap it is a name under that host instead (below). The unfaulted target
#       is that same host under the reserved `.invalid` suffix (RFC 2606): it is derived
#       from `--hosts` rather than named anew, it can never match the fault's list —
#       `github.com.invalid` neither equals `github.com` nor ends in `.github.com` — nobody
#       owns it, and no resolver answers for it, so only the proxy can answer it. Through the
#       proxy it reads HTTP 502 (the proxy's own answer, having failed to resolve it), and
#       through a bypass it reads nothing at all. A proxy started with an empty `--hosts` faults
#       every host, so it has no unfaulted host to read: there the verb says so and the faulted
#       reading stands alone.
#
#       The probe's own two requests are the proxy's first lines, and `report` leaves them out
#       of the site's counts: the state file carries the line count they reached. Under
#       --per-host-window a request opens the window of the host it names, so a probe of the
#       first entry by its bare name would open that host's window before the site runs, and a
#       site that first reached that host more than 60 s later would meet no fault at all. So
#       under that flag the faulted request names PROBE_LABEL under the first entry,
#       `download-retry-probe.github.com` for `github.com`: the entry covers it, so it is refused
#       as the site's host is, and no site fetches it, so the window it opens is its own, and each
#       host the site fetches gets its window from the site's own first request to it. Under
#       --coalesce-outage-gap the faulted request asks the same name, which `start` passed to the
#       proxy as --probe-host: the proxy answers that host 504 at every request and leaves it out
#       of every outage, which it opens, joins and logs no line of, so the probe leaves the
#       proxy's outages as it found them and outage 1 opens at the site's own first request.
#
#       Two things here are worth reusing in any fault rig, and both are about not depending on
#       a client's behaviour. Read every probe twice — what the client read, and whether the
#       proxy logged a line for the request at all. The second reading is the one that survives
#       a client nobody has thought of: a bypassed request leaves no line whatever caused it,
#       whether it was a variable, a client's own proxy configuration or a client honouring only
#       CONNECT. And derive the unfaulted control from the fault's own input rather than naming
#       a host of its own, so the control cannot drift from what it controls for: here both
#       targets come from the same `--hosts`, so a change to the fault moves the control with it
#       and no edit can leave them describing different things.
#
#   clear
#       Kills any proxy still running and refuses the job if a proxy variable carries a value in
#       its environment: the rig writes none to $GITHUB_ENV, so the steps after it — the ci-ok
#       report and the upload inside it — must see none. The one verb that names no proxy,
#       because it is about all of them. An emptied `no_proxy=` is not a proxy: it is how both
#       jobs clear the bypass above, so it is printed as accounted for rather than refused, and
#       the refusal is held to a variable that carries a value.
#
# What `report` checks, which is what each of the three modes claims:
#   recover  the step succeeded, the proxy refused at least one attempt (so the fault was in the
#            site's path at all) and passed at least one on (so the site recovered through the
#            same proxy), inside the budget. With --faulted, at least one of the site's own
#            requests for that host was refused (THE FAULTED-HOST CHECK): a run that faults one
#            host has met no fault without it, whatever the proxy refused the probe. With an
#            attempt log, one of its lines reads exit 0, an attempt failed before it, and none
#            reached --attempts (THE ATTEMPT CHECK): the call passed on a retry and with an
#            attempt to spare, where a call that passed at once met no fault it had to retry,
#            and one that passed on its last attempt would have failed had its fault lasted one
#            attempt longer. With a build log (`report` above), no retried call of the build
#            failed attempt n-1 of its n, so none ran its last attempt; no ladder printed `<what>
#            failed after <n> attempts`; and no RUN printed 7 `curl: (N)` lines that are not a
#            retry() attempt's own (THE ATTEMPT CHECK of an image build). A call that ran its
#            last attempt passed with none to spare or ran out, and the log cannot tell which.
#            curl's own --retry 7 ladders print one such line for each of their 8 attempts that
#            fails and are counted by RUN, which is exact for the two RUNs that hold them and
#            fails closed elsewhere (the comment above `report`'s reading of the log says why). A
#            build log that holds no attempt line and no `curl: (N)` line at all fails too, since
#            then the fault reached no retried call of the build.
#            One call that ran out is let through: an address of a fetch() that tries several
#            addresses in turn (the worker image's tar stage), on a host this arm did not fault
#            (the proxy refused or stalled no request of this site for it), where its RUN printed
#            that it moved on and a later address of the same call then passed with an attempt
#            to spare. A host down for hours that the proxy did not fault says nothing about
#            whether a ladder outlasted the injected minute
#            (dispatch://INFRA-1545/comment/86c10796-6529-433a-9625-cc7008282e1c). The report
#            names each such address in a line of its own, with its host, each failed attempt's
#            seconds and curl's error, and the host and attempt the later address passed on. An
#            address on a host this arm faulted, the last address of a fetch(), and an address
#            whose later address passed on its last attempt fail as any other call does.
#   stall    the step failed, which is the retry exhausting its five attempts against a host
#            that answers nothing; the proxy was reached at least once per attempt; the step
#            took at least --floor, the loop's own sleeps, so every attempt really happened
#            rather than the site failing fast on something else; and it ended inside --budget,
#            which is what a per-attempt bound buys — the step ends instead of consuming the
#            job. Each attempt's own duration is printed, against the bound, rather than
#            asserted: a client with a timeout shorter than the bound ends sooner and still
#            retries, and the budget above is what the check is for.
#   fail     the step succeeded and the proxy refused nothing at all, because the site never
#            asked the faulted hosts. That is the shape of a dependency the tree carries rather
#            than fetches: those hosts answer 504 for the whole step and the install does not
#            notice. A request to a host outside --hosts is passed on and counted, since an
#            install reads the npm registry whatever this proves.
#
# `report` refuses a site no `probe` ran for, whatever the mode: the pair a probe read is half
# the evidence a fault drive is read by, so a site that recorded none has none.
#
# Every path it writes goes under $RUNNER_TEMP (or $TMPDIR off a runner), and each name's state
# lives in a file of its own, so two sites in one job never read each other's proxy.
#
# Run from anywhere; the repository root is derived from this script's own path.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
state_dir="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/download-retry"

# The hosts `legion probe-image`'s TLS trust probe offers each client, which the image build's
# fault leaves alone: two chains it must refuse and the control it must accept. They are read
# from packages/daemon/internal/capabilities, which that command runs, and the `build` verb
# below says why a fault over them proves nothing and breaks the probe.
TRUST_PROBE_HOSTS="example.com,.example.com,we-have-a-problem.com,.we-have-a-problem.com"

# The probe's own bound, in seconds, for each of its two requests. A refusal under --mode
# recover or --mode fail is an immediate 504 and a pass is an immediate 502, so this bound is
# only ever spent under --mode stall, where spending it whole is the reading: a stalled request
# ends with no answer at all after the client's own bound, where a bypassed one is answered in
# about no time. Both requests are bounded, so a probe costs at most 2 x this, and that is the
# term each site's --budget in .github/workflows/ci-job-download-retry.yaml carries for it.
PROBE_BOUND=10

# RFC 2606's reserved suffix, which the probe hangs on a faulted host to make its unfaulted one.
# Nobody owns a name under it and no resolver answers for one, so only the proxy can answer a
# request for it, and a request that was not made through the proxy reads as nothing at all.
RESERVED_SUFFIX=".invalid"

# The label the probe puts before the first --hosts entry under --per-host-window and
# --coalesce-outage-gap (the probe paragraph of the header): a name the entry covers and no site
# fetches, so the window the probe's request opens is that name's own and never the window of a
# host the site reaches, and under the second flag the proxy's --probe-host, which no outage
# holds.
PROBE_LABEL="download-retry-probe"

die() {
  echo "::error::download-retry: $*" >&2
  exit 1
}

state_file() {
  printf '%s/%s.state\n' "$state_dir" "$1"
}

# state_read <file> <key>…: each named key of a proxy's state file, read as data into the
# caller's variable of that name, which the caller declares local. `start` writes the file as
# name=value lines and `probe` appends two, its probe_pair in single quotes, which are taken off
# here, so each variable holds what running the file as shell text gave it; a later line of a key
# wins, as it did then. A key the caller does not name, and a line of any other key, is passed
# over. The file is read rather than sourced because .github/scripts/check-download-retry.sh
# refuses a `.` or a `source` of any file but one of the tree, which a file written as the job
# runs is not (dispatch://INFRA-1545, round 42).
state_read() {
  local file=$1 key value
  shift
  while IFS='=' read -r key value; do
    case " $* " in
      *" $key "*) ;;
      *) continue ;;
    esac
    case $key in
      mode) mode=$value ;;
      hosts) hosts=$value ;;
      log) log=$value ;;
      proxy) proxy=$value ;;
      pid) pid=$value ;;
      started) started=$value ;;
      probe_lines) probe_lines=$value ;;
      probe_pair) value=${value#\'}; probe_pair=${value%\'} ;;
      per_host_window) per_host_window=$value ;;
      coalesce_gap) coalesce_gap=$value ;;
      attempt_log) attempt_log=$value ;;
    esac
  done < "$file"
}

# The docker bridge's gateway, which is the runner as a `RUN` of a build sees it: the build
# container's default route. Named rather than written as 172.17.0.1, which is only the usual
# value of a daemon's default pool.
docker_bridge_gateway() {
  local address
  address=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
  [ -n "$address" ] || die "the docker bridge names no gateway, so a build cannot reach the proxy"
  printf '%s\n' "$address"
}

# The host the probe's faulted request names under --per-host-window and --coalesce-outage-gap,
# which `start` passes to the proxy as --probe-host under the second: PROBE_LABEL under the first
# --hosts entry, its leading dot taken off.
probe_host_for() {
  local entry=${1%%,*}
  printf '%s.%s\n' "$PROBE_LABEL" "${entry#.}"
}

start() {
  local name=$1 mode="" hosts="" recover_after=60 per_host_window="" coalesce_gap="" bind=127.0.0.1
  local attempt_log=""
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --mode) mode=$2; shift 2 ;;
      --hosts) hosts=$2; shift 2 ;;
      --recover-after) recover_after=$2; shift 2 ;;
      --per-host-window) per_host_window=$1; shift ;;
      --coalesce-outage-gap) coalesce_gap=$2; shift 2 ;;
      --bind) bind=$2; shift 2 ;;
      --attempt-log) attempt_log="$state_dir/$name.attempts"; shift ;;
      *) die "start: unknown argument '$1'" ;;
    esac
  done
  [ -n "$mode" ] || die "start: --mode is required"
  # The flags that time a host's fault under --mode recover, each passed on as the proxy takes it.
  local window=() probe_host=""
  [ -z "$per_host_window" ] || window=(--per-host-window)
  if [ -n "$coalesce_gap" ]; then
    [ -z "$per_host_window" ] ||
      die "start: --coalesce-outage-gap gives the hosts of one call one outage they share and --per-host-window gives each host a window of its own: pass one of them"
    [ -n "$hosts" ] ||
      die "start: --coalesce-outage-gap needs --hosts: the probe's host is a name under its first entry, and with every host faulted any request would open an outage"
    probe_host=$(probe_host_for "$hosts")
    window=(--coalesce-outage-gap "$coalesce_gap" --probe-host "$probe_host")
  fi
  [ "$bind" != docker-bridge ] || bind=$(docker_bridge_gateway)

  mkdir -p "$state_dir"
  local log="$state_dir/$name.log" port_file="$state_dir/$name.port" port="" pid=""
  # An attempt log or a build log a step of an earlier run of this name left would be read as
  # this site's.
  rm -f "$log" "$port_file" "$state_dir/$name.build.log" ${attempt_log:+"$attempt_log"}
  # Each line of the proxy's log is stamped with the second it was written, which is what makes
  # the attempts countable afterwards: the proxy prints one line per request it refuses or
  # stalls, and the stamps turn those lines into a schedule. The stamping is a bash `read` loop
  # rather than an awk one, because mawk — the awk of the runner image and of this repository's
  # pods — holds its input in a block buffer, and a log that appears only once the proxy exits
  # is a log the step after it cannot read. $EPOCHSECONDS is bash's own clock, so no line costs
  # a process.
  (
    python3 "$root/.github/scripts/ci-fault-proxy.py" \
      --mode "$mode" --hosts "$hosts" --recover-after "$recover_after" "${window[@]}" \
      --bind "$bind" --port 0 --port-file "$port_file" 2>&1 \
      | while IFS= read -r line; do printf '%s %s\n' "$EPOCHSECONDS" "$line"; done > "$log"
  ) &
  local started
  started=$(date +%s)
  # The port file is written whole, by rename, before the proxy serves a request, and the
  # recovery window starts the moment it appears (ci-fault-proxy.py's header); under
  # --per-host-window the proxy's clock starts then, and each host's window at its first request,
  # and under --coalesce-outage-gap each outage at the request that opens it.
  local waited=0
  while [ ! -s "$port_file" ]; do
    sleep 0.1
    waited=$((waited + 1))
    [ "$waited" -lt 300 ] || { cat "$log" >&2 || true; die "start: the $name proxy reported no port in 30 s"; }
  done
  port=$(cat "$port_file")
  # The proxy announces its port before it logs the line that carries its pid, which `report`
  # stops it by, so the pid is waited for too rather than read from a log that is still empty.
  while [ -z "$pid" ]; do
    pid=$(awk '{ for (i = 1; i <= NF; i++) if ($i ~ /^pid=/) { sub(/^pid=/, "", $i); print $i; exit } }' "$log")
    [ -n "$pid" ] && break
    sleep 0.1
    waited=$((waited + 1))
    [ "$waited" -lt 300 ] || { cat "$log" >&2 || true; die "start: the $name proxy logged no pid in 30 s"; }
  done

  {
    echo "name=$name"
    echo "mode=$mode"
    echo "hosts=$hosts"
    echo "log=$log"
    echo "pid=$pid"
    echo "started=$started"
    echo "proxy=http://$bind:$port"
    echo "per_host_window=${per_host_window:+1}"
    echo "coalesce_gap=$coalesce_gap"
    echo "attempt_log=$attempt_log"
  } > "$(state_file "$name")"
  if [ -n "${GITHUB_OUTPUT:-}" ]; then
    {
      echo "proxy=http://$bind:$port"
      echo "port=$port"
      echo "started=$started"
      echo "attempt_log=$attempt_log"
    } >> "$GITHUB_OUTPUT"
  fi
  echo "download-retry: the $name fault proxy is http://$bind:$port (--mode $mode${per_host_window:+ $per_host_window}${coalesce_gap:+ --coalesce-outage-gap $coalesce_gap, its probe host $probe_host}, faulting ${hosts:-every host})${attempt_log:+, logging the attempts of its site to $attempt_log}"
}

# One request through the proxy, made the way the site makes its own fetch: the two variables
# the site's `env:` carries and nothing else, so whatever would carry the site past the fault
# carries this request past it too. Printed as `<status> <seconds>`, with a status of 000 where
# nothing answered at all. Its failure is the reading rather than a fault, so its error is
# silenced and its status consumed: the shape check-download-retry.sh reads as a probe, which is
# what keeps a reading of the fault out of every budget that runs this script.
through_proxy() {
  local proxy=$1 url=$2 reading
  reading=$(http_proxy="$proxy" https_proxy="$proxy" curl -sS --max-time "$PROBE_BOUND" \
    -o /dev/null -w '%{http_code} %{time_total}' "$url" 2>/dev/null || true)
  printf '%s\n' "${reading:-000 0}"
}

# One reading, in the words a person reading the run counts it in.
what_it_read() {
  if [ "$1" = 000 ]; then
    printf 'no answer at all, after %ss\n' "$2"
  else
    printf 'HTTP %s, after %ss\n' "$1" "$2"
  fi
}

# Whether a request spent its whole bound, which under --mode stall is the refusal itself: the
# proxy accepts the connection and sends nothing, so the client ends at its own bound. A
# bypassed request is answered in about no time, and the seconds are what tell the two apart.
spent_its_bound() {
  awk -v spent="$1" -v bound="$PROBE_BOUND" 'BEGIN { exit !(spent >= bound - 1) }'
}

# The line the proxy wrote for the request just made, or nothing where it wrote none. The log is
# `start`'s stamping loop, a line at a time, so a line lands a moment after the answer it belongs
# to and is waited for rather than missed; a request that never reached the proxy leaves none
# however long this waits, which is the reading that catches a bypass whatever caused it. A
# `window`, `outage` or `host` line is passed over: the proxy writes them as a faulted host's
# first request opens its window (--per-host-window), or opens an outage and decides the host
# (--coalesce-outage-gap), just before that request's own line, and waiting for that request's
# own line is what keeps it from being read as the line of the request made after it.
proxy_line_after() {
  local log=$1 skip=$2 waited=0 line=""
  while [ -z "$line" ] && [ "$waited" -lt 50 ]; do
    line=$(awk -v skip="$skip" 'NR > skip && $3 != "window" && $3 != "outage" && $3 != "host" { print; exit }' "$log")
    [ -n "$line" ] || sleep 0.1
    waited=$((waited + 1))
  done
  printf '%s\n' "$line"
}

probe() {
  local name=$1
  shift
  [ "$#" -eq 0 ] || die "probe: takes the proxy's name and nothing else"
  local file
  file=$(state_file "$name")
  [ -f "$file" ] || die "probe: no proxy named $name was started"
  local mode hosts log proxy per_host_window="" coalesce_gap=""
  state_read "$file" mode hosts log proxy per_host_window coalesce_gap

  local faulted control entry
  if [ -n "$hosts" ]; then
    entry=${hosts%%,*}
    entry=${entry#.}
    control="$entry$RESERVED_SUFFIX"
    # Under --per-host-window a name under the entry rather than the entry itself, so the window
    # this request opens is no host's the site reaches; under --coalesce-outage-gap the same
    # name, the proxy's --probe-host, which opens and joins no outage (the header's probe
    # paragraph).
    faulted=$entry
    [ -z "$per_host_window$coalesce_gap" ] || faulted=$(probe_host_for "$hosts")
  else
    # This proxy names no host, so it faults every one of them and has no unfaulted host left to
    # read. A name nobody owns is as faulted here as any other, and it is one no bypass can
    # answer for, since no resolver answers for it.
    faulted="every-host$RESERVED_SUFFIX"
    control=""
  fi

  echo "download-retry: the probe through the $name proxy, before the site (--mode $mode)"
  local problems=0
  probe_wrong() {
    echo "::error::download-retry: the probe before $name: $*" >&2
    problems=$((problems + 1))
  }
  local before reading code seconds line pair

  before=$(wc -l < "$log")
  reading=$(through_proxy "$proxy" "http://$faulted/")
  code=${reading%% *}
  seconds=${reading##* }
  line=$(proxy_line_after "$log" "$before")
  pair="the faulted host $faulted read $(what_it_read "$code" "$seconds")"
  echo "  $pair"
  echo "  the proxy's own line for it: ${line:-none at all}"
  if [ "$mode" = stall ]; then
    if [ "$code" != 000 ] || ! spent_its_bound "$seconds"; then
      probe_wrong "the faulted reading was wrong. This proxy accepts a connection for $faulted" \
        "and then sends nothing, so the request must end at its own ${PROBE_BOUND}s bound with no" \
        "answer; it read $(what_it_read "$code" "$seconds"). A faulted host that answers is the" \
        "proxy bypassed, which is what this probe is for: read no_proxy and NO_PROXY in this" \
        "job's environment, since either one set to a star sends every host past the proxy."
    fi
  elif [ "$code" != 504 ]; then
    probe_wrong "the faulted reading was wrong. This proxy answers HTTP 504 for $faulted, so the" \
      "request must be refused with one; it read $(what_it_read "$code" "$seconds"). A faulted" \
      "host that answers is the proxy bypassed, which is what this probe is for: read no_proxy" \
      "and NO_PROXY in this job's environment, since either one set to a star sends every host" \
      "past the proxy."
  fi
  if [ -z "$line" ]; then
    probe_wrong "the faulted reading was wrong: the proxy logged no line for the request to" \
      "$faulted, so that request was never made through it at all."
  fi

  if [ -n "$control" ]; then
    before=$(wc -l < "$log")
    reading=$(through_proxy "$proxy" "http://$control/")
    code=${reading%% *}
    seconds=${reading##* }
    line=$(proxy_line_after "$log" "$before")
    pair="$pair, and the unfaulted host $control read $(what_it_read "$code" "$seconds")"
    echo "  the unfaulted host $control read $(what_it_read "$code" "$seconds")"
    echo "  the proxy's own line for it: ${line:-none at all}"
    if [ "$code" = 000 ] || [ "$code" = 504 ]; then
      probe_wrong "the unfaulted reading was wrong. $control is off this proxy's --hosts, so the" \
        "proxy must answer it — HTTP 502, the answer it gives for a name nothing resolves —" \
        "rather than fault it; it read $(what_it_read "$code" "$seconds"). Nothing answering at" \
        "all is the request going nowhere near the proxy, and a 504 is the fault reaching a host" \
        "it was never given."
    fi
    if [ -z "$line" ]; then
      probe_wrong "the unfaulted reading was wrong: the proxy logged no line for the request to" \
        "$control, so that request was never made through it at all."
    fi
  else
    pair="$pair; this fault names no host, so every host is faulted and it has none to read unfaulted"
    echo "  no unfaulted host to read: this proxy's --hosts is empty, so it faults every host"
  fi

  [ "$problems" -eq 0 ] || exit 1
  echo "  the pair reads as it must, so this site's fetch meets the fault rather than the host"
  # What `report` prints beside its result, and the count of the log lines these two requests
  # left, which are the proxy's first and belong to no site.
  {
    printf 'probe_lines=%s\n' "$(wc -l < "$log")"
    printf "probe_pair='%s'\n" "$pair"
  } >> "$file"
}

report() {
  local name=$1 what="" outcome="" attempts=1 floor=0 budget=0 faulted="" build_log=""
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --what) what=$2; shift 2 ;;
      --outcome) outcome=$2; shift 2 ;;
      --attempts) attempts=$2; shift 2 ;;
      --floor) floor=$2; shift 2 ;;
      --budget) budget=$2; shift 2 ;;
      --faulted) faulted=$2; shift 2 ;;
      --build-log) build_log=$2; shift 2 ;;
      *) die "report: unknown argument '$1'" ;;
    esac
  done
  local file
  file=$(state_file "$name")
  [ -f "$file" ] || die "report: no proxy named $name was started"
  local mode log pid started probe_pair probe_lines attempt_log="" coalesce_gap=""
  state_read "$file" mode log pid started probe_pair probe_lines attempt_log coalesce_gap
  [ -n "${probe_pair:-}" ] ||
    die "report: no probe ran before $name's site, so this result would carry no reading of its own. Every fault drive records the pair a probe read through the proxy before the site (dispatch://INFRA-1545, the Verification document's proxy clauses): run \`download-retry-proof.sh probe $name\` in the step that starts the proxy."
  # The build's log, which `build` writes for this name; a site's step builds nothing, so it has
  # none and the attempt lines are not read at all.
  if [ -z "$build_log" ] && [ -f "$state_dir/$name.build.log" ]; then
    build_log="$state_dir/$name.build.log"
  fi
  [ -z "$build_log" ] || [ -f "$build_log" ] || die "report: --build-log names $build_log, and there is no such file"
  local now elapsed
  now=$(date +%s)
  elapsed=$((now - started))

  # The probe's own two requests are the proxy's first lines and belong to no site, so they are
  # left out of everything below: they would count as an attempt this site never made, and under
  # --mode fail — where the promise is that the proxy refused nothing — the probe's own refusal
  # would be read as the site fetching from a host the tree is supposed to carry.
  local site_log="$log.site"
  awk -v skip="${probe_lines:-0}" 'NR > skip' "$log" > "$site_log"

  local faults passes fault_count first last fault_line pass_line pass_hosts fault_hosts
  # One line per request the proxy refused or stalled, as offsets from the step's start, and the
  # same for the ones it passed on. An attempt may open more than one connection — a package
  # manager fetches in parallel — so these are requests, not attempts; the count below is held
  # to at least one per attempt, and the offsets are what a reader counts the attempts by.
  faults=$(awk -v t="$started" '$3 == "504" || $3 == "stall" { n++; if (n <= 40) printf "+%ds ", $1 - t }
                                END { if (n > 40) printf "and %d more", n - 40 }' "$site_log")
  passes=$(awk '$3 == "pass"' "$site_log" | wc -l)
  fault_count=$(awk '$3 == "504" || $3 == "stall"' "$site_log" | wc -l)
  first=$(awk -v t="$started" '$3 == "504" || $3 == "stall" { print $1 - t; exit }' "$site_log")
  last=$(awk -v t="$started" '$3 == "504" || $3 == "stall" { v = $1 - t } END { if (v != "") print v }' "$site_log")
  # The proxy's own words for this site's request, which a count cannot say: which host it was
  # asked for, and whether the 504 it injected answered a CONNECT or a plain request, since a
  # client retries the two differently.
  fault_line=$(awk '$3 == "504" || $3 == "stall" { print; exit }' "$site_log")
  pass_line=$(awk '$3 == "pass" || $3 == "502" { print; exit }' "$site_log")
  # The host a request's line names, which both counts by host below read: the host of a
  # CONNECT's `host:port`, of a plain request's absolute URI, or of a stall's bare host, without
  # its port.
  local request_host='function request_host(   target) {
                        target = $5
                        if ($4 != "CONNECT") { sub(/^[A-Za-z][A-Za-z0-9+.-]*:\/\//, "", target); sub(/\/.*$/, "", target) }
                        sub(/:[0-9]*$/, "", target)
                        return target
                      }'
  # The requests it passed on, counted by the host each one named, as
  # .github/workflows/ci-job-proof-sdk-offline.yaml's tally counts its own proxy's. It names every
  # host the proxy passed a request of this site on to, a faulted one after its window among
  # them, which the count alone does not: a host the site fetches from that --hosts leaves out
  # shows here by name. The lines are printed as the two above are, and checked against nothing.
  pass_hosts=$(awk "$request_host"' $3 == "pass" { print request_host() }' "$site_log" |
    LC_ALL=C sort | uniq -c | awk '{ printf "    %s %s\n", $1, $2 }')
  # The requests it faulted, counted the same way, each host with the second its first request
  # reached the proxy, counted from the proxy's start: what shows whether a host the site first
  # reached late met its fault at all. Under --per-host-window and --coalesce-outage-gap that
  # second is the proxy's own, from the line it writes at the host's first request, read from the
  # whole log, so a window opened before the site ran would show its true second; the probe's own
  # request names a host of its own under either flag (the header's probe paragraph), and only
  # the site's refused requests are counted, so the probe's host is never printed. The proxy
  # names that host lower-cased, so the request's host is too. With one window for every host a
  # faulted host's first request is its first refused one, as no request is refused after one is
  # passed, so it is that line's stamp. Printed beside the passes and checked against nothing.
  fault_hosts=$(awk -v t="$started" -v skip="${probe_lines:-0}" "$request_host"'
                  $3 == "window" { opened[$4] = $6; sub(/s$/, "", opened[$4]) }
                  NR > skip && ($3 == "504" || $3 == "stall") {
                    host = tolower(request_host())
                    count[host]++
                    if (!(host in first)) first[host] = $1 - t
                  }
                  END { for (host in count) print host, count[host], ((host in opened) ? opened[host] : first[host]) }' "$log" |
    LC_ALL=C sort | awk '{ printf "    %s %s, first request at %s s\n", $2, $1, $3 }')
  # The site's own refused requests for the one host a run faults, counted as the lines above
  # count them: the probe's two lines are out of the site's log, so its request is never one of
  # them (THE FAULTED-HOST CHECK, the header's `report` checks).
  local faulted_count=0
  if [ -n "$faulted" ]; then
    faulted_count=$(awk -v want="$faulted" "$request_host"'
                      ($3 == "504" || $3 == "stall") && tolower(request_host()) == tolower(want) { n++ }
                      END { print n + 0 }' "$site_log")
  fi
  # The site's attempt lines, `attempt <n> exit <status>` as the retry helpers write them under
  # CI_RETRY_ATTEMPT_LOG (THE ATTEMPT CHECK): the attempt that passed, and the highest attempt any
  # call of the step reached, since a second call that ran its ladder out is a call that passed
  # on no attempt to spare too.
  local attempt_lines="" passed_on="" highest=0
  if [ -n "$attempt_log" ]; then
    attempt_lines=$(cat "$attempt_log" 2> /dev/null || true)
    passed_on=$(awk '$1 == "attempt" && $3 == "exit" && $4 == "0" { print $2; exit }' <<<"$attempt_lines")
    highest=$(awk '$1 == "attempt" && $2 + 0 > n { n = $2 + 0 } END { print n + 0 }' <<<"$attempt_lines")
  fi
  # Under --coalesce-outage-gap, each outage the proxy opened, from its `outage <N> opened <t>s
  # after the proxy started, ending <u>s after` line, and each host it decided on, from the lines
  # it writes at that host's first request: `window <host> opened <t>s ...`, then `host <host>
  # joined outage <N>` or `host <host> not faulted: after outage <N>, within <G>s`. Each host
  # comes with the site's requests for it the proxy refused, counted from its 504 lines as the
  # counts above count them. The probe's host joins no outage and logs only its 504, so it is
  # never one of them. Hosts only, never a request's URL; printed and checked against nothing.
  local outages="" decided=""
  if [ -n "$coalesce_gap" ]; then
    outages=$(awk '$3 == "outage" && $5 == "opened" {
                     from = $6; to = $12; sub(/s$/, "", from); sub(/s$/, "", to)
                     printf "%soutage %s from %s s to %s s", (n++ ? "; " : ""), $4, from, to
                   }' "$log")
    decided=$(awk -v skip="${probe_lines:-0}" "$request_host"'
                $3 == "window" { opened[$4] = $6; sub(/s$/, "", opened[$4]) }
                $3 == "host" && $5 == "joined" { decision[$4] = "outage " $7 }
                $3 == "host" && $5 == "not" {
                  after = $9; gap = $11; sub(/,$/, "", after); sub(/s$/, "", gap)
                  decision[$4] = "not faulted: after outage " after ", within " gap " s"
                }
                NR > skip && $3 == "504" { count[tolower(request_host())]++ }
                END {
                  for (host in decision)
                    printf "%s\t    %s, first request at %s s, %s, %d request(s) faulted\n",
                      opened[host], host, opened[host], decision[host], count[host]
                }' "$log" |
      LC_ALL=C sort -t $'\t' -k1,1n | cut -f2-)
  fi
  # The build log's attempt lines (THE ATTEMPT CHECK of an image build, the header's `report`
  # checks). Each inline retry() of the Dockerfiles prints `retry: <what>: attempt <k> of <n>
  # failed` on stderr when an attempt fails, `<what> failed after <n> attempts (last exit <s>)`
  # when its last one does, and `retry: <what>: attempt <k> of <n> failed with an answer no retry
  # changes (exit <s>)` when an attempt meets an answer its RUN's `permanent` pattern names and is
  # the last (packages/daemon/docker/worker.Dockerfile, THE INLINE retry()). A fault lane injects
  # transient faults alone, so that last line is a failure of the check, by the call's name: the
  # call met an answer no retry changes and its RUN failed there. BuildKit's
  # plain progress writes each line a RUN prints as `#<step> <seconds> <text>`, and the RUN's own
  # header as `#<step> [<stage> k/m] RUN <command>`, whose command is the recipe's text, the
  # attempt line's echo among it. So an attempt line is read only where `retry: ` opens the text
  # after a step's number and seconds and `: attempt <k> of <n> failed` ends it: never in a
  # header line, never in a line with no step prefix, and never in the `+ echo ...` line the
  # shell's xtrace prints in a RUN under `set -x`. Each call is a step and a `what`, and its
  # reading is the highest k that failed: attempts 1 to k failed, so attempt k + 1 ran, unless k
  # was its last. Where k is n - 1 or more, attempt n of n ran, and the call passed with no
  # attempt to spare or ran out. Each step's stage and the first 80 characters of its header name
  # it in what this prints. A `what` can hold the URL it fetches (`"uv download from $u"`), so
  # every URL in a `what` or a header is printed as <url>.
  #
  # curl's own `--retry 7` ladders (the worker image's mise download and its notices stage's
  # reads) print no attempt line: under -sS curl prints one `curl: (N)` line for each attempt
  # that fails short of an answer and none for the one that passes. Those reads carry no `-f`, so
  # an HTTP status curl retries prints no line, but the lanes' fault is the proxy's refusal of
  # the CONNECT, which curl prints as `curl: (56)` for each attempt it meets. The log does not say
  # which call printed a line,
  # so they are counted by RUN, and 7 in one RUN fails. 7 is the limit because curl's own backoff
  # (1, 2, 4, 8, 16, 32 s) starts its 7th attempt about 63 s after its first, so one 60 s outage
  # costs a `curl --retry 7` call about 6 failed lines, under the limit; a 7th line means attempt
  # 8 of 8, its last, may have run. Counting by RUN is exact for those two RUNs: the mise download
  # is the one curl call of its RUN, and the notices stage's 24 calls run one after another
  # against one host. In a RUN where several curl calls fail it fails closed. A curl that retry()
  # wraps is -sS too, so each of its failed attempts prints a `curl: (N)` line, just before the
  # attempt line retry() prints for it. A `curl: (N)` line that is its step's line directly
  # before a `retry: <what>: attempt <k> of <n> failed` line of the same step, xtrace's `+ `
  # lines passed over, is that attempt's own failure, read above as its attempt line, and it is
  # counted apart and not toward the 7. Without that, the worker image's toolchain RUN, seven
  # retried curls whose hosts the worker arms' outages can fault, could print more than 7 and fail
  # a build whose retries held. No `curl --retry 7` of the tree runs inside retry().
  #
  # A fetch() that tries several addresses in turn (the worker image's tar stage) runs one
  # retry() call for each address, its `what` being `<name> from <url>`. When that call runs
  # out, fetch() prints `<word>: <name> did not download from <url> (exit <s>)` and tries the
  # next address; when one passes, it prints `<word>: <name> from <url>`. A host down for hours
  # that the proxy did not fault says nothing about whether a ladder outlasted the injected
  # minute, so an address that ran out, its attempt n of n failed or its ladder printed
  # `failed after`, is let through where all of these hold: the host of its URL is none this
  # arm faulted (faulted_set, each host with a request of this site that the proxy refused or
  # stalled, read as fault_hosts reads them); its step printed that it moved on from that URL;
  # and later in the same step a line names the same <name> from another URL whose own call
  # failed at most n - 2 of its n attempts, a call with no failed attempt counting as none, so
  # it passed with an attempt to spare. Such an address prints an S line in place of its F
  # lines: its step, its name, the host that ran out, each failed attempt's seconds and the
  # `curl: (N)` line just before it, and the host and the attempt the later address passed on.
  # Anything short of that keeps its F lines: an address on a faulted host; the last address of
  # a fetch(), which no later address follows; and an address whose later address passed on
  # its last attempt, which fails by its own F line too.
  #
  # Each line out of the awk opens with P, an attempt line to print, C, a count of curl's lines
  # to print, S, an address let through to print, or F, a failure for `fail` below.
  local build_read="" attempt_prints="" curl_counts="" spared_addresses="" attempt_failures="" faulted_set=""
  if [ -n "$build_log" ]; then
    faulted_set=$(awk -v skip="${probe_lines:-0}" "$request_host"'
                    NR > skip && ($3 == "504" || $3 == "stall") {
                      host = tolower(request_host())
                      if (!(host in seen)) { seen[host] = 1; printf " %s", host }
                    }' "$log")
    build_read=$(awk -v faulted_set="$faulted_set" '
      function where(step) {
        return "#" step " (" ((step in stage) ? stage[step] : "a step whose RUN header this log does not hold") ")"
      }
      function run_of(step) {
        return (step in head) ? head[step] : "its header is not in this log"
      }
      function plain(text) {
        gsub(/[A-Za-z][A-Za-z0-9+.-]*:\/\/[^ "]*/, "<url>", text)
        return text
      }
      function settle(step) {
        if (pending[step]) bare[step]++
        pending[step] = 0
      }
      function last_from(what,    i, at) {
        at = 0
        while ((i = index(substr(what, at + 1), " from ")) > 0) at += i
        return at
      }
      function host_of(url) {
        sub(/^[A-Za-z][A-Za-z0-9+.-]*:\/\//, "", url)
        sub(/\/.*$/, "", url)
        sub(/:[0-9]*$/, "", url)
        return tolower(url)
      }
      function excuse(call, n,    piece, cut, name, url, host, moved_on, j, land, later_url, later, k2, n2, a, list, sep, reason) {
        if (call in tried) return
        tried[call] = 1
        split(call, piece, SUBSEP)
        if (!(cut = last_from(piece[2]))) return
        name = substr(piece[2], 1, cut - 1); url = substr(piece[2], cut + 6); host = host_of(url)
        moved_on = piece[1] SUBSEP name SUBSEP url
        # The faulted-host guard: a host this arm faulted keeps its F lines.
        if (index(faulted_set " ", " " host " ")) return
        # The moved-on guard: the step printed that fetch() moved on from this URL.
        if (!(moved_on in moved)) return
        later_url = ""
        for (j = 1; j <= lands && later_url == ""; j++) {
          split(landed[j], land, SUBSEP)
          if (land[1] == piece[1] && land[2] == name && land[3] != url && land[4] + 0 > moved[moved_on] + 0) later_url = land[3]
        }
        # The later-success guard: a later address of the same call passed.
        if (later_url == "") return
        later = piece[1] SUBSEP name " from " later_url
        k2 = (later in failed) ? failed[later] : 0
        n2 = (later in of) ? of[later] : 0
        # The spare-attempt guard: that address failed at most n - 2 of its n attempts.
        if (k2 > 0 && k2 > n2 - 2) return
        list = ""; sep = ""
        for (a = 1; a <= n; a++) {
          if (!((call, a) in when)) continue
          reason = (cause[call, a] != "") ? plain(cause[call, a]) : "no `curl: (N)` line just before it"
          list = list sep when[call, a] " s: " reason
          sep = "; "
        }
        spared[++spares] = call
        spare_line[call] = sprintf("%s %s from %s, a host this arm did not fault: all %d attempts failed (%s); the same fetch() call then passed from %s on %s",
          where(piece[1]), plain(name), host, n, (list == "" ? "no attempt line of it is in this log" : list), host_of(later_url),
          (k2 ? "attempt " (k2 + 1) " of " n2 : "its first attempt"))
      }
      !/^#[0-9]+ / { next }
      { step = substr($1, 2); rest = substr($0, length($1) + 2) }
      substr(rest, 1, 1) == "[" && (closed = index(rest, "] RUN ")) > 0 {
        if (!(step in stage)) {
          stage[step] = substr(rest, 2, closed - 2)
          head[step] = plain(substr($0, 1, 80))
        }
        next
      }
      rest !~ /^[0-9]+(\.[0-9]+)? / { next }
      { seconds = substr(rest, 1, index(rest, " ") - 1); text = substr(rest, index(rest, " ") + 1) }
      text ~ /^\+ / { next }
      substr(text, 1, 7) == "retry: " && match(text, /: attempt [0-9]+ of [0-9]+ failed with an answer no retry changes \(exit [0-9]+\)$/) {
        split(substr(text, RSTART + 10), number, " ")
        stopped[++stops] = step SUBSEP substr(text, 8, RSTART - 8) SUBSEP number[1] SUBSEP number[3]
        if (pending[step]) wrapped[step]++
        pending[step] = 0
        next
      }
      substr(text, 1, 7) == "retry: " && match(text, /: attempt [0-9]+ of [0-9]+ failed$/) {
        call = step SUBSEP substr(text, 8, RSTART - 8)
        split(substr(text, RSTART + 10), number, " ")
        if (!(call in failed)) order[++calls] = call
        if (number[1] + 0 > failed[call]) failed[call] = number[1] + 0
        of[call] = number[3] + 0
        when[call, number[1] + 0] = seconds
        cause[call, number[1] + 0] = pending[step] ? said[step] : ""
        if (pending[step]) wrapped[step]++
        pending[step] = 0
        next
      }
      text ~ /^curl: \([0-9]+\)/ {
        settle(step)
        if (!(step in counted)) { counted[step] = 1; curl_order[++curl_steps] = step }
        pending[step] = 1
        said[step] = text
        next
      }
      { settle(step) }
      match(text, / failed after [0-9]+ attempts \(last exit [0-9]+\)$/) {
        split(substr(text, RSTART + 14), number, " ")
        ran_out[++outs] = step SUBSEP substr(text, 1, RSTART - 1) SUBSEP number[1]
      }
      match(text, / did not download from [^ ]+ \(exit [0-9]+\)$/) {
        prefix = substr(text, 1, RSTART - 1)
        url = substr(text, RSTART + 23)
        sub(/ \(exit [0-9]+\)$/, "", url)
        if (match(prefix, /^[^ :]+: /) && RLENGTH < length(prefix)) moved[step SUBSEP substr(prefix, RLENGTH + 1) SUBSEP url] = NR
        next
      }
      match(text, /^[^ :]+: /) && (cut = last_from(text)) > RLENGTH + 1 && substr(text, cut + 6) ~ /^[A-Za-z][A-Za-z0-9+.-]*:\/\/[^ ]+$/ {
        landed[++lands] = step SUBSEP substr(text, RLENGTH + 1, cut - RLENGTH - 1) SUBSEP substr(text, cut + 6) SUBSEP NR
      }
      END {
        for (step in pending) settle(step)
        for (i = 1; i <= calls; i++)
          if (failed[order[i]] >= of[order[i]]) excuse(order[i], of[order[i]])
        for (i = 1; i <= outs; i++) {
          split(ran_out[i], part, SUBSEP)
          excuse(part[1] SUBSEP part[2], part[3])
        }
        for (i = 1; i <= calls; i++) {
          split(order[i], part, SUBSEP)
          k = failed[order[i]]; n = of[order[i]]
          printf "P     %s %s: attempt %d of %d reached, %d failed\n", where(part[1]), plain(part[2]), (k < n ? k + 1 : n), n, k
          if (order[i] in spare_line) continue
          if (k >= n)
            printf "F the attempt check: %s in %s failed attempt %d of %d, its last, so it ran out; its RUN: %s\n",
              plain(part[2]), where(part[1]), k, n, run_of(part[1])
          else if (k >= n - 1)
            printf "F the attempt check: %s in %s failed attempt %d of %d, so attempt %d of %d, its last, ran: it passed with no attempt to spare or ran out; its RUN: %s\n",
              plain(part[2]), where(part[1]), k, n, n, n, run_of(part[1])
        }
        for (i = 1; i <= stops; i++) {
          split(stopped[i], part, SUBSEP)
          printf "F the attempt check: %s in %s failed attempt %d of %d with an answer no retry changes, so its RUN failed there; its RUN: %s\n",
            plain(part[2]), where(part[1]), part[3], part[4], run_of(part[1])
        }
        for (i = 1; i <= outs; i++) {
          split(ran_out[i], part, SUBSEP)
          if ((part[1] SUBSEP part[2]) in spare_line) continue
          printf "F the attempt check: %s in %s failed after %d attempts, its ladder run out; its RUN: %s\n",
            plain(part[2]), where(part[1]), part[3], run_of(part[1])
        }
        for (i = 1; i <= spares; i++)
          printf "S     %s\n", spare_line[spared[i]]
        for (i = 1; i <= curl_steps; i++) {
          step = curl_order[i]
          printf "C     %s: %d counted toward the 7, and %d that retry() attempt lines account for\n", where(step), bare[step], wrapped[step]
          if (bare[step] >= 7)
            printf "F the attempt check: %s printed %d `curl: (N)` lines that no retry() attempt line accounts for, and curl --retry 7 prints one for each failed attempt of its 8, so a curl call of that RUN may have reached attempt 8 of 8, its last (read by RUN, which is exact where one curl call of the RUN meets the fault and fails closed where several do); its RUN: %s\n",
              where(step), bare[step], run_of(step)
        }
        if (!calls && !curl_steps && !stops)
          print "F the attempt check: the build log holds no `retry: <what>: attempt <k> of <n> failed` line and no `curl: (N)` line at all, so the fault reached no retried call of this build"
      }' "$build_log")
    attempt_prints=$(sed -n 's/^P //p' <<<"$build_read")
    curl_counts=$(sed -n 's/^C //p' <<<"$build_read")
    spared_addresses=$(sed -n 's/^S //p' <<<"$build_read")
    attempt_failures=$(sed -n 's/^F //p' <<<"$build_read")
  fi

  echo "download-retry: $what, under --mode $mode"
  echo "  the step's own outcome: $outcome"
  echo "  the probe before this site read: $probe_pair"
  echo "  the proxy was reached $fault_count time(s) while it faulted, at ${faults:-no offset at all}"
  if [ -n "$first" ] && [ -n "$last" ]; then
    echo "  the first of those was $first s into the step and the last $last s, $((last - first)) s apart"
  fi
  echo "  the proxy's own line for the first request it faulted: ${fault_line:-none at all, it faulted no request of this site}"
  echo "  the proxy's own line for the first request it answered itself: ${pass_line:-none at all, it answered no request of this site itself}"
  echo "  requests the proxy passed on: $passes, by host:"
  [ -z "$pass_hosts" ] || printf '%s\n' "$pass_hosts"
  echo "  requests the proxy faulted: $fault_count, by host, each with its first request in seconds after the proxy started:"
  [ -z "$fault_hosts" ] || printf '%s\n' "$fault_hosts"
  echo "  it ran ${elapsed}s from the proxy's start, against a budget of ${budget}s and a floor of ${floor}s for its $attempts attempt(s)"
  if [ -n "$faulted" ]; then
    echo "  requests of this site for $faulted, the one host this run faults, that the proxy refused: $faulted_count"
  fi
  if [ -n "$attempt_log" ]; then
    echo "  the attempts the site's call logged, of the $attempts it may make:"
    if [ -n "$attempt_lines" ]; then sed 's/^/    /' <<<"$attempt_lines"; else echo "    none at all"; fi
  fi
  if [ -n "$coalesce_gap" ]; then
    echo "  the outages the proxy opened, in seconds after it started: ${outages:-none at all}"
    echo "  the hosts it decided on, each with its first request in seconds after the proxy started, the outage it joined or the ${coalesce_gap} s after an outage it was passed on in, and its requests the proxy refused:"
    [ -z "$decided" ] || printf '%s\n' "$decided"
  fi
  if [ -n "$build_log" ]; then
    echo "  the retried calls of $build_log that failed an attempt, each with its RUN, the last attempt it reached and how many failed (a call that passed on its first attempt prints no line):"
    if [ -n "$attempt_prints" ]; then printf '%s\n' "$attempt_prints"; else echo "    none at all"; fi
    echo "  the \`curl: (N)\` lines of each RUN, one for each failed attempt of a curl call: curl's own (curl --retry 7: the worker image's mise archive and its notices stage's reads), held under 7 a RUN, and a retry() attempt's own, which its attempt line above accounts for:"
    if [ -n "$curl_counts" ]; then printf '%s\n' "$curl_counts"; else echo "    none at all"; fi
    echo "  the addresses of a fetch() call that ran out on a host this arm did not fault, let through because a later address of the same call then passed with an attempt to spare, each with its host, each failed attempt's seconds and the curl line before it, and the host and attempt the later address passed on:"
    if [ -n "$spared_addresses" ]; then printf '%s\n' "$spared_addresses"; else echo "    none at all"; fi
  fi

  kill "$pid" 2> /dev/null || true

  local problems=0
  fail() { echo "::error::download-retry: $what: $*" >&2; problems=$((problems + 1)); }
  case $mode in
    recover)
      [ "$outcome" = success ] || fail "the step did not succeed, so the site did not recover from the fault"
      [ "$fault_count" -ge 1 ] || fail "the proxy refused nothing, so the fault was never in this site's path"
      [ "$passes" -ge 1 ] || fail "the proxy passed nothing on, so the site never fetched through it after the window"
      ;;
    stall)
      [ "$outcome" = failure ] || fail "the step did not fail, so its download never reached the stalling proxy"
      [ "$fault_count" -ge "$attempts" ] || fail "the proxy was reached $fault_count time(s), fewer than the $attempts attempts the retry makes"
      [ "$elapsed" -ge "$floor" ] || fail "it ended after ${elapsed}s, under the ${floor}s its attempts' sleeps alone cost, so they did not all run"
      ;;
    fail)
      [ "$outcome" = success ] || fail "the step did not succeed, though every host it reads but the faulted ones answered"
      [ "$fault_count" -eq 0 ] || fail "the proxy refused $fault_count request(s), so this site still fetches from a host the tree is supposed to carry"
      ;;
    *) fail "unknown mode $mode" ;;
  esac
  # The two checks a run that faults one host carries, whatever its mode (the header says what
  # each is for), each failing by its name.
  if [ -n "$faulted" ] && [ "$faulted_count" -lt 1 ]; then
    fail "the faulted-host check: none of this site's own requests for $faulted was refused (the probe's request is not counted), so the one host this run faults met no fault of this site"
  fi
  if [ -n "$attempt_log" ]; then
    if [ -z "$passed_on" ]; then
      fail "the attempt check: the attempt log $attempt_log holds no attempt that passed, so which attempt passed is unknown; the site's step passes this log to the retry as CI_RETRY_ATTEMPT_LOG"
    elif [ "$passed_on" -lt 2 ]; then
      fail "the attempt check: the call passed with no retry, on its first attempt, so the fault this run injects never made it retry"
    elif [ "$highest" -ge "$attempts" ]; then
      fail "the attempt check: the call reached attempt $highest of the $attempts it may make, its last, so it passed with no attempt to spare"
    fi
  fi
  if [ -n "$attempt_failures" ]; then
    local message
    while IFS= read -r message; do fail "$message"; done <<<"$attempt_failures"
  fi
  [ "$elapsed" -le "$budget" ] || fail "it took ${elapsed}s, over its ${budget}s budget"
  [ "$problems" -eq 0 ] || exit 1
  echo "  as this mode promises"
}

build() {
  local name=$1 file="" tag="" proxy="" args=()
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --file) file=$2; shift 2 ;;
      --tag) tag=$2; shift 2 ;;
      --build-arg) args+=(--build-arg "$2"); shift 2 ;;
      --secret) args+=(--secret "$2"); shift 2 ;;
      *) die "build: unknown argument '$1'" ;;
    esac
  done
  [ -n "$file" ] || die "build: --file is required"
  [ -n "$tag" ] || die "build: --tag is required"
  if [ "$name" != none ]; then
    local state
    state=$(state_file "$name")
    [ -f "$state" ] || die "build: no proxy named $name was started"
    proxy=$(sed -n 's/^proxy=//p' "$state")
    [ -n "$proxy" ] || die "build: the $name state names no proxy"
    # Docker's predefined proxy build arguments: BuildKit sets each as an environment variable
    # of every RUN and keeps it out of the cache key, so the retries inside the Dockerfile meet
    # the fault without the Dockerfile naming a proxy anywhere. The address is the docker bridge
    # gateway (`start --bind docker-bridge`), which is the runner as a RUN's own network
    # namespace can route to it; 127.0.0.1 there is the build container itself.
    #
    # no_proxy carries the hosts of the worker image's TLS trust probe, which is no download:
    # `legion probe-image` offers each client a revoked chain and a control and reads which it
    # refuses. Through the proxy, Chromium answered ERR_PROXY_CONNECTION_FAILED for all three,
    # the control among them, so the probe could tell nothing and the build failed at a step
    # this fault has no business reaching (run 42380686327, job 128427571683). Those hosts go
    # direct, which leaves the fault over the downloads alone, which is what it is for.
    args+=(--build-arg "http_proxy=$proxy" --build-arg "https_proxy=$proxy" \
      --build-arg "no_proxy=$TRUST_PROBE_HOSTS" --build-arg "NO_PROXY=$TRUST_PROBE_HOSTS")
  fi
  local build_log="$state_dir/$name.build.log"
  mkdir -p "$state_dir"
  echo "download-retry: building $file as $tag${proxy:+ through $proxy}, its output in $build_log too"
  # --no-cache: the layers this build must run are the ones that fetch, and a cached layer
  # fetches nothing, so a build that reused one would meet no fault. --progress plain writes every
  # line each RUN prints, prefixed with the RUN's step number and its seconds, which is what
  # `report` reads the attempt lines from; tee keeps that in the build log, and pipefail keeps
  # docker's own exit status as this build's.
  # The output: nothing reads a faulted build's image. `report` reads its log, and docker's exit
  # status says whether it reached its last stage, so it exports nothing (type=cacheonly). That
  # leaves out the export into the runner's daemon, the step in which the worker arms lost their
  # runners (dispatch://INFRA-1545/comment/48c9297b-6f80-4aa9-b31c-3c7b1009cb91). The `none`
  # build is the smoke image that the held-port builds take as their BASE, which BuildKit reads
  # from the runner's daemon, so it alone is loaded there and tagged. Nothing is pushed and no
  # registry is logged in to.
  local output=(--output type=cacheonly)
  [ "$name" != none ] || output=(--load --tag "$tag")
  (
    set -o pipefail
    docker buildx build --progress plain --no-cache "${output[@]}" --file "$file" "${args[@]}" "$root" 2>&1 |
      tee "$build_log"
  )
  if [ "$name" = none ]; then
    # The tag exists only once the last stage is exported, so this is the build reaching it.
    docker image inspect "$tag" --format 'download-retry: {{.RepoTags}} reached its last stage, {{.Id}}'
  else
    # set -e ends the verb above with docker's status when the build fails, so this runs only
    # once it reached its last stage.
    echo "download-retry: $tag reached its last stage, and its image was not exported (--output type=cacheonly)"
  fi
}

# The rig writes no proxy variable to $GITHUB_ENV, so none of them reaches the steps after it —
# the ci-ok report and the upload inside it. This is where that is checked rather than assumed,
# and where a proxy a `report` could not stop is stopped.
#
# What both jobs do write to $GITHUB_ENV is an emptied `no_proxy=` and `NO_PROXY=`, which is how
# they clear the bypass a runner image may carry for every step of the job. An emptied one is no
# proxy and routes nothing: it is the absence of a bypass list, which is what a client with no
# such variable at all reads. So the refusal below is held to a variable that carries a value,
# and an emptied one is printed as what it is. Reading the two the same way would leave this
# check with one of two faults: it would refuse every job that cleared its bypass, or — were the
# pattern loosened to let any no_proxy through — it would go blind to a `no_proxy=registry.
# npmjs.org` that quietly sent the report's own upload around the proxy.
clear() {
  [ "$#" -eq 0 ] || die "clear: takes no argument"
  pkill -f ci-fault-proxy.py || true
  local set_to_something emptied
  set_to_something=$(env | grep -Ei '^(http_proxy|https_proxy|all_proxy|no_proxy)=.' || true)
  emptied=$(env | grep -Ei '^(http_proxy|https_proxy|all_proxy|no_proxy)=$' | sort | tr '\n' ' ' || true)
  if [ -n "$set_to_something" ]; then
    # Two different faults share one refusal, so the message names the kind rather than calling
    # both a proxy: an `http_proxy` left behind routes the ci-ok report through a proxy that is
    # gone, and a `no_proxy` left behind routes it past one that is still there. Either is a
    # variable this job wrote and did not take back.
    echo "::error::the job's environment still carries a proxy variable the ci-ok report would read — an http, https or all proxy it would route through, or a no_proxy it would route past: $set_to_something"
    exit 1
  fi
  echo "no proxy variable carries a value in this job's environment${emptied:+, and these are emptied: $emptied}"
}

verb=${1:-}
# Every verb but `clear` names the proxy it is about; `clear` is about all of them.
[ "$verb" = clear ] || [ "$#" -ge 2 ] ||
  die "usage: $(basename "$0") <start|probe|report|build> <name> [options], or <clear>"
shift
case $verb in
  start) start "$@" ;;
  probe) probe "$@" ;;
  report) report "$@" ;;
  build) build "$@" ;;
  clear) clear "$@" ;;
  *) die "unknown verb '$verb'; it takes start, probe, report, build or clear" ;;
esac
