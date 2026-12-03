# The code-rule analyzers' job (ci-job-text-checks.yaml's code-rules job, in two legs): the
# analyzers' own tests, in the first leg, and `go vet -vettool` of ./cmd/code-rules over every
# package of packages/envoy for each linux tag set, the legs taking the sets in turn. The vet's
# reads name every .go file of the module, so a pull request that changes one starts the job. No
# Bun and no database: nothing here starts either.

GATE = gate("code_rules", CODE_RULES_JOB, runs=[
    step_run(CODE_RULES_JOB, LINT_STEP, LINT_TEXT, ENVOY, LINT_PKGS),
], exact=[
    linux_code_rules_vet(CODE_RULES_JOB, ENVOY_LINUX_CODE_RULES_VET, ENVOY),
], reads=(setup_go(CODE_RULES_JOB, f"{ENVOY}/go.mod") + install_gotestsum(CODE_RULES_JOB)
          + linux_code_rules_vet_reads(CODE_RULES_JOB, ENVOY_LINUX_CODE_RULES_VET, ENVOY)
          + go_test_events(CODE_RULES_JOB)))
