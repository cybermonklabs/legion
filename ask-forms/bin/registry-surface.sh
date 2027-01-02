set -euo pipefail
root=$PWD; w=$(mktemp -d); base=$1
git worktree add -q --detach "$w/base" "$base"
mkdir -p "$w/head/bin" "$w/main/bin"
go -C "$root/packages/daemon" build -o "$w/head/bin/legion" ./cmd/legion
go -C "$w/base/packages/daemon" build -o "$w/main/bin/legion" ./cmd/legion
for b in head main; do printf '#!/bin/sh\necho "STARTED A SECOND DAEMON: $*"\n' > "$w/$b/bin/legiond"; chmod 755 "$w/$b/bin/legiond"; done
bad=0
scene() {
  local build=$1 name=$2 identity=$3 d="$w/$1-$2"; mkdir -p "$d/home" "$d/xdg/legion" "$d/state" "$d/p"
  cp "$(command -v sleep)" "$d/p/$name"; "$d/p/$name" 600 & local pid=$!
  printf 'project: OLD\nport: 13370\npostgres_dsn: postgres://127.0.0.1:1/legion\nstate_dir: %s\n' "$d/state" > "$d/legion.yaml"
  printf '[{"team":"OLD","configPath":"%s","pid":%d,"port":13370,"bind":"127.0.0.1","stateDir":"%s","startedAt":"2027-01-02T00:00:00Z"}]\n' "$d/legion.yaml" "$pid" "$d/state" > "$d/xdg/legion/legions.json"
  if [ "$identity" = damaged ]; then printf '{"team":"OLD","pid":' > "$d/state/.legion-identity-$(printf OLD | sha256sum | cut -d' ' -f1).json"; fi
  for c in "status OLD" "stop --config $d/legion.yaml" "restart OLD"; do
    local rc=0 out; out=$(HOME="$d/home" XDG_STATE_HOME="$d/xdg" "$w/$build/bin/legion" $c 2>&1) || rc=$?
    local alive=gone kept=removed; kill -0 "$pid" 2>/dev/null && alive=alive
    grep -q '"team": *"OLD"' "$d/xdg/legion/legions.json" && kept=kept
    printf 'RESULT %s process=%s identity=%s | legion %s -> exit %s, process %s, entry %s | %s\n' "$build" "$name" "$identity" "${c%% *}" "$rc" "$alive" "$kept" "$(printf %s "$out" | tr '\n' ' ')"
    if [ "$build" = head ]; then [ "$rc" = 1 ] && [ "$alive" = alive ] && [ "$kept" = kept ] && [[ $out == *"cannot check whether pid $pid is this daemon"* ]] || bad=1; fi
  done
  kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true
}
for build in head main; do for name in legion worker; do for identity in none damaged; do scene $build $name $identity; done; done; done
[ "$bad" = 0 ] && echo "RESULT head: every command refused, signalled nothing and kept the entry"
exit "$bad"
