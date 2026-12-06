# Notes for the text-checks job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The quality report in the lint job” copied from ci-job-lint.md](ci-job-lint.md#the-quality-report-in-the-lint-job)

The derivations and the history of the `text-checks` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## text_checks: The text checks of the three Go modules, the Dispatch

The text checks of the three Go modules, the Dispatch API's static source
checks, and the two pure pins of packages/daemon's supervise table: the tests whose
subject is a file's words. Their job runs packages/envoy/internal/textcheck,
packages/envoy/infra/internal/textcheck and packages/daemon/internal/textcheck,
which the three Go lanes leave out of their own runs, those checks' tests
by name, and those two pins by name, which the daemon-go plain step skips.
packages/envoy stays a wide
root: file_copy_test.go walks every .go file under it (infra included), the API's
guards and one_expression_guard_test.go walk every non-test .go file of the
module, and the guard step compiles that package's whole test closure, which
reaches testdata and goldens across the module.
Of packages/daemon the job reads the .go files its own file_copy_test.go walks,
the .go files the supervise pins type-check from source - internal/supervise and
every package of this module it imports - the committed copies
its text checks hold to the texts they copy, and the store's migrations; and its
credential-argument check reads every text file of the repository, so the `text_checks` filter's `'**'`
selects the job for every change but one under docs/plans or docs/superpowers. The
patterns after it name what the other checks read, which `**` covers too, so that
each read keeps its reason here.

credential_argument_test.go's credentialTextFiles lists every file git tracks or would
track, but docs/plans and docs/superpowers, which are dated history, and its
TestNoTextGivesACredentialAsACommandArgument reads each of them.

## text_checks: The twelve copies of shipped texts that readExtract reads

The twelve copies of shipped texts that readExtract (waiting_line_texts_test.go)
reads to hold them to the texts themselves: the waiting line's four; the two upgrade
way backs' (`packages/daemon/internal/textcheck/way_back_doc_test.go#TestTheWayBackExtractIsTheGuidesWayBackBlock` and
`packages/daemon/internal/textcheck/way_back_doc_test.go#TestTheArchitectEntryWayBackExtractIsTheGuidesWayBackBlock`, through
`packages/daemon/internal/textcheck/way_back_doc_test.go#assertTheExtractIsTheGuidesBlock`); the three way backs of the store,
the plan-needs way back's (`packages/daemon/internal/textcheck/plan_needs_way_back_doc_test.go#TestThePlanNeedsWayBackExtractIsTheGuidesWayBackBlock`,
through the same assertTheExtractIsTheGuidesBlock), the step-variant way back's
(`packages/daemon/internal/textcheck/step_variant_way_back_doc_test.go#TestTheStepVariantWayBackExtractIsTheGuidesBlock`) and the owner-step delete's
(`packages/daemon/internal/textcheck/owner_told_way_back_doc_test.go#TestTheOwnerStepDeleteExtractIsTheGuidesBlock`), both through
`packages/daemon/internal/textcheck/waiting_line_texts_test.go#quotedBody`; the troubleshooting page's refusal table's
(`packages/daemon/internal/textcheck/troubleshooting_refusals_doc_test.go#TestTheTroubleshootingRefusalsExtractIsTheGuidesRefusalTable`); and the two of docs/kubernetes.md's regions
(`packages/daemon/internal/textcheck/kubernetes_doc_extracts_test.go#TestTheKubernetesDocExtractsAreTheGuidesOwnLines`), each committed beside
the package whose own check reads it. They are .txt files, which the module's `'packages/daemon/**/*.go'` in the `text_checks` filter does
not match.

## The quality report in the lint job
The tools module's
unit tests run in the text-checks job and block like any test; the ones that need a real linter
skip there (no step sets QUALITY_REQUIRE_TOOLS), since the report's own run on every pull request
reads the real tools.

## The checks whose subject is text: each module's internal/textcheck package, the Dispatch

The checks whose subject is text: each module's internal/textcheck package, the Dispatch API's
static source checks, which read the module's own source, and the two pure pins of
packages/daemon's supervise table. None of them opens a database or starts a container, so the
job carries no service and no `bun install`, and the three Go lanes (daemon-go, envoy-go and envoy-infra-build) leave those
packages, those tests and those two pins out of their own runs
(.github/scripts/ci_job_reads.py builds both sides). Its filter names the trees those tests
walk, so it is selected often, which is why the job is kept this cheap: five `go test` calls —
the four that preceded the supervise pins take 4 minutes 4 seconds with an empty build cache,
and the pins' call adds about a quarter more cold time
(.github/workflows/ci-job-text-checks.yaml's header).

