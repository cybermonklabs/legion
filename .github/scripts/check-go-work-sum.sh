#!/usr/bin/env bash
# Fails when a download in the root Go workspace, or in the worker image's workspace (go.work less
# the modules its Dockerfile drops), needs a checksum that neither go.work.sum nor the go.sum
# files of the modules it uses hold, when the go.mod of a module go.work uses does not hold the
# versions the workspace resolves, and when a used module that commits a go.sum is not tidy with
# no workspace: go mod tidy would change its go.mod or go.sum.
#
# Why the checksums: the worker image's go mod download (the go-modules stage of
# packages/daemon/docker/worker.Dockerfile) once died after 864 s on `stream error INTERNAL_ERROR`
# asking sum.golang.org for two modules.
# A workspace download asks the checksum database only for a hash no committed file holds.
# With every hash committed, the download needs only the module proxy (key-checkout control).
# This part does not cover downloads that do not read the root go.work.sum: a tool's build from its
# own module outside the workspace (each module under tools/pinned, such as the one
# scripts/go-third-party-notices.sh builds go-licenses from, whose go.sum holds every checksum that
# build reads), or module-mode downloads such as the listener image's go mod
# download, the GOWORK=off builds that .github/scripts/build-envoy-command.sh runs in
# packages/envoy for the architecture-check and spec-check actions, the heldport wrapper
# image's build of packages/envoy/infra, and the listener image's envoy-infra build, in a workspace
# of packages/envoy/infra and packages/envoy alone that holds no go.work.sum (`go work init . ..` in
# packages/envoy/docker/Dockerfile).
#
# Why the worker image's workspace too: the go-modules stage drops packages/envoy/infra from its
# go.work (its `go work edit -dropuse` RUN) and copies only the go.mod and go.sum of the modules
# left. Without infra's requirements the workspace selects lower versions of some modules, and its
# download needs their checksums, which a download in the root workspace never reads. So a second
# copy holds that workspace: go.work with the same edit, the go.work.sum the first download left
# (so a line both workspaces need is named once, for the root workspace), and the go.mod and go.sum
# of each module left. go mod download all runs there, as the stage's go mod download does: with no
# argument in a workspace it downloads all. Any line it adds to go.work.sum fails the check.
# The edit is read from the Dockerfile, not written here: the -dropuse flags of each `go work edit`
# command in the RUN instructions of the go-modules stage (the stage `FROM … AS go-modules`
# names) of packages/daemon/docker/worker.Dockerfile, up to the command that runs its go mod
# download (directly, or through the stage's retry wrapper /tmp/retry-fetch.sh), applied in the
# Dockerfile's order, so a flag the stage gains or loses changes the second copy too. The
# instructions are read as the image checks read them (workflow_paths.dockerfile_instructions,
# which skips comment and blank lines inside a continuation, as Docker does), each RUN's simple
# commands as shell_commands.py reads a shell line or an exec-form array, and a command's flags as
# Go's flag package reads its words, a boolean's value as strconv.ParseBool reads it: so a word
# echo or printf prints, a LABEL, a comment, an edit after the download, an edit in another stage
# and an edit that writes no go.work (-print or -json true) count for nothing. The check fails,
# naming the Dockerfile, when that stage holds no -dropuse before its download, since the second
# download would then only repeat the first, when no stage is named go-modules, or when that stage
# runs no go mod download. It fails, naming the line, on what it cannot copy or cannot read: a
# flag that drops no module go.work uses; a `go work edit` flag other than -dropuse, or a go work
# subcommand other than edit (use, sync, …), which the second copy would not make; a go.work file
# other than the stage's own (`go.work` resolved against the stage's WORKDIR); a script other than
# the retry wrapper, or the wrapper running anything but go mod download; another program handed a
# go command; and a heredoc, whose lines the instruction reader does not join. It reads no other
# way of changing the workspace before the download, such as a COPY onto go.work, an ENV GOWORK, a
# sed of go.work, or a go command that changes a module's go.mod.
#
# Why each module's go.sum: those module-mode builds read one module's go.mod and go.sum alone,
# and with -mod=readonly a hash missing there, such as a raised version's go.mod hash, fails them
# with "missing go.sum entry". A workspace download also reads go.work.sum and the other modules'
# go.sum files, so the part above does not see that hash missing. So in each used module that
# commits a go.sum, go mod tidy -diff runs with no workspace (GOWORK=off) in the copy, and any
# change it would make fails the check, with the diff.
#
# Why the go.mod files: Bazel builds and tests every Go target at the one resolution of the root
# workspace (MODULE.bazel's go_deps reads go.work), but the builds that ship resolve from one
# module's go.mod, or two: the envoy server image (packages/envoy/docker/Dockerfile), whose
# envoy-infra build resolves from the go.mod files of packages/envoy/infra and packages/envoy in a
# workspace of the two alone, the GOWORK=off builds of build-envoy-command.sh, the heldport wrapper
# image's build of packages/envoy/infra, and the worker image's go-modules stage, which drops
# packages/envoy/infra from its go.work. A
# `go get` in one module raises that module's go.mod alone, and a new import can take
# a package from a module that only another module's go.mod requires: Bazel would then test
# versions that no shipped build links. go work sync writes into each module's go.mod the version
# the workspace selects of every module that provides that module a package, so it changes no
# go.mod while each holds the workspace's resolution.
#
# Resolve the pinned toolchain once with go env GOROOT. An older Go can switch here and verify
# the toolchain against the checksum database, as a build does. Every later command uses that
# toolchain's Go with GOTOOLCHAIN=local.
#
# Copy go.work, go.work.sum, and each used module's go.mod and go.sum at the same relative paths
# so local replacements still resolve, and link every other file of each used module into the
# copy (cp -s): go work sync reads a module's packages to learn which modules provide them, and
# with no source it would change nothing. Run go mod download all in the copy with GOSUMDB=off,
# so the module download asks the checksum database for nothing. Go writes any missing content
# hashes and the go.mod hashes of versions it reads, even ones it does not select. Compare
# go.work.sum in the checkout and the copy: it is the only checksum file a workspace download
# writes. Then run go work sync in the copy, with GOSUMDB=off since it writes the go.sum of each
# module whose go.mod it changes. It loads each module's own graph, with no workspace, which can
# name versions the workspace's graph never reaches, so it fetches the go.mod of those from the
# same proxy. It runs with a build cache of its own in the scratch directory: it reads each
# package through Go's module index, which it writes to the build cache, and where that write
# fails (a read-only GOCACHE, as Bazel's sandbox mounts the caller's) the package does not load,
# no error is printed, and the sync changes nothing. Compare each used module's go.mod in the
# checkout and the copy. Unverified hashes and synced files stay in the copy, even if a kill
# prevents its cleanup.
# Before go work sync, go mod tidy -diff runs in each used module of the copy that holds a go.sum,
# with GOWORK=off and the sync's build cache, for the same reason.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
copy="$scratch/workspace"
mkdir -- "$copy"

# The used modules' directories, relative to the repository's root, as go.work names them.
uses=()

copy_inputs() {
  local dir other
  jq -j '.Use[]? | .DiskPath + "\u0000"' "$scratch/work.json" > "$scratch/uses" || return
  while IFS= read -r -d '' dir; do
    if [[ "$dir" = /* || "/$dir/" = */../* ]]; then
      printf '::error file=go.work::use path must stay inside the root workspace: %s\n' "$dir" >&2
      return 1
    fi
    uses+=("${dir#./}")
  done < "$scratch/uses"
  cp -- go.work "$copy/go.work" || return
  if [[ -e go.work.sum ]]; then
    cp -- go.work.sum "$copy/go.work.sum" || return
  fi
  # Link first, then copy: a module inside another used module (packages/envoy/infra) is linked
  # with that module, and the go.mod and go.sum of each used module, the files Go writes, then
  # replace their links with copies, so no write reaches the checkout.
  for dir in "${uses[@]}"; do
    for other in "${uses[@]}"; do
      if [[ "$other" != "$dir" && ("$other" = . || "$dir" = "$other"/*) ]]; then
        continue 2
      fi
    done
    mkdir -p -- "$copy/$dir" && cp -RsT -- "$PWD/$dir" "$copy/$dir" || return
  done
  for dir in "${uses[@]}"; do
    cp --remove-destination -- "./$dir/go.mod" "$copy/$dir/go.mod" || return
    if [[ -e "$dir/go.sum" ]]; then
      cp --remove-destination -- "./$dir/go.sum" "$copy/$dir/go.sum" || return
    fi
  done
}

# The worker image's workspace, as the go-modules stage of the Dockerfile builds it. image_drops
# holds the stage's edit, one "<line>\t<value>" row for each -dropuse flag of a `go work edit`
# command, <line> being the line its instruction starts on; image_uses the modules left and
# image_dropped the modules the edit drops, in go.work's order, relative to the repository's root.
# The Dockerfile is read before either download, so a refusal costs no download.
dockerfile=packages/daemon/docker/worker.Dockerfile
image_stage=go-modules
image="$scratch/image"
image_uses=()
image_dropped=()
image_noops=()

# The reader exits 3 when it refuses the Dockerfile, with an ::error line of its own, and with any
# other status when it could not run. PYTHONDONTWRITEBYTECODE keeps the imports from leaving a
# __pycache__ in the tree. The caller's PYTHONPATH stays after it: a Bazel target's declared PyYAML
# is there (bazel/tools/defs.bzl).
read_status=0
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts${PYTHONPATH:+:$PYTHONPATH} python3 - "$dockerfile" "$image_stage" \
  > "$scratch/image-drops" 2> "$scratch/image.err" <<'PY' || read_status=$?
import json
import posixpath
import re
import sys

from shell_commands import command_of, commands_of
from workflow_paths import dockerfile_instructions, read_docker_file

path, stage_name = sys.argv[1], sys.argv[2]
# Docker's own RUN flags (--mount, --network, --security, --device), before the command.
RUN_FLAGS = re.compile(r"^(?:--[A-Za-z][\w-]*(?:=\S*)?\s+)*")
# A heredoc's start, `<<WORD` or `<<-WORD`, quoted or not, and no here-string (`<<<`).
HEREDOC = re.compile(r"(?<!<)<<(?!<)-?[\"']?[A-Za-z_]")
# go work edit's flags that take no value but `=<bool>`. -print and -json print the edited go.work
# and write nothing while they are true; -fmt only reformats it.
BOOLEAN_FLAGS = {"fmt", "print", "json"}
# The words strconv.ParseBool reads, which Go's flag package reads a boolean flag's value with.
TRUE_WORDS = {"1", "t", "T", "TRUE", "true", "True"}
FALSE_WORDS = {"0", "f", "F", "FALSE", "false", "False"}
# The stage's retry wrapper (packages/daemon/docker/retry-fetch.sh, bind-mounted there): it runs
# its arguments as a command, and once more if they fail. This check reads it only as the stage's
# `go mod download`; any other script, and the wrapper running anything else, is refused.
RETRY_WRAPPER = "/tmp/retry-fetch.sh"
# Commands that print their words and run none of them.
PRINTERS = {"echo", "printf"}


def refuse(line, message):
    where = f"file={path},line={line}" if line else f"file={path}"
    print(f"::error {where}::{message}", file=sys.stderr)
    sys.exit(3)


def go_args(words):
    """The words after `go` when the command is go (by that name or a path to it), else None."""
    return words[1:] if words and (words[0] == "go" or words[0].endswith("/go")) else None


def runs_go(words):
    """Whether a word after the command is a go that runs `work` or `mod download`: the command
    hands a go command to another program."""
    return any((go_args(words[i:]) or [None])[0] == "work" or (go_args(words[i:]) or [])[:2] == ["mod", "download"]
               for i in range(1, len(words)))


def dropuse_values(line, words, workdir):
    """The -dropuse values of one `go work edit` command, whose words after `edit` are words, read
    as Go's flag package reads them: flags up to `--` or the first word that is no flag, a value
    after `=` or in the next word, but a boolean flag's only after `=`, read as strconv.ParseBool
    reads it. Any flag that changes go.work other than -dropuse is refused, since the second
    download would not make that change, and so is a file other than the stage's go.work (the
    operand, resolved against the stage's WORKDIR). A command with -print or -json true writes no
    go.work and drops nothing."""
    values, output, i = [], {"print": False, "json": False}, 0
    while i < len(words) and words[i] != "--" and words[i].startswith("-") and words[i] != "-":
        flag, has_value, value = words[i].partition("=")
        name = flag.lstrip("-")
        if name in BOOLEAN_FLAGS:
            if has_value and value not in TRUE_WORDS | FALSE_WORDS:
                refuse(line, f"go work edit {words[i]}, in this RUN of stage {stage_name}, gives {flag} a value "
                             f"strconv.ParseBool does not read, so Go refuses the command; write {flag}, "
                             f"{flag}=true or {flag}=false")
            if name in output:
                output[name] = not has_value or value in TRUE_WORDS
        elif name == "dropuse":
            if not has_value:
                i += 1
                value = words[i] if i < len(words) else ""
            values.append(value)
        else:
            refuse(line, f"go work edit {flag}, in this RUN of stage {stage_name}, changes go.work in a way "
                         f"this check does not make in its copy of the worker image's workspace, which it "
                         f"edits with the stage's -dropuse flags alone; teach "
                         f".github/scripts/check-go-work-sum.sh the flag, or make the edit with -dropuse")
        i += 1
    operands = words[i + 1:] if words[i:i + 1] == ["--"] else words[i:]
    workspace = posixpath.join(workdir, "go.work")
    if len(operands) > 1:
        refuse(line, f"go work edit, in this RUN of stage {stage_name}, is given {len(operands)} files "
                     f"({' '.join(operands)}), and Go takes one at most; edit go.work, by no file name or "
                     f"by its own")
    for operand in operands:
        if posixpath.normpath(posixpath.join(workdir, operand)) != workspace:
            refuse(line, f"go work edit, in this RUN of stage {stage_name}, edits {operand}, which is not the "
                         f"stage's go.work ({workspace}, from its WORKDIR), so this check cannot tell what "
                         f"it does to the workspace the stage downloads; edit go.work, by no file name or "
                         f"by its own")
    return [] if output["print"] or output["json"] else values


# Each RUN of the stage, up to the command that runs its go mod download, in order, with the WORKDIR
# it runs under: a stage built FROM an earlier stage starts in that stage's last WORKDIR, any
# other in `/`, as check-image-build-inputs.sh reads them.
stage, found, downloaded = None, False, False
workdir, finals = "/", {}
for line, command, arguments in dockerfile_instructions(read_docker_file(path)):
    if command == "FROM":
        if stage is not None:
            finals[stage] = workdir
        words = [word for word in arguments.split() if not word.startswith("--")]
        stage = words[2].lower() if len(words) >= 3 and words[1].upper() == "AS" else None
        workdir = finals.get(words[0].lower(), "/") if words else "/"
        found = found or stage == stage_name
        continue
    if command == "WORKDIR":
        workdir = posixpath.normpath(posixpath.join(workdir, arguments))
        continue
    if stage != stage_name or command != "RUN" or downloaded:
        continue
    body = RUN_FLAGS.sub("", arguments, count=1)
    if body.startswith("["):
        try:
            words = json.loads(body)
        except json.JSONDecodeError as error:
            refuse(line, f"this RUN of stage {stage_name} is a malformed JSON array ({error.msg}), so this "
                         f"check cannot read its go work edit flags; write it as valid JSON")
        if not isinstance(words, list) or not all(isinstance(word, str) for word in words):
            refuse(line, f"this RUN of stage {stage_name} is a JSON value other than an array of strings; "
                         f"write each word as a string")
        # The exec form runs its words with no shell; an interpreter's -c script among them is read
        # as shell, as shell_commands reads one.
        commands = command_of(list(words))
    elif HEREDOC.search(body):
        refuse(line, f"this RUN of stage {stage_name} holds a heredoc, whose lines this check does not "
                     f"read as the RUN's, so it cannot tell whether they run go work edit; write the "
                     f"commands on the RUN's own lines")
    else:
        commands = commands_of(body)
    for words in commands:
        if words[0] == RETRY_WRAPPER:
            if (go_args(words[1:]) or [])[:2] != ["mod", "download"]:
                refuse(line, f"{RETRY_WRAPPER}, in this RUN of stage {stage_name}, runs `{' '.join(words[1:])}`; this "
                             f"check reads that wrapper only as the stage's `go mod download`, so it cannot tell "
                             f"what this does to the workspace. Run the command directly")
            downloaded = True
            break
        if words[0].endswith(".sh"):
            refuse(line, f"this RUN of stage {stage_name} runs the script {words[0]}, which this check cannot "
                         f"read, so it cannot tell whether the script edits go.work or runs the download. Run "
                         f"go work edit and go mod download directly, the download also through {RETRY_WRAPPER}")
        args = go_args(words)
        if args is not None and args[:2] == ["mod", "download"]:
            downloaded = True
            break
        if args is not None and args[:1] == ["work"]:
            if args[1:2] != ["edit"]:
                refuse(line, f"go {' '.join(args[:2])}, in this RUN of stage {stage_name}, changes the workspace "
                             f"in a way this check does not make in its copy of the worker image's workspace, "
                             f"which it edits with the stage's go work edit -dropuse flags alone; make the "
                             f"change with go work edit -dropuse, or teach .github/scripts/check-go-work-sum.sh "
                             f"the command")
            for value in dropuse_values(line, args[2:], workdir):
                print(f"{line}\t{value}")
            continue
        if words[0] not in PRINTERS and runs_go(words):
            refuse(line, f"this RUN of stage {stage_name} hands a go command to {words[0]}, whose effect "
                         f"this check cannot tell; run go work edit and go mod download directly, the "
                         f"download also through {RETRY_WRAPPER}")
if not found:
    refuse(None, f"no stage of this Dockerfile is named {stage_name} (FROM … AS {stage_name}), the "
                 f"stage whose go mod download the worker image ships, so this check cannot read the "
                 f"edit that stage makes to go.work. Make this check's image_stage the stage that "
                 f"downloads the image's Go modules now")
if not downloaded:
    refuse(None, f"no RUN of stage {stage_name} runs go mod download, directly or through "
                 f"{RETRY_WRAPPER}, so this check cannot tell which of the stage's go work edit flags "
                 f"apply to the download the worker image ships. Make this check's image_stage the "
                 f"stage that downloads the image's Go modules now")
PY
if ((read_status == 3)); then
  cat -- "$scratch/image.err" >&2
  exit 1
elif ((read_status != 0)); then
  printf '::error file=%s::Could not read the worker image'"'"'s Dockerfile, so this check says nothing about the checksums its download needs:\n' "$dockerfile" >&2
  cat -- "$scratch/image.err" >&2
  exit 1
fi
if [[ ! -s "$scratch/image-drops" ]]; then
  printf '::error file=%s::no `go work edit` in a RUN of this Dockerfile'"'"'s %s stage drops a module with -dropuse before its go mod download, so that download reads the root workspace, which the first download already checks, and the second download would only repeat it. If the stage drops no module now, take the second download out of .github/scripts/check-go-work-sum.sh.\n' "$dockerfile" "$image_stage" >&2
  exit 1
fi

{
  goroot=$(GOWORK="$PWD/go.work" go env GOROOT) &&
    GOTOOLCHAIN=local "$goroot/bin/go" work edit -json go.work > "$scratch/work.json" &&
    copy_inputs &&
    (cd "$copy" && GOWORK="$copy/go.work" GOSUMDB=off GOTOOLCHAIN=local "$goroot/bin/go" mod download all >&2)
} 2> "$scratch/check.err" || {
  echo '::error::Could not download the root workspace in a copy, so this check says nothing about the committed checksums:' >&2
  cat -- "$scratch/check.err" >&2
  exit 1
}

# use_dirs <work-file> <out>: write the directories <work-file> uses to <out>, NUL-separated, as
# it names them.
use_dirs() {
  GOTOOLCHAIN=local "$goroot/bin/go" work edit -json "$1" > "$scratch/edit.json" &&
    jq -j '.Use[]? | .DiskPath + "\u0000"' "$scratch/edit.json" > "$2"
}

# copy_image_inputs: write the worker image's workspace into $image: go.work with each row of
# image_drops applied in turn, as the stage's edits apply, the go.work.sum the first download
# left, and the go.mod and go.sum of each module left. A row whose flag drops no module goes to
# image_noops.
copy_image_inputs() {
  local dir line value before after
  mkdir -- "$image" && cp -- go.work "$image/go.work" || return
  if [[ -e "$copy/go.work.sum" ]]; then
    cp -- "$copy/go.work.sum" "$image/go.work.sum" || return
  fi
  use_dirs "$image/go.work" "$scratch/image-uses" || return
  while IFS=$'\t' read -r line value; do
    before=$(tr -cd '\0' < "$scratch/image-uses" | wc -c) &&
      GOTOOLCHAIN=local "$goroot/bin/go" work edit -dropuse="$value" "$image/go.work" &&
      use_dirs "$image/go.work" "$scratch/image-uses" &&
      after=$(tr -cd '\0' < "$scratch/image-uses" | wc -c) || return
    if ((after == before)); then
      image_noops+=("$line"$'\t'"$value")
    fi
  done < "$scratch/image-drops"
  while IFS= read -r -d '' dir; do
    image_uses+=("${dir#./}")
  done < "$scratch/image-uses"
  for dir in "${image_uses[@]}"; do
    mkdir -p -- "$image/$dir" && cp -- "./$dir/go.mod" "$image/$dir/go.mod" || return
    if [[ -e "$dir/go.sum" ]]; then
      cp -- "./$dir/go.sum" "$image/$dir/go.sum" || return
    fi
  done
}

copy_image_inputs 2> "$scratch/image.err" || {
  echo '::error::Could not copy the worker image'"'"'s workspace, so this check says nothing about the checksums its download needs:' >&2
  cat -- "$scratch/image.err" >&2
  exit 1
}
if ((${#image_noops[@]} > 0)); then
  for row in "${image_noops[@]}"; do
    printf '::error file=%s,line=%s::go work edit -dropuse=%s, in the worker image'"'"'s go-modules stage, drops no module from go.work: go.work does not use it, or an earlier -dropuse dropped it. So this check cannot tell which workspace that stage downloads. Take the flag out, or make go.work use that module again.\n' "$dockerfile" "${row%%$'\t'*}" "${row#*$'\t'}" >&2
  done
  exit 1
fi
for dir in "${uses[@]}"; do
  kept=false
  for other in "${image_uses[@]}"; do
    [[ "$other" != "$dir" ]] || kept=true
  done
  [[ "$kept" = true ]] || image_dropped+=("$dir")
done
# dropped_text names the dropped modules ("a", "a and b", "a, b and c"); edit_flags is the
# stage's edit as one command's flags.
dropped_text=${image_dropped[0]}
for ((i = 1; i < ${#image_dropped[@]}; i++)); do
  if ((i == ${#image_dropped[@]} - 1)); then
    dropped_text+=" and ${image_dropped[i]}"
  else
    dropped_text+=", ${image_dropped[i]}"
  fi
done
edit_flags=$(cut -f2- -- "$scratch/image-drops" | sed 's/^/-dropuse=/' | paste -sd ' ' -)
root_remedy='Run `go mod download all` at the repository root with the checksum database on, and commit what it writes.'
image_remedy="That workspace is go.work without $dropped_text, as the go-modules stage of $dockerfile edits it. A line a download in the root workspace needs too is not in this list: the error for the root workspace names it. At the repository root, with the checksum database on, run \`go work edit $edit_flags\`, then \`go mod download all\`, then \`git checkout go.work\`, and commit what the download wrote to go.work.sum."

# Under Bazel the module proxy is the tree of bazel/go/module_proxy.bzl, which holds the zip of a
# version only the image's workspace selects where go.work.sum pins it. So there a checksum
# go.work.sum lacks fails the download, naming each module whose file the file:// proxy lacks,
# rather than adding a line to go.work.sum; image-missing lists those modules, and image-other
# keeps the download's other lines, such as a checksum mismatch, which that error prints too.
missing_file='^(go: |\t)([^ @]+@[^ :]+): reading file://.*: no such file or directory$'
if ! (cd "$image" && GOWORK="$image/go.work" GOSUMDB=off GOTOOLCHAIN=local "$goroot/bin/go" mod download all) > "$scratch/image.err" 2>&1; then
  sed -nE "s#$missing_file#\2#p" -- "$scratch/image.err" | LC_ALL=C sort -u > "$scratch/image-missing"
  sed -nE "\#$missing_file#!p" -- "$scratch/image.err" > "$scratch/image-other"
  if [[ ! -s "$scratch/image-missing" ]]; then
    echo '::error::Could not download the worker image'"'"'s workspace in a copy, so this check says nothing about the checksums its download needs:' >&2
    cat -- "$scratch/image.err" >&2
    exit 1
  fi
fi

# compare_sum <before> <after> <workspace> <remedy>: name each line the download in <workspace>
# added to go.work.sum, <after> being what it left and <before> what it started from.
compare_sum() {
  local before=$1 after=$2 workspace=$3 remedy=$4
  if [[ -e "$before" && -e "$after" ]]; then
    if cmp -s -- "$before" "$after"; then
      return 0
    elif [[ $? -ne 1 ]]; then
      echo '::error file=go.work.sum::Could not compare the checksum files.' >&2
      return 1
    fi
  elif [[ ! -e "$before" && ! -e "$after" ]]; then
    return 0
  fi

  if [[ -e "$before" ]]; then
    LC_ALL=C sort -- "$before"
  fi > "$scratch/before"
  if [[ -e "$after" ]]; then
    LC_ALL=C sort -- "$after"
  fi > "$scratch/after"
  LC_ALL=C comm -13 "$scratch/before" "$scratch/after" > "$scratch/added"
  if [[ -s "$scratch/added" ]]; then
    local count
    count=$(wc -l < "$scratch/added")
    printf '::error file=go.work.sum::no committed file holds %d of the checksums a download in %s needs, so that download asks sum.golang.org for each of them and fails when that request fails. %s The lines:\n' "$count" "$workspace" "$remedy" >&2
    printf 'go.work.sum:\n' >&2
    sed 's/^/  /' "$scratch/added" >&2
  else
    printf '::error file=go.work.sum::Go rewrote go.work.sum in the copy of %s without adding a checksum line. %s\n' "$workspace" "$remedy" >&2
  fi
  return 1
}

# compare_module_files: name each used module's go.mod that go work sync changed in the copy,
# with the diff.
compare_module_files() {
  local dir result=0
  for dir in "${uses[@]}"; do
    cmp -s -- "$dir/go.mod" "$copy/$dir/go.mod" && continue
    if [[ $? -ne 1 ]]; then
      printf '::error file=%s/go.mod::Could not compare the go.mod with its copy.\n' "$dir" >&2
      result=1
      continue
    fi
    printf '::error file=%s/go.mod::go work sync in a copy of the root workspace changed this go.mod, so it does not hold the versions the workspace resolves. Bazel tests the module at those versions, and a build of it with no workspace (an image, a GOWORK=off build) links the versions this go.mod names. Run `go work sync` at the repository root and commit what it writes. The diff:\n' "$dir" >&2
    diff -u --label "$dir/go.mod (committed)" --label "$dir/go.mod (after go work sync)" \
      -- "$dir/go.mod" "$copy/$dir/go.mod" | sed 's/^/  /' >&2 || true
    result=1
  done
  return "$result"
}

# compare_module_sums: in each used module that commits a go.sum, run go mod tidy -diff with no
# workspace in the copy, and name each module it would change, with the diff. It counts those
# modules in tidied.
tidied=0
compare_module_sums() {
  local dir result=0 code
  for dir in "${uses[@]}"; do
    [[ -e "$dir/go.sum" ]] || continue
    tidied=$((tidied + 1))
    code=0
    (cd "$copy/$dir" && GOWORK=off GOCACHE="$scratch/gocache" GOSUMDB=off GOTOOLCHAIN=local "$goroot/bin/go" mod tidy -diff) \
      > "$scratch/tidy.diff" 2> "$scratch/tidy.err" || code=$?
    if ((code == 0)); then
      continue
    fi
    result=1
    if [[ ! -s "$scratch/tidy.diff" ]]; then
      printf '::error file=%s/go.sum::Could not run go mod tidy -diff with no workspace in the copy, so this check says nothing about this go.sum:\n' "$dir" >&2
      sed 's/^/  /' "$scratch/tidy.err" >&2
      continue
    fi
    printf '::error file=%s/go.sum::go mod tidy with no workspace would change this module'"'"'s go.mod or go.sum, so a build of the module alone (an image, a GOWORK=off build) can fail with "missing go.sum entry". Run `GOWORK=off go mod tidy` in %s and commit what it writes. The diff:\n' "$dir" "$dir" >&2
    sed 's/^/  /' "$scratch/tidy.diff" >&2
  done
  return "$result"
}

status=0
compare_sum go.work.sum "$copy/go.work.sum" 'the root workspace' "$root_remedy" || status=1
if [[ -s "$scratch/image-missing" ]]; then
  printf '::error file=go.work.sum::no committed file holds the checksums of %d of the modules a download in the worker image'"'"'s workspace needs, so that download asks sum.golang.org for each of them and fails when that request fails, and the module proxy this check downloads from (%s), which holds only what the committed sums pin, lacks them. %s The modules:\n' \
    "$(wc -l < "$scratch/image-missing")" "$(GOTOOLCHAIN=local "$goroot/bin/go" env GOPROXY)" "$image_remedy" >&2
  sed 's/^/  /' -- "$scratch/image-missing" >&2
  if [[ -s "$scratch/image-other" ]]; then
    printf 'The download'"'"'s other output:\n' >&2
    sed 's/^/  /' -- "$scratch/image-other" >&2
  fi
  status=1
else
  compare_sum "$copy/go.work.sum" "$image/go.work.sum" "the worker image's workspace" "$image_remedy" || status=1
fi
compare_module_sums || status=1

if ! (cd "$copy" && GOWORK="$copy/go.work" GOCACHE="$scratch/gocache" GOSUMDB=off GOTOOLCHAIN=local "$goroot/bin/go" work sync) > "$scratch/sync.err" 2>&1; then
  echo '::error::Could not run go work sync in the copy of the root workspace, so this check says nothing about the go.mod files:' >&2
  cat -- "$scratch/sync.err" >&2
  exit 1
fi
compare_module_files || status=1

if ((status != 0)); then
  exit 1
fi
printf 'no checksum is missing: go mod download all in a copy of the root workspace added nothing to go.work.sum\n'
printf 'no checksum is missing for the worker image: go mod download all in a copy of go.work without %s, as the image'"'"'s go-modules stage builds it, added nothing to go.work.sum\n' "$dropped_text"
printf 'each go.mod holds the workspace resolution: go work sync in the copy changed no go.mod\n'
if ((tidied == 0)); then
  printf 'no used module commits a go.sum, so no module was tidied with no workspace\n'
else
  printf 'each used module that commits a go.sum, %d of them, is tidy with no workspace: go mod tidy -diff in the copy changed nothing\n' "$tidied"
fi
