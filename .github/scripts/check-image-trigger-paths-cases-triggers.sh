# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

echo "case: every input is covered"
root=$(fixture green)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it checked" "$(contains "$out" 'docker/Dockerfile: checked 5 inputs (7 files) against .github/workflows/image.yaml on.push.paths')"

echo "case: a file the .dockerignore drops needs no filter, and one it keeps does"
root=$(fixture dockerignore-applied)
sed -i 's|      - "packages/app/\*\*"|      - "packages/app/package.json"\n      - "packages/app/src/**"|' \
  "$root/.github/workflows/image.yaml"
run_check "$root"
check "passes only because **/dist drops dist/out.js" "$(is "$status" 0)"
: > "$root/.dockerignore"
run_check "$root"
check "fails once the .dockerignore keeps dist" "$(is "$status" 1)"
check "names the file" "$(contains "$out" "does not cover packages/app (docker/Dockerfile:3): packages/app/dist/out.js is built")"

echo "case: repeated sources and builds scan the effective ignore rules once"
root=$(fixture context-ignore-reuse)
# Count the real predicate's calls without replacing it; keep the report outside the walked tree.
cat > "$root/.github/scripts/sitecustomize.py" <<'PY'
import atexit
import json
import os
import sys

calls = {}


def profile(frame, event, arg):
    if (
        event == "call"
        and frame.f_code.co_name == "ignored"
        and frame.f_globals.get("__name__") == "workflow_paths"
    ):
        relative = frame.f_locals["relative"]
        calls[relative] = calls.get(relative, 0) + 1


def report():
    sys.setprofile(None)
    with open(os.environ["IMAGE_IGNORE_PROFILE"], "w") as output:
        json.dump(calls, output)


atexit.register(report)
sys.setprofile(profile)
PY
cat >> "$root/docker/Dockerfile" <<'DOCKERFILE'
COPY packages/app /repeat
ADD packages/app/src/*.ts /src/
RUN --mount=type=bind,source=packages/other,target=/other cat /other/readme.md
DOCKERFILE
cat >> "$root/.github/workflows/image.yaml" <<'YAML'
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Dockerfile
YAML
IMAGE_IGNORE_PROFILE="$work/context-ignore-reuse.json" run_check "$root"
check "the uncovered bind source still fails" "$(is "$status" 1)"
check "names the uncovered bind source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:9): packages/other/readme.md is built")"
ignore_scan_max=$(python3 - "$work/context-ignore-reuse.json" <<'PY'
import json
import sys

try:
    with open(sys.argv[1]) as report:
        calls = json.load(report)
except FileNotFoundError:
    print("no report")
else:
    print(max(calls.values(), default=0))
PY
)
check "each file reaches the real ignore predicate only once" "$(is "$ignore_scan_max" 1)"

echo "case: one context keeps general, absent and Dockerfile-specific ignore rules separate"
for ignore in general none; do
  root=$(fixture "context-ignore-$ignore")
  printf 'FROM scratch\nCOPY packages /packages\n' > "$root/docker/Dockerfile"
  cp "$root/docker/Dockerfile" "$root/docker/Secondfile"
  if [ "$ignore" = general ]; then
    printf '**/dist\npackages/other\n' > "$root/.dockerignore"
    printf '**/dist\n' > "$root/docker/Secondfile.dockerignore"
    uncovered_dockerfile=Secondfile
  else
    rm "$root/.dockerignore"
    printf '**/dist\npackages/other\n' > "$root/docker/Secondfile.dockerignore"
    uncovered_dockerfile=Dockerfile
  fi
  cat >> "$root/.github/workflows/image.yaml" <<'YAML'
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Secondfile
YAML
  run_check "$root"
  check "$ignore and specific rules leave exactly one build uncovered" "$(is "$status" 1)"
  check "only that build owes the file its own rules keep" \
    "$(has_line "$out" "::error file=.github/workflows/image.yaml::.github/workflows/image.yaml on.push.paths does not cover packages (docker/$uncovered_dockerfile:2): packages/other/readme.md is built into the image, so a commit touching only that builds no image; add a path covering it to that trigger")"
  check "the other build uses its own ignore rules" "$(has_line "$out" '::error::1 image trigger problem(s)')"
done

echo "case: a path filter removed"
root=$(fixture dropped-source)
drop_path "$root" "packages/app/**"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the source, its line and an uncovered file" "$(contains "$out" "does not cover packages/app (docker/Dockerfile:3): packages/app/[a-z/.]* and 2 more are built")"

echo "case: a new COPY source without a filter"
root=$(fixture new-source)
echo 'COPY packages/other /other' >> "$root/docker/Dockerfile"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the new source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7): packages/other/readme.md is built")"

echo "case: a directory copied whole but filtered in part"
root=$(fixture partial)
sed -i 's|"packages/app/\*\*"|"packages/app/package.json"|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names a file outside the partial filter" "$(contains "$out" 'packages/app/src/[a-z/]*\.ts and 1 more are built')"

echo "case: * stays inside one directory"
root=$(fixture single-star)
sed -i 's|      - "packages/app/\*\*"|      - "packages/app/*"\n      - "packages/app/src/*"|' \
  "$root/.github/workflows/image.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names only the file one level further down" "$(contains "$out" 'packages/app/src/deep/nested.ts is built')"

echo "case: the Dockerfile, the .dockerignore and the workflow are inputs too"
for input in docker/** .dockerignore .github/workflows/image.yaml; do
  root=$(fixture "self-$(echo "$input" | tr '/.*' '---')")
  drop_path "$root" "$input"
  run_check "$root"
  check "leaving out $input fails" "$(is "$status" 1)"
done
check "and names it" "$(contains "$out" 'does not cover .github/workflows/image.yaml')"

echo "case: two callers pass different build paths to the same workflow"
root=$(fixture called-build-paths)
mkdir -p "$root/docker/one" "$root/docker/two"
for image in one two; do
  printf 'FROM scratch\nCOPY layer /layer\n' > "$root/docker/$image/Image.Dockerfile"
  printf '%s\n' "$image" > "$root/docker/$image/layer"
  cat > "$root/.github/workflows/$image.yaml" <<YAML
name: Build $image
on:
  push:
    paths:
      - "docker/$image/**"
      - ".github/workflows/$image.yaml"
      - ".github/workflows/image.yaml"
jobs:
  publish:
    uses: ./.github/workflows/image.yaml
    with:
      context: docker/$image
      dockerfile: docker/$image/Image.Dockerfile
YAML
done
cat > "$root/.github/workflows/image.yaml" <<'YAML'
name: Shared image build
on:
  workflow_call:
    inputs:
      context:
        type: string
        required: true
      dockerfile:
        type: string
        required: true
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: docker/build-push-action@v6
        with:
          context: ${{ inputs.context }}
          file: ${{ inputs.dockerfile }}
YAML
run_check "$root"
check "each caller only owes its own input set" "$(is "$status" 0)"
sed -i 's|"docker/two/\*\*"|"docker/two/Image.Dockerfile"|' "$root/.github/workflows/two.yaml"
run_check "$root"
check "a caller missing a file from its own context fails" "$(is "$status" 1)"
check "names the second caller's missed source" \
  "$(contains "$out" '.github/workflows/two.yaml on.push.paths .* does not cover layer .* docker/two/layer is built')"
sed -i 's|context: docker/two|context: ${{ inputs.context }}|' "$root/.github/workflows/two.yaml"
run_check "$root"
check "a caller cannot pass an expression in place of a path" "$(is "$status" 1)"
check "names the caller and the unreadable input" \
  "$(contains "$out" '.github/workflows/two.yaml jobs.publish must pass context as a plain repository path')"

echo "case: a negated path filter that drops an input"
root=$(fixture negated)
sed -i 's|      - "packages/app/\*\*"|&\n      - "!packages/app/src/**"|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names a negated file" "$(contains "$out" 'packages/app/src/')"

echo "case: an event without a path filter covers everything"
root=$(fixture unfiltered)
cat > "$root/.github/workflows/image.yaml" <<'YAML'
name: Image
on:
  push:
    branches: [main]
jobs:
  docker:
    runs-on: ubuntu-24.04
    steps:
      - uses: docker/build-push-action@v6
        with:
          file: docker/Dockerfile
YAML
run_check "$root"
check "passes" "$(is "$status" 0)"

echo "case: paths-ignore naming an input"
root=$(fixture ignored)
sed -i '/^    paths:$/,/^  workflow_dispatch:$/{/^  workflow_dispatch:$/!d}' "$root/.github/workflows/image.yaml"
sed -i 's|^    branches: \[main\]$|&\n    paths-ignore:\n      - "packages/app/src/**"|' \
  "$root/.github/workflows/image.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the trigger" "$(contains "$out" 'on.push.paths-ignore does not cover packages/app')"

echo "case: a GitHub path pattern using ?, + or \\ is refused, not guessed"
# GitHub reads `package.json?` as package.jso or package.json; picomatch as package.json plus one
# character. The check refuses GitHub's form rather than read it either way.
root=$(fixture github-question)
sed -i 's|      - "package.json"|      - "package.json?"|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the pattern" "$(contains "$out" "on.push.paths has package.json?: this check does not read GitHub's ?, + or")"

echo "case: a RUN bind mount reads the context"
root=$(fixture bind-mount)
echo 'RUN --mount=type=bind,source=packages/other,target=/o cat /o/readme.md' >> "$root/docker/Dockerfile"
echo 'RUN --mount=type=secret,id=token true' >> "$root/docker/Dockerfile"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the mounted source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
check "a secret mount is not a source" "$(is "$(contains "$out" "Dockerfile:8")" false)"
for spelling in "type=bind,src=packages/other,target=/o" "source=packages/other,target=/o"; do
  root=$(fixture "bind-mount-${spelling//[=,\/]/-}")
  echo "RUN --mount=$spelling cat /o/readme.md" >> "$root/docker/Dockerfile"
  run_check "$root"
  check "a mount --mount=$spelling fails" "$(is "$status" 1)"
  check "  and names the mounted source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
done

echo "case: an instruction word ends at any white space, and a continued line is one instruction, as BuildKit reads them"
# BuildKit's splitCommand splits an instruction at the first run of [\t\v\f\r ] after its word, so a
# tab after COPY or RUN makes the same instruction as a space, and the check reads its source.
root=$(fixture tab-copy)
printf 'COPY\tpackages/other /other\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a COPY with a tab after its word fails" "$(is "$status" 1)"
check "  and names its source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
root=$(fixture tab-mount)
printf 'RUN\t--mount=type=bind,source=packages/other,target=/o cat /o/readme.md\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a RUN with a tab before its mount fails" "$(is "$status" 1)"
check "  and names the mounted source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
# BuildKit ends a line at a line feed alone (bufio.ScanLines), so a vertical tab, a form feed or a
# lone carriage return after COPY is white space inside the instruction, not the end of its line.
for space in 'vertical tab:\v' 'form feed:\f' 'carriage return:\r'; do
  name=${space%%:*}
  root=$(fixture "copy-${name// /-}")
  # shellcheck disable=SC2059 # the format holds the escape of the character under test
  printf "COPY${space#*:}packages/other /other\n" >> "$root/docker/Dockerfile"
  run_check "$root"
  check "a COPY with a $name after its word fails" "$(is "$status" 1)"
  check "  and names its source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
done
root=$(fixture continued)
printf 'COPY \\\n    packages/other /other\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a COPY continued on the next line fails" "$(is "$status" 1)"
check "  and names its source at the line it starts on" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"

echo "case: a source the check cannot resolve fails instead of reading nothing"
root=$(fixture variable)
# shellcheck disable=SC2016 # a literal Dockerfile variable, no expansion wanted
echo 'COPY ${SRC} /src' >> "$root/docker/Dockerfile"
run_check "$root"
check "a variable fails" "$(is "$status" 1)"
check "says so" "$(contains "$out" 'names a variable')"

root=$(fixture missing-source)
echo 'COPY packages/gone /gone' >> "$root/docker/Dockerfile"
run_check "$root"
check "a source that matches nothing fails" "$(is "$status" 1)"
check "says so" "$(contains "$out" 'packages/gone matches no file in the context')"

root=$(fixture no-build)
sed -i 's|docker/build-push-action@v6|actions/checkout@v5|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "no image build at all fails" "$(is "$status" 1)"
check "says it proves nothing" "$(contains "$out" 'proves nothing')"

echo "case: a called workflow is covered by its caller's trigger and the gates of the call"
root=$(fixture called-green)
callers "$root"
run_check "$root"
check "a caller whose push covers every input passes" "$(is "$status" 0)"
check "names the caller and its job" "$(contains "$out" 'caller.yaml on.push.paths (jobs.image)')"

# The calling job is gated by the jobs it needs as well as by its own if:: a gate that admits no
# push leaves the caller's push owing nothing.
root=$(fixture called-transitive-gate)
callers "$root"
python3 - "$root/.github/workflows/caller.yaml" <<'PYEOF'
import sys
path = sys.argv[1]
text = open(path).read()
text = text.replace(
    "  image:\n",
    "  gatekeeper:\n"
    "    if: github.event_name == 'workflow_dispatch'\n"
    "    runs-on: ubuntu-24.04\n"
    "    steps:\n      - run: echo gate\n"
    "  image:\n    needs: gatekeeper\n",
)
open(path, "w").write(text)
PYEOF
run_check "$root"
check "a gate the calling job inherits through needs: reaches the call" "$(is "$status" 0)"
check "names the job it came from" "$(contains "$out" 'caller.yaml on.push.paths: not checked, since jobs.gatekeeper.if admits no push run')"

echo "case: a gate on a job's output fails, rather than reading as ungated"
root=$(fixture called-output-gate)
callers "$root"
sed -i 's|^  image:$|&\n    if: needs.setup.outputs.image == '"'"'true'"'"'|' "$root/.github/workflows/caller.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "quotes the term" "$(contains "$out" "jobs.image builds or calls an image, and its if: is narrowed by \`needs.setup.outputs.image == 'true'\`")"

echo "case: the tested-source gate keeps the production push's coverage"
root=$(fixture called-release-pin)
callers "$root"
mv "$root/.github/workflows/caller.yaml" "$root/.github/workflows/release.yaml"
cat > "$root/.github/workflows/release-tree-tested.yaml" <<'YAML'
name: Release tree check
on: workflow_call
jobs: {}
YAML
sed -i "s|^  image:$|  tree_tested:\n    uses: ./.github/workflows/release-tree-tested.yaml\n    permissions: {actions: read, checks: read, contents: read}\n  worker_image_attest:\n    needs: [tree_tested, worker_image]\n    if: always() \\&\\& needs.tree_tested.result == 'success' \\&\\& needs.tree_tested.outputs.release_sha != '' \\&\\& needs.worker_image.outputs.digest != ''|" \
  "$root/.github/workflows/release.yaml"
cat >> "$root/.github/workflows/release.yaml" <<'YAML'
  worker_image:
    runs-on: ubuntu-24.04
    outputs:
      digest: ${{ steps.digest.outputs.value }}
    steps:
      - id: digest
        run: echo 'value=fixture' >> "$GITHUB_OUTPUT"
YAML
run_check "$root"
check "pin and full push coverage pass together" "$(is "$status" 0)"
check "the main push still owes the build's inputs" "$(contains "$out" 'release.yaml on.push.paths (jobs.worker_image_attest)')"
sed -i 's|^      - "\*\*"$|      - "docker/**"|' "$root/.github/workflows/release.yaml"
run_check "$root"
check "the pin does not excuse missing inputs" "$(is "$status" 1)"
check "names the production push's missing input" "$(contains "$out" 'release.yaml on.push.paths (jobs.worker_image_attest) does not cover')"
sed -i 's|^      - "docker/\*\*"$|      - "**"|; s|checks: read|checks: write|' \
  "$root/.github/workflows/release.yaml"
run_check "$root"
check "a similarly named write-capable gate is not a trusted release intake" "$(is "$status" 1)"
check "names the rejected pin condition" "$(contains "$out" "jobs.worker_image_attest builds or calls an image, and its if: is narrowed by \`needs.tree_tested.outputs.release_sha != ''\`")"
