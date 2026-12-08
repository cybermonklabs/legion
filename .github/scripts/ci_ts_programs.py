"""The sources the TypeScript half of each Bun gate's reads is derived from: a filter of ci.yaml's
changes job and either the tsc project the job that filter gates typechecks (PROGRAMS) or the
entry a step of that job runs with Bun (BUNDLES). The changes job's filter generation lists them
(ci_ts_listing.py) into the LISTED blocks, and check-ts-filters.sh, whose header says what it
proves, which gates it leaves out and why, holds every filter to them.

Each entry of PROGRAMS is (filter, project, why):
  filter   a filter of the changes job, the gate of the job whose typecheck this program is
  project  what `bunx tsc -p` takes: the directory holding the tsconfig.json the job's typecheck
           reads, the project file itself where the job's step names another one, or each
           program a solution references where the job's step builds that solution with `tsc -b`
           (the solution itself, a `"files": []` holding only references, lists no file)
  why      the step the pair stands for, read from the steps of the job that runs it and named
           with the file that holds them — ci.yaml's job of the filter's gate keeps the gate and
           calls that file, which holds the step in a job of the caller's id or in another job of
           the same file — which the failure message carries so the reader knows which
           typecheck holds the file

The pairs are hand-kept and few; the files of each program are derived, which is the point. A
job that typechecks a second project is a second entry (dispatch_ui's seven programs: the
dashboard's four, its app, unit tests, scripts and browser tests, which dispatch-ui-harness
typechecks with one `tsc -b` over their solution, the design package's and its independent
consumer's, which dispatch-ui-harness typechecks each with its own `bun run typecheck`, and the
proof editor's, which dispatch-ui typechecks, both jobs of the file ci.yaml's dispatch-ui calls;
and the tooling-checks job's six, its five script directories that are no workspace and the
guide checker's project file, scripts/tsconfig.guide-layout.json).
"""


def at(job: str, step: str, held_by: str = "") -> str:
    """A `why` naming a step of `job`, in the file that holds it:
    .github/workflows/ci-job-<id>.yaml, whose id is `held_by` where that is given and `job` where
    it is not. ci.yaml's job of that id keeps the gate and calls the file. `held_by` names it for a
    job whose steps are in a file of another job's id: a half of a split job (the job's
    `.github/workflows/ci.yaml#uses:` names that file), or another job of a called file, as dispatch-ui-harness is of
    ci-job-dispatch-ui.yaml. A job whose steps are in a file of another name writes its own `why`,
    as the docs row does."""
    return f"ci-job-{held_by or job}.yaml's {job} job: {step}"


# The one step that typechecks the dashboard's four programs, which every entry of theirs names.
DASHBOARD_TYPECHECK = at("dispatch-ui-harness",
                         "Typecheck dispatch dashboard (bun run typecheck: bunx tsc -b over packages/dispatch/tsconfig.json)",
                         "dispatch-ui")


PROGRAMS = [
    ("contracts", "packages/contracts", at("contracts", "Typecheck contracts (bun run typecheck: bunx tsc --noEmit)")),
    ("envoy_client", "packages/envoy-client", at("envoy-client", "Typecheck Envoy client")),
    # approve-check's session (packages/envoy/scripts/approve/session.ts) runs on envoy-client's
    # credential and Dispatch client, so the job that typechecks envoy-client typechecks it too.
    ("envoy_client", "packages/envoy/scripts/approve",
     at("envoy-client", "Typecheck approve-check's session (bunx tsc --noEmit -p ../envoy/scripts/approve)")),
    ("envoy_go_build", "packages/envoy/internal/dispatch/pmdoc/gen",
     at("envoy-go-build", "Typecheck pmdoc's generator scripts (bunx tsc --noEmit -p internal/dispatch/pmdoc/gen)")),
    ("broker_client", "packages/cipher-client", at("broker-client", "Typecheck the broker client")),
    ("pi_shared", "packages/pi-shared", at("pi-shared", "Typecheck pi-shared")),
    ("pi_envoy", "packages/pi-envoy", at("pi-envoy", "Typecheck pi-envoy")),
    ("pi_legion_build", "packages/pi-legion", at("pi-legion-build", "Typecheck pi-legion", "pi-legion")),
    ("claude_envoy", "packages/claude-envoy", at("claude-envoy", "Typecheck Claude Envoy plugin")),
    # The dashboard's step runs `tsc -b` over packages/dispatch/tsconfig.json, a solution that lists
    # no file of its own, so each program it references is an entry: listed alone, a composite
    # program lists its own root files and what it reaches through a package, and not the sources
    # of the programs it references, which are entries of their own. The census the same job runs
    # next (`packages/dispatch/scripts/check-programs.ts#ciTable`) fails while these entries are
    # not exactly the solution's references and the proof editor's program.
    ("dispatch_ui", "packages/dispatch/web/tsconfig.app.json", DASHBOARD_TYPECHECK),
    ("dispatch_ui", "packages/dispatch/web/tsconfig.test.json", DASHBOARD_TYPECHECK),
    ("dispatch_ui", "packages/dispatch/web/tsconfig.scripts.json", DASHBOARD_TYPECHECK),
    ("dispatch_ui", "packages/dispatch/e2e/tsconfig.json", DASHBOARD_TYPECHECK),
    ("dispatch_ui", "packages/proof-editor", at("dispatch-ui", "Typecheck proof editor (bun run typecheck: bunx tsc --noEmit)")),
    # The design package's program leaves consumer/** to the consumer's, so the two hold disjoint
    # roots; the census beside the dashboard's (check-programs.ts) holds each tracked file of
    # packages/design to exactly one of them.
    ("dispatch_ui", "packages/design/tsconfig.json",
     at("dispatch-ui-harness", "Typecheck design (bun run typecheck: tsc --noEmit -p .)", "dispatch-ui")),
    ("dispatch_ui", "packages/design/consumer/tsconfig.json",
     at("dispatch-ui-harness", "Typecheck the design consumer (bun run typecheck: tsc --noEmit -p .)", "dispatch-ui")),
    # The docs site's step runs `bun run typecheck`, whose recipe names a project file of its own
    # rather than the directory's tsconfig.json.
    ("docs", "docs/site/tsconfig.tools.json",
     "docs-site.yaml's build job: Typecheck the docs site (bun run typecheck: tsc --noEmit -p tsconfig.tools.json), "
     "which ci.yaml's docs job calls"),
    ("conflicts_script", "scripts/conflicts", at("conflicts-script", "Typecheck the conflict measurement script")),
    ("tooling_checks", "scripts/dispatch",
     at("tooling-checks", "Typecheck the Dispatch census script (bunx tsc --noEmit -p scripts/dispatch)", "test")),
    ("tooling_checks", "scripts/tsconfig.guide-layout.json",
     at("tooling-checks", "Typecheck the semantic line-break scripts (bunx tsc --noEmit -p scripts/tsconfig.guide-layout.json)", "test")),
    ("tooling_checks", "scripts/github-apps",
     at("tooling-checks", "Typecheck the GitHub App registration script (bunx tsc --noEmit -p scripts/github-apps)", "test")),
    ("tooling_checks", "scripts/sessions",
     at("tooling-checks", "Typecheck the session message-wait script (bunx tsc --noEmit -p scripts/sessions)", "test")),
    ("tooling_checks", "scripts/approval-eval",
     at("tooling-checks", "Typecheck the approval-eval statistics (bunx tsc --noEmit -p scripts/approval-eval)", "test")),
    ("tooling_checks", "scripts/e2e/lib",
     at("tooling-checks", "Typecheck the e2e scripts and their tests (bunx tsc --noEmit -p scripts/e2e/lib)", "test")),
]

# The entries a step runs with Bun rather than typechecks: what such a step loads is the entry's
# runtime closure, which no tsc program of its job lists. check-ts-filters.sh builds each one with
# `bun build <entry> --target bun --outdir <scratch> --metafile=<scratch>/meta.json`, whose
# metafile's `inputs` are every module the bundler loaded, resolved under the `bun` export
# condition `bun <entry>` resolves under, keeps the files inside the repository and outside
# node_modules, and holds every one of them to the filter as it holds a program's files. A bundle
# that fails to build, leaves no metafile to read, or leaves one whose `inputs` name no file of the
# repository is a refusal naming the entry, never a bundle of no files.
#
# Each entry is (filter, entry, why):
#   filter  a filter of the changes job, the gate of the step that runs the entry
#   entry   the file `bun build` takes, repository-relative
#   why     the step that runs it and the line of that step's code that does, which every
#           refusal carries
BUNDLES = [
    ("dispatch_two_builds_go", "packages/envoy-client/bin/dispatch.ts",
     at("dispatch-two-builds", "Two-build tests of the Dispatch server (`packages/envoy/cmd/dispatch/twobuild_cli_test.go#currentCLI` runs "
                               "`bun ../../../envoy-client/bin/dispatch.ts`, this tree's dispatch command)")),
    ("envoy_go_race_api", "packages/envoy-client/bin/dispatch.ts",
     at("envoy-go-race-api-legs", "Race-test the Dispatch API (internal/dispatch/api/decision_entries_test.go's "
                                  "runDispatchCLI runs `bun ../../../../envoy-client/bin/dispatch.ts`, this tree's "
                                  "dispatch command)", "envoy-go-race-api")),
    ("envoy_go_checks", "packages/envoy/scripts/approve/scan.ts",
     at("envoy-go-checks", "Scan tests of approve-check's session (bun test scripts/approve/, whose tests spawn "
                           "`bun scripts/approve/scan.ts`)")),
]

# The trees a filter names file by file rather than whole: the changes job's generation writes
# into the filter one listed block holding one pattern per file under any of `trees` that the
# programs PROGRAMS pairs with filters `sources` compile or the bundles BUNDLES pairs with them
# load, the union of every tree's files in sorted order, and check-ts-filters.sh lists them again
# in the lint job and refuses a block that is not exactly those files. A filter that took a whole
# tree would select its job for a change to a module no program or bundle of it reaches; a
# hand-kept list of the modules would go stale the day one more is imported. Derived when the
# changes job runs, it moves with the imports.
#
# Each entry is (filter, trees, sources, why):
#   filter   the changes filter whose list holds the block, one entry per filter
#   trees    the directories the block lists files of, a tuple of one or more disjoint
#            repository-relative paths; every other pattern of the filter that matches a file
#            under any of them is refused, since which of those files the filter selects is the
#            block's to say
#   sources  the filters whose PROGRAMS and BUNDLES pairs give the files, one or more, the block
#            holding the union of theirs: the filter itself where its job runs those programs or
#            that bundle, another where the job runs none of its own and loads what that filter's
#            compile or load
#   why      why `sources`' files are this job's reads of the trees, carried by every refusal
#
# The four filters whose jobs build the dashboard or drive its browser rows list
# packages/design/src beside packages/contracts/src: the dashboard imports the design package's
# public entries, whose `packages/design/package.json#exports` name its sources, and the SPA build
# bundles what those reach. The package's stylesheets, font and other files no program compiles
# are hand-kept reads of each gate.
LISTED = [
    ("dispatch_ui", ("packages/contracts/src", "packages/design/src"), ("dispatch_ui",),
     "the dashboard's and the proof editor's typechecks, tests and SPA build compile the contracts modules "
     "their five programs import and what those import, and no other: the SPA build resolves each entry the dashboard imports "
     "through the package's own exports, whose `packages/contracts/package.json#browser` condition names the same sources, "
     "and the dashboard imports ./legion-api, which its tsc programs compile: the SPA's sources take its types alone, "
     "and the e2e seed takes `packages/dispatch/e2e/dashboard-seed.ts#LEGION_CLAIM_STATES` as a value, which Playwright's Node run reads from dist/legion-api.js; "
     "the design package's typecheck and tests, its consumer's typecheck, tests, build and checks, and the dashboard's programs and SPA build "
     "compile the design sources `packages/design/package.json#exports` names and what those import"),
    # The browser suite has no tsc program of its own. Its rows drive the SPA built from
    # packages/dispatch, which bundles the proof editor, and the Playwright config and the e2e
    # helpers it loads are packages/dispatch/e2e, which the dashboard's e2e program compiles: that
    # much of @legion/contracts is dispatch_ui's set. Its rows also spawn the dispatch command:
    # `packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry` runs `bun packages/envoy-client/bin/dispatch.ts`
    # for the inbox-cli, asked-of-cli, asked-of and doc specs, and ci_job_reads.py's
    # dispatch_browser gate declares that entry as a read. The contracts modules that command
    # loads are its bundle's, which BUNDLES pairs with dispatch_two_builds_go, so the block is
    # the union of the two sets: a module only the command loads is one the suite loads too.
    # Its jobs' `Build contracts for dispatch e2e` step runs packages/contracts' `build:dispatch`,
    # which bundles the entries packages/dispatch imports
    # (`packages/dispatch/e2e/__tests__/contracts-build-entries.test.ts` holds the script to every
    # one of them, ./legion-api among them, whose types the SPA's sources import and whose
    # `packages/dispatch/e2e/dashboard-seed.ts#LEGION_CLAIM_STATES` the e2e seed imports as a
    # value, read from dist/legion-api.js by Playwright's Node run); the dashboard's tsc programs
    # compile every one of them, and so the build compiles nothing outside dispatch_ui's set. A
    # change that breaks the package's full `build` fails the contracts job's own
    # `Build contracts` step, whose filter takes the whole tree.
    ("dispatch_browser", ("packages/contracts/src", "packages/design/src"), ("dispatch_ui", "dispatch_two_builds_go"),
     "the browser suite runs the SPA built from packages/dispatch and the Playwright config and e2e helpers of "
     "packages/dispatch/e2e, which load the contracts modules and the design sources dispatch_ui's programs compile, and its rows spawn "
     "the dispatch command (`packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry` runs `bun packages/envoy-client/bin/dispatch.ts`) "
     "whose bundle dispatch_two_builds_go's row builds; no step loads any other"),
    # The browser suite's pull-request lane runs the same file under ci.yaml's dispatch-browser-pr
    # job, so its filter takes the same block for the same reason.
    ("dispatch_browser_pr", ("packages/contracts/src", "packages/design/src"), ("dispatch_ui", "dispatch_two_builds_go"),
     "the browser suite's pull-request lane runs the SPA built from packages/dispatch and the Playwright config "
     "and e2e helpers of packages/dispatch/e2e, which load the contracts modules and the design sources dispatch_ui's programs compile, "
     "and its rows spawn the dispatch command (`packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry` runs "
     "`bun packages/envoy-client/bin/dispatch.ts`) whose bundle dispatch_two_builds_go's row builds; no step loads "
     "any other"),
    # The two-build job's Go step reaches packages/contracts through the one dispatch command its
    # twobuild_cli_test.go runs, which BUNDLES builds.
    ("dispatch_two_builds_go", ("packages/contracts/src",), ("dispatch_two_builds_go",),
     "the step's cmd/dispatch/twobuild_cli_test.go runs `bun packages/envoy-client/bin/dispatch.ts`, which loads "
     "the contracts modules that entry's bundle loads and no other"),
    # The two-build job runs that Go step and a browser half, which is dispatch_browser's case: it
    # builds the SPA from packages/dispatch and runs the Playwright config and the e2e helpers of
    # packages/dispatch/e2e (`build:web`, then `e2e:multiprocess:run -- cross-build.multiprocess`),
    # and its `Build contracts for dispatch e2e` step runs `build:dispatch`, as dispatch_browser's
    # row says. Its block is the union of the two, so it holds every file the Go step's block holds.
    ("dispatch_two_builds", ("packages/contracts/src", "packages/design/src"), ("dispatch_ui", "dispatch_two_builds_go"),
     "the job's browser half runs the SPA built from packages/dispatch and the Playwright config and e2e helpers "
     "of packages/dispatch/e2e, which load the contracts modules and the design sources dispatch_ui's programs compile, and its Go step "
     "runs the dispatch command whose bundle dispatch_two_builds_go's row builds; no step loads any other"),
]
