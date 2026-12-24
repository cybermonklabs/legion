# shellcheck shell=bash disable=SC2154 # set by the harness that sources this file

echo "case: a workflow_call input tested == '' is a call mode, not a path filter"
root=$(fixture call-mode-green)
call_modes "$root" "if: inputs.mode == ''" ""
run_check "$root"
check "a build job gated on its own workflow's workflow_call input passes" "$(is "$status" 0)"
check "the called workflow's own trigger is still checked" "$(contains "$out" 'against .github/workflows/image.yaml on.pull_request.paths$')"
check "and so is the call that leaves the input unset" "$(contains "$out" 'against .github/workflows/caller.yaml on.push.paths (jobs.build)$')"
check "and the call that sets it" "$(contains "$out" 'against .github/workflows/caller.yaml on.push.paths (jobs.attest)$')"

root=$(fixture call-mode-narrow-caller)
call_modes "$root" "if: inputs.mode == ''" ""
sed -i 's|^      - "\*\*"$|      - "docker/**"|' "$root/.github/workflows/caller.yaml"
run_check "$root"
check "a call-mode gate does not excuse a caller's narrow push" "$(is "$status" 1)"
check "  which is named" "$(contains "$out" 'caller.yaml on.push.paths (jobs.build) does not cover')"

root=$(fixture call-mode-case)
call_modes "$root" "if: \"!cancelled() && Inputs.MODE == ''\"" ""
run_check "$root"
check "any letter case reads the same, as GitHub compares" "$(is "$status" 0)"

# A build job whose call mode stands beside the closed and draft event terms, as worker-image.yaml's
# build job's did while pull requests called it. The draft term still needs every pull request
# trigger that runs the build to list ready_for_review.
call_mode_events="if: \${{ inputs.mode == '' && github.event.action != 'closed' && !github.event.pull_request.draft }}"
root=$(fixture call-mode-beside-event-terms)
call_modes "$root" "$call_mode_events" ""
sed -i 's|^  pull_request:$|&\n    types: [opened, synchronize, reopened, ready_for_review, closed]|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "a call mode beside the closed and draft terms passes" "$(is "$status" 0)"
root=$(fixture call-mode-beside-event-terms-unready)
call_modes "$root" "$call_mode_events" ""
run_check "$root"
check "  and without ready_for_review the draft term is refused as before" "$(is "$status" 1)"
check "  naming the trigger" "$(contains "$out" 'image.yaml on.pull_request, which runs it, does not list ready_for_review')"

# The check admits one known-safe shape, `inputs.<name> == ''` on a `type: string` input with no
# default or `default: ""`: an input left out is "" on a call and null on the called workflow's own
# pull_request, which GitHub compares equal to ''. It does not model GitHub's number coercion
# beyond that shape, so every other comparison is refused, whether or not it would hold while the
# input is left out.
root=$(fixture call-mode-equals-non-empty)
call_modes "$root" "if: inputs.mode == 'attest'" ""
run_check "$root"
check "inputs.mode == 'attest', false while mode is left out, is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.mode == 'attest'\`")"
check "  and says what is admitted" "$(contains "$out" "an \`inputs.<name> == ''\` comparison is admitted only in a job's if:, on a \`type: string\` input the workflow's \`on.workflow_call.inputs\` declares with no default or \`default: \"\"\`")"

root=$(fixture call-mode-not-equals-empty)
call_modes "$root" "if: inputs.mode != ''" ""
run_check "$root"
check "inputs.mode != '', false while mode is left out, is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.mode != ''\`")"

root=$(fixture call-mode-not-equal)
call_modes "$root" "if: \"!cancelled() && Inputs.MODE != 'Attest'\"" ""
run_check "$root"
check "Inputs.MODE != 'Attest' is refused: != admits nothing" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`Inputs.MODE != 'Attest'\`")"

# Null coerces to 0 against a numeric-looking literal, so this is false on the own pull_request.
root=$(fixture call-mode-not-equals-zero)
call_modes "$root" "if: inputs.mode != '0'" ""
run_check "$root"
check "inputs.mode != '0' is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.mode != '0'\`")"

# A call that leaves the input out gets its default, so == '' is false on it.
root=$(fixture call-mode-non-empty-default)
call_modes "$root" "if: inputs.mode == ''" ""
sed -i 's|^        default: ""$|        default: "build"|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "inputs.mode == '' on an input with default: \"build\" is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.mode == ''\`")"

# A dispatch that sets no value gets the default its workflow_dispatch declares, so on an input
# workflow_dispatch declares with a non-empty default, == '' is false on that dispatch.
root=$(fixture call-mode-dispatch-default)
call_modes "$root" "if: inputs.mode == ''" ""
sed -i 's|^  pull_request:$|  workflow_dispatch:\n    inputs:\n      mode:\n        type: string\n        default: "build"\n&|' \
  "$root/.github/workflows/image.yaml"
run_check "$root"
check "inputs.mode == '' on an input workflow_dispatch declares with default: \"build\" is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.mode == ''\`")"
check "  and names the workflow_dispatch default" "$(contains "$out" "on.workflow_dispatch.inputs.mode declares it with default: \"build\", which this check does not read as '' on a dispatch that sets no value")"
sed -i 's|^        default: "build"$|        default: ""|' "$root/.github/workflows/image.yaml"
run_check "$root"
check "  while the same input with default: \"\" there passes" "$(is "$status" 0)"

# A boolean input is not the admitted shape, whatever its default: its type alone refuses it, so
# the input here declares no default at all.
root=$(fixture call-mode-boolean)
call_modes "$root" "if: inputs.mode == ''" ""
sed -i -e 's|^        type: string$|        type: boolean|' -e '/^        default: ""$/d' \
  "$root/.github/workflows/image.yaml"
run_check "$root"
check "inputs.mode == '' on a type: boolean input is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.mode == ''\`")"

# '''' is GitHub's escaped quote: a one-quote literal, not the empty one.
root=$(fixture call-mode-escaped-quote)
call_modes "$root" "if: inputs.mode == ''''" ""
run_check "$root"
check "inputs.mode == '''' (one quote, not empty) is refused" "$(is "$status" 1)"
root=$(fixture call-mode-not-escaped-quote)
call_modes "$root" "if: inputs.mode != ''''" ""
run_check "$root"
check "inputs.mode != '''' is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.mode != ''''\`")"

echo "case: an inputs. term is refused where it is no call mode of the job's own workflow"
# A caller's own if: in a workflow with no workflow_call: there `inputs.` is whatever its
# own trigger supplies, which this check does not trace.
root=$(fixture call-mode-in-caller)
call_modes "$root" "if: inputs.mode == ''" "if: inputs.mode == ''"
run_check "$root"
check "inputs.mode == '' in a caller's own job if: is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.build builds or calls an image, and its if: is narrowed by \`inputs.mode == ''\`")"
check "  and says where it is admitted" "$(contains "$out" "admitted only in a job's if:, on a \`type: string\` input the workflow's \`on.workflow_call.inputs\` declares with no default or \`default: \"\"\`")"

# A workflow_dispatch input of that name is not a workflow_call one.
root=$(fixture call-mode-in-caller-dispatch-input)
call_modes "$root" "if: inputs.mode == ''" "if: inputs.mode == ''" "  workflow_dispatch:
    inputs:
      mode:
        type: string"
run_check "$root"
check "the same, though the caller's workflow_dispatch declares mode" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.build builds or calls an image, and its if: is narrowed by \`inputs.mode == ''\`")"

# In the called workflow, an input its workflow_call does not declare - a typo, or one only
# workflow_dispatch supplies - is no call mode the callers pick.
root=$(fixture call-mode-undeclared)
call_modes "$root" "if: inputs.other == ''" ""
run_check "$root"
check "an input workflow_call does not declare is refused" "$(is "$status" 1)"
check "  and quotes the term" "$(contains "$out" "jobs.docker builds or calls an image, and its if: is narrowed by \`inputs.other == ''\`")"

shape_index=0
for shape in "inputs.mode" "contains(inputs.mode, 'attest')" "inputs.mode == github.ref_name" "'' == inputs.mode"; do
  shape_index=$((shape_index + 1))
  root=$(fixture "call-mode-shape-$shape_index")
  call_modes "$root" "if: \"$shape\"" ""
  run_check "$root"
  check "if: $shape is refused" "$(is "$status" 1)"
  check "  and quotes the term" "$(contains "$out" "is narrowed by \`$shape\`")"
done

push_checked="against .github/workflows/image.yaml on.push.paths"

echo "case: the terms that do not narrow by path stay accepted"
# `!cancelled()` and a bare `!github…` need quoting or ${{ }}: bare, YAML reads them as tags.
# The draft and closed event terms are true on every event that builds a pinnable image (push,
# merge_group, workflow_dispatch and a workflow_call from one of them carry no pull_request and
# no closed action), and this fixture's trigger is push; the draft term under a pull_request
# trigger is a later case. Each leaves push owed, so the trigger is still checked.
shape_index=0
for shape in "success()" '"!cancelled()"' "always()" \
  '"!github.event.pull_request.draft"' "github.event.action != 'closed'" \
  "\${{ !github.event.pull_request.draft && github.event.action != 'closed' }}" \
  "github.run_attempt == '1'" \
  "\${{ github.event_name != 'merge_group' || github.run_attempt == '1' }}"; do
  shape_index=$((shape_index + 1))
  root=$(fixture "gate-neutral-$shape_index")
  gate_probe "$root" "  docker:
    if: $shape
    runs-on: ubuntu-24.04
"
  run_check "$root"
  check "if: $shape passes" "$(is "$status" 0)"
  check "  and push is still checked" "$(contains "$out" "$push_checked")"
done

root=$(fixture gate-event-on-needed)
needed_if "$root" "\${{ github.event.action != 'closed' && !github.event.pull_request.draft }}"
run_check "$root"
check "both event terms on a needed job pass" "$(is "$status" 0)"
check "  and push is still checked" "$(contains "$out" "$push_checked")"

root=$(fixture gate-event-on-needed-refused)
needed_if "$root" "github.event.pull_request.draft"
run_check "$root"
check "a positive draft test on a needed job is refused" "$(is "$status" 1)"
check "  and names that job" "$(contains "$out" 'jobs.gatekeeper builds or calls an image, and its if: is narrowed by')"

# ci.yaml's merge-group re-run guard: a re-run attempt runs on the commit attempt 1 ran on, so
# the build's coverage is unchanged.
root=$(fixture gate-attempt-on-needed)
needed_if "$root" "\${{ !github.event.pull_request.draft && (github.event_name != 'merge_group' || github.run_attempt == '1') }}"
run_check "$root"
check "the merge-group re-run guard on a needed job passes" "$(is "$status" 0)"
check "  and push is still checked" "$(contains "$out" "$push_checked")"

# The control: the same guard against any other attempt skips the first attempt of a change, so
# it is refused on the needed job too.
root=$(fixture gate-attempt-on-needed-refused)
needed_if "$root" "\${{ github.event_name != 'merge_group' || github.run_attempt == '2' }}"
run_check "$root"
check "an attempt test the allowlist does not admit is refused on the needed job" "$(is "$status" 1)"
check "  and names that job" "$(contains "$out" 'jobs.gatekeeper builds or calls an image, and its if: is narrowed by')"
