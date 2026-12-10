#!/usr/bin/env bash
# The outcomes step of formal-models-deep's jobs: .github/scripts/model-outcomes.sh over the leg's part, with the
# part's model id, job, leg and suffix
# (.github/ci-notes/ci.md#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks).
#
#   .github/scripts/formal-models-deep-outcomes.sh
#
# Who runs it: the step "List the outcome of each check step for its check" of the job formal-models-deep and of
# the plan-workflow jobs of the same caller in .github/workflows/ci-job-models.yaml, from the repository root,
# whose env sets STEPS, the job's steps, which model-outcomes.sh reads with GITHUB_OUTPUT, and in formal-models-deep
# PART, the leg's part. A fixture or airlock part's one check step is check-<part>, so --leg <part> takes that step
# alone, and no check step of another leg, which the leg skips; its model id is the one the case below names for
# the part, and its job formal-models-deep's. A plan-workflow part passes the model id, the check-run name of its
# job, the leg and the suffix that its read step, .github/scripts/plan-workflow-deep-part.sh, writes to the job's
# environment: OUTCOMES_MODEL, OUTCOMES_JOB, OUTCOMES_LEG and OUTCOMES_SUFFIX.
#
# Exit status: model-outcomes.sh's, which refuses with 2 a part that has no model id here and no
# OUTCOMES_MODEL.
#
# The options are those of the step's own bash, -e and pipefail, so the body runs as it ran inline.
set -eo pipefail

case ${PART-} in
  fixture-simulate | fixture-tlc) model=fixture ;;
  airlock-fuzz) model=airlock ;;
  *) model= ;;
esac
args=(--leg "${OUTCOMES_LEG:-$PART}")
[[ -z ${OUTCOMES_SUFFIX-} ]] || args+=(--suffix "$OUTCOMES_SUFFIX")
exec "$(dirname "${BASH_SOURCE[0]}")/model-outcomes.sh" "${OUTCOMES_MODEL:-$model}" \
  "formal-models-deep / ${OUTCOMES_JOB:-formal-models-deep}" "${args[@]}"
