# This job's exact memberships in shared Go-test exceptions, keyed by package/functions.
GO_TEST_STEPS = {
    ('github.com/sjawhar/envoy/internal/dispatch/pmdoc', None): frozenset({
        ('.github/workflows/ci-job-envoy-go-build.yaml', "Test pmdoc's tables in a build without inlining"),
    }),
}
# The leg placements and outside runners owned by this job. go_legs.module_entry
# joins these with the other owners and the module-wide policy in go-legs.yaml.
LEG_ENTRIES = {
    'packages/envoy': {
        # Packages of the module no leg runs, each with the job that does.
        'elsewhere': {
            'internal/dispatch/architecture/notes': 'envoy-go-build',
            'internal/runnerlog': 'envoy-go-build',
            'internal/dispatch/specgraph': 'envoy-go-build',
            'cmd/architecture-check': 'envoy-go-build',
            'cmd/spec-check': 'envoy-go-build',
            'cmd/ci-report': 'envoy-go-build',
            'listenerwire': 'envoy-go-build',
            'internal/wirecheck': 'envoy-go-build',
        },
    },
}
ENVOY_DARWIN_VET = "Vet envoy for darwin, its tagged tests included"
# The steps whose go commands are not in the simple form, pinned whole: envoy-go-build's
# pack step, envoy-smoke's schema step (`.github/ci-gates/envoy-smoke.py#SCHEMA_STEP`), and the tag
# steps (`.github/scripts/ci_job_reads.py#TAGGED_TESTS`).
PACK_STEP = "Pack envoy binaries"
PACK_SCRIPT = """\
for arch in $(jq -r '.envoy[]' ../../.github/go-release-targets.json); do
  out="../../out/pr-artifacts/envoy-$arch"
  mkdir -p "$out"
  GOOS=linux GOARCH=$arch go build -buildvcs=false -o "$out/envoy-listener" ./cmd/listener
  GOOS=linux GOARCH=$arch ../../scripts/go-third-party-notices.sh "$out/THIRD_PARTY_NOTICES" ./cmd/listener
  tar czf "../../out/pr-artifacts/legion-envoy-$arch.tar.gz" -C "$out" envoy-listener THIRD_PARTY_NOTICES
  tar tzvf "../../out/pr-artifacts/legion-envoy-$arch.tar.gz"
done"""
# The architecture-note and spec-file rules and the commands that run them, which envoy-go-build
# tests in a step of their own: they need no database, so they run there on every push, and that
# step is their one run. Both that step's package list and the unit step's exclusion of them are
# built from this list, so go-test-step-expansion.py finds no pair the two steps both run and
# neither step can come to name a package the other does not leave out.
NOTE_AND_SPEC_PACKAGES = ["internal/dispatch/architecture/notes", "internal/runnerlog", "internal/dispatch/specgraph",
                          "cmd/architecture-check", "cmd/spec-check", "cmd/ci-report"]
NOTE_AND_SPEC_STEP = "Test the architecture-note and spec-file rules and their commands"
NOTE_AND_SPEC_PKGS = [f"./{p}/" for p in NOTE_AND_SPEC_PACKAGES]
NOTE_AND_SPEC_TEXT = "go test -count=1 " + " ".join(NOTE_AND_SPEC_PKGS)

# listenerwire's tests and wirecheck's, the tool its clients test runs, which envoy-go-build runs
# in a step of their own, their one run. clients_test.go type-checks the daemon's listener clients
# (its //ci: lines), so run in envoy-go's unit step a change to one of those daemon packages would
# start that whole job, its database and its 20-minute unit step, for one type check. They need no
# database. As with the architecture-note and spec-file packages, that step's package list and the
# unit step's exclusion are built from this one list.
LISTENERWIRE_PACKAGES = ["listenerwire", "internal/wirecheck"]
LISTENERWIRE_STEP = "Test the listener's wire package, its clients and wirecheck"
LISTENERWIRE_PKGS = [f"./{p}/" for p in LISTENERWIRE_PACKAGES]
LISTENERWIRE_TEXT = "go test -count=1 " + " ".join(LISTENERWIRE_PKGS)
# ---------------------------------------------------------------- the web app's display fixture
# The tests of internal/dispatch/pmdoc that touch the committed display-tree fixture the web
# app's own unit tests draw. `packages/envoy/internal/dispatch/pmdoc/web_fixtures_test.go#TestWebDisplayFixture` is the one whose
# subject it is. Its `--check` is a flag of its own (`packages/envoy/internal/dispatch/pmdoc/web_fixtures_test.go#checkWebFixture`): with it
# the test compares the committed fixture with what this build makes and fails where they
# differ, and without it it writes that fixture and asserts nothing. So the fixture step below is
# the run with a requirement behind it, and the envoy-go unit step - which runs every package of
# the module the race lane, internal/integration and the text checks leave it, pmdoc among them -
# skips the test by name: a second run there would rewrite the committed file and pass whatever
# that file held, so the pair would run twice per run of the router with nothing asked of the
# second (dispatch://INFRA-1413). The other test,
# `packages/envoy/internal/dispatch/pmdoc/web_fixtures_test.go#TestTheWebFixtureFindsItsFilesFromAnyDirectory`, stats that the same file
# exists, and an existence check is a read by this table's own rule (the contracts gate declares
# skills/dispatch-writing-specs/SKILL.md for an existsSync alone), so it runs in the fixture step
# too and the unit step skips it, which leaves the fixture a read of the fixture step alone.
# Both step texts are built from this one list, and check-ci-filters.sh pins each step's whole
# script, so the -skip and the -run cannot come to name different tests.
WEB_FIXTURE_TESTS = ["TestWebDisplayFixture", "TestTheWebFixtureFindsItsFilesFromAnyDirectory"]
WEB_FIXTURE_PACKAGE = "internal/dispatch/pmdoc"
WEB_FIXTURE_SOURCE = f"{ENVOY}/{WEB_FIXTURE_PACKAGE}"
FIXTURE_STEP = "Check the web app's display-tree fixture is up to date"
WEB_FIXTURE_PATTERN = names_pattern(WEB_FIXTURE_TESTS)
# The fixture check's `-run` and its `-args --check` are not flags the simple form reduces, and
# they move no closure: the whole pmdoc package compiles, whichever test the run selects.
FIXTURE_SCRIPT = f"{gotestsum_prefix('web-display-fixture')} -count=1 -run {WEB_FIXTURE_PATTERN} ./{WEB_FIXTURE_PACKAGE}/ -args --check"
# pmdoc's readers on tables in a build made without inlining (-gcflags=all=-l), envoy-go-build's
# step of its own: goldmark builds pmdoc's readers through an interface, which Go's initialization
# order does not look through, so a reader that copies a variable of pmdoc can be handed nil in
# that build alone. The table tests read through the block reader, and the display fixture test
# through the display reader. Its `-run` and `-gcflags` are not flags the simple form reduces, and
# they move no closure: the whole pmdoc package compiles, whichever test the run selects.
NO_INLINE_TABLE_STEP = "Test pmdoc's tables in a build without inlining"
NO_INLINE_TABLE_SCRIPT = (f"{gotestsum_prefix('pmdoc-tables-no-inline')} -count=1 -gcflags=all=-l "
                          f"-run '^(TestTable.*|TestReadForDisplayMatchesItsFixtures)$' ./{WEB_FIXTURE_PACKAGE}/")
# The check that no migration a database may have run is edited without its replaces line: a
# script that builds the command with `go build` and runs the binary, so pinned whole, and the Run
# stands for the command it compiles. EDITED_MIGRATIONS_BASE, which the step runs first, picks the
# base and starts no go command.
EDITED_MIGRATIONS_STEP = "Check that no migration a database may have run is edited without its replaces line"
EDITED_MIGRATIONS_SCRIPT = "\n".join([
    f'base=$(../../{EDITED_MIGRATIONS_BASE})',
    'echo "base=$base" >> "$GITHUB_OUTPUT"',
    'go build -o "$RUNNER_TEMP/edited-migrations" ./internal/pgmigrate/cmd/edited-migrations',
    '"$RUNNER_TEMP/edited-migrations" --base "$base"',
])
PROGRAMS = [
    ("envoy_go_build", "packages/envoy/internal/dispatch/pmdoc/gen",
     "ci-job-envoy-go-build.yaml's envoy-go-build job: Typecheck pmdoc's generator scripts "
     "(bunx tsc --noEmit -p internal/dispatch/pmdoc/gen)"),
]

# envoy's Go build, vet, format, generated-code and migration checks, the half of the old
# envoy-go-checks job a pull request runs
# (.github/ci-notes/ci-job-envoy-go-build.md#envoy-go-build-envoys-go-build-vet-format-generated-code-and-migration-checks
# says what it holds), with the tests of the
# architecture-note and spec-file rules and their commands, the note check over this
# repository's notes through the composite action, the spec-file check over its spec
# directory through the other one, and the guard that no CI file compares the spec files with
# the approved spec. Its gofmt step reads the whole module, so no closure stands for it.
PMDOC = f"{ENVOY}/internal/dispatch/pmdoc"
PMDOC_FIXTURES_STEP = "Check pmdoc fixtures are up to date"
PMDOC_TYPECHECK_STEP = "Typecheck pmdoc's generator scripts (bunx tsc --noEmit -p internal/dispatch/pmdoc/gen)"
PMDOC_DIFF_STEP = "Compare pmdoc's reading with the browser editor's"

GATE = gate("envoy_go_build", "envoy-go-build", runs=[
    step_run("envoy-go-build", "Build envoy services", "go build ./cmd/dispatch ./cmd/listener", ENVOY,
             ["./cmd/dispatch", "./cmd/listener"], mode="build"),
    # The architecture-note and spec-file rules and their commands: the closure of the five
    # packages, tests, testdata and all, built from the list `.github/ci-gates/envoy-go-build.py#LEG_ENTRIES`
    # names them in, which keeps them out of envoy-go's unit legs.
    step_run("envoy-go-build", NOTE_AND_SPEC_STEP, NOTE_AND_SPEC_TEXT, ENVOY, NOTE_AND_SPEC_PKGS),
    # LISTENERWIRE_PACKAGES' tests (listenerwire's, its clients test's type check of the daemon's
    # listener clients among them, and internal/wirecheck's), built from the list
    # `.github/ci-gates/envoy-go-build.py#LEG_ENTRIES` names them in, which keeps them out of the unit legs.
    step_run("envoy-go-build", LISTENERWIRE_STEP, LISTENERWIRE_TEXT, ENVOY, LISTENERWIRE_PKGS),
], exact=[
    # `go run` is not one of the three forms the reducer reads, so the step is pinned whole
    # and this Run stands for the command it compiles.
    pinned_step("envoy-go-build", "Check the OpenAPI document is generated from the route table", ENVOY,
                "go run ./cmd/dispatch openapi --check", [
                    (ENVOY, ["./cmd/dispatch"],
                     "go run ./cmd/dispatch openapi --check, which emits the document from the "
                     "route table and compares it with the committed one", {"mode": "build"}),
                ]),
    # The guard that no CI file runs the comparison of the spec files with the approved spec:
    # `go run` again, so pinned whole, and the Run stands for the command it builds.
    pinned_step("envoy-go-build", "Check that no CI file of this repository compares the spec files", ENVOY,
                "go run ./cmd/spec-check guard --root ../..", [
                    (ENVOY, ["./cmd/spec-check"],
                     "go run ./cmd/spec-check guard, which builds the command and runs it over the "
                     "repository root", {"mode": "build"}),
                ]),
    pinned_step("envoy-go-build", EDITED_MIGRATIONS_STEP, ENVOY, EDITED_MIGRATIONS_SCRIPT, [
        (ENVOY, ["./internal/pgmigrate/cmd/edited-migrations"],
         "go build of ./internal/pgmigrate/cmd/edited-migrations, whose binary the step then runs to "
         "compare each store's migrations with the base's", {"mode": "build"}),
    ]),
    # One linux build of the listener per architecture the loop reads from the target list.
    pinned_step("envoy-go-build", PACK_STEP, ENVOY, PACK_SCRIPT, [
        (ENVOY, ["./cmd/listener"], f"GOOS=linux GOARCH={arch} go build ./cmd/listener",
         {"mode": "build", "env": {"GOOS": "linux", "GOARCH": arch}})
        for arch in targets(GO_TARGETS, "envoy")
    ]),
    # differential.sh builds a pmdoc test binary at each revision with the same command.
    pinned_step("envoy-go-build", PMDOC_DIFF_STEP, PMDOC,
        'bash gen/differential.sh --base "$BASE" --out "$RUNNER_TEMP/pmdoc-differential" --rendering-reported', [
        (PMDOC, ["."], "differential.sh's GOWORK=off go test -c . at the base and head",
         {"env": {"GOWORK": "off"}}),
    ]),
    # The display-tree fixture check: one test of pmdoc, which compiles that package.
    pinned_step("envoy-go-build", FIXTURE_STEP, ENVOY, FIXTURE_SCRIPT, [
        (ENVOY, ["./internal/dispatch/pmdoc/"], "go test ./internal/dispatch/pmdoc/", {}),
    ]),
    # The table tests of pmdoc in a build without inlining: the same package, compiled again
    # with -gcflags=all=-l.
    pinned_step("envoy-go-build", NO_INLINE_TABLE_STEP, ENVOY, NO_INLINE_TABLE_SCRIPT, [
        (ENVOY, ["./internal/dispatch/pmdoc/"], "go test -gcflags=all=-l ./internal/dispatch/pmdoc/", {}),
    ]),
    darwin_vet("envoy-go-build", ENVOY_DARWIN_VET, ENVOY),
], reads=reads(
    (f"{ENVOY}/**", f"{at('envoy-go-build', 'Check Go formatting')}: gofmt -l . in packages/envoy reads every .go file under it, infra included"),
    ("packages/contracts/scripts/gen-go.ts", f"{at('envoy-go-build', 'Check Go contracts are generated from the shared schema')} (packages/contracts/package.json check:go)"),
    ("packages/contracts/scripts/gen-go-tools.ts", "`packages/contracts/scripts/gen-go.ts#renderDispatchTools` imports renderDispatchTools, whose output --check compares"),
    ("packages/contracts/scripts/gen-go-dispatch-frame.ts", "`packages/contracts/scripts/gen-go.ts#renderDispatchFrameSchema`, `packages/contracts/scripts/gen-go.ts#renderDispatchFrameSchemaGo` and `packages/contracts/scripts/gen-go.ts#renderDispatchFrameVerdicts` import the Dispatch frame renderers, whose outputs --check compares"),
    ("packages/contracts/scripts/dispatch-frame-corpus.ts", "`packages/contracts/scripts/gen-go-dispatch-frame.ts#dispatchFrameCorpus` imports dispatchFrameCorpus, the payloads whose verdicts --check compares with fixtures/dispatch-frame-verdicts.json"),
    (f"{FIX}/dispatch-frame-verdicts.json", "`packages/contracts/scripts/gen-go.ts#outputs` holds it, rendered by `packages/contracts/scripts/gen-go.ts#renderDispatchFrameVerdicts`: an output --check reads to compare with its render"),
    ("packages/contracts/schemas/**", "packages/contracts/scripts/gen-go.ts's envelopeFile and blockSchemaFile read schemas/, and --check reads schemas/dispatch-frame.schema.json to compare"),
    # The pinned step above compares the emitter's bytes with this file, so an edit of it alone
    # must start this job: the Run stands for what the command compiles, never for what it reads.
    ("packages/contracts/schemas/dispatch-openapi.json",
     f"{at('envoy-go-build', 'Check the OpenAPI document is generated from the route table')}: "
     "`packages/envoy/cmd/dispatch/subcommands.go#writeOpenAPIDocument` and `packages/envoy/cmd/dispatch/subcommands.go#committedOpenAPIPath`: the first reads each "
     "committed document to compare it, and the second only builds a candidate path for it"),
    ("packages/contracts/schemas/dispatch-openapi-v2.json",
     f"{at('envoy-go-build', 'Check the OpenAPI document is generated from the route table')}: "
     "`packages/envoy/cmd/dispatch/subcommands.go#writeOpenAPIDocument` reads the committed /api/v2 document to compare it, as it reads the "
     "/api/v1 one"),
    (CONTRACTS_SRC, "packages/contracts/scripts/gen-go.ts's imports of ../src/*; "
                    f"{at('envoy-go-build', PMDOC_DIFF_STEP)} and {at('envoy-go-build', PMDOC_TYPECHECK_STEP)}: "
                    "the editor's sources import @legion/contracts"),
    (f"{PMDOC}/gen/**", f"{at('envoy-go-build', PMDOC_FIXTURES_STEP)} runs gen.ts --check, "
                       f"{at('envoy-go-build', PMDOC_DIFF_STEP)} runs differential.ts through differential.sh, and "
                       f"{at('envoy-go-build', PMDOC_TYPECHECK_STEP)} reads gen/tsconfig.json and all gen/**/*.ts"),
    (f"{PMDOC}/testdata/**", f"{at('envoy-go-build', PMDOC_DIFF_STEP)} reads corpus/*.md and corpus-display/*.md, "
                            f"and {at('envoy-go-build', PMDOC_FIXTURES_STEP)} reads engine-answers.json"),
    (f"{PMDOC}/schema/blocks.json", f"{at('envoy-go-build', PMDOC_DIFF_STEP)} and "
                                   f"{at('envoy-go-build', PMDOC_FIXTURES_STEP)}: gen/engine.ts reads the block schema"),
    ("packages/proof-editor/src/**", f"{at('envoy-go-build', PMDOC_FIXTURES_STEP)}, "
                                    f"{at('envoy-go-build', PMDOC_DIFF_STEP)} and {at('envoy-go-build', PMDOC_TYPECHECK_STEP)}: "
                                    "gen/engine.ts imports the @legion/proof-editor headless entry point, "
                                    "and gen/gen.ts imports @legion/proof-editor/reading"),
    # The web app's display-tree fixture, whose content the fixture step's --check compares the
    # trees it builds with, and whose existence the other test of WEB_FIXTURE_TESTS,
    # `packages/envoy/internal/dispatch/pmdoc/web_fixtures_test.go#TestTheWebFixtureFindsItsFilesFromAnyDirectory`, stats in
    # that same step. Declared on this step and not as a //ci:reads line in
    # web_fixtures_test.go: a line in that file would put the fixture into every job that
    # compiles pmdoc's tests, envoy-go's unit step among them, which skips both tests and so
    # touches the file in no way. The fixture is this job's read alone.
    ("packages/dispatch/web/src/features/refs/__fixtures__/display-trees.json",
     f"{at('envoy-go-build', FIXTURE_STEP)}: `packages/envoy/internal/dispatch/pmdoc/web_fixtures_test.go#webFixturePath` "
     "joins it under pmdocSourceDir, and --check reads its content to compare"),
    (NOTICES, f"{at('envoy-go-build', 'Pack envoy binaries')} runs it"),
    (GO_TARGETS, f"{at('envoy-go-build', 'Pack envoy binaries')}: jq -r '.envoy[]'"),
    # Each action builds its command with GOWORK=off, so it reads packages/envoy's go.mod and
    # go.sum and the command's packages, all under the packages/envoy/** read; what is outside
    # packages/envoy is the action itself, the build script both actions run, and the files
    # it judges.
    (".github/actions/architecture-check/action.yml",
     f"{at('envoy-go-build', './.github/actions/architecture-check')} runs the action it defines"),
    (".github/actions/architecture-check/check.sh",
     f"{at('envoy-go-build', './.github/actions/architecture-check')}: "
     "`.github/actions/architecture-check/action.yml#Check the Go on PATH is the release packages/envoy/go.mod names`, `.github/actions/architecture-check/action.yml#Build the architecture-check command` and `.github/actions/architecture-check/action.yml#Check the architecture notes` run it"),
    (".dispatch/architecture/**",
     f"{at('envoy-go-build', './.github/actions/architecture-check')} judges the action's default path "
     "(`.github/actions/architecture-check/action.yml#default: .dispatch/architecture`), which `.github/actions/architecture-check/check.sh#run()` "
     "resolves against GITHUB_WORKSPACE and the command it runs reads"),
    (".github/actions/spec-check/action.yml",
     f"{at('envoy-go-build', './.github/actions/spec-check')} runs the action it defines"),
    (".github/actions/spec-check/check.sh",
     f"{at('envoy-go-build', './.github/actions/spec-check')}: "
     "`.github/actions/spec-check/action.yml#Build the spec-check command` and `.github/actions/spec-check/action.yml#Check the spec files` run it"),
    (".github/scripts/build-envoy-command.sh",
     f"{at('envoy-go-build', './.github/actions/architecture-check')} and "
     f"{at('envoy-go-build', './.github/actions/spec-check')}: "
     "`.github/actions/architecture-check/check.sh#build()` and `.github/actions/spec-check/check.sh#build()` run it"),
    (EDITED_MIGRATIONS_BASE, f"{at('envoy-go-build', EDITED_MIGRATIONS_STEP)} runs it for the base it compares with"),
    (".github/scripts/fetch-depth-if-shallow.sh",
     f"{at('envoy-go-build', EDITED_MIGRATIONS_STEP)}: "
     "edited-migrations-base.sh fetches the base through it"),
    # The step judges the action's default path, .dispatch/spec, which holds no file on main;
    # the read names .dispatch whole because a read that matches no file is refused, and the
    # envoy_go_build filter names .dispatch whole too.
    (".dispatch/**",
     f"{at('envoy-go-build', './.github/actions/spec-check')} judges the action's default path "
     "(`.github/actions/spec-check/action.yml#default: .dispatch/spec`), which `.github/actions/spec-check/check.sh#run()` "
     "resolves against GITHUB_WORKSPACE and the command it runs reads"),
    *[(glob, f"{at('envoy-go-build', 'Check that no CI file of this repository compares the spec files')}: "
             "spec-check guard reads every file under it")
      for glob in (".github/workflows/**", ".github/actions/**", ".github/scripts/**", "scripts/**")],
) + setup_go("envoy-go-build", f"{ENVOY}/go.mod") + bun_job("envoy-go-build")
  + dispatch_api_types(at("envoy-go-build", PMDOC_TYPECHECK_STEP))
  + darwin_vet_reads("envoy-go-build", ENVOY_DARWIN_VET, ENVOY)
  + install_gotestsum("envoy-go-build") + go_test_events("envoy-go-build"))
