#!/usr/bin/env bash
set -u

scratch=/scratch
here=$scratch/pack-memory
peak=$here/pack-memory-peak.py

repo=mozilla-firefox/firefox
walk_file=config/milestone.txt
second_file=browser/config/version.txt

bound_kib=2097152
fetch_floor=104857600
fetch_ladder=(4096 6400 8192 12800)
row_timeout=7200

setting_keys=(core.packedGitWindowSize core.packedGitLimit pack.windowMemory core.deltaBaseCacheLimit)
setting_values=(32m 256m 64m 64m)
defaults=(-c core.packedGitWindowSize=1g -c core.packedGitLimit=32768g -c pack.windowMemory=0 -c core.deltaBaseCacheLimit=96m)

time_url=https://deb.debian.org/debian/pool/main/t/time/time_1.9-0.2_amd64.deb
time_sha256=10257c6fe888e6578550b1f20705d282dd630b76f8df0c006aec3031fefe5e23
control_version=0.45.1-sami.20260910-043938
control_url=https://github.com/sjawhar/jj/releases/download/v${control_version}/jj-v${control_version}-x86_64-unknown-linux-musl.tar.gz
control_asset_sha256=19f6ffdecb4b3eb9e15bdeb3248f891c9e2f26fffe816c2771171243f96e01db
control_binary_sha256=fe32ffcd64432000027c87030af074eb48e55181ca389e09d3ab4b44200aba7a
r10_control_version=0.46.0-sami.20261008-234600
r10_control_url=https://github.com/sjawhar/jj/releases/download/v${r10_control_version}/jj-v${r10_control_version}-x86_64-unknown-linux-musl.tar.gz
r10_control_asset_sha256=7ee6a7f6fd9f80285a0bee4e1f44d71264fca4c290c1893b9db4b6c811644a9a
r10_control_binary_sha256=3ac2d61600a732171179d3d94c432d98aa28233c0db206a96f97290d54689a62
r10_control_prints="jj 0.46.0-sami.20261008-234600-28c47103ae4e0ea8f8ab770de1422ad6f8a8c9ef"
released_jj=/usr/local/bin/jj

issue=PACKMEM-1
cache_listen=127.0.0.1:8418
daemon_port=9418
jj_timestamp=2026-11-19T00:00:00+00:00

budgets=(64m 256m 512m 1g)
declare -A budget_kib=([64m]=65536 [256m]=262144 [512m]=524288 [1g]=1048576)
chunk_kib=8192
slack_kib=32768
derived_slack_kib=131072
control_share=90
r10_copies=(r10-control "${budgets[@]/#/r10-}")
copies=(control "${r10_copies[@]}")
declare -A copy_jj=() copy_budget=()
for budget in "${budgets[@]}"; do
  copy_budget[r10-$budget]=$budget
done
r10_role_commands=(file-list standing new diff log-walk)
r10_provision_commands=(git-init workspace-add sparse-reset)

expected=(
  "setup arguments"
  "setup GNU time"
  "setup control jj asset"
  "setup control jj binary"
  "setup r10-control jj asset"
  "setup r10-control jj binary"
  "setup r10-control jj version"
  "setup r10 released jj"
)
for key in "${setting_keys[@]}"; do
  expected+=("c-pack-window-config system $key")
done
expected+=(
  "c-release-source image jj version"
  "setup git daemon"
  "setup cache ready"
  "setup cache-backed provision"
  "setup provision"
  "setup walk file"
  "setup image workspace's git common dir"
)
for key in "${setting_keys[@]}"; do
  expected+=("c-git-rows role scope $key" "c-git-rows clone local $key")
done
for row in log status push; do
  expected+=("c-git-rows $row settings" "c-git-rows $row defaults")
done
expected+=("setup fetch lacking clone" "c-git-rows fetch settings" "c-git-rows fetch defaults")
expected+=("setup room for the copies")
for copy in "${copies[@]}"; do
  expected+=("setup $copy workspace's git common dir")
done
for copy in "${copies[@]}"; do
  expected+=("setup $copy jj reads the copied store")
done
expected+=(
  "c-jj-snapshot-memory diff image"
  "c-jj-snapshot-memory diff control"
  "c-jj-snapshot-memory name-only image"
  "c-jj-snapshot-memory name-only control"
  "c-jj-snapshot-memory name-only outputs"
  "c-handoff-head-read-memory push image"
  "c-handoff-head-read-memory standing image"
  "c-handoff-head-read-memory standing image commit"
  "c-handoff-head-read-memory push control"
  "c-handoff-head-read-memory standing control"
  "c-handoff-head-read-memory standing control commit"
)
for copy in "${r10_copies[@]}"; do
  expected+=("setup $copy fresh root")
done
for command in "${r10_role_commands[@]}" "${r10_provision_commands[@]}"; do
  expected+=("c-budget-under-gvisor $command control")
  for budget in "${budgets[@]}"; do
    expected+=("c-budget-under-gvisor $command $budget" "c-budget-under-gvisor $command $budget output")
  done
done

declare -A decided=()
passes=0
fails=0
voids=0

say() { printf '[%s] %s\n' "$(date -u +%FT%TZ)" "$*"; }

group() {
  local n=$1 grouped=""
  [[ $n =~ ^[0-9]+$ ]] || { printf '%s' "$n"; return; }
  while [ "${#n}" -gt 3 ]; do
    grouped=",${n: -3}$grouped"
    n=${n:0:${#n}-3}
  done
  printf '%s' "$n$grouped"
}

verdict() {
  local name=$1 word=$2 got=${3//$'\n'/ } want=${4//$'\n'/ } why=${5:-} known=0 each
  why=${why//$'\n'/ }
  for each in "${expected[@]}"; do
    [ "$each" = "$name" ] && known=1 && break
  done
  if [ "$known" -eq 0 ] || [ -n "${decided[$name]:-}" ]; then
    echo "CHECK probe: got [a verdict named $name] want [each expected name decided once] MISMATCH: this probe decides a verdict it does not list, or one twice"
    fails=$((fails + 1))
    return
  fi
  decided[$name]=1
  case "$word" in
    pass)
      passes=$((passes + 1))
      echo "CHECK $name: got [$got] want [$want]"
      ;;
    void)
      voids=$((voids + 1))
      echo "CHECK $name: got [$got] want [$want] VOID${why:+: $why}"
      ;;
    *)
      fails=$((fails + 1))
      echo "CHECK $name: got [$got] want [$want] MISMATCH${why:+: $why}"
      ;;
  esac
}

same() {
  if [ "$2" = "$3" ]; then verdict "$1" pass "$2" "$3"; else verdict "$1" fail "$2" "$3"; fi
}

stopped=""
stop() {
  stopped=$1
  say "STOPPED: $1"
}
going() { [ -z "$stopped" ]; }

out=$scratch/rows
results=$scratch/results.jsonl
time_bin=""

field() {
  jq -r --arg label "$1" "select(.label == \$label) | ($2 | tostring)" "$results" 2> /dev/null | tail -n 1
}

has_result() { [ -n "$(field "$1" .label)" ]; }

figures() {
  printf 'exit %s, GNU time %s KiB, sampled %s KiB (pack %s KiB, anonymous %s KiB, %s pack mappings, %s resident, of %s files), wall %s s (%s); %s' \
    "$(field "$1" .exit)" "$(group "$(field "$1" .maxrss_kib)")" "$(group "$(field "$1" .sampled_total_kib)")" \
    "$(group "$(field "$1" .sampled_pack_kib)")" "$(group "$(field "$1" .sampled_anon_kib)")" \
    "$(field "$1" .pack_mappings)" "$(field "$1" .pack_mappings_resident)" "$(field "$1" .pack_files)" "$(field "$1" .wall_s)" \
    "$(stops "$1")" "$(charge "$1")"
}

stops() {
  printf '%s ms of it stopped, in %s samples, %s of them with a process not stopped in time' \
    "$(field "$1" .stop_ms_total)" "$(field "$1" .samples_stopped)" "$(field "$1" .samples_not_stopped_in_time)"
}

charge() {
  local less daemon text
  less=$(field "$1" .cgroup_peak_less_baseline_kib)
  if signed "$less"; then
    text="pod charge $(group "$less") KiB (cgroup peak $(group "$(field "$1" .cgroup_peak_kib)") KiB less baseline $(group "$(field "$1" .cgroup_baseline_kib)") KiB; $(group "$(field "$1" .cgroup_at_largest_sample_kib)") KiB over the baseline at the tree's largest sample)"
  elif [ "$less" = null ]; then
    text="pod charge unread: no sample was taken"
  else
    text="pod charge ${less:-unread}"
  fi
  daemon=$(field "$1" .daemon_tree_peak_kib)
  [ "$daemon" = null ] || [ -z "$daemon" ] || text+=", git daemon's tree $(group "$daemon") KiB"
  printf '%s' "$text"
}

whole() { [[ $1 =~ ^[0-9]+$ ]]; }

under_bound() {
  local name=$1 label=$2 maxrss sampled want
  want="exit 0, GNU time and sampled both under $(group "$bound_kib") KiB"
  if ! has_result "$label"; then
    verdict "$name" fail "no result for $label" "$want" "the row did not run"
    return
  fi
  maxrss=$(field "$label" .maxrss_kib)
  sampled=$(field "$label" .sampled_total_kib)
  if [ "$(field "$label" .exit)" != 0 ]; then
    verdict "$name" fail "$(figures "$label")" "$want" "the command failed"
  elif ! whole "$maxrss" || ! whole "$sampled"; then
    verdict "$name" fail "$(figures "$label")" "$want" "a figure is missing"
  elif [ "$maxrss" -lt "$bound_kib" ] && [ "$sampled" -lt "$bound_kib" ]; then
    verdict "$name" pass "$(figures "$label")" "$want"
  else
    verdict "$name" fail "$(figures "$label")" "$want" "over the bound"
  fi
}

reaches_bound() {
  local name=$1 label=$2 bound=$3 what=$4 maxrss sampled top want
  want="GNU time or sampled at or over $(group "$bound") KiB ($what)"
  if ! has_result "$label"; then
    verdict "$name" fail "no result for $label" "$want" "the control did not run"
    return
  fi
  maxrss=$(field "$label" .maxrss_kib)
  sampled=$(field "$label" .sampled_total_kib)
  whole "$maxrss" || maxrss=0
  whole "$sampled" || sampled=0
  top=$maxrss
  [ "$sampled" -gt "$top" ] && top=$sampled
  if ! whole "$bound"; then
    verdict "$name" fail "$(figures "$label")" "$want" "the bound could not be read"
  elif [ "$(field "$label" .exit)" != 0 ]; then
    verdict "$name" void "$(figures "$label")" "$want" "the control did not run to its end"
  elif [ "$top" -ge "$bound" ]; then
    verdict "$name" pass "$(figures "$label")" "$want"
  else
    verdict "$name" void "$(figures "$label")" "$want" "the control stayed under its bound"
  fi
}

exits_zero() {
  if ! has_result "$2"; then
    verdict "$1" fail "no result for $2" "$3 exits 0" "the row did not run"
  elif [ "$(field "$2" .exit)" = 0 ]; then
    verdict "$1" pass "$(figures "$2")" "$3 exits 0"
  else
    verdict "$1" fail "$(figures "$2")" "$3 exits 0" "$(field "$2" .stderr_tail)"
  fi
}

print_processes() {
  jq -r --arg label "$1" 'select(.label == $label) | .processes // [] | .[] |
    "  \($label) process \(.pid) [\(.name)]: largest total \(.total_kib) KiB at \(.at_s) s: .pack \(.pack_kib) KiB, .idx \(.idx_kib) KiB, other file \(.other_file_kib) KiB, anonymous \(.anon_kib) KiB"' \
    "$results" 2> /dev/null | awk -v label="$1" 'BEGIN { n = 0 } { lines[n++] = $0 } END { if (n == 0) print "  " label ": no process was sampled"; for (i = 0; i < n; i++) print lines[i] }'
}

signed() { [[ $1 =~ ^-?[0-9]+$ ]]; }

git_holds() {
  local name=$1 label=$2 key=$3 what=$4 void=${5:-} value want
  want="exit 0, $what under $(group "$bound_kib") KiB"
  print_processes "$label"
  if ! has_result "$label"; then
    verdict "$name" fail "no result for $label" "$want" "the row did not run"
    return
  fi
  value=$(field "$label" "$key")
  if [ "$(field "$label" .exit)" != 0 ]; then
    verdict "$name" fail "$(figures "$label")" "$want" "the command failed"
  elif ! signed "$value"; then
    verdict "$name" fail "$(figures "$label")" "$want" "$what could not be read: $value"
  elif [ -n "$void" ]; then
    verdict "$name" void "$(figures "$label")" "$want" "$void"
  elif [ "$value" -lt "$bound_kib" ]; then
    verdict "$name" pass "$(figures "$label")" "$want"
  else
    verdict "$name" fail "$(figures "$label")" "$want" "over the bound"
  fi
}

git_control() {
  local name=$1 label=$2 key=$3 what=$4 void=${5:-} value want
  want="$what at or over $(group "$bound_kib") KiB (2 GiB)"
  print_processes "$label"
  if ! has_result "$label"; then
    verdict "$name" fail "no result for $label" "$want" "the control did not run"
    return
  fi
  value=$(field "$label" "$key")
  if [ -n "$void" ]; then
    verdict "$name" void "$(figures "$label")" "$want" "$void"
  elif [ "$(field "$label" .exit)" != 0 ]; then
    verdict "$name" void "$(figures "$label")" "$want" "the control did not run to its end"
  elif ! signed "$value"; then
    verdict "$name" fail "$(figures "$label")" "$want" "$what could not be read: $value"
  elif [ "$value" -ge "$bound_kib" ]; then
    verdict "$name" pass "$(figures "$label")" "$want"
  else
    verdict "$name" void "$(figures "$label")" "$want" "the control stayed under its bound"
  fi
}

measure() {
  local label=$1
  shift
  python3 "$peak" --label "$label" --time-bin "$time_bin" --out-dir "$out" --results "$results" \
    --timeout "$row_timeout" "$@"
}

setup_git() { env -u GIT_CONFIG_COUNT /usr/bin/git "$@"; }

largest_pack_bytes() {
  local bytes
  bytes=$(find "$1/.git/objects/pack" -maxdepth 1 -name '*.pack' -printf '%s\n' 2> /dev/null | sort -n | tail -n 1)
  whole "$bytes" && echo "$bytes"
}

largest_pack_kib() {
  local bytes
  bytes=$(largest_pack_bytes "$1") && echo $((bytes / 1024))
}

common_dir() {
  local dir
  dir=$(setup_git -C "$1" rev-parse --path-format=absolute --git-common-dir 2>&1) && dir=$(realpath -m "$dir")
  printf '%s' "$dir"
}

common_dir_matches() {
  local got want
  got=$(common_dir "$2")
  want=$(realpath -m "$3/.git")
  same "$1" "$got" "$want"
  [ "$got" = "$want" ]
}

copy_clone() { printf '%s' "$scratch/$1/repos/github.com/$owner/$name"; }
copy_ws() { printf '%s' "$scratch/$1/workspaces/$owner/$name/${issue,,}"; }

copy_root() {
  local to=$1 from=$root part entry i
  local -a parts made
  IFS=/ read -r -a parts <<< "${clone#"$root"/}/.git/objects/pack"
  mkdir "$to" || return 1
  made=("$from" "$to")
  for part in "${parts[@]}"; do
    for entry in "$from"/* "$from"/.[!.]* "$from"/..?*; do
      [ -e "$entry" ] || [ -L "$entry" ] || continue
      [ "${entry##*/}" != "$part" ] || continue
      cp -a "$entry" "$to/" || return 1
    done
    from=$from/$part
    to=$to/$part
    mkdir "$to" || return 1
    made+=("$from" "$to")
  done
  for entry in "$from"/* "$from"/.[!.]* "$from"/..?*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    ln "$entry" "$to/" || return 1
  done
  for ((i = 0; i < ${#made[@]}; i += 2)); do
    chmod --reference="${made[i]}" "${made[i + 1]}" || return 1
    touch -r "${made[i]}" "${made[i + 1]}" || return 1
  done
}

derived_figure() {
  local maxrss anon other
  maxrss=$(field "$1" .maxrss_kib)
  anon=$(field "$1" .max_anon_kib)
  other=$(field "$1" .max_other_file_kib)
  if whole "$maxrss" && whole "$anon" && whole "$other"; then
    echo $((maxrss - anon - other))
  fi
}

r10_figures() {
  printf 'exit %s, pack figure %s KiB (its largest sampled pack Rss), derived figure %s KiB (GNU time %s KiB less anonymous %s KiB and other file %s KiB); %s mappings of its largest pack file; wall %s s (%s); %s' \
    "$(field "$1" .exit)" "$(group "$(field "$1" .max_pack_kib)")" "$(group "${2:-unread}")" \
    "$(group "$(field "$1" .maxrss_kib)")" "$(group "$(field "$1" .max_anon_kib)")" \
    "$(group "$(field "$1" .max_other_file_kib)")" "$(field "$1" .largest_pack_file_mappings)" "$(field "$1" .wall_s)" \
    "$(stops "$1")" "$(charge "$1")"
}

same_output() {
  has_result "$1" && has_result "$2" || return 2
  cmp -s "$out/$1.out" "$out/$2.out"
}

r10_result() {
  local line
  line=$(jq -c --arg command "$1" --arg copy "$2" --arg label "$3" --argjson equal "$4" \
    --arg budget "${copy_budget[$2]:-unset}" --arg derived "$5" --arg stores "$6" --arg bound "$7" \
    --argjson slack "$derived_slack_kib" \
    'select(.label == $label) | {r10: $command, copy: $copy, jj: .argv[0], budget: $budget, label,
      exit, outputs_equal: $equal, max_pack_kib, max_other_file_kib, max_anon_kib, maxrss_kib, wall_s,
      stop_ms_total, cgroup_peak_less_baseline_kib, pack_figure_kib: .max_pack_kib,
      derived_figure_kib: ($derived | tonumber? // null), stores: ($stores | tonumber? // null),
      bound_kib: ($bound | tonumber? // null),
      derived_bound_kib: ($bound | tonumber? // null | if . == null then null else . + $slack end)}' \
    "$results" 2> /dev/null | tail -n 1)
  [ -n "$line" ] || line="{\"r10\": \"$1\", \"copy\": \"$2\", \"label\": \"$3\", \"ran\": false}"
  echo "RESULT $line"
}

r10_control() {
  local name=$1 label=$2 bytes=$3 derived=$4 pack least larger want
  if whole "$bytes"; then
    least=$(((bytes * control_share + 102399) / 102400))
    want="larger figure at or over $(group "$least") KiB, $control_share% of the .pack file's $(group "$bytes") bytes"
  else
    want="larger figure at or over $control_share% of the .pack file's size"
  fi
  if ! has_result "$label"; then
    verdict "$name" fail "no result for $label" "$want" "the control did not run"
    return
  fi
  pack=$(field "$label" .max_pack_kib)
  larger=$pack
  if signed "$derived" && whole "$pack" && [ "$derived" -gt "$pack" ]; then
    larger=$derived
  fi
  if ! whole "$bytes"; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "the .pack file's size could not be read"
  elif [ "$(field "$label" .exit)" != 0 ]; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "the control did not run to its end"
  elif ! whole "$pack" || ! signed "$derived"; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "a figure is missing"
  elif [ "$larger" -ge "$least" ]; then
    verdict "$name" pass "$(r10_figures "$label" "$derived"); larger figure $(group "$larger") KiB" "$want"
  else
    verdict "$name" fail "$(r10_figures "$label" "$derived"); larger figure $(group "$larger") KiB" "$want" \
      "the control read less than $control_share% of the pack, so it proves nothing about its patched row"
  fi
}

r10_bound() {
  local name=$1 label=$2 budget=$3 stores=$4 bound=$5 derived=$6 pack want derived_bound=unread
  whole "$bound" && derived_bound=$(group $((bound + derived_slack_kib)))
  want="exit 0, pack figure within $(group "${bound:-unread}") KiB ($budget, ${stores:-unread} stores of one $chunk_kib KiB chunk, and $slack_kib KiB) and derived figure within $derived_bound KiB (that and $derived_slack_kib KiB)"
  if ! has_result "$label"; then
    verdict "$name" fail "no result for $label" "$want" "the row did not run"
    return
  fi
  pack=$(field "$label" .max_pack_kib)
  if [ "$(field "$label" .exit)" != 0 ]; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "the command failed"
  elif ! whole "$pack" || ! signed "$derived"; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "a figure is missing"
  elif ! whole "$bound"; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "the store count could not be read from the control row"
  elif [ "$pack" -gt "$bound" ]; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "the pack figure is over its bound"
  elif [ "$derived" -gt "$((bound + derived_slack_kib))" ]; then
    verdict "$name" fail "$(r10_figures "$label" "$derived")" "$want" "the derived figure is over its bound"
  else
    verdict "$name" pass "$(r10_figures "$label" "$derived")" "$want"
  fi
}

r10_output() {
  local name=$1 label=$2 control=$3 same=$4 want
  want="stdout the same bytes as $control's"
  case $same in
    0) verdict "$name" pass "the same $(wc -c < "$out/$label.out") bytes" "$want" ;;
    1) verdict "$name" fail "$(cmp "$out/$label.out" "$out/$control.out" 2>&1 | head -n 1)" "$want" ;;
    *) verdict "$name" fail "no result for $(has_result "$label" && echo "$control" || echo "$label")" "$want" "a row did not run" ;;
  esac
}

fetched=""
fetch_jj() {
  local copy=$1 url=$2 asset_sha256=$3 binary_sha256=$4 dir=$scratch/$1-jj asset_got binary_got
  fetched=""
  mkdir -p "$dir"
  asset_got=$( (curl -fsSL --retry 3 -o "$dir/jj.tar.gz" "$url" && sha256sum "$dir/jj.tar.gz" | cut -d' ' -f1) 2>&1)
  same "setup $copy jj asset" "$asset_got" "$asset_sha256"
  [ "$asset_got" = "$asset_sha256" ] || return 0
  binary_got=$(python3 - "$dir/jj.tar.gz" "$dir/jj" 2>&1 << 'PY'
import hashlib, sys, tarfile
with tarfile.open(sys.argv[1]) as archive:
    data = archive.extractfile(archive.getmember("./jj")).read()
with open(sys.argv[2], "wb") as f:
    f.write(data)
print(hashlib.sha256(data).hexdigest())
PY
)
  same "setup $copy jj binary" "$binary_got" "$binary_sha256"
  if [ "$binary_got" = "$binary_sha256" ] && chmod 0755 "$dir/jj"; then
    fetched=$dir/jj
  fi
}

cache_pid=""
daemon_pid=""
daemon_tree=()
stop_background() {
  local pid
  for pid in "$cache_pid" "$daemon_pid"; do
    [ -n "$pid" ] || continue
    kill -TERM -- "-$pid" 2> /dev/null || kill -TERM "$pid" 2> /dev/null
    wait "$pid" 2> /dev/null
  done
  cache_pid=""
  daemon_pid=""
}

finish() {
  stop_background
  echo
  echo "======== the rows"
  if [ -s "$results" ]; then
    printf 'label\texit\twall_s\tgnu_time_kib\tsampled_kib\tpack_kib\tanonymous_kib\tpack_mappings\tpack_files\tmax_pack_kib\tmax_other_file_kib\tmax_anonymous_kib\tlargest_pack_file_mappings\tcgroup_peak_less_baseline_kib\tdaemon_tree_peak_kib\tsamples_stopped\tstop_ms_total\tstop_ms_median\tstop_ms_max\tsamples_not_stopped_in_time\n'
    jq -r '[.label, .exit, .wall_s, .maxrss_kib, .sampled_total_kib, .sampled_pack_kib, .sampled_anon_kib, .pack_mappings, .pack_files, .max_pack_kib, .max_other_file_kib, .max_anon_kib, .largest_pack_file_mappings, .cgroup_peak_less_baseline_kib, .daemon_tree_peak_kib, .samples_stopped, .stop_ms_total, .stop_ms_median, .stop_ms_max, .samples_not_stopped_in_time] | @tsv' "$results"
  else
    echo "no row was measured"
  fi
  echo
  echo "======== the verdicts no row reached"
  local name missing=0
  for name in "${expected[@]}"; do
    if [ -z "${decided[$name]:-}" ]; then
      missing=$((missing + 1))
      verdict "$name" fail "no result" "a result" "${stopped:-the step that decides it did not run}"
    fi
  done
  [ "$missing" -gt 0 ] || echo "none"
  echo
  echo "======== summary"
  echo "repository: $repo"
  echo "image: ${PACK_MEMORY_IMAGE:-unnamed}"
  echo "verdicts: ${#expected[@]}; held: $passes; void: $voids; mismatched: $fails"
  [ -z "$stopped" ] || echo "stopped: $stopped"
  if [ "$fails" -eq 0 ]; then
    echo "JOB-RESULT pass"
  else
    echo "JOB-RESULT fail"
  fi
  exit 0
}

bad_arguments=""
while [ $# -gt 0 ]; do
  case "$1" in
    --repo | --walk-file)
      if [ $# -lt 2 ]; then
        bad_arguments="$1 takes a value"
        break
      fi
      if [ "$1" = --repo ]; then repo=$2; else walk_file=$2; fi
      shift 2
      ;;
    *)
      bad_arguments="unknown argument $1"
      break
      ;;
  esac
done
if [ -z "$bad_arguments" ] && ! [[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
  bad_arguments="--repo $repo is no <owner>/<name>"
fi
if [ -z "$bad_arguments" ]; then
  case "/$walk_file/" in
    //* | */../* | */./* | *//*) bad_arguments="--walk-file $walk_file is no relative path inside the repository" ;;
  esac
fi
owner=${repo%%/*}
name=${repo#*/}

echo "== the run"
echo "repository: $repo"
echo "walk file: $walk_file"
echo "second edit: $second_file"
echo "image: ${PACK_MEMORY_IMAGE:-unnamed}"
echo "image revision label: ${PACK_MEMORY_IMAGE_REVISION:-unread}"
echo "uname: $(uname -a)"
echo "id: $(id)"
echo "processors: $(nproc)"
echo "memory: $(grep MemTotal /proc/meminfo); cgroup limit $(cat /sys/fs/cgroup/memory.max 2> /dev/null || echo unread)"
if [ -n "$bad_arguments" ]; then
  verdict "setup arguments" fail "$bad_arguments" "--repo <owner>/<name> and --walk-file <relative path>"
  stop "the arguments: $bad_arguments"
  finish
fi
verdict "setup arguments" pass "--repo $repo --walk-file $walk_file" "--repo <owner>/<name> and --walk-file <relative path>"

export HOME=$scratch/home
export XDG_CONFIG_HOME=$scratch/config
export TMPDIR=$scratch/tmp
export GIT_AUTHOR_NAME='Pack Memory Probe' GIT_COMMITTER_NAME='Pack Memory Probe'
export GIT_AUTHOR_EMAIL=probe@example.invalid GIT_COMMITTER_EMAIL=probe@example.invalid
export JJ_USER='Pack Memory Probe' JJ_EMAIL=probe@example.invalid
unset JJ_PACK_MAPPED_LIMIT JJ_TIMESTAMP JJ_OP_TIMESTAMP JJ_RANDOMNESS_SEED
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$TMPDIR" "$out" "$scratch/logs" || {
  stop "the run's directories on $scratch could not be made"
  finish
}
: > "$results"

echo
say "== GNU time 1.9, from Debian trixie's package"
time_deb=$scratch/time_1.9-0.2_amd64.deb
time_got=$( (curl -fsSL --retry 3 -o "$time_deb" "$time_url" && sha256sum "$time_deb" | cut -d' ' -f1) 2>&1)
if [ "$time_got" = "$time_sha256" ] && dpkg-deb -x "$time_deb" "$scratch/time-package" && [ -x "$scratch/time-package/usr/bin/time" ]; then
  time_bin=$scratch/time-package/usr/bin/time
  version=$(dpkg-deb -f "$time_deb" Package Version 2>&1 | tr '\n' ' ')
  same "setup GNU time" "sha256 $time_got, ${version% }" "sha256 $time_sha256, Package: time Version: 1.9-0.2"
else
  verdict "setup GNU time" fail "$time_got" "sha256 $time_sha256, extracted"
fi
[ -n "$time_bin" ] || stop "no GNU time: no row can be measured"

echo
say "== jj $control_version, R3 to R5's control, from the fork's release"
fetch_jj control "$control_url" "$control_asset_sha256" "$control_binary_sha256"
control_jj=$fetched

echo
say "== jj $r10_control_version, R10's control, from the fork's release"
fetch_jj r10-control "$r10_control_url" "$r10_control_asset_sha256" "$r10_control_binary_sha256"
r10_control_jj=""
if [ -n "$fetched" ]; then
  printed=$("$fetched" --version 2>&1)
  same "setup r10-control jj version" "$printed" "$r10_control_prints"
  [ "$printed" != "$r10_control_prints" ] || r10_control_jj=$fetched
fi

echo
say "== the volume, the image and the versions"
echo "the volume: $(awk -v at="$scratch" '$2 == at' /proc/mounts)"
df -B1 "$scratch" | tail -n 1
echo "image: ${PACK_MEMORY_IMAGE:-unnamed} (org.opencontainers.image.revision: ${PACK_MEMORY_IMAGE_REVISION:-unread})"
echo "legion version: $(legion version 2>&1)"
echo "git: $(command -v git) -> $(/usr/bin/git --version)"
image_jj=$(command -v jj)
image_jj_version=$("$image_jj" --version 2>&1)
echo "the image's jj: $image_jj -> $image_jj_version"
echo "R3 to R5's control jj: ${control_jj:-none} -> $([ -n "$control_jj" ] && "$control_jj" --version 2>&1)"
echo "R10's control jj: ${r10_control_jj:-none} -> $([ -n "$r10_control_jj" ] && "$r10_control_jj" --version 2>&1)"
echo "JJ_PACK_MAPPED_LIMIT: ${JJ_PACK_MAPPED_LIMIT-unset}"
echo "the role's git block:"
env | grep '^GIT_CONFIG_' | sort -V | sed 's/^/  /'

if [ -x "$released_jj" ] && grep -qxF "real=$released_jj" "$image_jj" 2> /dev/null; then
  verdict "setup r10 released jj" pass "$image_jj runs $released_jj: $("$released_jj" --version 2>&1)" "the binary the image's jj wrapper runs"
else
  verdict "setup r10 released jj" fail "$image_jj names $(grep -m 1 '^real=' "$image_jj" 2>&1 || echo 'no real= line'); $released_jj is $([ -x "$released_jj" ] || echo 'not ')executable" \
    "the binary the image's jj wrapper runs, $released_jj"
  released_jj=""
fi
copy_jj[control]=$control_jj
copy_jj[r10-control]=$r10_control_jj
for budget in "${budgets[@]}"; do
  copy_jj[r10-$budget]=$released_jj
done

echo
say "== the image reads: git config --system --get of the four pack settings, and the image's jj --version"
for i in "${!setting_keys[@]}"; do
  same "c-pack-window-config system ${setting_keys[$i]}" "$(git config --system --get "${setting_keys[$i]}" 2>&1)" "${setting_values[$i]}"
done
tool_version=${PACK_MEMORY_JJ_TOOL_VERSION:-}
want="jj $tool_version-<commit>, the release worker.Dockerfile's ARG JJ_TOOL names"
if [ -z "$tool_version" ]; then
  verdict "c-release-source image jj version" fail "$image_jj_version" "$want" "the harness passed no PACK_MEMORY_JJ_TOOL_VERSION"
else
  case "$image_jj_version" in
    "jj $tool_version" | "jj $tool_version-"*) verdict "c-release-source image jj version" pass "$image_jj_version" "$want" ;;
    *) verdict "c-release-source image jj version" fail "$image_jj_version" "$want" ;;
  esac
fi

daemon_dir=$scratch/daemon
github_url=https://github.com/$repo

root=$scratch/legion
clone=$root/repos/github.com/$owner/$name
source_repo=$clone/.git
ws=$root/workspaces/$owner/$name/${issue,,}
default_branch=""
if going; then
  echo
  say "== legion workspace-init cache --repo $repo"
  secrets=$scratch/secrets
  mkdir -p "$secrets" "$scratch/cache"
  chmod 0700 "$secrets"
  od -An -N16 -tx1 /dev/urandom | tr -d ' \n' > "$secrets/provision-token"
  od -An -N16 -tx1 /dev/urandom | tr -d ' \n' > "$secrets/cache-token"
  chmod 0600 "$secrets/provision-token" "$secrets/cache-token"
  started=$SECONDS
  LEGION_PROVISION_TOKEN_FILE=$secrets/provision-token LEGION_REPOSITORY_CACHE_TOKEN_FILE=$secrets/cache-token \
    setsid legion workspace-init cache --repo "$repo" --root "$scratch/cache" --listen "$cache_listen" --refresh 24h \
    > "$scratch/logs/cache.log" 2>&1 < /dev/null &
  cache_pid=$!
  health=""
  while :; do
    if health=$(curl -fsS --max-time 10 "http://$cache_listen/healthz" 2> /dev/null) &&
      [ "$(jq -r .ready <<< "$health" 2> /dev/null)" = true ] && [ "$(jq -r '.defaultBranchOnly // false' <<< "$health" 2> /dev/null)" = true ]; then
      break
    fi
    health=""
    if ! kill -0 "$cache_pid" 2> /dev/null; then
      echo "the cache's process ended before it answered ready"
      break
    fi
    if [ $((SECONDS - started)) -ge "$row_timeout" ]; then
      echo "the cache did not answer ready in $row_timeout s"
      break
    fi
    sleep 5
  done
  tail -n 20 "$scratch/logs/cache.log"
  if [ -n "$health" ]; then
    if default_branch=$(setup_git --git-dir="$scratch/cache/$owner/$name.git" symbolic-ref --short HEAD 2>&1); then
      verdict "setup cache ready" pass "ready after $((SECONDS - started)) s: $health" "/healthz answers ready and defaultBranchOnly"
    else
      verdict "setup cache ready" fail "default branch: $default_branch" "/healthz answers ready and defaultBranchOnly"
      stop "the repository cache named no default branch"
    fi
  else
    verdict "setup cache ready" fail "no ready answer" "/healthz answers ready and defaultBranchOnly"
    stop "the repository cache never answered ready"
  fi
fi


if going; then
  echo
  say "== legion workspace-init provision, its jj commands through the measuring jj"
  mkdir -p "$here/bin" "$root"
  {
    echo '#!/usr/bin/env bash'
    echo '# The measuring jj of pack-memory-probe.sh: the image'"'"'s jj under the sampler.'
    printf 'image_jj=%q\npeak=%q\nout=%q\nresults=%q\ntime_bin=%q\ncounter=%q\ntimeout=%q\n' \
      "$image_jj" "$peak" "$out" "$results" "$time_bin" "$here/provision-count" "$row_timeout"
    cat << 'SH'
n=$(($(cat "$counter" 2> /dev/null || echo 0) + 1))
echo "$n" > "$counter"
# The label names the subcommand: the first two words that are no option or an option's value.
words=""
count=0
skip=0
for arg; do
  if [ "$skip" -eq 1 ]; then
    skip=0
    continue
  fi
  case "$arg" in
    -R | --repository | --config | --config-file | --at-operation | --at-op | --color | \
      -r | --revision | --revisions | -m | --message | -T | --template | --name | --sparse-patterns) skip=1 ;;
    -*) ;;
    *[!a-z-]*) break ;;
    *)
      words="$words-$arg"
      count=$((count + 1))
      [ "$count" -lt 2 ] || break
      ;;
  esac
done
label=$(printf 'provision-%02d-jj%s' "$n" "$words")
exec python3 "$peak" --label "$label" --time-bin "$time_bin" --out-dir "$out" --results "$results" \
  --timeout "$timeout" --inherit -- "$image_jj" "$@"
SH
  } > "$here/bin/jj"
  chmod 0755 "$here/bin/jj"
  before=$(wc -l < "$results")
  started=$SECONDS
  (cd "$root" && PATH=$here/bin:$PATH TMPDIR=/tmp LEGION_PROVISION_TOKEN_FILE=$secrets/provision-token \
    LEGION_REPOSITORY_CACHE_URL="http://$cache_listen" LEGION_REPOSITORY_CACHE_TOKEN_FILE=$secrets/cache-token \
    legion workspace-init provision --issue "$issue" --repo "$repo" --default-branch "$default_branch" \
    --root "$root" --credential-helper '!legion git-credential') \
    > "$scratch/logs/provision.log" 2>&1 < /dev/null
  status=$?
  cat "$scratch/logs/provision.log"
  echo "exit $status in $((SECONDS - started)) s"
  cache_success_re="^workspace-init: [1-9][0-9,]* bytes from the repository cache http://${cache_listen//./\\.} in [0-9a-zµ.]+, its history verified in [0-9a-zµ.]+; [0-9,]+ bytes from GitHub for the delta \([0-9]+ refs?\)$"
  from_cache=$(grep -cE "$cache_success_re" "$scratch/logs/provision.log")
  if [ "$status" -eq 0 ] && [ "$from_cache" -gt 0 ]; then
    verdict "setup cache-backed provision" pass "exit 0, filled the clone from the repository cache" "exit 0, filled the clone from the repository cache"
  else
    verdict "setup cache-backed provision" fail "exit $status, $from_cache cache-stream success lines" "exit 0, filled the clone from the repository cache"
    stop "workspace-init provision did not fill the clone from the cache"
  fi
  tail -n +"$((before + 1))" "$results" | sed 's/^/RESULT /'
  provisioned=$(wc -l < "$results")
  if [ "$status" -eq 0 ] && [ -d "$ws" ] && [ "$provisioned" -gt "$before" ]; then
    verdict "setup provision" pass "exit 0, $ws, $((provisioned - before)) jj commands measured" "exit 0, the workspace, its jj commands measured"
  else
    verdict "setup provision" fail "exit $status, $((provisioned - before)) jj commands measured" "exit 0, the workspace, its jj commands measured"
    stop "workspace-init provision made no workspace"
  fi
fi

if going; then
  stop_background
  echo
  say "== the git daemon, outside every measured tree, serving a bare copy of the clone to the push rows"
  daemon_ok=0
  mkdir -p "$daemon_dir"
  if setup_git clone --bare --local --quiet "$source_repo" "$daemon_dir/source.git" > "$scratch/logs/source-copy.log" 2>&1; then
    setsid env -u GIT_CONFIG_COUNT /usr/bin/git daemon --export-all --enable=receive-pack --informative-errors \
      --reuseaddr --listen=127.0.0.1 --port="$daemon_port" --base-path="$daemon_dir" \
      > "$scratch/logs/git-daemon.log" 2>&1 < /dev/null &
    daemon_pid=$!
    for _ in $(seq 1 60); do
      if setup_git ls-remote "git://127.0.0.1:$daemon_port/source.git" HEAD > /dev/null 2>&1; then
        daemon_ok=1
        daemon_tree=(--daemon "$daemon_pid")
        break
      fi
      sleep 1
    done
  else
    cat "$scratch/logs/source-copy.log"
  fi
  served=$(setup_git ls-remote "git://127.0.0.1:$daemon_port/source.git" HEAD 2>&1 | head -n 1)
  if [ "$daemon_ok" -eq 1 ]; then
    verdict "setup git daemon" pass "serving the clone's HEAD: $served" "the daemon serves the clone's copy"
  else
    verdict "setup git daemon" fail "${served:-nothing}" "the daemon serves the clone's copy"
    tail -n 20 "$scratch/logs/git-daemon.log"
  fi
fi

if going; then
  echo
  say "== the workspace"
  if common_dir_matches "setup image workspace's git common dir" "$ws" "$clone"; then
    echo "files: $(setup_git -C "$ws" ls-files | wc -l); HEAD $(setup_git -C "$ws" rev-parse HEAD); .git: $(cat "$ws/.git")"
    echo "the clone's packs:"
    find "$clone/.git/objects/pack" -maxdepth 1 -type f -printf '  %s %f\n' | sort -k2
    tracked=$(setup_git -C "$ws" ls-files --error-unmatch -- "$walk_file" 2>&1)
    same "setup walk file" "$tracked" "$walk_file"
    setup_git --git-dir="$clone/.git" config remote.origin.pushurl "git://127.0.0.1:$daemon_port/source.git"
  else
    stop "the workspace's git common dir is not its own clone's .git"
  fi
fi

mkdir -p "$scratch/leak-check"
cat > "$scratch/leak-check/public-leak-check.sh" << 'SH'
#!/usr/bin/env bash
# Clears every call: the push rows measure memory, and the rule pass still reads each push.
exit 0
SH
chmod 0755 "$scratch/leak-check/public-leak-check.sh"
export PUBLIC_LEAK_CHECK=$scratch/leak-check/public-leak-check.sh
mkdir -p "$scratch/rules"
cat > "$scratch/rules/private-name-rules.toml" << 'TOML'
title = "the pack-memory probe's own rules"

[[rules]]
id = "pack_memory_probe_rule"
description = "a host no push of this probe carries"
regex = '''never-pushed-host[.]pack-memory[.]invalid'''
TOML
export LEGION_PRIVATE_NAME_RULES_FILE=$scratch/rules/private-name-rules.toml

if going; then
  echo
  say "== the four pack settings, in the role's environment"
  cd "$ws" || stop "cd $ws"
  for i in "${!setting_keys[@]}"; do
    key=${setting_keys[$i]}
    value=${setting_values[$i]}
    scoped=$(git config --show-scope --get "$key" 2>&1 | tr '\t' ' ')
    clone_local=$(git --git-dir="$clone/.git" config --local --get "$key" 2>&1)
    same "c-git-rows role scope $key" "$scoped" "command $value"
    same "c-git-rows clone local $key" "$clone_local" "$value"
  done
fi

forced=(--unset GIT_CONFIG_COUNT --env GIT_CONFIG_NOSYSTEM=1)
charge_field=.cgroup_peak_less_baseline_kib
charge_what="the pod's charge"
tree_field=.sampled_total_kib
tree_what="the push's own process tree (its largest sampled total)"

fetch_estimate() {
  local tip=$1 k=$2 base
  base=$(setup_git --git-dir="$clone/.git" rev-parse --verify --quiet "$tip~$k^{commit}") || return 0
  printf '%s %s %s\n' "$base" "$(setup_git --git-dir="$clone/.git" rev-list --count "$base..$tip")" \
    "$(setup_git "${defaults[@]}" --git-dir="$clone/.git" rev-list --objects --no-object-names "$base..$tip" |
      setup_git "${defaults[@]}" --git-dir="$clone/.git" cat-file --batch-check='%(objectsize:disk)' |
      awk '/missing/ { next } { n++; s += $1 } END { print n + 0, s + 0 }')"
}

pack_objects() {
  od -An -tu1 -j8 -N4 "$1" | awk '{ print $1 * 16777216 + $2 * 65536 + $3 * 256 + $4 }'
}

fetch_rows() {
  local tip k line base="" commits objects bytes chosen="" lack=$scratch/lacking.git arm row
  local before new pack status held absent got want reason void lack_pack branch=$default_branch
  local -a tried=()
  local -A received=() received_objects=()
  echo
  say "== the fetch rows: the newer commits of $branch from $github_url, into a clone that lacks them"
  tip=$(setup_git --git-dir="$clone/.git" rev-parse --verify --quiet "refs/remotes/origin/$branch^{commit}")
  want="a bare repository holding $branch at <tip>~K alone, fetched by id from GitHub, in one pack, <tip> absent"
  if [ -z "$tip" ]; then
    verdict "setup fetch lacking clone" fail "the workspace's clone has no refs/remotes/origin/$branch" "$want"
    return
  fi
  echo "the default branch's tip in the workspace's clone: $tip"
  for k in "${fetch_ladder[@]}"; do
    line=$(fetch_estimate "$tip" "$k")
    if [ -z "$line" ]; then
      echo "K=$k: $tip~$k does not exist"
      tried+=("K=$k: no such commit")
      continue
    fi
    read -r base commits objects bytes <<< "$line"
    echo "K=$k: $tip~$k is $base; $commits commits, $objects objects, $(group "$bytes") bytes on the clone's disk"
    tried+=("K=$k: $(group "$bytes") bytes")
    if [ "$bytes" -ge "$fetch_floor" ]; then
      chosen=$k
      break
    fi
  done
  if [ -z "$chosen" ]; then
    reason="no step of the ladder has newer objects taking $(group "$fetch_floor") bytes on the clone's disk ($(printf '%s; ' "${tried[@]}" | sed 's/; $//'))"
    echo "$reason, so no fetch row runs"
    verdict "setup fetch lacking clone" void "no repository was made" "$want" "$reason"
    verdict "c-git-rows fetch settings" void "no fetch row ran" "exit 0, $charge_what under $(group "$bound_kib") KiB" "$reason"
    verdict "c-git-rows fetch defaults" void "no fetch row ran" "$charge_what at or over $(group "$bound_kib") KiB (2 GiB)" "$reason"
    return
  fi
  echo "K CHOSEN: $chosen; $tip~$chosen is $base; the estimate: $commits commits, $objects objects, $(group "$bytes") bytes"
  rm -rf "$lack"
  started=$SECONDS
  setup_git init --bare --quiet "$lack" && setup_git --git-dir="$lack" symbolic-ref HEAD "refs/heads/$branch" &&
    setup_git -c fetch.unpackLimit=1 --git-dir="$lack" fetch --no-tags --quiet "$github_url" "$base:refs/heads/$branch" \
      > "$scratch/logs/lacking-fetch.log" 2>&1
  status=$?
  echo "git fetch --no-tags $github_url $base:refs/heads/$branch into a new bare repository: exit $status in $((SECONDS - started)) s"
  tail -n 5 "$scratch/logs/lacking-fetch.log"
  held=$(setup_git --git-dir="$lack" rev-parse --verify --quiet "refs/heads/$branch")
  lack_pack=$(find "$lack/objects/pack" -maxdepth 1 -name '*.pack' 2> /dev/null)
  absent=present
  setup_git --git-dir="$lack" cat-file -e "$tip" 2> /dev/null || absent=absent
  got="exit $status; $branch at ${held:-nothing}; $(grep -c . <<< "$lack_pack") packs; $tip $absent"
  want="exit 0; $branch at $base; 1 packs; $tip absent"
  same "setup fetch lacking clone" "$got" "$want"
  if [ "$got" != "$want" ]; then
    rm -rf "$lack"
    return
  fi
  echo "its pack: $(group "$(stat -c %s "$lack_pack")") bytes, $(group "$(pack_objects "$lack_pack")") objects"
  for arm in settings defaults; do
    row=$scratch/fetch-$arm
    rm -rf "$row"
    if ! setup_git clone --local --no-checkout --quiet "$lack" "$row" > "$scratch/logs/fetch-$arm-copy.log" 2>&1; then
      cat "$scratch/logs/fetch-$arm-copy.log"
      continue
    fi
    before=$(find "$row/.git/objects/pack" -maxdepth 1 -name '*.pack' | sort)
    echo "the $arm row, GitHub's $branch now: $(setup_git ls-remote "$github_url" "refs/heads/$branch" 2>&1)"
    if [ "$arm" = settings ]; then
      (cd "$row" && measure git-fetch-settings -- git fetch --no-tags "$github_url" "+refs/heads/$branch:refs/remotes/origin/$branch")
    else
      (cd "$row" && measure git-fetch-defaults "${forced[@]}" -- git "${defaults[@]}" fetch --no-tags "$github_url" "+refs/heads/$branch:refs/remotes/origin/$branch")
    fi
    new=$(comm -13 <(echo "$before") <(find "$row/.git/objects/pack" -maxdepth 1 -name '*.pack' | sort))
    received[$arm]=0
    received_objects[$arm]=0
    for pack in $new; do
      received[$arm]=$((received[$arm] + $(stat -c %s "$pack")))
      received_objects[$arm]=$((received_objects[$arm] + $(pack_objects "$pack")))
    done
    echo "the $arm fetch: K $chosen, estimate $(group "$bytes") bytes; its new pack $(group "${received[$arm]}") bytes, $(group "${received_objects[$arm]}") objects (${new:-no pack});" \
      "$(setup_git --git-dir="$row/.git" rev-list --count "$base..refs/remotes/origin/$branch" 2>&1) commits it brought"
    rm -rf "$row"
  done
  rm -rf "$lack"
  for arm in settings defaults; do
    void=""
    if [ -n "${received[$arm]:-}" ] && [ "${received[$arm]}" -lt "$fetch_floor" ]; then
      void="its new pack was $(group "${received[$arm]}") bytes, under the $(group "$fetch_floor") the row needs to exercise index-pack"
    fi
    if [ "$arm" = settings ]; then
      git_holds "c-git-rows fetch settings" git-fetch-settings "$charge_field" "$charge_what" "$void"
    else
      git_control "c-git-rows fetch defaults" git-fetch-defaults "$charge_field" "$charge_what" "$void"
    fi
  done
}

if going; then
  echo
  say "== the git rows: each with the role's settings, then with git's defaults forced"
  cd "$ws" || stop "cd $ws"
fi
if going; then
  measure git-log-settings -- git log --first-parent -- "$walk_file"
  measure git-log-defaults "${forced[@]}" -- git "${defaults[@]}" log --first-parent -- "$walk_file"
  git_holds "c-git-rows log settings" git-log-settings "$charge_field" "$charge_what"
  git_control "c-git-rows log defaults" git-log-defaults "$charge_field" "$charge_what"

  measure git-status-settings -- git status
  measure git-status-defaults "${forced[@]}" -- git "${defaults[@]}" status
  git_holds "c-git-rows status settings" git-status-settings "$charge_field" "$charge_what"
  git_control "c-git-rows status defaults" git-status-defaults "$charge_field" "$charge_what"

  if [ "${daemon_ok:-0}" -eq 1 ]; then
    for arm in settings defaults; do
      printf 'pack-memory probe: the push with %s\n' "$arm" >> "$ws/$walk_file"
      git add -- "$walk_file" && git commit --quiet -m "pack-memory probe: the push with $arm"
      if [ "$arm" = settings ]; then
        measure git-push-settings "${daemon_tree[@]}" -- git push origin "HEAD:refs/heads/pack-memory/push-settings"
      else
        measure git-push-defaults "${daemon_tree[@]}" "${forced[@]}" -- git "${defaults[@]}" push origin "HEAD:refs/heads/pack-memory/push-defaults"
      fi
    done
    git_holds "c-git-rows push settings" git-push-settings "$tree_field" "$tree_what"
    git_control "c-git-rows push defaults" git-push-defaults "$tree_field" "$tree_what"
  fi

  fetch_rows
fi

control_clone=$(copy_clone control)
control_ws=$(copy_ws control)
export JJ_TIMESTAMP=$jj_timestamp JJ_OP_TIMESTAMP=$jj_timestamp
if going; then
  echo
  say "== the room for ${#copies[@]} copies of the provisioning root, and one fresh root at a time"
  cd "$scratch" || stop "cd $scratch"
  df -k "$scratch"
  root_kib=$(du -sk "$root" | cut -f1)
  packs_kib=$(du -sk "$clone/.git/objects/pack" | cut -f1)
  echo "du -s of the original root $root: $(group "$root_kib") KiB, of which its clone's packs, which every copy hardlinks: $(group "$packs_kib") KiB"
  available_kib=$(df -Pk "$scratch" | awk 'NR == 2 { print $4 }')
  want="room for ${#copies[@]} copies and one fresh root, each the original root less its packs"
  if whole "$root_kib" && whole "$packs_kib" && whole "$available_kib"; then
    need_kib=$(((${#copies[@]} + 1) * (root_kib - packs_kib)))
    if [ "$available_kib" -ge "$need_kib" ]; then
      verdict "setup room for the copies" pass "$(group "$available_kib") KiB available, $(group "$need_kib") KiB needed" "$want"
    else
      verdict "setup room for the copies" fail "$(group "$available_kib") KiB available, $(group "$need_kib") KiB needed" "$want"
      stop "the volume cannot hold the copies: $(group "$available_kib") KiB available, $(group "$need_kib") KiB needed"
    fi
  else
    verdict "setup room for the copies" fail "du or df unread: root [$root_kib], packs [$packs_kib], available [$available_kib]" "$want"
    stop "the room for the copies could not be read"
  fi
fi

if going; then
  pointer=$(cat "$ws/.git")
  entry=${pointer##*/}
  echo "the image workspace's .git: $pointer"
  echo "the original's packs:"
  stat -c '  inode %i, %h links: %n' "$clone/.git/objects/pack"/*
  for copy in "${copies[@]}"; do
    each_clone=$(copy_clone "$copy")
    each_ws=$(copy_ws "$copy")
    echo
    say "== the $copy copy of the provisioning root, its packs hardlinked"
    started=$SECONDS
    if copy_root "$scratch/$copy"; then
      echo "copied in $((SECONDS - started)) s; its packs:"
      stat -c '  inode %i, %h links: %n' "$each_clone/.git/objects/pack"/*
      printf 'gitdir: %s\n' "$each_clone/.git/worktrees/$entry" > "$each_ws/.git"
      echo "the $copy workspace's .git: $(cat "$each_ws/.git")"
      (cd "$each_ws" && setup_git worktree repair 2>&1)
    else
      echo "the copy to $scratch/$copy failed"
    fi
    if ! common_dir_matches "setup $copy workspace's git common dir" "$each_ws" "$each_clone"; then
      stop "the $copy workspace's git common dir is not its own clone's .git"
      break
    fi
  done
fi
if going; then
  original=$(common_dir "$ws")
  echo "the image workspace's git common dir now: $original"
  [ "$original" = "$(realpath -m "$clone/.git")" ] || stop "the image workspace's git common dir is no longer its own clone's .git"
fi

declare -A ready=()
if going; then
  echo
  say "== each jj reads its copy's store, the working copy untouched"
  echo "the image's jj on the original:"
  (cd "$ws" && JJ_RANDOMNESS_SEED=100 "$image_jj" --ignore-working-copy -R "$ws" op log -n1 2>&1)
  for copy in "${copies[@]}"; do
    jj=${copy_jj[$copy]}
    budget=${copy_budget[$copy]:-}
    each_ws=$(copy_ws "$copy")
    want="exit 0"
    [ "$copy" != control ] || want="exit 0, no Reindexing"
    if [ -z "$jj" ]; then
      verdict "setup $copy jj reads the copied store" fail "no jj for the $copy copy" "$want"
      [ "$copy" != control ] || { stop "no control jj"; break; }
      continue
    fi
    read_back=$(cd "$each_ws" && env JJ_RANDOMNESS_SEED=100 ${budget:+"JJ_PACK_MAPPED_LIMIT=$budget"} "$jj" --ignore-working-copy -R "$each_ws" op log -n1 2>&1)
    status=$?
    echo "$jj ($("$jj" --version 2>&1)) on the $copy copy, JJ_PACK_MAPPED_LIMIT ${budget:-unset}:"
    echo "$read_back"
    got="exit $status"
    ! grep -q Reindexing <<< "$read_back" || got="$got, Reindexing"
    if [ "$status" -eq 0 ] && { [ "$copy" != control ] || [ "$got" = "exit 0" ]; }; then
      verdict "setup $copy jj reads the copied store" pass "$got" "$want"
      ready[$copy]=1
    else
      verdict "setup $copy jj reads the copied store" fail "$got" "$want"
      if [ "$copy" = control ]; then
        stop "jj $control_version cannot read the store the image's jj wrote"
        break
      fi
    fi
  done
fi

standing_args=(log -r @- --no-graph -T commit_id)

edit_two_dirs() {
  printf 'pack-memory probe: an edit the jj rows snapshot\n' >> "$1/$walk_file"
  mkdir -p "$(dirname "$1/$second_file")"
  printf 'pack-memory probe: an edit the jj rows snapshot\n' >> "$1/$second_file"
}

declare -A pushed=()
jj_rows() {
  local copy=$1 dir=$2 jj=$3
  echo
  say "== the jj rows on the $copy copy, with $jj ($("$jj" --version 2>&1))"
  cd "$dir" || {
    stop "cd $dir"
    return
  }
  edit_two_dirs "$dir"
  measure "$copy-jj-diff" --env JJ_RANDOMNESS_SEED=101 -- "$jj" -R "$dir" diff
  measure "$copy-jj-diff-name-only" --env JJ_RANDOMNESS_SEED=102 -- "$jj" -R "$dir" diff --name-only
  git add -- "$walk_file" "$second_file" && git commit --quiet -m "pack-memory probe: the $copy copy's commit"
  measure "$copy-git-push" "${daemon_tree[@]}" -- git push origin "HEAD:refs/heads/pack-memory/$copy"
  pushed[$copy]=$(git rev-parse HEAD)
  echo "pushed: ${pushed[$copy]}"
  measure "$copy-standing" --env JJ_RANDOMNESS_SEED=103 -- "$jj" -R "$dir" "${standing_args[@]}"
}

if going; then
  jj_rows image "$ws" "$image_jj"
fi
if going; then
  jj_rows control "$control_ws" "$control_jj"
fi

if going; then
  echo
  say "== the jj verdicts"
  control_pack_kib=$(largest_pack_kib "$control_clone")
  echo "the control clone's pack: $(group "${control_pack_kib:-unread}") KiB"
  edited=$(printf '%s\n' "$walk_file" "$second_file" | sort)

  under_bound "c-jj-snapshot-memory diff image" image-jj-diff
  reaches_bound "c-jj-snapshot-memory diff control" control-jj-diff "${control_pack_kib:-unread}" "the pack's size"
  under_bound "c-jj-snapshot-memory name-only image" image-jj-diff-name-only
  reaches_bound "c-jj-snapshot-memory name-only control" control-jj-diff-name-only "${control_pack_kib:-unread}" "the pack's size"
  image_names=$(sort "$out/image-jj-diff-name-only.out" 2> /dev/null | tr '\n' ' ')
  control_names=$(sort "$out/control-jj-diff-name-only.out" 2> /dev/null | tr '\n' ' ')
  same "c-jj-snapshot-memory name-only outputs" "image: $image_names; control: $control_names" \
    "image: $(tr '\n' ' ' <<< "$edited"); control: $(tr '\n' ' ' <<< "$edited")"

  for copy in image control; do
    exits_zero "c-handoff-head-read-memory push $copy" "$copy-git-push" "git push of the $copy copy's commit"
    standing=$(cat "$out/$copy-standing.out" 2> /dev/null)
    if [[ ${pushed[$copy]:-} =~ ^[0-9a-f]{40}$ ]]; then
      same "c-handoff-head-read-memory standing $copy commit" "$standing" "${pushed[$copy]}"
    else
      verdict "c-handoff-head-read-memory standing $copy commit" fail "$standing" "the pushed commit's 40-character id" "no commit was pushed"
    fi
  done
  under_bound "c-handoff-head-read-memory standing image" image-standing
  reaches_bound "c-handoff-head-read-memory standing control" control-standing "${control_pack_kib:-unread}" "the pack's size"
fi

r10_rows() {
  local copy=$1 dir jj
  local -a limit=()
  dir=$(copy_ws "$copy")
  jj=${copy_jj[$copy]}
  [ -z "${copy_budget[$copy]:-}" ] || limit=(--env "JJ_PACK_MAPPED_LIMIT=${copy_budget[$copy]}")
  echo
  say "== R10's role commands on the $copy copy, with $jj ($("$jj" --version 2>&1)), JJ_PACK_MAPPED_LIMIT ${copy_budget[$copy]:-unset}"
  cd "$dir" || {
    echo "cd $dir failed, so the $copy copy runs no role command"
    return
  }
  measure "$copy-file-list" "${limit[@]}" --env JJ_RANDOMNESS_SEED=201 -- "$jj" --ignore-working-copy -R "$dir" file list -r @-
  measure "$copy-standing" "${limit[@]}" --env JJ_RANDOMNESS_SEED=202 -- "$jj" -R "$dir" "${standing_args[@]}"
  measure "$copy-new" "${limit[@]}" --env JJ_RANDOMNESS_SEED=205 -- "$jj" -R "$dir" new
  edit_two_dirs "$dir"
  measure "$copy-diff" "${limit[@]}" --env JJ_RANDOMNESS_SEED=206 -- "$jj" -R "$dir" diff
  measure "$copy-log-walk" "${limit[@]}" --env JJ_RANDOMNESS_SEED=207 -- "$jj" --ignore-working-copy -R "$dir" log -r '::@-' -- "$walk_file"
}

if going; then
  for copy in "${r10_copies[@]}"; do
    if [ -n "${ready[$copy]:-}" ]; then
      r10_rows "$copy"
    fi
  done
fi

fresh=$scratch/r10-provision
fresh_clone=$fresh/repos/github.com/$owner/$name
declare -A r10_label=()
for command in "${r10_role_commands[@]}"; do
  r10_label[$command]=$command
done
provision_steps=()

rewritten=""
fresh_path() {
  local text=$1 before after digits
  while [[ $text == *"$clone.clone-"* ]]; do
    before=${text%%"$clone.clone-"*}
    after=${text#*"$clone.clone-"}
    digits=${after%%[!0-9]*}
    text=$before$clone${after#"$digits"}
  done
  rewritten=${text//"$root"/"$fresh"}
}

r10_provision() {
  local copy=$1 jj=${copy_jj[$1]} step label cwd n=0 status i source_inodes fresh_inodes
  local -a limit=() argv
  [ -z "${copy_budget[$copy]:-}" ] || limit=(--env "JJ_PACK_MAPPED_LIMIT=${copy_budget[$copy]}")
  echo
  say "== R10's provisioning rows for the $copy copy's jj, $jj, JJ_PACK_MAPPED_LIMIT ${copy_budget[$copy]:-unset}, on a fresh root"
  cd "$scratch" || return
  rm -rf "$fresh"
  mkdir -p "${fresh_clone%/*}" "$fresh/workspaces/$owner/$name"
  if ! setup_git clone --quiet --no-checkout "$source_repo" "$fresh_clone" > "$scratch/logs/$copy-fresh-clone.log" 2>&1; then
    verdict "setup $copy fresh root" fail "$(tail -n 3 "$scratch/logs/$copy-fresh-clone.log")" "a git clone --no-checkout of the source clone, its packs hardlinked"
    rm -rf "$fresh"
    return
  fi
  source_inodes=$(stat -c %i "$source_repo/objects/pack"/*.pack 2> /dev/null | sort | tr '\n' ' ')
  fresh_inodes=$(stat -c %i "$fresh_clone/.git/objects/pack"/*.pack 2> /dev/null | sort | tr '\n' ' ')
  same "setup $copy fresh root" "a git clone --no-checkout of the source clone, its packs' inodes ${fresh_inodes% }" \
    "a git clone --no-checkout of the source clone, its packs' inodes ${source_inodes% }"
  if [ "$fresh_inodes" != "$source_inodes" ]; then
    rm -rf "$fresh"
    return
  fi
  for step in "${provision_steps[@]}"; do
    n=$((n + 1))
    label=$(jq -r .label <<< "$step")
    fresh_path "$(jq -r .cwd <<< "$step")"
    cwd=$rewritten
    mapfile -d '' argv < <(jq -j '.argv[1:][] | ., "\u0000"' <<< "$step")
    for i in "${!argv[@]}"; do
      fresh_path "${argv[i]}"
      argv[i]=$rewritten
    done
    (cd "$cwd" && measure "$copy-$label" --unset GIT_CONFIG_COUNT "${limit[@]}" --env "JJ_RANDOMNESS_SEED=$((300 + n))" -- "$jj" "${argv[@]}")
    status=$?
    if [ "$status" -ne 0 ]; then
      echo "$copy-$label exited $status, so the steps after it, which rest on it, do not run"
      break
    fi
  done
  rm -rf "$fresh"
  echo "the fresh root is removed"
}

if going; then
  mapfile -t provision_steps < <(jq -c 'select(.label | startswith("provision-"))' "$results")
  echo
  say "== the original provision's jj commands, which each fresh root replays: ${#provision_steps[@]}"
  for step in "${provision_steps[@]}"; do
    label=$(jq -r .label <<< "$step")
    echo "  $label"
    for command in "${r10_provision_commands[@]}"; do
      if [[ $label == *-jj-$command ]] && [ -z "${r10_label[$command]:-}" ]; then
        r10_label[$command]=$label
      fi
    done
  done
  for copy in "${r10_copies[@]}"; do
    if [ -n "${copy_jj[$copy]}" ]; then
      r10_provision "$copy"
    fi
  done
fi

if going; then
  echo
  say "== R10's verdicts"
  r10_pack_bytes=$(largest_pack_bytes "$(copy_clone r10-control)")
  echo "the .pack file's size, read from the r10-control copy's clone: $(group "${r10_pack_bytes:-unread}") bytes"
  for command in "${r10_role_commands[@]}" "${r10_provision_commands[@]}"; do
    suffix=${r10_label[$command]:-unrecorded-$command}
    control=r10-control-$suffix
    stores=$(field "$control" .largest_pack_file_mappings)
    control_derived=$(derived_figure "$control")
    r10_result "$command" r10-control "$control" null "$control_derived" "$stores" ""
    r10_control "c-budget-under-gvisor $command control" "$control" "$r10_pack_bytes" "$control_derived"
    for budget in "${budgets[@]}"; do
      label=r10-$budget-$suffix
      bound=""
      if whole "$stores"; then
        bound=$((${budget_kib[$budget]} + stores * chunk_kib + slack_kib))
      fi
      derived=$(derived_figure "$label")
      same_output "$label" "$control"
      same=$?
      case $same in
        0) equal=true ;;
        1) equal=false ;;
        *) equal=null ;;
      esac
      r10_result "$command" "r10-$budget" "$label" "$equal" "$derived" "$stores" "$bound"
      r10_bound "c-budget-under-gvisor $command $budget" "$label" "$budget" "$stores" "$bound" "$derived"
      r10_output "c-budget-under-gvisor $command $budget output" "$label" "$control" "$same"
    done
  done
fi

finish
