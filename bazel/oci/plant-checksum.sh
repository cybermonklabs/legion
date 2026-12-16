#!/usr/bin/env bash
# plant-checksum.sh <kind> [--remote-downloader <grpc address>] [--root <dir>] [--no-plant]
#
# Shows that a repository rule of bazel/oci/inputs.bzl refuses bytes its checksum does not name. It
# copies the worktree (each file git lists, tracked or untracked but not ignored) to a scratch
# directory, changes the last hex digit of one checksum that one repository of the kind reads, and
# fetches that repository with a fresh output base and a fresh repository cache:
#
#   fetch    dockerfile_fetch     the sha256 of the pins lock's first row
#   base     oci_layout_pull      the digest of the FROM line of the repository's stage
#   debs     apt_lock_debs        the sha256 of the apt lock's first row
#   proxy    recorded_proxy       the sha256 of the record's first row fetched from its upstream
#   notices  notices_lock_files   the sha256 of notices.lock's first row
#   wheels   url_lock_files       the sha256 of the lock's first row
#
# The repository is the first call of the rule in MODULE.bazel, spelled with the rule's own name. It
# prints Bazel's last 20 lines and then `plant-checksum: <kind>: refused as expected` or
# `plant-checksum: <kind>: NOT refused: <why>`. A refusal counts only where Bazel exited non-zero and
# its output names the planted digest: `Checksum was <x> but wanted <planted>`, or for base
# oci_layout_pull's own `the blob sha256:<planted>`, since a planted FROM digest names a blob
# ghcr.io does not serve and so never reaches a checksum comparison. A refusal that names another
# digest is no proof that the plant was seen. With --remote-downloader the fetch goes through that
# remote downloader, with credentials propagated, as the image leg runs it; its refusal is its own
# text, so it counts where Bazel exited non-zero and its output names the repository.
#
# --root <dir>: the tree to copy instead of this script's worktree. It must be in a git worktree.
#   bazel/oci/inputs-fixture.sh points it at its scratch copy of the fixture module.
# --no-plant: plants nothing, as a control. The fetch then passes, and this reports NOT refused.
#
# Bazel reads no home or system bazelrc: one could name a remote downloader or a repository cache,
# and then which source served the bytes would be that file's choice and not this command's.
#
# Exit 0 when refused as expected; 1 when not; 2 on a usage error, or where nothing can be planted:
# MODULE.bazel holds no repository of the kind, or the file it reads holds no checksum of the shape
# above. No repository is no pass.
# BAZEL names the Bazel command (default: bazel).
set -euo pipefail
shopt -s inherit_errexit

bazel=${BAZEL:-bazel}

usage() {
  echo "usage: plant-checksum.sh <fetch|base|debs|proxy|notices|wheels> [--remote-downloader <grpc address>] [--root <dir>] [--no-plant]" >&2
  exit 2
}

kind=${1-}
[ "$#" -eq 0 ] || shift
case $kind in
  fetch) rule=dockerfile_fetch ;;
  base) rule=oci_layout_pull ;;
  debs) rule=apt_lock_debs ;;
  proxy) rule=recorded_proxy ;;
  notices) rule=notices_lock_files ;;
  wheels) rule=url_lock_files ;;
  *) usage ;;
esac

# nothing <reason>: exit 2, naming why there is nothing to plant or nothing to fetch.
nothing() {
  echo "plant-checksum: $kind: $*" >&2
  exit 2
}

downloader=
root=
plant=true
while [ "$#" -gt 0 ]; do
  case $1 in
    --remote-downloader)
      [ "$#" -ge 2 ] && [ -n "$2" ] || usage
      downloader=$2
      shift 2
      ;;
    --root)
      [ "$#" -ge 2 ] && [ -n "$2" ] || usage
      root=$2
      shift 2
      ;;
    --no-plant)
      plant=false
      shift
      ;;
    *) usage ;;
  esac
done

if [ -z "$root" ]; then
  root=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel) ||
    nothing "this script is in no git worktree; name one with --root"
fi
[ -d "$root" ] || nothing "--root $root is no directory"
root=$(cd "$root" && pwd)
git -C "$root" rev-parse --git-dir >/dev/null 2>&1 ||
  nothing "$root is in no git worktree, and this copies the files git lists there"
[ -f "$root/MODULE.bazel" ] || nothing "$root holds no MODULE.bazel"

# Prints `<line>\t<name>\t<attr>...` of the first call of `rule` in MODULE.bazel (ARGV[1]), each
# attr of `attrs` a string; exits 1 where there is no call, and 3, naming why, where the first call
# lacks one of them. It reads tokens, not lines, as scripts/check-pins-locks.sh reads MODULE.bazel,
# so a call spread over lines reads as one, and a comment that looks like a call is none.
first_call='
function token(kind, value, line) {
  tokens++
  token_kind[tokens] = kind
  token_value[tokens] = value
  token_line[tokens] = line
}

# Splits the file into names, strings and single punctuation characters, and drops comments.
function tokenize(path,    line, n, i, j, len, c, quote, text, start_line, in_string) {
  n = 0
  in_string = 0
  while ((getline line < path) > 0) {
    n++
    len = length(line)
    i = 1
    while (i <= len) {
      c = substr(line, i, 1)
      if (in_string) {
        if (c == "\\") {
          text = text substr(line, i + 1, 1)
          i += 2
          continue
        }
        if (c == quote) {
          in_string = 0
          token("string", text, start_line)
        } else text = text c
        i++
        continue
      }
      if (c == "#") break
      if (c == "\"" || c == "\047") {
        in_string = 1
        quote = c
        text = ""
        start_line = n
        i++
        continue
      }
      if (c ~ /[A-Za-z_]/) {
        j = i + 1
        while (j <= len && substr(line, j, 1) ~ /[A-Za-z0-9_]/) j++
        token("name", substr(line, i, j - i), n)
        i = j
        continue
      }
      if (c != " " && c != "\t") token("punct", c, n)
      i++
    }
    if (in_string) text = text "\n"
  }
  close(path)
}

BEGIN {
  module = ARGV[1]
  tokenize(module)
  wanted = split("name " attrs, want, " ")
  for (t = 1; t <= tokens; t++) {
    if (token_kind[t] != "name" || token_value[t] != rule) continue
    if (token_kind[t + 1] != "punct" || token_value[t + 1] != "(") continue
    depth = 0
    for (u = t + 1; u <= tokens; u++) {
      if (token_kind[u] == "punct" && index("([{", token_value[u])) depth++
      else if (token_kind[u] == "punct" && index(")]}", token_value[u])) {
        depth--
        if (depth == 0) break
      } else if (depth == 1 && token_kind[u] == "name" && token_kind[u + 1] == "punct" &&
                 token_value[u + 1] == "=" && token_kind[u + 2] == "string" &&
                 token_kind[u + 3] == "punct" && (token_value[u + 3] == "," || token_value[u + 3] == ")"))
        value[token_value[u]] = token_value[u + 2]
    }
    out = token_line[t]
    for (i = 1; i <= wanted; i++) {
      if (!(want[i] in value) || value[want[i]] == "") {
        print module ":" token_line[t] ": the first " rule " call has no " want[i] " = \"<string>\"" > "/dev/stderr"
        exit 3
      }
      out = out "\t" value[want[i]]
    }
    print out
    exit 0
  }
  exit 1
}
'

attrs=lock
[ "$kind" != base ] || attrs="dockerfile stage"
found_status=0
found=$(awk -v rule="$rule" -v attrs="$attrs" "$first_call" "$root/MODULE.bazel") || found_status=$?
case $found_status in
  0) ;;
  1) nothing "$root/MODULE.bazel holds no $rule( call, so there is no repository of this kind to plant in" ;;
  *) nothing "cannot read the first $rule( call of $root/MODULE.bazel" ;;
esac
IFS=$'\t' read -r call_line repo label stage <<<"$found"

# label_path <label>: the path from the root of a label of the main repository (//pkg:file, //:file
# or :file, with or without a leading @ or @@), or a failure for any other label.
label_path() {
  local label=$1 rest package file
  label=${label#@@}
  label=${label#@}
  case $label in
    //*:*)
      rest=${label#//}
      package=${rest%%:*}
      file=${rest#*:}
      ;;
    :*)
      package=
      file=${label#:}
      ;;
    *) return 1 ;;
  esac
  [ -n "$file" ] || return 1
  printf '%s\n' "${package:+$package/}$file"
}
read_file=$(label_path "$label") ||
  nothing "@$repo (MODULE.bazel:$call_line) reads $label, which is no file of the main repository"

scratch=$(mktemp -d)
copy=$scratch/tree
output_base=$scratch/output-base
cache=$scratch/repository-cache
mkdir -p "$copy" "$output_base" "$cache"

# Stops the Bazel server of this output base, by its own command and failing that by the exact PID
# it recorded, and removes the scratch directory. A fetched repository's context/ is read-only, so
# write permission comes back before the removal.
# shellcheck disable=SC2329 # run by the EXIT trap below
cleanup() {
  local pid_file=$output_base/server/server.pid.txt pid
  if [ -f "$pid_file" ]; then
    pid=$(<"$pid_file")
    (cd "$copy" && "$bazel" --nohome_rc --nosystem_rc --output_base="$output_base" shutdown) >/dev/null 2>&1 ||
      kill "$pid" 2>/dev/null || true
  fi
  chmod -R u+w "$scratch" 2>/dev/null || true
  rm -rf -- "$scratch" || echo "plant-checksum: could not remove $scratch" >&2
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The files git lists, less any that are gone from the tree, any node_modules and the bazel-*
# links of a workspace that made them: the sources, as a fresh checkout holds them with this
# worktree's edits.
git -C "$root" ls-files -z --cached --others --exclude-standard >"$scratch/listed"
while IFS= read -r -d '' path; do
  case /$path/ in */node_modules/*) continue ;; esac
  case $path in bazel-*) continue ;; esac
  [ -e "$root/$path" ] || [ -L "$root/$path" ] || continue
  printf '%s\0' "$path"
done <"$scratch/listed" >"$scratch/files"
tar -C "$root" --null --no-recursion -T "$scratch/files" -cf - | tar -C "$copy" -xf -

target=$copy/$read_file
[ -f "$target" ] || nothing "@$repo (MODULE.bazel:$call_line) reads $read_file, which the copy of $root does not hold"

# Finds the checksum of the shape the table above names in the file (ARGV[1]), writes
# `<where> <old hex> <new hex>` to the file `info`, and prints the file with the new hex in place of
# the old one; exits 1, printing nothing, where there is none. The new hex is the old one with its
# last digit changed, so the plant is one character and the rule's own refusal names it.
# shellcheck disable=SC2016 # an awk program: its $ fields are awk's, not the shell's
plant_lines='
function is_hex(text) {
  return length(text) == 64 && text ~ /^[0-9a-f]+$/
}

function found(hex,    p) {
  if (old != "" || !is_hex(hex)) return
  old = hex
  new = substr(hex, 1, 63) (substr(hex, 64, 1) == "0" ? "1" : "0")
  where = FNR
  p = index($0, old)
  $0 = substr($0, 1, p - 1) new substr($0, p + 64)
}

{
  if (old == "" && !tried) {
    if (kind == "base") {
      if (NF == 4 && toupper($1) == "FROM" && $4 == stage && toupper($3) == "AS") {
        tried = 1
        at = index($2, "@sha256:")
        if (at) found(substr($2, at + 8))
      }
    } else if (kind == "fetch") {
      if (NF > 0 && $1 !~ /^#/) {
        tried = 1
        n = split($2, sums, ",")
        for (i = 1; i <= n; i++)
          if (substr(sums[i], 1, 7) == "sha256:") found(substr(sums[i], 8))
      }
    } else if (kind == "debs") {
      if (NF > 0 && substr($0, 1, 1) != "#") {
        tried = 1
        if (NF == 6) found($4)
      }
    } else if (kind == "notices") {
      if (FNR > 1 && NF > 0) {
        tried = 1
        if (split($0, row, "\t") == 5) found(row[5])
      }
    } else if (kind == "wheels") {
      if (NF > 0 && substr($0, 1, 1) != "#") {
        tried = 1
        if (split($0, row, "\t") == 3) found(row[1])
      }
    }
  }
  lines[FNR] = $0
}

END {
  if (old == "") exit 1
  print where " " old " " new > info
  for (i = 1; i <= FNR; i++) print lines[i]
}
'

# The same for a record (ARGV[1]): the first row with no committed file, which the rule fetches
# from the record's upstream with its sha256. A committed body is held by the rule's own comparison,
# which names no "Checksum was" line, so a plant there would prove nothing this command reads.
plant_record='
import json
import re
import sys

path, info = sys.argv[1], sys.argv[2]
with open(path) as handle:
    record = json.load(handle)
for index, row in enumerate(record.get("responses") or []):
    old = row.get("sha256")
    if row.get("file") or not isinstance(old, str) or not re.fullmatch("[0-9a-f]{64}", old):
        continue
    new = old[:63] + ("1" if old[63] == "0" else "0")
    row["sha256"] = new
    with open(info, "w") as handle:
        handle.write("responses[%d]:%s %s %s\n" % (index, row.get("path"), old, new))
    json.dump(record, sys.stdout, indent=2)
    sys.stdout.write("\n")
    sys.exit(0)
sys.exit(1)
'

planted_status=0
if [ "$kind" = proxy ]; then
  PYTHONDONTWRITEBYTECODE=1 python3 -c "$plant_record" "$target" "$scratch/info" >"$scratch/planted" || planted_status=$?
else
  awk -v kind="$kind" -v stage="$stage" -v info="$scratch/info" "$plant_lines" "$target" >"$scratch/planted" || planted_status=$?
fi
case $kind in
  fetch) shape="sha256:<64 hex> in its first row" ;;
  base) shape="line FROM <reference>@sha256:<64 hex> AS $stage" ;;
  debs) shape="first row of six fields whose fourth is a sha256" ;;
  proxy) shape="row with no committed file and a sha256" ;;
  notices) shape="first row of five tab-separated fields whose fifth is a sha256" ;;
  wheels) shape="first row of three tab-separated fields whose first is a sha256" ;;
esac
[ "$planted_status" -eq 0 ] || nothing "@$repo (MODULE.bazel:$call_line) reads $read_file, which holds no $shape"
read -r where old new <"$scratch/info"
if [ "$plant" = true ]; then
  # The copy is the file's own: cat keeps its mode, where a rename would take the new file's.
  cat "$scratch/planted" >"$target"
  echo "plant-checksum: $kind: @$repo (MODULE.bazel:$call_line) reads $read_file; planted $new at $read_file:$where, where it held $old"
else
  echo "plant-checksum: $kind: @$repo (MODULE.bazel:$call_line) reads $read_file; --no-plant: $read_file:$where keeps $old, and a plant would write $new"
fi

flags=(--repository_cache="$cache" "--repo=@$repo")
if [ -n "$downloader" ]; then
  # Bazel 8.9.0 refuses the remote downloader without a gRPC remote cache, so the address is both.
  flags+=("--remote_cache=$downloader" "--experimental_remote_downloader=$downloader" --experimental_remote_downloader_propagate_credentials=true)
fi
echo "plant-checksum: $kind: bazel fetch ${flags[*]:1}, with a fresh output base and repository cache, in a copy of $root"
status=0
(cd "$copy" && "$bazel" --nohome_rc --nosystem_rc --output_base="$output_base" fetch "${flags[@]}") >"$scratch/bazel.log" 2>&1 || status=$?
tail -n 20 "$scratch/bazel.log"

if [ "$status" -eq 0 ]; then
  echo "plant-checksum: $kind: NOT refused: bazel fetch exited 0"
  exit 1
fi
if [ -n "$downloader" ]; then
  if grep -qF -- "$repo" "$scratch/bazel.log"; then
    echo "plant-checksum: $kind: refused as expected"
    exit 0
  fi
  echo "plant-checksum: $kind: NOT refused: bazel fetch exited $status, and its output does not name $repo"
  exit 1
fi
if [ "$kind" = base ]; then
  refusal="the blob sha256:$new"
  grep -qF -- "$refusal" "$scratch/bazel.log" && refused=true || refused=false
else
  refusal="Checksum was <x> but wanted $new"
  grep -qE -- "Checksum was [^ ]+ but wanted $new" "$scratch/bazel.log" && refused=true || refused=false
fi
if [ "$refused" = true ]; then
  echo "plant-checksum: $kind: refused as expected"
  exit 0
fi
echo "plant-checksum: $kind: NOT refused: bazel fetch exited $status, and its output holds no \`$refusal\`"
exit 1
