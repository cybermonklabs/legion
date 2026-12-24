# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

echo "case: an if: this check does not model is refused, never read as ungated"
# A positive draft test and an == 'closed' test would skip every pinnable build (the case above
# says why). The attempt shapes are the re-run guard's neighbours: only `github.run_attempt ==
# '1'`, which skips no first attempt, is neutral, and an event exclusion is read beside a
# neutral term alone.
shape_index=0
for shape in "false" "vars.RUN_IT == 'true'" "always() && vars.RUN_IT" "always() && false" \
  "always() && github.actor != 'dependabot'" "github.ref == 'refs/heads/main'" \
  "github.event.pull_request.draft" "github.event.pull_request.draft == true" "github.event.action == 'closed'" \
  "github.run_attempt" "github.run_attempt == '2'" "github.run_attempt != '1'" \
  "github.event_name != 'merge_group' || github.actor == 'dependabot'"; do
  shape_index=$((shape_index + 1))
  root=$(fixture "gate-unmodelled-$shape_index")
  gate_probe "$root" "  docker:
    if: $shape
    runs-on: ubuntu-24.04
"
  run_check "$root"
  check "if: $shape is refused" "$(is "$status" 1)"
  check "  and quotes the term" "$(contains "$out" 'which this check cannot')"
done

# gatekeeper: a job that runs only on a dispatch, so a build that inherits its gate owes push
# nothing, and the output says so.
gatekeeper="  gatekeeper:
    if: github.event_name == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    steps:
      - run: echo gate"

echo "case: needs.<job>.result is neutral only when it admits 'skipped'"
# The shape this guards is #1562's regression: a smoke job tidied up to reuse another job's setup.
# always() does not free the build from that job's gate, because `result == 'success'` re-imposes
# it - GitHub skips the smoke on a change that skips the job it needs. The push
# trigger leaves .dockerignore out, so a build the gatekeeper's gate reaches owes push nothing and
# passes, and one it does not reach fails on that file.
# result_gate <fixture> <docker job's if:>: the docker job needs the gatekeeper under that if:.
result_gate() {
  root=$(fixture "$1")
  gate_probe "$root" "  docker:
    needs: gatekeeper
    if: $2
    runs-on: ubuntu-24.04
" "$gatekeeper"
  drop_path "$root" .dockerignore
  run_check "$root"
}
inherited="image.yaml on.push.paths: not checked, since jobs.gatekeeper.if admits no push run"
result_gate gate-result-requires-success "always() && needs.gatekeeper.result == 'success'"
check "result == 'success' pulls in the named job's gate, even past always()" "$(is "$status" 0)"
check "  and says so" "$(contains "$out" "$inherited")"

result_gate gate-result-admits-skipped "always() && needs.gatekeeper.result != 'failure'"
check "result != 'failure' admits skipped, so it stays neutral" "$(is "$status" 1)"
check "  and push is checked" "$(contains "$out" 'image.yaml on.push.paths does not cover .dockerignore')"

result_gate gate-result-or-skipped "always() && (needs.gatekeeper.result == 'success' || needs.gatekeeper.result == 'skipped')"
check "an || that includes 'skipped' stays neutral" "$(is "$status" 1)"
check "  so the named job's gate is not pulled in" "$(is "$(contains "$out" 'jobs.gatekeeper.if')" false)"

result_gate gate-result-requires-success-bang-cancelled "\"!cancelled() && needs.gatekeeper.result == 'success'\""
check "the same, past !cancelled() rather than always()" "$(is "$status" 0)"
check "  and says so" "$(contains "$out" "$inherited")"

echo "case: a result comparison is compared case-insensitively, as GitHub does"
result_gate gate-result-capital-success "always() && needs.gatekeeper.result == 'Success'"
check "result == 'Success' is read like 'success'" "$(contains "$out" "$inherited")"

result_gate gate-result-capital-skipped "always() && needs.gatekeeper.result != 'FAILURE'"
check "result != 'FAILURE' still admits skipped" "$(is "$status" 1)"
check "  so the named job's gate is not pulled in" "$(is "$(contains "$out" 'jobs.gatekeeper.if')" false)"

echo "case: the draft term is admitted only under pull request triggers that list ready_for_review"
# A draft's head that the draft term skips is built once the draft is marked ready only by a
# ready_for_review run. A trigger whose types leave it out, or that has none and so GitHub's
# default (opened, synchronize, reopened), would merge that head with no image built at it.
# on_pull_request <workflow file> [types]: makes the file's push trigger a pull_request trigger
# on the same paths, with `types: [<types>]` when given and GitHub's default types when not. It
# also gives image.yaml's building job, its last, a step after the build, and image.yaml a job
# that builds nothing, so neither that job nor a call of image.yaml only builds and the other
# direction (a pull request trigger whose filters match a file no build reads) is not owed here;
# these cases are about the draft term.
on_pull_request() {
  local file=$1 types=${2:-}
  sed -i 's|^  push:$|  pull_request:|' "$file"
  if [ -n "$types" ]; then
    sed -i "s|^    branches: \[main\]$|&\n    types: [$types]|" "$file"
  fi
  printf '      - run: echo tested\n  tested:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo tested\n' \
    >> "$(dirname "$file")/image.yaml"
}
draft_build='  docker:
    if: "!github.event.pull_request.draft"
    runs-on: ubuntu-24.04
'
without_ready="opened, synchronize, reopened, closed"
with_ready="opened, synchronize, reopened, ready_for_review, closed"

root=$(fixture draft-default-types)
gate_probe "$root" "$draft_build"
on_pull_request "$root/.github/workflows/image.yaml"
run_check "$root"
check "a draft-gated build under a pull_request trigger with the default types is refused" "$(is "$status" 1)"
check "  and names the trigger and ready_for_review" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"

root=$(fixture draft-types-without-ready)
gate_probe "$root" "$draft_build"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "types that leave out ready_for_review are refused" "$(is "$status" 1)"
check "  and name ready_for_review" "$(contains "$out" 'does not list ready_for_review in its types')"

root=$(fixture draft-types-with-ready)
gate_probe "$root" "$draft_build"
on_pull_request "$root/.github/workflows/image.yaml" "$with_ready"
run_check "$root"
check "types that list ready_for_review pass" "$(is "$status" 0)"

root=$(fixture draft-step-without-ready)
sed -i 's|^      - uses: docker/build-push-action@v6$|      - if: "!github.event.pull_request.draft"\n        uses: docker/build-push-action@v6|' \
  "$root/.github/workflows/image.yaml"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "the draft term on the build step itself is refused the same way" "$(is "$status" 1)"
check "  and names the step" "$(contains "$out" "jobs.docker step 'an unnamed step' builds or calls an image and its if: skips a draft")"

called_draft() {
  root=$(fixture "$1")
  callers "$root"
  sed -i 's|^  docker:$|&\n    if: "!github.event.pull_request.draft"|' "$root/.github/workflows/image.yaml"
  on_pull_request "$root/.github/workflows/caller.yaml" "${2:-}"
  run_check "$root"
}
called_draft draft-called-default-types
check "a called draft-gated build whose caller's pull_request lacks ready_for_review is refused" "$(is "$status" 1)"
check "  and names the caller's trigger" "$(contains "$out" 'caller.yaml on.pull_request, which runs it, does not list ready_for_review')"
called_draft draft-called-with-ready "$with_ready"
check "a called draft-gated build whose caller's pull_request lists ready_for_review passes" "$(is "$status" 0)"

root=$(fixture draft-on-needed-without-ready)
needed_if "$root" "\${{ github.event.action != 'closed' && !github.event.pull_request.draft }}"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "the draft term on a needed job is refused the same way" "$(is "$status" 1)"
check "  and names that job" "$(contains "$out" 'jobs.gatekeeper builds or calls an image and its if: skips a draft')"

root=$(fixture closed-without-ready)
gate_probe "$root" "  docker:
    if: github.event.action != 'closed'
    runs-on: ubuntu-24.04
"
on_pull_request "$root/.github/workflows/image.yaml" "$without_ready"
run_check "$root"
check "github.event.action != 'closed' alone needs no ready_for_review" "$(is "$status" 0)"

draft_on() {
  root=$(fixture "$1")
  gate_probe "$root" "$draft_build"
  on_pull_request "$root/.github/workflows/image.yaml"
  python3 - "$root/.github/workflows/image.yaml" "$2" <<'PYEOF'
import sys
path, block = sys.argv[1], sys.argv[2]
head, marker, rest = open(path).read().partition("\non:\n")
_, jobs, tail = rest.partition("jobs:\n")
open(path, "w").write(f"{head}\n{block}\n{jobs}{tail}")
PYEOF
  run_check "$root"
}
draft_on draft-pull-request-target-without-ready "on:
  pull_request_target:
    types: [opened, synchronize, reopened]"
check "pull_request_target without ready_for_review is refused like pull_request" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" 'image.yaml on.pull_request_target, which runs it, does not list ready_for_review')"
draft_on draft-pull-request-target-with-ready "on:
  pull_request_target:
    types: [opened, synchronize, reopened, ready_for_review]"
check "pull_request_target listing ready_for_review passes" "$(is "$status" 0)"
draft_on draft-on-list "on: [pull_request, workflow_dispatch]"
check "list-form on: [pull_request, ...] has the default types, so it is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"
draft_on draft-on-string "on: pull_request"
check "string-form on: pull_request has the default types, so it is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"
draft_on draft-types-empty "on:
  pull_request:
    types: []"
check "types: [] lists no ready_for_review, so it is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"
draft_on draft-types-string-ready "on:
  pull_request:
    types: ready_for_review"
check "a string types: ready_for_review passes" "$(is "$status" 0)"
draft_on draft-types-string-other "on:
  pull_request:
    types: opened"
check "a string types: opened is refused" "$(is "$status" 1)"
check "  and names on.pull_request" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"
