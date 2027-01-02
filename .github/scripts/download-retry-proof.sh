#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
state_dir="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/download-retry"

TRUST_PROBE_HOSTS="example.com,.example.com,we-have-a-problem.com,.we-have-a-problem.com"

PROBE_BOUND=10

RESERVED_SUFFIX=".invalid"

PROBE_LABEL="download-retry-probe"

die() {
  echo "::error::download-retry: $*" >&2
  exit 1
}

state_file() {
  printf '%s/%s.state\n' "$state_dir" "$1"
}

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

docker_bridge_gateway() {
  local address
  address=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
  [ -n "$address" ] || die "the docker bridge names no gateway, so a build cannot reach the proxy"
  printf '%s\n' "$address"
}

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
  rm -f "$log" "$port_file" "$state_dir/$name.build.log" ${attempt_log:+"$attempt_log"}
  (
    python3 "$root/.github/scripts/ci-fault-proxy.py" \
      --mode "$mode" --hosts "$hosts" --recover-after "$recover_after" "${window[@]}" \
      --bind "$bind" --port 0 --port-file "$port_file" 2>&1 \
      | while IFS= read -r line; do printf '%s %s\n' "$EPOCHSECONDS" "$line"; done > "$log"
  ) &
  local started
  started=$(date +%s)
  local waited=0
  while [ ! -s "$port_file" ]; do
    sleep 0.1
    waited=$((waited + 1))
    [ "$waited" -lt 300 ] || { cat "$log" >&2 || true; die "start: the $name proxy reported no port in 30 s"; }
  done
  port=$(cat "$port_file")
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

through_proxy() {
  local proxy=$1 url=$2 reading
  reading=$(http_proxy="$proxy" https_proxy="$proxy" curl -sS --max-time "$PROBE_BOUND" \
    -o /dev/null -w '%{http_code} %{time_total}' "$url" 2>/dev/null || true)
  printf '%s\n' "${reading:-000 0}"
}

what_it_read() {
  if [ "$1" = 000 ]; then
    printf 'no answer at all, after %ss\n' "$2"
  else
    printf 'HTTP %s, after %ss\n' "$1" "$2"
  fi
}

spent_its_bound() {
  awk -v spent="$1" -v bound="$PROBE_BOUND" 'BEGIN { exit !(spent >= bound - 1) }'
}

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
    faulted=$entry
    [ -z "$per_host_window$coalesce_gap" ] || faulted=$(probe_host_for "$hosts")
  else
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
    die "report: no probe ran before $name's site, so this result would carry no reading of its own. Every fault drive records the pair a probe read through the proxy before the site: run \`download-retry-proof.sh probe $name\` in the step that starts the proxy."
  if [ -z "$build_log" ] && [ -f "$state_dir/$name.build.log" ]; then
    build_log="$state_dir/$name.build.log"
  fi
  [ -z "$build_log" ] || [ -f "$build_log" ] || die "report: --build-log names $build_log, and there is no such file"
  local now elapsed
  now=$(date +%s)
  elapsed=$((now - started))

  local site_log="$log.site"
  awk -v skip="${probe_lines:-0}" 'NR > skip' "$log" > "$site_log"

  local faults passes fault_count first last fault_line pass_line pass_hosts fault_hosts
  faults=$(awk -v t="$started" '$3 == "504" || $3 == "stall" { n++; if (n <= 40) printf "+%ds ", $1 - t }
                                END { if (n > 40) printf "and %d more", n - 40 }' "$site_log")
  passes=$(awk '$3 == "pass"' "$site_log" | wc -l)
  fault_count=$(awk '$3 == "504" || $3 == "stall"' "$site_log" | wc -l)
  first=$(awk -v t="$started" '$3 == "504" || $3 == "stall" { print $1 - t; exit }' "$site_log")
  last=$(awk -v t="$started" '$3 == "504" || $3 == "stall" { v = $1 - t } END { if (v != "") print v }' "$site_log")
  fault_line=$(awk '$3 == "504" || $3 == "stall" { print; exit }' "$site_log")
  pass_line=$(awk '$3 == "pass" || $3 == "502" { print; exit }' "$site_log")
  local request_host='function request_host(   target) {
                        target = $5
                        if ($4 != "CONNECT") { sub(/^[A-Za-z][A-Za-z0-9+.-]*:\/\//, "", target); sub(/\/.*$/, "", target) }
                        sub(/:[0-9]*$/, "", target)
                        return target
                      }'
  pass_hosts=$(awk "$request_host"' $3 == "pass" { print request_host() }' "$site_log" |
    LC_ALL=C sort | uniq -c | awk '{ printf "    %s %s\n", $1, $2 }')
  fault_hosts=$(awk -v t="$started" -v skip="${probe_lines:-0}" "$request_host"'
                  $3 == "window" { opened[$4] = $6; sub(/s$/, "", opened[$4]) }
                  NR > skip && ($3 == "504" || $3 == "stall") {
                    host = tolower(request_host())
                    count[host]++
                    if (!(host in first)) first[host] = $1 - t
                  }
                  END { for (host in count) print host, count[host], ((host in opened) ? opened[host] : first[host]) }' "$log" |
    LC_ALL=C sort | awk '{ printf "    %s %s, first request at %s s\n", $2, $1, $3 }')
  local faulted_count=0
  if [ -n "$faulted" ]; then
    faulted_count=$(awk -v want="$faulted" "$request_host"'
                      ($3 == "504" || $3 == "stall") && tolower(request_host()) == tolower(want) { n++ }
                      END { print n + 0 }' "$site_log")
  fi
  local attempt_lines="" passed_on="" highest=0
  if [ -n "$attempt_log" ]; then
    attempt_lines=$(cat "$attempt_log" 2> /dev/null || true)
    passed_on=$(awk '$1 == "attempt" && $3 == "exit" && $4 == "0" { print $2; exit }' <<<"$attempt_lines")
    highest=$(awk '$1 == "attempt" && $2 + 0 > n { n = $2 + 0 } END { print n + 0 }' <<<"$attempt_lines")
  fi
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
  local build_read="" attempt_prints="" spared_addresses="" attempt_failures="" faulted_set=""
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
        pending[step] = 0
        next
      }
      text ~ /^curl: \([0-9]+\)/ {
        pending[step] = 1
        said[step] = text
        next
      }
      { pending[step] = 0 }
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
        if (!calls && !stops)
          print "F the attempt check: the build log holds no `retry: <what>: attempt <k> of <n> failed` line at all, so the fault reached no retried call of this build"
      }' "$build_log")
    attempt_prints=$(sed -n 's/^P //p' <<<"$build_read")
    spared_addresses=$(sed -n 's/^S //p' <<<"$build_read")
    [ "$mode" != recover ] || attempt_failures=$(sed -n 's/^F //p' <<<"$build_read")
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
    echo "  the addresses of a fetch() call that ran out on a host this arm did not fault, let through because a later address of the same call then passed with an attempt to spare, each with its host, each failed attempt's seconds and the curl line before it, and the host and attempt the later address passed on:"
    if [ -n "$spared_addresses" ]; then printf '%s\n' "$spared_addresses"; else echo "    none at all"; fi
    if [ "$mode" = stall ]; then
      echo "  each attempt line of $build_log, with its BuildKit step and the seconds into that step it was printed at:"
      grep -E 'retry: .*: attempt [0-9]+ of [0-9]+ failed|failed after [0-9]+ attempts' "$build_log" | sed 's/^/    /' || echo "    none at all"
    fi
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
  local name=$1 file="" tag="" proxy="" target="" rerun="" args=()
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --file) file=$2; shift 2 ;;
      --tag) tag=$2; shift 2 ;;
      --build-arg) args+=(--build-arg "$2"); shift 2 ;;
      --build-context) args+=(--build-context "$2"); shift 2 ;;
      --target) target=$2; args+=(--target "$2"); shift 2 ;;
      --rerun) rerun=$2; shift 2 ;;
      *) die "build: unknown argument '$1'" ;;
    esac
  done
  [ -n "$file" ] || die "build: --file is required"
  [ -n "$tag" ] || die "build: --tag is required"
  local cache=(--no-cache)
  if [ "$name" = none ]; then
    [ -z "$rerun" ] || die "build: --rerun runs a stage again under a proxy, and a build named none has none"
    cache=()
  else
    local state
    state=$(state_file "$name")
    [ -f "$state" ] || die "build: no proxy named $name was started"
    proxy=$(sed -n 's/^proxy=//p' "$state")
    [ -n "$proxy" ] || die "build: the $name state names no proxy"
    args+=(--build-arg "http_proxy=$proxy" --build-arg "https_proxy=$proxy" \
      --build-arg "no_proxy=$TRUST_PROBE_HOSTS" --build-arg "NO_PROXY=$TRUST_PROBE_HOSTS")
    [ -z "$rerun" ] || cache=(--no-cache-filter "$rerun")
  fi
  local build_log="$state_dir/$name.build.log"
  mkdir -p "$state_dir"
  echo "download-retry: building $file${target:+ to $target} as $tag${proxy:+ through $proxy}${rerun:+, running $rerun again}, its output in $build_log too"
  (
    set -o pipefail
    docker buildx build --progress plain ${cache[@]+"${cache[@]}"} --output type=cacheonly --file "$file" "${args[@]}" "$root" 2>&1 |
      tee "$build_log"
  )
  echo "download-retry: $tag reached ${target:-its last stage}, and its image was not exported (--output type=cacheonly)"
}

clear() {
  [ "$#" -eq 0 ] || die "clear: takes no argument"
  pkill -f ci-fault-proxy.py || true
  local set_to_something emptied
  set_to_something=$(env | grep -Ei '^(http_proxy|https_proxy|all_proxy|no_proxy)=.' || true)
  emptied=$(env | grep -Ei '^(http_proxy|https_proxy|all_proxy|no_proxy)=$' | sort | tr '\n' ' ' || true)
  if [ -n "$set_to_something" ]; then
    echo "::error::the job's environment still carries a proxy variable a later step would read — an http, https or all proxy it would route through, or a no_proxy it would route past: $set_to_something"
    exit 1
  fi
  echo "no proxy variable carries a value in this job's environment${emptied:+, and these are emptied: $emptied}"
}

verb=${1:-}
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
