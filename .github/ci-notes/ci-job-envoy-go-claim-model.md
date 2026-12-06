# Notes for the envoy-go-claim-model job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `envoy-go-claim-model` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## envoy_go_claim_model: The mention sender's claim model's own job

The mention sender's claim model's own job: `go test -run` of its two tests in
./internal/dispatch/api. A -run moves no closure, so this is what the package's plain
test build reads. packages/envoy stays a wide root, as text_checks' does: the !race
source guards that build compiles walk every non-test .go file of the module, infra
and testdata included, and the package's test closure reaches embedded files,
migrations and goldens across it.

## The mention sender's claim model alone, on a runner of its own

The mention sender's claim model alone, on a runner of its own: its search takes every core
the runner has for as long as it runs, which beside envoy-go's other steps would put its
minutes on theirs and theirs on its deadline. Its rules' test opens the store, so the job
carries a Postgres service.

