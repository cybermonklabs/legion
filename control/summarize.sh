#!/usr/bin/env bash
# Judges row 113's control from the evidence arm.sh kept. It writes one row a site, arm and run to
# <dir>/summary.md, and to the job's step summary, then one verdict line a site over its runs, and
# exits 1 unless each run of each site did what the control expects of it: at base, a start that
# Docker refused on every port its walk tried; at head, the outcome the site's row names (pass, or
# a refusal by name: a run log that names the row's variable, with no container of the site
# created), with no host port asked of Docker or published, no step of Docker's allocator on the
# probed addresses, no container of Testcontainers' reaper, Ryuk, created, and no container left
# under the name the row's leftover gives; at planted, a test that failed because Docker refused
# the host port of the Ryuk container it started.
# Usage: summarize.sh <evidence dir> <arms>
set -euo pipefail

[ $# = 2 ] || { echo "usage: summarize.sh <evidence dir> <arms>" >&2; exit 2; }
root=$1
arms=$2
: "${ROW113_SITES:?the workflow names the sites in ROW113_SITES}"
[[ ${ROW113_RUNS:-} =~ ^[1-9]$ ]] || { echo "summarize.sh: ROW113_RUNS is '${ROW113_RUNS:-}', not a count of runs from 1 to 9" >&2; exit 2; }
planted_sites=
if [[ " $arms " == *" planted "* ]]; then
  planted_sites=${ROW113_PLANTED_SITES:-}
  [ -n "$planted_sites" ] || { echo "summarize.sh: <arms> runs planted, and ROW113_PLANTED_SITES names no site" >&2; exit 2; }
  for site in $planted_sites; do
    [[ " $ROW113_SITES " == *" $site "* ]] || { echo "summarize.sh: ROW113_PLANTED_SITES names $site, which ROW113_SITES does not" >&2; exit 2; }
  done
fi

field() { sed -n "s/^$1=//p" "$2" 2> /dev/null || true; }

# asked <site dir>: the host ports the site's containers asked Docker to choose, in a network mode
# where Docker publishes them (host, none and container modes publish nothing).
asked() {
  local -a files=("$1"/containers/*.create.json)
  [ -e "${files[0]}" ] || { echo 0; return; }
  jq -s '[.[][0] | select(. != null) | select(.Name | startswith("/row113-probe-") | not)
    | select(.HostConfig.NetworkMode as $m | $m != "host" and $m != "none" and ($m | startswith("container:") | not))
    | (.HostConfig.PortBindings // {}) | to_entries[] | .value[]?
    | select((.HostPort // "") == "" or .HostPort == "0")] | length' "${files[@]}"
}

# published <site dir>: the host ports Docker published for the site's containers once started.
published() {
  local -a files=("$1"/containers/*.start.json)
  [ -e "${files[0]}" ] || { echo 0; return; }
  jq -s '[.[][0] | select(. != null) | select(.Name | startswith("/row113-probe-") | not)
    | (.NetworkSettings.Ports // {}) | to_entries[] | .value[]? | select((.HostPort // "") != "")] | length' "${files[@]}"
}

# bindings <site dir>: each container the site created, its network mode and its port bindings.
bindings() {
  local -a files=("$1"/containers/*.create.json)
  [ -e "${files[0]}" ] || return 0
  jq -r '.[0] | select(. != null) | select(.Name | startswith("/row113-probe-") | not)
    | "\(.Name) \(.HostConfig.NetworkMode) \(.HostConfig.PortBindings // {} | tojson)"' "${files[@]}"
}

# ryuk <run dir>: the containers of Testcontainers' reaper, Ryuk, created on the run's daemon: each
# create watch-containers.sh kept whose event or inspect names an image testcontainers/ryuk.
ryuk() {
  local -a files=("$1"/containers/*.create.json)
  {
    if [ -f "$1/containers/events.txt" ]; then
      awk '$2 == "create" && $5 ~ /(^|\/)testcontainers\/ryuk[:@]/ { print $3 }' "$1/containers/events.txt"
    fi
    if [ -e "${files[0]}" ]; then
      jq -r '.[0] | select(. != null) | select(.Config.Image // "" | test("(^|/)testcontainers/ryuk[:@]")) | .Id' "${files[@]}"
    fi
  } | sort -u | wc -l
}

# created <run dir>: the containers created on the run's daemon but the forcing's probes, each
# create watch-containers.sh kept.
created() {
  [ -f "$1/containers/events.txt" ] || { echo 0; return; }
  awk '$2 == "create" && $4 !~ /^row113-probe-/' "$1/containers/events.txt" | wc -l
}

# recorded_after <run dir>: whether watch-containers.sh kept the create of the probe force-ports.sh
# runs after the test, so that its record spans the test.
recorded_after() {
  local id
  id=$(cat "$1/forcing/probe-after.id" 2> /dev/null) || return 1
  [ -n "$id" ] && grep -q " create $id " "$1/containers/events.txt" 2> /dev/null
}

# test_run <run dir>: whether Bazel ran the test (ran), or reused a result (cached).
test_run() {
  [ "$(field kind "$1/../site.env")" = bazel ] || { echo ran; return; }
  [ -f "$1/bep.json" ] || { echo no-bep; return; }
  if [ -f "$1/testlogs/test.log" ] && grep -q 'no tests to run' "$1/testlogs/test.log"; then
    echo no-tests
    return
  fi
  jq -s -r '[.[] | select(.id.testResult != null) | .testResult
    | (.cachedLocally // false) or (.executionInfo.cachedRemotely // false)]
    | if length == 0 then "no-result" elif any then "cached" else "ran" end' "$1/bep.json"
}

table="| Site | Arm | Run | Form | Exit | P | Held | Allocator steps | Daemon retries | Asked | Published | Created | Ryuk | Test | Verdict | First allocator line |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |"
failed=0
# The runs of each arm and site that held, keyed <arm>/<site>.
declare -A held_runs=()
for arm in $arms; do
  arm_sites=$ROW113_SITES
  arm_runs=$ROW113_RUNS
  if [ "$arm" = planted ]; then
    arm_sites=$planted_sites
    arm_runs=1
  fi
  for site in $arm_sites; do
    site_dir=$root/$arm/$site
    form=$(field form "$site_dir/site.env")
    leftover=$(field leftover "$site_dir/site.env")
    held_runs[$arm/$site]=0
    for ((n = 1; n <= arm_runs; n++)); do
      dir=$site_dir/run-$n
      exit_status=$(cat "$dir/exit" 2> /dev/null || echo -)
      forcing=$dir/forcing/forcing.env
      P=$(field P "$forcing")
      held=$(field HELD "$forcing")
      count=$(field COUNT "$forcing")
      consumed=$(field CONSUMED "$forcing")
      retries=$(cat "$dir/retries" 2> /dev/null || echo 0)
      line=$(grep -m 1 -E 'address already in use|port is already allocated' "$dir/allocator-lines.txt" 2> /dev/null ||
        grep -m 1 . "$dir/allocator-lines.txt" 2> /dev/null || true)
      asked_ports=0
      published_ports=0
      created_count=0
      ryuk_created=0
      run=-
      reasons=()
      if [ ! -f "$site_dir/site.env" ]; then
        reasons+=("no evidence: the arm did not reach this site")
      elif [ "$(cat "$site_dir/build.exit" 2> /dev/null || echo 0)" != 0 ]; then
        reasons+=("not run: its target did not build (exit $(cat "$site_dir/build.exit"))")
      elif [ ! -d "$dir" ]; then
        reasons+=("no evidence: the arm did not reach this run (the arm's step log says why)")
      elif [ -z "$consumed" ] || [ "$exit_status" = - ]; then
        reasons+=("control error: the forcing or the after-probe did not complete (forcing.log)")
      else
        asked_ports=$(asked "$dir")
        published_ports=$(published "$dir")
        created_count=$(created "$dir")
        ryuk_created=$(ryuk "$dir")
        run=$(test_run "$dir")
        bindings "$dir" > "$dir/bindings.txt"
        if [ "$arm" = base ]; then
          [ "$exit_status" != 0 ] || reasons+=("it passed under the forcing")
          [[ $line == *"address already in use"* ]] || reasons+=("no line of its output says a bind found the address in use")
          [ "$retries" -ge "$count" ] || reasons+=("the daemon logged $retries refused ports, not $count")
          [ "$consumed" -ge "$count" ] || reasons+=("Docker's allocator took $consumed steps, not $count")
          [ "$asked_ports" -ge 1 ] || reasons+=("no container of it asked Docker to choose a host port")
          [ "$run" = ran ] || reasons+=("Bazel did not run the test: $run")
        elif [ "$arm" = planted ]; then
          refusal=$(grep -m 1 -E 'new reaper: .*address already in use' "$dir/allocator-lines.txt" 2> /dev/null || true)
          [ "$exit_status" != 0 ] || reasons+=("it passed: Docker refused no host port of the reaper's")
          [ "$run" = ran ] || reasons+=("Bazel did not run the test: $run")
          [ "$ryuk_created" -ge 1 ] || reasons+=("no container of the image testcontainers/ryuk was created on its Docker")
          [ -n "$refusal" ] || reasons+=("no line of its output says the reaper's start found its host port in use")
          [ -z "$refusal" ] || line=$refusal
        else
          [ "$consumed" = 0 ] || reasons+=("Docker's allocator took $consumed steps on the probed addresses")
          [ "$asked_ports" = 0 ] || reasons+=("its containers asked Docker to choose $asked_ports host ports")
          [ "$published_ports" = 0 ] || reasons+=("Docker published $published_ports host ports for it")
          [ -z "$line" ] || reasons+=("its output still names a refused bind")
          [ "$ryuk_created" = 0 ] || reasons+=("Docker created $ryuk_created Ryuk containers for it")
          recorded_after "$dir" ||
            reasons+=("the container record (watch-containers.sh) does not reach the probe after it, so it cannot show that no Ryuk container was created")
          if [ -n "$leftover" ] && [ "$leftover" != - ]; then
            if [ ! -f "$dir/leftover.txt" ]; then
              reasons+=("no record of the containers named $leftover after it")
            elif [ -s "$dir/leftover.txt" ]; then
              reasons+=("it left containers named $leftover: $(paste -sd, "$dir/leftover.txt")")
            fi
          fi
          head_outcome=$(field head "$site_dir/site.env")
          case "$head_outcome" in
            pass)
              [ "$exit_status" = 0 ] || reasons+=("it failed (exit $exit_status)")
              [ "$run" = ran ] || reasons+=("Bazel did not run the test: $run")
              ;;
            refuse:?*)
              [ "$exit_status" != 0 ] || reasons+=("it passed where it should refuse by name")
              grep -qF -- "${head_outcome#refuse:}" "$dir/run.log" || reasons+=("its refusal does not name ${head_outcome#refuse:}")
              [ "$created_count" = 0 ] || reasons+=("it created $created_count containers")
              ;;
            *) reasons+=("its row names no head outcome") ;;
          esac
        fi
      fi
      if [ "${#reasons[@]}" = 0 ]; then
        verdict=holds
        held_runs[$arm/$site]=$((held_runs[$arm/$site] + 1))
      else
        verdict="does not hold: $(printf '%s; ' "${reasons[@]}")"
        verdict=${verdict%; }
        failed=1
      fi
      line=${line:0:240}
      table+=$'\n'"| $site | $arm | $n | ${form:--} | $exit_status | ${P:--} | ${held:--} | ${consumed:--} | $retries | $asked_ports | $published_ports | $created_count | $ryuk_created | $run | ${verdict//|/\\|} | ${line//|/\\|} |"
    done
  done
done

# One line a site: of its runs in each arm, how many held. It holds where every run of every arm
# that ran held.
if [ -n "$planted_sites" ]; then
  verdicts="Each site over its $ROW113_RUNS runs in base and in head, and over its planted run where it has one:"
else
  verdicts="Each site over its $ROW113_RUNS runs in each arm:"
fi
for site in $ROW113_SITES; do
  base_part="BASE not run"
  head_part="HEAD not run (ARMS=$arms)"
  planted_part=
  verdict=holds
  for arm in $arms; do
    runs=$ROW113_RUNS
    if [ "$arm" = planted ]; then
      [[ " $planted_sites " == *" $site "* ]] || continue
      runs=1
    fi
    kept=${held_runs[$arm/$site]}
    [ "$kept" = "$runs" ] || verdict="does not hold"
    if [ "$arm" = base ]; then
      base_part="BASE $kept/$runs refused through Docker's allocator"
    elif [ "$arm" = planted ]; then
      planted_part="PLANTED $kept/$runs refused at the reaper's host port"
    elif [[ $(field head "$root/head/$site/site.env") == refuse:?* ]]; then
      head_part="HEAD $kept/$runs refusing by name, naming $(field head "$root/head/$site/site.env" | cut -d: -f2-), with no container created"
    else
      head_part="HEAD $kept/$runs passing with nothing published and no Ryuk container"
    fi
  done
  if [ -n "$planted_part" ]; then
    verdicts+=$'\n'"- $site: $base_part, $head_part, and $planted_part: $verdict"
  else
    verdicts+=$'\n'"- $site: $base_part and $head_part: $verdict"
  fi
done

printf '%s\n\n%s\n' "$table" "$verdicts" > "$root/summary.md"
printf '%s\n\n%s\n' "$table" "$verdicts"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  printf '## Row 113 control\n\n%s\n\n%s\n' "$table" "$verdicts" >> "$GITHUB_STEP_SUMMARY"
fi
exit "$failed"
