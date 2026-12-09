#!/usr/bin/env bash
# The outcomes step of formal-models-deep: .github/scripts/model-outcomes.sh over the leg's part, with
# the part's model id, leg and suffix
# (.github/ci-notes/ci.md#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks).
#
#   .github/scripts/formal-models-deep-outcomes.sh
#
# Who runs it: the step "List the outcome of each check step for its check" of the job
# formal-models-deep of .github/workflows/ci-job-models.yaml, from the repository root, whose env
# sets PART, the leg's part, and STEPS, the job's steps, which model-outcomes.sh reads with
# GITHUB_OUTPUT. A fixture or airlock part's one check step is check-<part>, so --leg <part> takes
# that step alone, and no check step of another leg, which the leg skips; its model id is the one
# the case below names for the part. A plan-workflow part passes the model id, leg and suffix that
# its read step, .github/scripts/plan-workflow-deep-part.sh, writes to the job's environment:
# OUTCOMES_MODEL, OUTCOMES_LEG and OUTCOMES_SUFFIX.
#
# Exit status: model-outcomes.sh's, which refuses with 2 a part that has no model id here and no
# OUTCOMES_MODEL.
#
# The options are those of the step's own bash, -e and pipefail, so the body runs as it ran inline.
set -eo pipefail

case $PART in
  fixture-simulate | fixture-tlc) model=fixture ;;
  airlock-fuzz) model=airlock ;;
  *) model= ;;
esac
args=(--leg "${OUTCOMES_LEG:-$PART}")
[[ -z ${OUTCOMES_SUFFIX-} ]] || args+=(--suffix "$OUTCOMES_SUFFIX")
exec "$(dirname "${BASH_SOURCE[0]}")/model-outcomes.sh" "${OUTCOMES_MODEL:-$model}" 'formal-models-deep / formal-models-deep' "${args[@]}"
