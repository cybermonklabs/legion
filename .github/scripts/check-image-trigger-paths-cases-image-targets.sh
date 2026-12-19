# shellcheck shell=bash
# .github/scripts/check-image-trigger-paths-cases-image-targets.sh
#
# The cases of check-image-trigger-paths.test.sh's part image-targets: each image target's data
# against the files its build reads. The harness sources this file after its own set -euo pipefail,
# test-lib.sh and its fixture helpers, in a process that runs this part alone; it is not run on its
# own.
# shellcheck disable=SC2154 # out and status (run_check), check_script and work are the harness's

echo "case: a file under a directory whose context_tree an image target holds names bazel/tree-aggregates.sh"
# bazel/tree-aggregates.sh writes the context_tree of each directory its CONTEXT_TREES names, the
# context_files of every Bazel package under it, and the worker image's target holds those lists:
# a package added under such a directory is in no list until the script runs again. A file that
# context_files leave out (bazel/go/defs.bzl's CONTEXT_EXCLUDED: a Go test file, testdata) is in no
# list whatever the script writes, so its refusal keeps the one remedy of the target's data, as the
# refusal of a file outside every such directory does. The check reads both lists from those two
# files, which every fixture links but the ones that replace them.
# tree_data <root> [<path>...]: the files docker/Dockerfile reads as the fixture writes it, and
# each <path>, are the data of the stand-in's image target //docker:image.
tree_data() {
  local root=$1
  shift
  image_data "$root" //docker:image docker/Dockerfile .dockerignore package.json packages/app/package.json \
    packages/app/src/index.ts packages/app/src/deep/nested.ts "$@"
}
# tree_target <root>: image.yaml's push covers every path, so the trigger owes nothing, and the
# stand-in's one image target is //docker:image, whose data are tree_data's.
tree_target() {
  sed -i 's|      - "package.json"|      - "**"|' "$1/.github/workflows/image.yaml"
  image_rule //docker:image docker/Dockerfile . > "$1/.standin/rules.jsonl"
  tree_data "$1"
}
# copied_file <root> <directory> <path>...: the Dockerfile's web stage copies <directory>, on its
# line 3, and the tree holds each <path>, which the stand-in's data do not hold.
copied_file() {
  local root=$1 directory=$2
  shift 2
  sed -i "s|^COPY package.json ./\$|&\nCOPY $directory $directory|" "$root/docker/Dockerfile"
  for path in "$@"; do
    mkdir -p "$(dirname "$root/$path")"
    echo 'package tool' > "$root/$path"
  done
}
# set_source <root> <path> <how>: leaves the linked source <path> as it is (real), takes it away
# (absent), puts an empty directory in its place (unreadable), or writes <how> in its place.
set_source() {
  case $3 in
    real) ;;
    absent) rm -f "$1/$2" ;;
    unreadable) rm -f "$1/$2" && mkdir "$1/$2" ;;
    *) rm -f "$1/$2" && printf '%s' "$3" > "$1/$2" ;;
  esac
}
# refusal <directory> <what is missing> <remedy> [<label> <Dockerfile>]: the whole line that
# refuses <what is missing>, the files of copied_file's <directory> the message names, for the
# build of <Dockerfile> (docker/Dockerfile) by the image target <label> (//docker:image).
refusal() {
  local label=${4:-//docker:image} dockerfile=${5:-docker/Dockerfile}
  printf '%s' "::error::$label builds $dockerfile, which reads $1 ($dockerfile:3): $2 no source file of the target's data, so a change to it starts no build of the image; $3"
}
# tree_remedy <path> <tree>: the remedy for <path>, a file context_files hold under <tree>.
tree_remedy() {
  printf '%s' "$1 is under $2, whose context_tree lists the context_files of every Bazel package under it: for a file of a package that list does not hold yet, run bazel/tree-aggregates.sh, and add any other such file to that target's data"
}
data_only_remedy="add it to that target's data"

root=$(fixture image-target-context-tree)
tree_target "$root"
copied_file "$root" packages/daemon packages/daemon/newpkg/main.go
run_check "$root"
check "a file under a context tree that the image target's data do not hold fails" "$(is "$status" 1)"
check "  naming bazel/tree-aggregates.sh for a package the context_tree does not list yet, and the target's data for any other file" \
  "$(has_line "$out" "$(refusal packages/daemon 'packages/daemon/newpkg/main.go is' "$(tree_remedy packages/daemon/newpkg/main.go packages/daemon)")")"

root=$(fixture image-target-context-tree-not-go)
tree_target "$root"
copied_file "$root" packages/pi-legion packages/pi-legion/src/new.ts
run_check "$root"
check "a file that is not Go under another context tree fails" "$(is "$status" 1)"
check "  naming bazel/tree-aggregates.sh too" \
  "$(has_line "$out" "$(refusal packages/pi-legion 'packages/pi-legion/src/new.ts is' "$(tree_remedy packages/pi-legion/src/new.ts packages/pi-legion)")")"

root=$(fixture image-target-context-tree-test-file)
tree_target "$root"
copied_file "$root" packages/daemon packages/daemon/newpkg/main_test.go
run_check "$root"
check "a Go test file under a context tree, which the .dockerignore keeps, fails" "$(is "$status" 1)"
check "  with the target's data as its one remedy" \
  "$(has_line "$out" "$(refusal packages/daemon 'packages/daemon/newpkg/main_test.go is' "$data_only_remedy")")"

for row in "packages/daemon packages/daemon/testdata/a" "packages/envoy packages/envoy/x/testdata/a.json"; do
  read -r tree testdata <<<"$row"
  root=$(fixture "image-target-context-tree-testdata-${testdata//\//-}")
  tree_target "$root"
  copied_file "$root" "$tree" "$testdata"
  run_check "$root"
  check "a testdata file under a context tree, $testdata, which the .dockerignore keeps, fails" "$(is "$status" 1)"
  check "  with the target's data as its one remedy" \
    "$(has_line "$out" "$(refusal "$tree" "$testdata is" "$data_only_remedy")")"
done

for prefixed in packages/envoy-client/x.go packages/daemonx/a; do
  root=$(fixture "image-target-context-tree-prefix-${prefixed//\//-}")
  tree_target "$root"
  copied_file "$root" "${prefixed%/*}" "$prefixed"
  run_check "$root"
  check "a file whose path starts with a context tree's name but not its directory, $prefixed, fails" "$(is "$status" 1)"
  check "  with the target's data as its one remedy" \
    "$(has_line "$out" "$(refusal "${prefixed%/*}" "$prefixed is" "$data_only_remedy")")"
done

# Several files of one COPY: the message names the first the walk lists (workflow_paths.walk), which
# takes the last subdirectory of a directory first, so packages/other's readme.md comes before
# packages/daemon's files, and they before a file of packages/app.
root=$(fixture image-target-context-tree-several)
tree_target "$root"
copied_file "$root" packages packages/daemon/newpkg/main.go packages/app/extra.md
tree_data "$root" packages/other/readme.md
run_check "$root"
check "several files, the first under a context tree and a later one outside every such tree, fail" "$(is "$status" 1)"
check "  with the remedy of the file the message names, one context_files hold" \
  "$(has_line "$out" "$(refusal packages 'packages/daemon/newpkg/main.go and 1 more are' "$(tree_remedy packages/daemon/newpkg/main.go packages/daemon)")")"

root=$(fixture image-target-context-tree-several-outside-first)
tree_target "$root"
copied_file "$root" packages packages/daemon/newpkg/main.go
run_check "$root"
check "several files, the first outside every context tree and a later one under one, fail" "$(is "$status" 1)"
check "  with the remedy of the file the message names, which is outside" \
  "$(has_line "$out" "$(refusal packages 'packages/other/readme.md and 1 more are' "$data_only_remedy")")"

root=$(fixture context-tree-path-trigger)
copied_file "$root" packages/daemon packages/daemon/newpkg/main.go
run_check "$root"
check "a file under a context tree that a path trigger leaves out fails" "$(is "$status" 1)"
check "  with that trigger's remedy alone" \
  "$(has_line "$out" "::error file=.github/workflows/image.yaml::.github/workflows/image.yaml on.push.paths does not cover packages/daemon (docker/Dockerfile:3): packages/daemon/newpkg/main.go is built into the image, so a commit touching only that builds no image; add a path covering it to that trigger")"

# Where the check cannot read, decode or parse either list, or compile an entry of CONTEXT_EXCLUDED,
# the refusal keeps the remedy of the target's data, and the whole output is that of the run with
# neither file.
# unread_lists <fixture> <what> <tree-aggregates.sh> <defs.bzl>: packages/daemon/newpkg/main.go,
# the file of the first case above, with each source as set_source leaves it.
unread_lists() {
  local root
  root=$(fixture "$1")
  tree_target "$root"
  copied_file "$root" packages/daemon packages/daemon/newpkg/main.go
  set_source "$root" bazel/tree-aggregates.sh "$3"
  set_source "$root" bazel/go/defs.bzl "$4"
  run_check "$root"
  check "$2: a file under a context tree fails" "$(is "$status" 1)"
  check "  with the target's data as its one remedy" \
    "$(has_line "$out" "$(refusal packages/daemon 'packages/daemon/newpkg/main.go is' "$data_only_remedy")")"
}
unread_lists context-lists-neither "with neither source file" absent absent
neither=$out
check "  and no other problem" "$(has_line "$out" '::error::1 image trigger problem(s)')"
while IFS='|' read -r name what trees rules <&3; do
  unread_lists "context-lists-$name" "$what" "$(printf '%b' "$trees")" "$(printf '%b' "$rules")"
  check "  and the output of the run with neither file" "$(is "$out" "$neither")"
done 3<<'ROWS'
no-trees-file|with no bazel/tree-aggregates.sh|absent|real
no-trees-assignment|with no CONTEXT_TREES assignment|TREES=(\n  packages/daemon\n)\n|real
unreadable-trees|with bazel/tree-aggregates.sh unreadable|unreadable|real
no-rules-file|with no bazel/go/defs.bzl|real|absent
no-rules-assignment|with no CONTEXT_EXCLUDED assignment|real|EXCLUDED = ["**/*_test.go"]\n
unreadable-rules|with bazel/go/defs.bzl unreadable|real|unreadable
not-utf8-trees|with bazel/tree-aggregates.sh not valid UTF-8|CONTEXT_TREES=(\n  packages/daemon\n)\n# \xff\n|real
not-utf8-rules|with bazel/go/defs.bzl not valid UTF-8|real|CONTEXT_EXCLUDED = ["**/*_test.go"]\n# \xff\n
uncompilable-exclusion|with a CONTEXT_EXCLUDED entry the check cannot compile, [z-a]|real|CONTEXT_EXCLUDED = ["[z-a]"]\n
warned-exclusion|with a CONTEXT_EXCLUDED entry that warns before it fails to compile, [[z-a]|real|CONTEXT_EXCLUDED = ["[[z-a]"]\n
warned-rules|with bazel/go/defs.bzl whose parse warns of an invalid escape sequence|real|CONTEXT_EXCLUDED = ["\\d"]\n
empty-trees|with CONTEXT_TREES=(), which names no directory|CONTEXT_TREES=()\n|real
ROWS

# Two builds whose .dockerignore patterns give one warning each, [[a] and [[b], from the same line
# of workflow_paths.py: Python prints it once. The check's first read of the lists must not reset
# that record between the builds, so the run prints it once, beside both refusals. Its whole
# output, stderr included, is that of the same two builds where only the first pattern warns,
# which prints that warning once whatever the check does.
# two_builds <fixture> <the second build's .dockerignore>: a second image target, //docker:second,
# builds docker/Secondfile, a copy of docker/Dockerfile beside its own .dockerignore; both copy
# row 1's file, with no bazel/go/defs.bzl; out is the output with the fixture's path in the
# warning made `<root>`.
two_builds() {
  local root
  root=$(fixture "$1")
  tree_target "$root"
  copied_file "$root" packages/daemon packages/daemon/newpkg/main.go
  set_source "$root" bazel/go/defs.bzl absent
  printf '**/dist\n[[a]\n' > "$root/.dockerignore"
  cp "$root/docker/Dockerfile" "$root/docker/Secondfile"
  printf '%b' "$2" > "$root/docker/Secondfile.dockerignore"
  image_rule //docker:second docker/Secondfile . >> "$root/.standin/rules.jsonl"
  image_data "$root" //docker:second docker/Secondfile docker/Secondfile.dockerignore package.json \
    packages/app/package.json packages/app/src/index.ts packages/app/src/deep/nested.ts
  cat >> "$root/.github/workflows/image.yaml" <<'YAML'
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Secondfile
YAML
  run_check "$root"
  out=${out//"$root"/<root>}
}
two_builds context-lists-warning-in-one-build '**/dist\n'
one_warning=$out
two_builds context-lists-warning-across-builds '**/dist\n[[b]\n'
check "two builds whose ignore patterns warn alike, with no bazel/go/defs.bzl, fail" "$(is "$status" 1)"
check "  refusing the first build's file" \
  "$(has_line "$out" "$(refusal packages/daemon 'packages/daemon/newpkg/main.go is' "$data_only_remedy")")"
check "  and the second's" \
  "$(has_line "$out" "$(refusal packages/daemon 'packages/daemon/newpkg/main.go is' "$data_only_remedy" //docker:second docker/Secondfile)")"
check "  printing their shared warning once" \
  "$(is "$(grep -c 'FutureWarning: Possible nested set at position 1' <<<"$out")" 1)"
check "  with the whole output of the builds where only the first pattern warns" "$(is "$out" "$one_warning")"

root=$(fixture image-target-context-tree-nothing-excluded)
tree_target "$root"
copied_file "$root" packages/daemon packages/daemon/newpkg/main_test.go
set_source "$root" bazel/go/defs.bzl $'CONTEXT_EXCLUDED = []\n'
run_check "$root"
check "with CONTEXT_EXCLUDED = [], a Go test file under a context tree fails" "$(is "$status" 1)"
check "  naming bazel/tree-aggregates.sh, since context_files then hold it" \
  "$(has_line "$out" "$(refusal packages/daemon 'packages/daemon/newpkg/main_test.go is' "$(tree_remedy packages/daemon/newpkg/main_test.go packages/daemon)")")"

echo "case: each image target holds the files its build reads, read from its own args"
root=$(fixture image-targets)
image_rule //docker:image docker/Dockerfile . >> "$root/.standin/rules.jsonl"
image_data "$root" //docker:image docker/Dockerfile .dockerignore package.json packages/app/package.json \
  packages/app/src/index.ts packages/app/src/deep/nested.ts
run_check "$root"
check "two targets whose data hold their builds' files pass" "$(is "$status" 0)"
check "  each named" "$(contains "$out" '^//docker:image: its data hold the 6 files its build of docker/Dockerfile reads')"
check "  the other's data left out of each target's" \
  "$(contains "$(cat "$root/.standin/queries")" 'deps(labels(data, //docker:image) except set(//image:image))')"

echo "case: the Bazel pins, the step's runner and a module tree's downloader and check are no input of the build"
# A step_test with a deadline holds its runner, bazel/sh/checkout.sh, in its data (deadline_test
# puts its src there), as every test holds the Bazel pins, and a declared module tree the build
# reads as a named context brings the downloader and the check its own action runs: the query of
# the data leaves the four out.
root=$(fixture image-target-runner)
run_check "$root"
check "passes" "$(is "$status" 0)"
check "  the query leaves the pins, the runner and the module tree's downloader and check out of the data" \
  "$(contains "$(cat "$root/.standin/queries")" 'except kind("source file", deps(set(//:bazel_pins //bazel/sh:checkout.sh //bazel/go:module-proxy.sh //bazel/tools:go-module-pinned.sh)))')"

echo "case: the downloader of a module tree's action is no input of the build"
# go_module_proxy's action (bazel/go/module_proxy.bzl) runs bazel/go/module-proxy.sh over a tree's
# module files and checks the download with go-module-pinned.sh, so a declared module tree in an
# image target's data brings both into deps(data). The stand-in answers the data query without the
# labels the query leaves out, so with the downloader's exclusion gone this case reports
# bazel/go/module-proxy.sh as a file no build reads.
root=$(fixture image-target-module-tree)
mkdir -p "$root/bazel/tools"
echo 'echo download' > "$root/bazel/go/module-proxy.sh"
echo 'echo check' > "$root/bazel/tools/go-module-pinned.sh"
printf '%s\n' //image:Dockerfile //image:tool.sh //bazel/go:module-proxy.sh //bazel/tools:go-module-pinned.sh \
  > "$root/.standin/data/__image_image"
run_check "$root"
check "passes" "$(is "$status" 0)"
check "  names neither script of the tree's action as an input of the build" \
  "$(is "$(contains "$out" 'module-proxy.sh\|go-module-pinned.sh')" false)"
check "  the query leaves the downloader out of the data" \
  "$(contains "$(cat "$root/.standin/queries")" '//bazel/go:module-proxy.sh //bazel/tools:go-module-pinned.sh)))')"

echo "case: an image target under another directory reads its paths from there"
root=$(fixture image-target-in)
image_rule //image:image Dockerfile . image > "$root/.standin/rules.jsonl"
run_check "$root"
check "--in image with --file Dockerfile and the context . passes" "$(is "$status" 0)"

echo "case: a named build context reads from the target's runfiles, or is refused"
# A runfile is a file or tree the target's data or deps hold, which Bazel keys (the merge window
# image's module tree); a directory of the checkout is a tree no data declare, so a change to it
# would start no build of the image.
root=$(fixture image-target-named-context)
image_rule_words //image:image image --build-context 'tree=$${TEST_SRCDIR}/$${TREE}' --file Dockerfile . \
  > "$root/.standin/rules.jsonl"
run_check "$root"
check "a context from \$\${TEST_SRCDIR} passes" "$(is "$status" 0)"
check "  and the target's data are still read" "$(contains "$out" '^//image:image: its data hold')"
for context in tree=packages/app --build-context=tree=packages/app 'tree=$${TEST_SRCDIR}/../packages/app' \
  tree=docker-image://ghcr.io/cybermonklabs/legion/ci; do
  case $context in
    --build-context=*) words=("$context") ;;
    *) words=(--build-context "$context") ;;
  esac
  image_rule_words //image:image image "${words[@]}" --file Dockerfile . > "$root/.standin/rules.jsonl"
  run_check "$root"
  check "${words[*]} fails" "$(is "$status" 1)"
  check "  naming the context" "$(contains "$out" "::error:://image:image passes \`--build-context ${context#--build-context=}\`, a tree its build reads that is no runfile of the target")"
done

echo "case: an image target whose data miss a file its build reads"
root=$(fixture image-target-missing)
image_data "$root" //image:image image/Dockerfile
run_check "$root"
check "fails" "$(is "$status" 1)"
check "  names the target, the source and the file" \
  "$(contains "$out" '::error:://image:image builds image/Dockerfile, which reads tool.sh (image/Dockerfile.*): image/tool.sh is no source file of the target.s data')"
check "  and does not also say its data hold every file" "$(is "$(contains "$out" '^//image:image: its data hold')" false)"

echo "case: an image target whose data hold a file its build does not read"
root=$(fixture image-target-extra)
echo extra > "$root/image/extra.txt"
image_data "$root" //image:image image/Dockerfile image/tool.sh image/extra.txt
run_check "$root"
check "fails" "$(is "$status" 1)"
check "  names the target and the file" \
  "$(contains "$out" '::error:://image:image holds image/extra.txt in its data, which its build of image/Dockerfile does not read')"

echo "case: a directory a COPY reads may be declared whole, the files the .dockerignore drops among them"
root=$(fixture image-target-directory)
image_rule //docker:image docker/Dockerfile . > "$root/.standin/rules.jsonl"
image_data "$root" //docker:image docker/Dockerfile .dockerignore package.json packages/app/package.json \
  packages/app/src/index.ts packages/app/src/deep/nested.ts packages/app/dist/out.js packages/app/BUILD.bazel
run_check "$root"
check "passes" "$(is "$status" 0)"
image_data "$root" //docker:image docker/Dockerfile .dockerignore package.json packages/app/package.json \
  packages/app/src/index.ts packages/app/src/deep/nested.ts packages/other/readme.md
run_check "$root"
check "a file outside every copied directory fails" "$(is "$status" 1)"
check "  naming it" "$(contains "$out" '::error:://docker:image holds packages/other/readme.md in its data')"

echo "case: a BUILD file in a directory a COPY reads is an input the data must hold"
# The .dockerignore keeps a package's BUILD.bazel, so a COPY of the package's directory brings it
# in: data that hold only the Go sources (a go_srcs) miss it, and the package's context_files
# hold it.
root=$(fixture image-target-build-file)
echo 'filegroup(name = "app")' > "$root/packages/app/BUILD.bazel"
image_rule //docker:image docker/Dockerfile . > "$root/.standin/rules.jsonl"
image_data "$root" //docker:image docker/Dockerfile .dockerignore package.json packages/app/package.json \
  packages/app/src/index.ts packages/app/src/deep/nested.ts
run_check "$root"
check "data without the copied BUILD file fail" "$(is "$status" 1)"
check "  naming it" \
  "$(contains "$out" '::error:://docker:image builds docker/Dockerfile, which reads packages/app (docker/Dockerfile.*): packages/app/BUILD.bazel is no source file of the target.s data')"
image_data "$root" //docker:image docker/Dockerfile .dockerignore package.json packages/app/package.json \
  packages/app/src/index.ts packages/app/src/deep/nested.ts packages/app/BUILD.bazel
run_check "$root"
check "data that hold it pass" "$(is "$status" 0)"

echo "case: args this check cannot read are refused, not passed over"
root=$(fixture image-target-unreadable)
printf '%s\n' '{"type":"RULE","rule":{"name":"//image:image","attribute":[{"name":"args","stringListValue":["--in",".","--","'"'"'docker'"'"'","'"'"'buildx'"'"'","'"'"'build'"'"'","'"'"'--file'"'"'","'"'"'image/Dockerfile'"'"'"]}]}}' \
  > "$root/.standin/rules.jsonl"
run_check "$root"
check "a build with no context fails" "$(is "$status" 1)"
check "  saying why" "$(contains "$out" '::error:://image:image names --file in its args, and their last word, the build.s context, is no plain repository path')"

echo "case: a missing Dockerfile, a failed query and no image target at all each fail"
root=$(fixture image-target-no-dockerfile)
image_rule //image:image image/Gone.Dockerfile image > "$root/.standin/rules.jsonl"
run_check "$root"
check "a missing Dockerfile fails" "$(is "$status" 1)"
check "  naming it" "$(contains "$out" '::error:://image:image builds image/Gone.Dockerfile, which is missing')"
root=$(fixture image-target-query-fails)
echo fail > "$root/.standin/rules.jsonl"
run_check "$root"
check "a failed query fails" "$(is "$status" 1)"
check "  with Bazel's error" "$(contains "$out" "the image targets fails: ERROR: the stand-in's query of the targets fails")"
root=$(fixture image-target-none)
: > "$root/.standin/rules.jsonl"
run_check "$root"
check "no image target fails" "$(is "$status" 1)"
check "  saying it proves nothing of them" "$(contains "$out" 'this check read 0 image targets, so it proves nothing of them')"
