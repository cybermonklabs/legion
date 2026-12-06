"""What each ci.yaml job reads that check-ci-filters.sh cannot find by itself, from which the
changes job computes its filters (ci_filter_coverage.py is the engine; check-ci-filters.sh's header
says what is proved). This module keeps the helpers and constants two or more gates share and
loads the hand-kept facts from beside their owners (ci_filter_sources.py says how). A name only one
gate uses - a step's name, a script, a list of tests - is written in that gate's file, which runs
in this module's namespace, so two pull requests that each add or change a different job edit
different files. No comment here counts the entries of a list that grows: a count is a line every
addition to the list edits.

Job-owned bootstrap values are projected from those same gate files by load_gate_files before
the existing eager lane, leg and skip holds use them. The projections contain no independent
expectation: their declarations and supporting job constants have one home beside the job.
The complete gates still execute last, with the shared helpers and validated bootstrap values.

  GATES     one Gate per file of .github/ci-gates, `GATE = gate(...)`: the job (or step) a filter
            gates, the go commands the job runs, and the files its other steps read. Each go
            command is pinned to the text that starts it:
            `step=` a step of the job whose run: holds `text`, or `source=` a script that holds it.
            A step whose go commands are not in the simple form is an `exact=` entry instead
            (pinned_step): its whole run: script and directory, and the Runs that stand for what
            it compiles. The check fails when a run: step of a ci.yaml job - or of a job of a
            local workflow that job calls, whose steps it reads the same way - starts a go
            command no Run or exact entry claims, when a pin's text is gone, and when a step an
            exact entry pins runs another script or directory, or under an env, shell, container
            or job that could move what it compiles, naming the step and what differs, so the
            table cannot drift from ci.yaml silently. A claimed command the check does not reduce
            (check-ci-filters.sh's header says which it does) counts as reading every Go file of
            the repository and every file under a Go module's directory; a script's pin is its
            whole line.
  RULES     a source file -> what it does when a test run compiles it: a go command it starts (a
            Run, whose closure is added) or a file it reads outside its package (a Read), from the
            //ci: lines of that file, which sit in one block right after its package clause. A
            _test.go file counts when go list lists it in a tested package under the job's tags;
            any other file when it is compiled into a test run's closure. These are found by
            reading the tests, not by the check: a new read through `..` or a new go command a
            test starts is declared by the change that makes it, in that block.
  EXCLUDED  filters the check leaves to another, each a file of .github/ci-gates holding its
            patterns: worker_image gates worker-image.yaml's image build, whose every input
            .github/scripts/check-image-trigger-paths.sh proves its filter covers. (envoy_smoke's
            image inputs are that check's too, but its job's go commands and other step reads are
            a gate here.)
  PUSH_WORKFLOWS  filter -> a workflow that runs that filter's job's work on a push to main in a
            workflow of its own, since ci.yaml runs on no push, selected by its `on.push.paths`,
            which must equal the filter: the filter decides the pull request's and merge group's
            run, the paths main's.
  TAG_RUNS  one entry per step that runs a package under a build tag and passes -run, bound in the
            gate file of that step's filter (`TAG_RUNS = [TagRun(...)]` beside its GATE, the entry
            naming that filter first; the loader refuses an entry of another filter): the job
            whose untagged run of that package that -run leans on, which check-ci-filters.sh holds
            to running in every run the tag step runs (check_tag_runs), and whose filter must
            therefore cover every file the tag step reads (the read set of the gate on its filter,
            and that filter's listed block). The note says which step runs the untagged tests, the
            judgement the check cannot derive. An entry may pair a job with itself (envoy_go's): the
            subset then holds trivially, and the entry is there so the rule covers every -run step
            and a later move of one to another job is caught.
  READ_SETS the sets a //ci:reads-set line names, each computed when the table is read.

A Read's glob is expanded over the repository's files; a why cites the step (at()) or the
source line that reads it - the line that performs the read, not the one naming its path, and
never a line of the file the why itself lives in, which moves with every line added above it:
inside its own file a why names the function or test that reads, the filter, the anchor, the
glob or the path instead, which a grep resolves. at()'s third argument, and a gate's `workflow`,
is the workflow file
that holds the job's steps, and it is the job's own called file (job_file): ci.yaml's job of
each gated id keeps the gate and calls, by its `uses:`, .github/workflows/ci-job-<id>.yaml or the
file of the job it was split from, which holds the steps. The one
gate whose steps are elsewhere names its file itself: ci.yaml's docs job calls
docs-site.yaml, whose job carries an id of its own, so that gate stays on ci.yaml, the file its
own job id is in, and cites docs-site.yaml's build job (at_docs). The Read lists of the jobs
without Go steps (the Bun packages) are as hand-kept as RULES: the check proves the filter
covers them, not that they are complete.

Until the change that moved them, GATES, RULES and EXCLUDED were literal lists in this module and
the filters a committed file, .github/ci-filters.yaml; until a later change, TAG_RUNS was a list
here too and SHARED_FILE mapped each job that calls another job's file. A branch made before keeps
them in its copy of this module when it merges main; .github/scripts/ci-reads-convert moves what
the branch added to the first three into the gate files and //ci: lines,
.github/scripts/ci-router-carry its TAG_RUNS entries into their gate files, and this module
refuses to load while it still binds one of those names.
"""

import dataclasses
import functools
import json
import os
import re
import subprocess
from pathlib import Path
from typing import NamedTuple

from ci_filter_coverage import CACHE_WORKFLOW, TEST_SUFFIX, Read, TagRun, exact, gotestsum_prefix, repo_files, run
from ci_filter_coverage import at as at_in, gate as gate_in, load_repository_yaml, workflow_callers, REPO
from ci_filter_coverage import read_router, router_file
# Rule 10 of check-workflow-files.sh requires this wrapper for each bun test step of ci.yaml's
# run and this upload action for each such job. bun_test_record.py defines both paths.
from bun_test_record import UPLOAD_ACTION, UPLOAD_ACTION_DIR, WRAPPER as BUN_TEST_WRAPPER
from ci_filter_sources import excluded, load_directives, load_gate_files
from go_build_tags import compiled, go_skips_dir, tag_sets
import go_legs

ENVOY = "packages/envoy"
DAEMON = "packages/daemon"
INFRA = "packages/envoy/infra"
FIX = "packages/contracts/fixtures"
GO_TARGETS = ".github/go-release-targets.json"
CLIENT_TARGETS = ".github/agent-secrets-client-targets.json"
INFRA_TARGETS = ".github/envoy-infra-targets.json"
NOTICES = "scripts/go-third-party-notices.sh"
NOTICES_LOOPS = ".github/scripts/go-release-notices.sh"
CI = ".github/workflows/ci.yaml"
DOCS_SITE = ".github/workflows/docs-site.yaml"
BROWSER_SITE = ".github/workflows/dispatch-browser.yaml"
BROWSER_NIGHTLY = ".github/workflows/dispatch-browser-nightly.yaml"
BUILD_TAGS = ".github/scripts/go_build_tags.py"


# A ci.yaml job's `uses:` is the one place that says which file holds its steps: the halves of a
# job that was split so a pull request runs one and the merge queue the other, envoy-refill and
# step-models-chain each call another job's file there, because ci.yaml already calls as many
# reusable workflows as .github/scripts/check-workflow-files.sh allows it
# (.github/ci-notes/ci.md#two-jobs-that-call-one-file), and each job of the file runs under its
# own caller alone (ci_filter_coverage.check_called_jobs). A job added beside them writes its file
# in its own `uses:` and nowhere else, so two pull requests that add one each edit no line here.
CALLED_JOB_FILE = re.compile(r"\.github/workflows/ci-job-[A-Za-z0-9_-]+\.yaml")


@functools.cache
def called_job_files() -> dict:
    """Each job of ci.yaml that calls a .github/workflows/ci-job-*.yaml file, mapped to that file,
    read once from the ci.yaml of the tree the check runs in, through the check's own reader of a
    job's `uses:` (workflow_callers)."""
    callers = workflow_callers(load_repository_yaml(REPO / CI) or {})
    return {job: path for path, jobs in callers.items() if CALLED_JOB_FILE.fullmatch(path) for job in jobs}


def job_file(job: str) -> str:
    """The workflow file that holds a job's steps. ci.yaml's job of that id keeps the gate - its
    `needs: changes` and its whole `if:` - and calls the ci-job-*.yaml file its `uses:` names,
    .github/workflows/ci-job-<id>.yaml or another job's, which holds the steps; so that is where a
    gate's step, an Exact entry's, a TAG_RUNS row's and a why's citation are looked for."""
    return called_job_files().get(job, f".github/workflows/ci-job-{job}.yaml")


def at(job, step, workflow=""):
    """A citation of a step, in the file that holds it: the job's own called file, unless the
    caller names another (at_docs, for the build job ci.yaml's docs job calls)."""
    return at_in(job, step, workflow or job_file(job))


def gate(filter, job, runs=(), reads=(), step="", exact=(), workflow=""):
    """A gate, whose job holds its steps in its own called file unless another file is named.
    The job is ci.yaml's, which keeps the `if:` the filter gates whichever file holds the
    steps.

    Every such gate reads: ci.yaml, where every job's `if:` is, and the file that holds the changes
    job's steps (CI_SELF), the file job_file names, where the steps it runs are, and its own file
    of .github/ci-gates, which its filter is computed from (ci_filter_sources.load_gate_files adds
    that one). CI_SELF and job_file's file are appended here rather than written out on each gate,
    so a gate's own `reads` say only what is its own. The eight gates that name a file - docs,
    dispatch_browser and dispatch_browser_pr, and the five whose jobs run in legs (daemon_go_tests,
    envoy_go, envoy_go_race, envoy_go_race_api and envoy_go_race_docs), whose called workflows
    carry job ids of their own - declare what they read themselves, CI_SELF among it."""
    if not workflow:
        reads = list(reads) + CI_SELF + job_self(job)
    return gate_in(filter, job, runs, reads, step, exact, workflow or job_file(job))


def targets(path: str, key: str) -> list:
    return json.loads(Path(path).read_text())[key]


def step_run(job, step, text, workdir, pkgs, workflow="", **options):
    """A go command a ci.yaml step starts, pinned to the step and its text, in `workflow` when the
    job's steps are not in its own called file (envoy-go-natslive's, in ci-job-envoy-go.yaml)."""
    return run(workdir, pkgs, f"{at(job, step, workflow)}: {text}", step=step, text=text, **options)


def script_run(source, text, started_by, workdir, pkgs, **options):
    return run(workdir, pkgs, f"{source} ({started_by}): {text}", source=source, text=text, **options)


def pinned_step(job, step, workdir, script, runs, workflow=""):
    """A step pinned to its whole run: script and the directory it runs in (an Exact entry). Each
    of `runs`, (workdir, packages, what the script compiles there, run options), stands for a go
    command of the script; together they must name all it compiles. `job` and `workflow` are the
    job and the file the citation names, the job's own called file unless another is given: the
    step of a gate whose ci.yaml job calls a workflow holding jobs of its own
    (dispatch-browser.yaml) is in that workflow under one of those, while the entry stays on the
    gate."""
    return exact(step, workdir, script, [run(where, pkgs, f"{at(job, step, workflow)} (its pinned script): {what}", **options)
                                         for where, pkgs, what, options in runs])


def darwin_vet_script(workdir):
    """The run of a darwin vet step in `workdir`: the tag sets BUILD_TAGS prints for the module,
    each as a whole `-tags=` flag so no line is empty, taken into a variable first so a failure
    of the script fails the step before go runs, then one vet of every package per set."""
    up = "/".join([".."] * len(Path(workdir).parts))
    return (f"flags=$(python3 {up}/{BUILD_TAGS} . darwin arm64)\n"
            "while IFS= read -r flag; do\n"
            '  echo "Vetting for darwin with $flag"\n'
            '  GOOS=darwin GOARCH=arm64 go vet "$flag" ./...\n'
            'done <<< "$flags"')


def darwin_vet(job, step, workdir):
    """A step that vets every package of a module, its tests and every tagged file included, as
    darwin/arm64 compiles them: the vet each Go module's job runs so that a file compiling on
    linux alone fails the pull request, not a Mac. The step loops over the tag sets BUILD_TAGS
    reads off the module's own build constraints, so a command substitution, a loop and GOOS and
    GOARCH in front of the go command put it outside the simple form: it is pinned whole, with
    one Run per set the script prints for the module now, each carrying the platform and that
    set, which makes the closure the one darwin compiles. check-ci-filters.sh's rule 20 then asks
    go list whether those vets between them pass over any file darwin builds under some tags.

    The gate reads BUILD_TAGS and every .go file of the module, whose constraints it scans;
    darwin_vet_reads names both for the gate's `reads`."""
    return pinned_step(job, step, workdir, darwin_vet_script(workdir), [
        (workdir, ["./..."], f"GOOS=darwin GOARCH=arm64 go vet -tags {','.join(tags) or '(none)'} ./...",
         {"tags": ",".join(tags), "mode": "vet", "env": {"GOOS": "darwin", "GOARCH": "arm64"}})
        for tags in tag_sets(Path(workdir), "darwin", "arm64")
    ])


def darwin_vet_reads(job, step, workdir):
    return reads(
        (BUILD_TAGS, f"{at(job, step)} runs it for the vet's tag sets"),
        (f"{workdir}/**/*.go", f"{at(job, step)}: {BUILD_TAGS} reads the build constraint of each"),
    )




def reads(*entries):
    return [Read(glob, why) for glob, why in entries]


def credential_check_reads():
    """The files packages/daemon/internal/textcheck/credential_argument_test.go reads: every one
    git tracks but those under docs/plans and docs/superpowers. A glob cannot leave a tree out, so
    the read is one glob per top-level entry git tracks - `<dir>/**` for a directory, the name for
    a file - with docs/ split the same way one level down, and each glob names a tracked file, as
    rule 9 holds every read to."""
    listed = subprocess.run(["git", "ls-files", "-z"], capture_output=True, check=True).stdout
    globs = set()
    for path in os.fsdecode(listed).split("\0"):
        parts = path.split("/")
        if not path:
            continue
        if parts[0] == "docs" and len(parts) > 1:
            if parts[1] in {"plans", "superpowers"}:
                continue
            globs.add(f"docs/{parts[1]}/**" if len(parts) > 2 else path)
        else:
            globs.add(f"{parts[0]}/**" if len(parts) > 1 else path)
    return sorted(globs)


def files_but_tests(directory, suffix=".go", tree=False, skip=()):
    """The files of `directory` a reader that passes over Go test files reads, one path each: the
    ones whose name ends in `suffix` ("" for every name) but each `_test.go` one, and with `tree`
    those of every directory under it too, but a directory named in `skip` and node_modules, which
    holds no file of the repository. A `<dir>/*` or `<dir>/**` read would count every test file
    of the directory as read, so rule 17 of check-ci-filters.sh would write no `!` pattern for one
    and a change to a test file alone would start the job; no glob leaves the test files out, so
    the files are listed from the repository as it is on each run, and one added later is declared
    with no edit here. The repository is repo_files(): a build output a local run leaves in the
    tree, such as the e2e harness's packages/envoy/out/dispatch-e2e-broker, is in no checkout CI
    makes, and rule 9 would refuse a read of it as matching no file. They come in the order a
    top-down walk visits them: a directory's own files, then each directory under it.
    `directory` is refused unless it is relative and in normal form (os.path.normpath), since
    repo_files() spells every path that way: `./d`, `d/` or an absolute path would match no file
    of it, and the reads would go missing with nothing failing."""
    if os.path.isabs(directory) or directory == "." or os.path.normpath(directory) != directory:
        raise ValueError(f"files_but_tests is given {directory!r}, which is not a path relative to the "
                         f"repository root in normal form, so no file of repo_files() would match it; "
                         f"write it as {os.path.normpath(directory)!r}")
    prefix, pruned = f"{directory}/", {"node_modules", *skip}
    out = []
    for path in repository_files():
        if not path.startswith(prefix):
            continue
        *dirs, name = path[len(prefix):].split("/")
        if dirs and (not tree or pruned.intersection(dirs)):
            continue
        if name.endswith(suffix) and not name.endswith(TEST_SUFFIX):
            out.append(path)
    return sorted(out, key=lambda path: [(1, part) for part in path.split("/")[:-1]] + [(0, path.rsplit("/", 1)[-1])])


@functools.cache
def repository_files():
    """repo_files(), read once: the repository does not change while this module builds its tables,
    and files_but_tests asks for it a dozen times."""
    return tuple(repo_files())


ENVOY_MODULE = "github.com/sjawhar/envoy"
GO_IMPORT = re.compile(r'^\s*(?:import\s+)?(?:[A-Za-z_.][A-Za-z0-9_]*\s+)?"(' + re.escape(ENVOY_MODULE) + r'/[^"]+)"', re.M)
GO_IMPORT_BLOCK = re.compile(r'^import\s*\((.*?)^\)', re.M | re.S)
GO_IMPORT_LINE = re.compile(r'^import\s+(?:[A-Za-z_.][A-Za-z0-9_]*\s+)?"[^"]*"', re.M)


def envoy_import_closure(*directories):
    """The directories of `directories` and of every package of this module their non-test .go
    files import, then those packages' imports in turn, sorted: each a package directory under
    packages/envoy. The imports are read from each file's import declarations as text, whatever
    build constraint the file carries, so the set holds every package a build of any tag reaches."""
    seen, todo = set(), list(directories)
    while todo:
        directory = todo.pop()
        if directory in seen:
            continue
        seen.add(directory)
        for path in files_but_tests(directory):
            text = Path(path).read_text(encoding="utf-8")
            decls = "\n".join([m.group(1) for m in GO_IMPORT_BLOCK.finditer(text)]
                              + [m.group(0) for m in GO_IMPORT_LINE.finditer(text)])
            for imported in GO_IMPORT.findall(decls):
                todo.append(f"{ENVOY}/{imported.removeprefix(ENVOY_MODULE + '/')}")
    return tuple(sorted(seen))


# ---------------------------------------------------------------- shared step reads
def root_workspaces():
    return [workspace.removesuffix("/") for workspace in targets("package.json", "workspaces")]


# The root manifest's own list: a workspace added to or deleted from package.json's workspaces
# needs no edit here.
WORKSPACES = root_workspaces()


def setup_bun(job, workflow=""):
    """.github/actions/setup-bun alone: the Bun a job runs its own file with, where no step of it
    installs the workspace's dependencies. The one job on this read without bun_job below is
    sessions-script, whose test and the script it spawns import node: builtins and bun alone."""
    return reads(
        (".github/actions/setup-bun/**", at(job, "./.github/actions/setup-bun", workflow)),
        (".bun-version", "`.github/actions/setup-bun/action.yml#bun-version-file`, `.github/actions/setup-bun/action.yml#bun-already-here` and `.github/actions/setup-bun/action.yml#bun-second-source`: "
                         "oven-sh/setup-bun installs the version bun-version-file names, and the steps bun-already-here "
                         "and bun-second-source read the version it pins to tell a Bun of that version from any other"),
        (".github/ci-tools.yaml", "`.github/actions/setup-bun/action.yml#bun-second-source`, `.github/actions/setup-bun/action.yml#ci_tools_fetch_fallback` and `.github/actions/setup-bun/action.yml#ci_tools_verify`: "
                                  "the bun-second-source step chooses the bun row of this runner's build variant, "
                                  "ci_tools_fetch_fallback fetches that row's second source where no Bun of the pinned "
                                  "version is installed, and ci_tools_verify holds the bun on PATH to that row's digest"),
        (".github/scripts/ci-tools.sh", "`.github/actions/setup-bun/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` "
                                        "source it: ci_tools_source_name reads the word for the source that served the bytes, "
                                        "ci_tools_fetch_fallback installs the npm copy and ci_tools_verify checks the installed binary"),
    )


def bun_job(job, workflow="", *, install_step="bun install --frozen-lockfile"):
    """setup_bun and a frozen `bun install`. No .npmrc anywhere, and one Bun configuration file,
    packages/dispatch/bunfig.toml, which holds `[test]` alone and so changes no install: an
    install runs at the repository root, and Bun reads bunfig.toml from the working directory.
    Pass the step's name if its run text is not the bare install command."""
    install = at(job, install_step, workflow)
    return setup_bun(job, workflow) + reads(
        ("package.json", f"{install} reads the root manifest, `package.json#workspaces` and `package.json#patchedDependencies`"),
        ("bun.lock", f"{install} reads the lockfile to install the versions it records"),
        ("patches/**", f"{install} applies the patches `package.json#patchedDependencies` names"),
        ("packages/proof-editor/proof-sdk-*.tgz",
         f"{install} installs proof-sdk-upstream from it, the file: dependency of packages/proof-editor/package.json"),
        *[(f"{w}/package.json", f"{install}: `package.json#workspaces` lists {w}; a frozen install reads every workspace manifest")
          for w in WORKSPACES],
    )


# The module that defines the record and checks whether a run's record is whole.
BUN_TEST_RECORD = ".github/scripts/bun_test_record.py"


def bun_test_step(job, step, workflow=""):
    return reads(
        (BUN_TEST_WRAPPER, f"{at(job, step, workflow)} runs its bun test under it, which writes the report"),
        (BUN_TEST_RECORD, f"{BUN_TEST_WRAPPER} imports the record's names and its rule from it"),
    )


def bun_test_run(job, step, workflow=""):
    """bun_test_step for one of the job's bun test steps (the rest run the same two files), and
    the job's upload of what they write."""
    return bun_test_step(job, step, workflow) + reads(
        (f"{UPLOAD_ACTION_DIR}/**", at(job, UPLOAD_ACTION, workflow)),
    )


def biome(where):
    return reads(
        ("biome.json", f"{where}: Biome reads the root config"),
        (".gitignore", f"{where}: `biome.json#useIgnoreFile`, in its vcs block, reads the root .gitignore"),
    )


def install_jj(job, workflow=""):
    return reads(
        (".github/actions/install-jj/**", at(job, "./.github/actions/install-jj", workflow)),
        (f"{DAEMON}/docker/worker.Dockerfile", "`.github/actions/install-jj/action.yml#jj_tool` reads ARG JJ_TOOL, the tool spec mise installs"),
        (".github/ci-tools.yaml", "`.github/actions/install-jj/action.yml#ci_tools_fetch` and `.github/actions/install-jj/action.yml#ci_tools_verify`: ci_tools_fetch "
                                  "installs the archive of the mise row, or of mise-aarch64 on an arm64 runner, and "
                                  "ci_tools_verify holds the jj binary to the digest of the jj row or of jj-aarch64, "
                                  "whichever source served it"),
        (".github/scripts/ci-tools.sh", "`.github/actions/install-jj/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` "
                                        "source it: ci_tools_fetch installs mise, ci_tools_fetch_fallback reads the jj row's "
                                        "second source and ci_tools_verify checks the binary"),
    )


def install_omp(job, workflow=""):
    return reads(
        (".github/actions/install-omp/**", at(job, "./.github/actions/install-omp", workflow)),
        (".omp-pin", "`.github/actions/install-omp/action.yml#pin=$(<.omp-pin)`"),
        (f"{DAEMON}/docker/worker.Dockerfile", "`.github/actions/install-omp/action.yml#s/^ARG OMP_SHA256=//p` reads ARG OMP_SHA256, the "
                                               "sha256 the release archive is held to"),
    )


def setup_go(job, gomod, workflow=""):
    return reads((gomod, f"{at(job, 'actions/setup-go', workflow)} go-version-file"))


def install_gotestsum(job, workflow=""):
    return reads(
        (".github/actions/install-gotestsum/**", at(job, "Install gotestsum", workflow)),
        (".github/ci-tools.yaml", "`.github/actions/install-gotestsum/action.yml#ci_tools_fetch` fetches the tarball "
                                  "of the gotestsum row, or gotestsum-aarch64 on an arm64 runner"),
        (".github/scripts/ci-tools.sh", "`.github/actions/install-gotestsum/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` "
                                        "sources it, and ci_tools_fetch reads that row's two sources"),
    )


def install_model_tools(job, workflow=""):
    return reads(
        (".github/actions/install-model-tools/**", at(job, "Install pinned Quint for model replay", workflow)),
        (".github/ci-tools.yaml", "`.github/actions/install-model-tools/install.sh#ci_tools_field` reads the Quint and evaluator pins"),
        (".github/scripts/ci-tools.sh", "`.github/actions/install-model-tools/install.sh#source` loads ci_tools_fetch to fetch and verify the assets"),
    )


def go_test_events(job, workflow=""):
    return reads((".github/actions/go-test-events-upload/**", at(job, "Upload the go test events", workflow)))


# Every job reads ci.yaml, where its `if:` is, and the file that holds the changes job's steps,
# which compute every output an `if:` reads: the one ci.yaml's changes job calls, taken from the
# router's reading (read_router) so the two cannot drift apart, or ci.yaml while it holds them. A
# change to either reaches every job. The docs and dispatch_browser gates add this by hand, since
# they name the file their steps are in. Each gate reads its own file of .github/ci-gates too,
# which the loader adds (ci_filter_sources.py): the job's filter is computed from it, as it was
# read from the filters file this replaced.
ROUTER_FILE = router_file(read_router()[0])
CI_SELF = reads(
    (CI, "a job reads its own definition"),
) + ([] if ROUTER_FILE == CI else reads(
    (ROUTER_FILE, "ci.yaml's changes job runs its steps from it, which compute every job's selection"),
))


def job_self(job):
    """The file holding a job's steps (job_file), which ci.yaml's job of that id calls: the job
    reads the definition of the steps it runs, as it reads ci.yaml for the `if:` that selects it,
    so each moved job's gate declares this beside CI_SELF and its filter names the file. That is
    what makes a change to one ci-job-<id>.yaml select the jobs whose steps it holds and no
    other."""
    return reads((job_file(job), "the job reads the definition of the steps it runs"))


globals().update(load_gate_files(globals(), symbols=("DOCS_JOB",),
                                 paths=(".github/ci-gates/docs.py",)))


def at_docs(step):
    return at(DOCS_JOB, step, DOCS_SITE)


BROWSER_BINARIES, BROWSER_SHARD = "binaries", "shard"
BROWSER_ALONE, BROWSER_MP, BROWSER_MERGE = "alone", "multiprocess", "merge"
BROWSER_EMBEDDER = "embedder"
globals().update(load_gate_files(globals(), symbols=("BROWSER_VISUAL",),
                                 paths=(".github/ci-gates/dispatch-browser.py",)))
BROWSER_DASHBOARD = "dashboard"
BROWSER_SITE_SELF = reads((BROWSER_SITE, "the browser suite reads the definition of the steps it runs"))


def at_browser(step, job=BROWSER_SHARD):
    return at(job, step, BROWSER_SITE)


CONTRACTS_SRC = "packages/contracts/src/**"
ENVOY_CLIENT_SRC = "packages/envoy-client/src/**"
BROKER_CLIENT_SRC = "packages/cipher-client/**"
# The shared test fixtures every other Bun package's tests import.
TEST_FIXTURES_SRC = "packages/test-fixtures/src/**"



def dispatch_api_types(step):
    """What a typecheck that compiles packages/contracts/src/dispatch-api.generated.ts reads in its
    place: git ignores that module, and the job's own `bun install` renders it (the root
    package.json's postinstall runs packages/contracts/scripts/gen-api.ts over the OpenAPI
    document), so a change to either file changes what `step` compiles, and no change carries the
    module itself. ci_ts_listing.py's RENDERED lists the same two files in the module's place, so
    check-ts-filters.sh holds the gate's filter to them. The same run of gen-api.ts renders the
    /api/v2 document into dispatch-api-v2.generated.ts, and the postinstall removes both modules
    when that render fails, so that document is read too."""
    return reads(
        ("packages/contracts/schemas/dispatch-openapi.json",
         f"{step} compiles packages/contracts/src/dispatch-api.generated.ts, which the job's bun install renders "
         "from this document (package.json postinstall)"),
        ("packages/contracts/schemas/dispatch-openapi-v2.json",
         "the job's bun install renders packages/contracts/src/dispatch-api-v2.generated.ts from this document too "
         "(package.json postinstall), and on one it cannot render removes "
         f"packages/contracts/src/dispatch-api.generated.ts, which {step} compiles"),
        ("packages/contracts/scripts/gen-api.ts",
         f"the job's bun install runs it (package.json postinstall) to render the module {step} compiles"),
    )


def envoy_client_dep(why):
    """The reads of a gate whose job compiles @legion/envoy-client: that package's sources, and
    packages/cipher-client's with them. envoy-client's src/broker-credential.ts imports
    @legion/cipher-client/environment (brokerTokenClient), /signins (chooseSignIn) and
    /token-client (isFinalRefusal), and that package's exports map every
    entry to ./src/<module>.ts, so all seven of its sources land in the same program - measured
    with `bunx tsc --listFilesOnly`, which counts seven of them in each of claude-envoy,
    envoy-client, pi-envoy, pi-legion, pi-shared and scripts/dispatch, and in the closures of
    envoy-client's bin/dispatch.ts, src/delivery.ts and src/transport.ts. Rule 14 holds the
    workspace *manifests*, which is another thing: a job can compile a workspace whose sources
    its filter never selects, and then the change that breaks that job starts nothing. This is
    one place rather than one entry per gate, so the next workspace envoy-client depends on
    reaches every one of those filters at once."""
    return reads(
        (ENVOY_CLIENT_SRC, why),
        (BROKER_CLIENT_SRC, f"{why}; and @legion/cipher-client comes with it, through "
                            "packages/envoy-client/src/broker-credential.ts, which imports brokerTokenClient from "
                            "@legion/cipher-client/environment"),
    )


# What packages/claude-envoy/scripts/verify-build.sh and the scripts/build.ts it runs read, which
# is every file the published plugin is built from: the claude-envoy gate, and the tooling-checks
# gate, for two of that job's steps - verify-build, which runs the same command release.yaml's
# claude_envoy_build does, and the build-input-list step
# (packages/claude-envoy/tests/build-inputs.test.ts, which runs the build's two halves itself).
# Those two steps are the whole of what the tooling-checks job does in this package, so a file
# only the claude-envoy job's lint, typecheck or other tests read is in
# `.github/ci-gates/claude-envoy.py#CLAUDE_ENVOY_JOB`,
# not here.
VERIFY_BUILD_STEP = "Build, check and pack the Claude Code plugin as the release does"
BUILD_INPUTS_STEP = "Check the Claude Code plugin's build input list covers what the build reads"
globals().update(load_gate_files(globals(), symbols=("TOOLING_JOB",),
                                 paths=(".github/ci-gates/tooling-checks.py",)))
CLAUDE_ENVOY_BUILD = reads(
        ("packages/claude-envoy/**", f"{at('claude-envoy', 'Lint Claude Envoy plugin')}, typecheck, verify-build, test and pack in "
                                     f"packages/claude-envoy; {at(TOOLING_JOB, VERIFY_BUILD_STEP)} and {at(TOOLING_JOB, BUILD_INPUTS_STEP)} "
                                     "run scripts/verify-build.sh and tests/build-inputs.test.ts of it"),
        (CONTRACTS_SRC, "packages/claude-envoy/tsconfig.json paths @legion/contracts; bundles import it"),
        ("packages/envoy-client/bin/dispatch.ts", "`packages/claude-envoy/scripts/build.ts#bundleFromPackageRoot` and `packages/claude-envoy/scripts/build.ts#BUNDLE_ENTRYPOINTS` "
                                                  "bundles BUNDLE_ENTRYPOINTS' dispatch, which verify-build runs and "
                                                  "`packages/claude-envoy/tests/dist-fresh.test.ts#bin/dispatch is executable and runs a fresh dist/dispatch.js without node_modules` "
                                                  "holds to this path"),
        ("packages/pi-shared/src/**", "`packages/claude-envoy/src/envoy-channel-server.ts#@legion/pi-shared/handoff-record`, "
                                      "`packages/claude-envoy/src/legion-claim.ts#@legion/pi-shared/daemon-client` and `packages/claude-envoy/src/legion-claim.ts#@legion/pi-shared/legion-claim-core` "
                                      "and `packages/claude-envoy/src/legion-tool.ts#@legion/pi-shared/legion-phase-ops` import @legion/pi-shared/*"),
        ("scripts/third-party-notices.ts", "`packages/claude-envoy/scripts/build.ts#thirdPartyNotices` imports it"),
        ("scripts/pi-plugin-prepack.sh", "`packages/claude-envoy/scripts/build.ts#buildLegionPlugin` runs it with --stage-skills @sjawhar/pi-legion"),
        ("packages/pi-legion/agents/**", "`packages/claude-envoy/scripts/build.ts#buildLegionPlugin` reads each agent of it"),
        ("skills/**", "`packages/claude-envoy/scripts/build.ts#buildLegionPlugin` stages pi-legion's partition of it; packages/claude-envoy/skills/* symlinks into ../../../skills"),
        (".bun-version", "`packages/claude-envoy/scripts/build.ts#pinnedBunVersion` reads the Bun pin"),
        (f"{FIX}/daemon-api/**", "`packages/claude-envoy/scripts/build.ts#pluginManifest` writes this tree's contract into the "
                                 "manifest it builds and its bundles inline, `packages/contracts/src/daemon-contract.ts#daemonContract` of the "
                                 "committed manifest, which names none, for which `packages/contracts/src/daemon-contract.ts#lastReleased` "
                                 "reads released-contracts.json and `packages/contracts/src/daemon-contract.ts#entryFixtures` lists "
                                 "contracts/*.json; the glob is the directory's, since contracts/ holds no file until the "
                                 "first entry lands, and a glob of no file is refused"),
        (".github/scripts/release-push.sh", "packages/claude-envoy/scripts/verify-build.sh runs its check-built; the claude-envoy job runs its extract-built"),
        (".github/workflows/release.yaml", "`packages/claude-envoy/tests/build-inputs.test.ts#.github/workflows/release.yaml's $CLAUDE_ENVOY_VERSION_ARGS carries the build inputs` "
                                           "holds its $CLAUDE_ENVOY_VERSION_ARGS equal to scripts/build-inputs.txt"),
) + envoy_client_dep("`packages/claude-envoy/src/envoy-channel-server.ts#@legion/envoy-client/transport` and `packages/claude-envoy/hooks/session-hook.ts#@legion/envoy-client/dispatch-http` import @legion/envoy-client/*")



# ---------------------------------------------------------------- shared read sets
LEGION_BUILD = "./cmd/legion"
PACK_READS = [  # bun pm pack of pi-envoy / pi-legion runs their prepack (scripts/pi-plugin-prepack.sh)
    "packages/pi-envoy/**", "packages/pi-legion/**", "packages/pi-shared/**", "packages/envoy-client/**",
    "packages/contracts/**", "scripts/pi-plugin-prepack.sh", "scripts/third-party-notices.ts", "skills/**",
    "package.json", "bun.lock", "patches/**",
]
# broker-refgen's tests parse the broker's packages through
# `packages/envoy/cmd/cipher-refgen/source.go#parseDir`, which reads the non-test .go files of one directory and
# none under it. `packages/envoy/cmd/cipher-refgen/pages.go#readAPI` parses the API package
# (`packages/envoy/cmd/cipher-refgen/routes.go#newGraph`), the approval page's through the pageAnswerers call
# its routes make (`packages/envoy/cmd/cipher-refgen/routes.go#resolve`), and each package a route's refusal
# takes a sentinel error's message from (`packages/envoy/cmd/cipher-refgen/routes.go#sentinel`);
# `packages/envoy/cmd/cipher-refgen/pages.go#apiPage` parses the packages declaring the struct types of the
# bodies it documents (`packages/envoy/cmd/cipher-refgen/bodies.go#structOf`). refgen finds a
# sentinel's or a body's package from the import of the file naming it
# (`packages/envoy/cmd/cipher-refgen/source.go#importDir`), an import of this module, so every package it can
# parse beside those two is in their import closure within the module: REFGEN_API is that
# closure, read from the imports of the non-test files at each run (envoy_import_closure), so a
# route that names one more package's error or type is declared with no edit here. The
# `//ci:reads-set refgen_api` lines of cmd/cipher-refgen's tests name it (READ_SETS).
REFGEN_API = envoy_import_closure(f"{ENVOY}/internal/cipher/api", f"{ENVOY}/internal/cipher/approval")


globals().update(load_gate_files(globals(), symbols=("NOTICES_STEP",),
                                 paths=(".github/ci-gates/lint.go_notices.py",)))


def go_notices_runs():
    """Every go command .github/scripts/go-release-notices.sh starts, one per release target of
    each list it reads. The lines are the script's, not the step's: lint's notices step runs the
    script, and ci-caches.yaml's notices job runs the same one to fill the cache lint restores. The
    legion build is started through release-build-legion.sh's link mode, so its line is that
    script's, with the environment its for_target gives the target."""
    started_by = at("lint", NOTICES_STEP)
    out = []
    for target in targets(GO_TARGETS, "legion"):
        goos, goarch = target.split("/")
        env = {"CGO_ENABLED": "0", "GOOS": goos, "GOARCH": goarch}
        out.append(script_run(RELEASE_BUILD_LEGION, 'for_target "$1" go -C packages/daemon build -buildvcs=false -ldflags "$2" -o "$3" ./cmd/legion',
                              started_by, DAEMON, ["./cmd/legion"], mode="build", env=env))
        out.append(script_run(NOTICES_LOOPS, '../../scripts/go-third-party-notices.sh "$notices/legion-${target%/*}-${target#*/}" ./cmd/legion',
                              started_by, DAEMON, ["./cmd/legion"], mode="build", env=env))
    for arch in targets(GO_TARGETS, "envoy"):
        out.append(script_run(NOTICES_LOOPS, '../../scripts/go-third-party-notices.sh "$notices/legion-envoy-$arch" ./cmd/listener',
                              started_by, ENVOY, ["./cmd/listener"], mode="build", env={"GOOS": "linux", "GOARCH": arch}))
        out.append(script_run(NOTICES_LOOPS, '../../scripts/go-third-party-notices.sh "$notices/agent-secrets-$arch" ./cmd/cipher ./cmd/cipher-helper',
                              started_by, ENVOY, ["./cmd/cipher", "./cmd/cipher-helper"], mode="build",
                              env={"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch}))
    for target in targets(CLIENT_TARGETS, "agent-secrets-client"):
        goos, goarch = target.split("/")
        out.append(script_run(NOTICES_LOOPS, f"go -C {ENVOY} build -buildvcs=false -o /dev/null ./cmd/cipher",
                              started_by, ENVOY, ["./cmd/cipher"], mode="build",
                              env={"CGO_ENABLED": "0", "GOOS": goos, "GOARCH": goarch}))
    for target in targets(INFRA_TARGETS, "envoy-infra"):
        goos, goarch = target.split("/")
        out.append(script_run(NOTICES_LOOPS, f"go -C {INFRA} build -buildvcs=false -o /dev/null ./cmd/...",
                              started_by, INFRA, ["./cmd/..."], mode="build",
                              env={"CGO_ENABLED": "0", "GOOS": goos, "GOARCH": goarch}))
    return out


globals().update(load_gate_files(globals(), symbols=("RELEASE_PATHS_STEP", "RELEASE_PATHS_CHECK", "RELEASE_BUILD_LEGION"),
                                 paths=(".github/ci-gates/lint.go_notices.py",)))


def legion_release_paths_runs():
    """The go list lint's release-path check runs for each legion target: the line is
    release-build-legion.sh's list mode, which the check runs with -deps over ./cmd/legion, with
    the environment that script's build gives the target."""
    started_by = at("lint", RELEASE_PATHS_STEP)
    out = []
    for target in targets(GO_TARGETS, "legion"):
        goos, goarch = target.split("/")
        out.append(script_run(RELEASE_BUILD_LEGION, 'for_target "$target" go -C packages/daemon list "$@" ./cmd/legion',
                              started_by, DAEMON, ["./cmd/legion"], mode="build",
                              env={"CGO_ENABLED": "0", "GOOS": goos, "GOARCH": goarch}))
    return out




# The steps that run only what their build tag adds. A tag adds files to a package and
# subtracts none, so `go test -tags T ./pkg` would run the untagged tests another job already
# ran: each step takes its -run from .github/scripts/go-tagged-tests.sh, which reads the names
# off the source at run time. The assignment is a line of its own, so that under bash -e an empty
# or refused list fails the step instead of running -run "", which matches every test. That
# substitution and quote are outside the simple form, so each step is pinned whole here. A -run
# moves no closure: the whole package compiles under the tag, whichever tests the run selects, so
# each entry's Run is the plain tagged go test the step ran before.
TAGGED_TESTS = ".github/scripts/go-tagged-tests.sh"
globals().update(load_gate_files(globals(), symbols=("TWO_BUILDS_JOB", "TWO_BUILDS_STEP", "TWO_BUILDS_SCRIPT",
                                                   "TWO_BUILDS_SAME_JOB", "TWO_BUILDS_SAME_STEP"),
                                 paths=(".github/ci-gates/dispatch-two-builds.py",)))
globals().update(load_gate_files(globals(), symbols=("CLEANUP_DETECTOR",),
                                 paths=(".github/ci-gates/envoy-go-race-docs.py",)))
CLEANUP_DETECTOR_PACKAGES = ("internal/dispatch/docs",)
# ---------------------------------------------------------------- a job whose steps run in legs
# Each job's LEG_ENTRIES declares the packages each leg runs and, for a package too long for one
# leg, the group of its tests each leg runs. .github/go-legs.yaml holds shared module policy;
# .github/scripts/go_legs.py joins them and prints the leg, checked against Go's own listings.
# why: .github/ci-notes/ci-job-daemon-go.md#why-the-daemons-tests-run-in-legs
GO_LEGS = go_legs.LEGS
GO_LEGS_SCRIPT = ".github/scripts/go_legs.py"
GO_LEGS_GROUPS = go_legs.GROUPS


def legs_script(module, job, command):
    """The whole run: of a legs job's go test step: its leg's packages, piped from go_legs.py into
    `command` (a go test, or a script that runs one). go_legs.py takes the leg's number and how
    many legs the matrix runs, and refuses a file whose legs are not those or a leg with no
    package. It also takes the command's own build flags (-race, -tags), under which it lists the
    tests of a package a leg runs a group of, so the listing is the build the run then reuses and
    names the tests the run can choose from. `set -o pipefail` is what fails the step when
    go_legs.py refuses the file or go list fails, and `xargs -r` runs nothing on the empty output a
    refusal leaves, where a plain xargs would run the command once with no package (for the skip
    counter, a run of its whole default table) before the pipeline's status failed the step."""
    words = command.split()
    # `--race` is how packages/envoy/scripts/database-skips.sh takes the same flag, and a leg
    # piped into that counter builds under the detector as surely as one piped into go test.
    build = "".join(" -race" if word in ("-race", "--race") else f" {word}"
                    for word in words if word in ("-race", "--race") or word.startswith("-tags="))
    build += "".join(f" -tags={words[i + 1]}" for i, word in enumerate(words[:-1]) if word == "-tags")
    up = "/".join([".."] * len(Path(module).parts))
    return ("set -o pipefail\n"
            f"python3 {up}/{GO_LEGS_SCRIPT} {module} {job} ${{{{ matrix.leg }}}} ${{{{ strategy.job-total }}}}{build} "
            f"| xargs -r {command}")


# Every lane whose tests start a Dispatch process checks its Postgres service's max_connections in
# its CEILING_STEP, which runs .github/scripts/pg-connection-ceiling.sh. The check reads the step's
# run: line, not what the script runs, so each such gate declares the script, and the go run on the
# script's line CEILING_GO_RUN, whose closure is internal/dispatch/store/cmd/connections,
# internal/dispatch/testlimits and the store.
CEILING = ".github/scripts/pg-connection-ceiling.sh"
CEILING_STEP = "Check the service allows this lane's Dispatch processes"
CEILING_GO_RUN = 'server=$(cd -- "$repo_root/packages/envoy" && go run ./internal/dispatch/store/cmd/connections)'


def ceiling_run(job, workflow=""):
    return script_run(CEILING, CEILING_GO_RUN, f"run by {at(job, CEILING_STEP, workflow)}", ENVOY,
                      ["./internal/dispatch/store/cmd/connections"], mode="build")


def ceiling_reads(job, workflow=""):
    return reads((CEILING, f"{at(job, CEILING_STEP, workflow)} runs it"))


# Every job with a Postgres service starts it on the command line
# .github/scripts/postgres-service-settings.sh prints and reads the settings back with that script
# in its SERVICE_SETTINGS_STEP, before its tests (.github/scripts/check-workflow-files.sh refuses a
# service or a job that does not). The check reads the step's run: line, not what the script runs,
# so each such gate declares the script, and FETCH_DEPTH_IF_SHALLOW, through which the script
# fetches a workflow revision the checkout lacks.
SERVICE_SETTINGS = ".github/scripts/postgres-service-settings.sh"
SERVICE_SETTINGS_STEP = "Read the service's settings back"
FETCH_DEPTH_IF_SHALLOW = ".github/scripts/fetch-depth-if-shallow.sh"


def service_settings_reads(job, workflow="", step=SERVICE_SETTINGS_STEP):
    """postgres-service-settings.sh itself, which `job`'s read-back step runs, and the script it
    fetches a workflow revision through."""
    where = at(job, step, workflow)
    return reads((SERVICE_SETTINGS, f"{where} runs it"),
                 (FETCH_DEPTH_IF_SHALLOW, f"postgres-service-settings.sh, which {where} runs, fetches a "
                                          "workflow revision through it"))


# The forced-order steps run packages/envoy/scripts/forced-order.sh, whose go test builds each
# package's TestForcedOrder tests under -tags odatrace and -race against a copy of nats-server
# that the script hooks with internal/testnats/testdata/hooked/v<version>, and replaces through a
# copy of the workspace file or of the module's go.mod: a replacement outside the repository, of a
# third-party module, so the first-party closure is the plain one under those tags. The check reads the step's run: line,
# not what the script runs, so each such gate declares the script and the hooks it applies, and
# the go test on the script's line FORCED_ORDER_GO_TEST, pinned as a Run per step.
FORCED_ORDER = f"{ENVOY}/scripts/forced-order.sh"
FORCED_ORDER_HOOKS = f"{ENVOY}/internal/testnats/testdata/hooked/**"
FORCED_ORDER_GO_TEST = (
    '"${go_cmd[@]}" test -json "${flags[@]}" -count=1 -v -timeout "${GO_TEST_TIMEOUT:-10m}" '
    "-run '^TestForcedOrder' \"$@\"")


def forced_order_step(server, of=""):
    """The step that runs the forced-order tests on nats-server `server`, or, for "", on the
    version the workspace links: envoy-go-race's, or daemon-go's with `of` "of the daemon "."""
    return f"Forced-order tests {of}on the hooked nats-server " + (f"v{server}" if server else "the module links")


def forced_order_run(job, step, workdir, pkgs, workflow=""):
    """The go test forced-order.sh starts in `job`'s `step`, over `pkgs` of the module at `workdir`,
    in `workflow` when the job's steps are not in its own called file (daemon-go-legs', in
    ci-job-daemon-go.yaml)."""
    return script_run(FORCED_ORDER, FORCED_ORDER_GO_TEST, f"run by {at(job, step, workflow)}", workdir, pkgs,
                      tags="odatrace", race=True)


def forced_order_reads(job, step, workflow=""):
    return reads((FORCED_ORDER, f"{at(job, step, workflow)} runs it"),
                 (FORCED_ORDER_HOOKS, f"{FORCED_ORDER}, run by {at(job, step, workflow)}, patches nats-server with them"))


def forced_order_steps(job, pkgs_by_server, workdir, of="", workflow=""):
    """The runs and the reads of `job`'s forced-order steps, one per nats-server key of
    `pkgs_by_server` (forced_order_step, with `of`), each over that key's packages of the module
    at `workdir`, in `workflow` when the job's steps are not in its own called file."""
    steps = {forced_order_step(server, of): pkgs for server, pkgs in pkgs_by_server.items()}
    return ([forced_order_run(job, step, workdir, pkgs, workflow) for step, pkgs in steps.items()],
            [read for step in steps for read in forced_order_reads(job, step, workflow)])


def two_builds_go_step():
    """The two-build job's Go step, pinned whole, since its -run is outside the simple form. Both
    of that job's gates carry it: dispatch_two_builds_go, the step's own gate, and
    dispatch_two_builds, since the job must be selected for the step to run in it."""
    return pinned_step(TWO_BUILDS_JOB, TWO_BUILDS_STEP, ENVOY, TWO_BUILDS_SCRIPT, [
        (ENVOY, ["./cmd/dispatch"], "go test -tags twobuild ./cmd/dispatch", {"tags": "twobuild"}),
    ])


def two_builds_same_step():
    return pinned_step(TWO_BUILDS_SAME_JOB, TWO_BUILDS_SAME_STEP, ENVOY, TWO_BUILDS_SCRIPT, [
        (ENVOY, ["./cmd/dispatch"], "go test -tags twobuild ./cmd/dispatch", {"tags": "twobuild"}),
    ], workflow=job_file(TWO_BUILDS_JOB))


def two_builds_go_reads():
    """What the two-build job's Go step reads beyond its closure and the //ci:reads lines of the
    twobuild files: the script its -run comes from, the script that wrote the previous build it
    runs against, the checks of the Postgres it runs on, and the Go and the Bun install its CLI
    test runs this tree's dispatch command with."""
    event_reads = (
        install_gotestsum(TWO_BUILDS_JOB) + go_test_events(TWO_BUILDS_JOB)
        + install_gotestsum(TWO_BUILDS_SAME_JOB, job_file(TWO_BUILDS_JOB))
        + go_test_events(TWO_BUILDS_SAME_JOB, job_file(TWO_BUILDS_JOB))
    )
    return reads(
        (TAGGED_TESTS, f"{at(TWO_BUILDS_JOB, TWO_BUILDS_STEP)} takes its -run from it"),
        (f"{ENVOY}/scripts/build-dispatch-build.sh",
         f"{at(TWO_BUILDS_JOB, 'Build the previous build')} writes the previous build "
         f"{at(TWO_BUILDS_JOB, TWO_BUILDS_STEP)} runs against (DISPATCH_PREVIOUS_BUILD), whose parts "
         "cmd/dispatch/twobuild_harness_test.go checks, and "
         f"{at(TWO_BUILDS_SAME_JOB, 'Build this tree as the previous build', job_file(TWO_BUILDS_JOB))} "
         "writes the one its own Go step runs against"),
    ) + ceiling_reads(TWO_BUILDS_JOB) + service_settings_reads(TWO_BUILDS_JOB) + setup_go(TWO_BUILDS_JOB, f"{ENVOY}/go.mod") + bun_job(TWO_BUILDS_JOB) + event_reads


# ---------------------------------------------------------------- reading a Go file as text
# The lanes below read Go source as text rather than with a toolchain's listing of each step's
# build: the holds of PLUGIN_PACK_TESTS, SESSION_CLIENT_LEFT_TESTS, SUPERVISE_TABLE_TESTS,
# WEB_FIXTURE_TESTS and UNIT_ALONE_TESTS read the tests a package declares (declared_tests), and
# the envoy lane finds the tests only a plain run covers (race_impossible_tests_of). Each looks for
# an identifier the compiler reads, so each blanks what it does not read first. Which files the
# five holds read is no reading of theirs: `go list -find` says which test files a runner's build
# compiles (declared_tests, through go_build_tags.compiled), so Go's own constraint grammar,
# `// +build` lines, file-name suffixes and cgo decide it.
def go_code_only(text: str) -> str:
    """`text` with every comment, string and rune literal blanked out and its newlines kept, so a
    name found in what is left is an identifier the compiler reads, at its own offset."""
    out, i, n = [], 0, len(text)
    while i < n:
        if text.startswith("//", i):
            end = text.find("\n", i)
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            end = -1 if end < 0 else end + 2
        elif text[i] in "\"'`":
            quote, end = text[i], i + 1
            while end < n and text[end] != quote:
                end += 2 if quote != "`" and text[end] == "\\" else 1
            end = min(end + 1, n)
        else:
            out.append(text[i])
            i += 1
            continue
        end = n if end < 0 else end
        out.append("".join(c if c == "\n" else " " for c in text[i:end]))
        i = end
    return "".join(out)


# A test of a Go file: `go help test`'s Test, Fuzz and Example functions, whose name goes on with
# no lower-case letter. TestMain is the package's entry point, not a test. The signature is no
# part of this: a Fuzz takes a *testing.F, an Example takes nothing, a test may take its
# *testing.T under an aliased import of the package, and gofmt keeps a signature its author wrote
# over more than one line - so a test is its name and the `(` that opens its parameters, in
# column 0, which a method (`func (s *suite) TestX(`) and a `func TestX` gofmt indents inside
# another function are not. Both lanes below read this one pattern, so a shape one of them learns
# the other has too.
GO_TEST_FUNC = re.compile(r"^func ((?:Test|Fuzz|Example)(?:[^\Wa-z]\w*)?)\(", re.M)
# A file's `//go:build` line, read as text: the envoy lane's derivation of what only a plain run
# covers (race_impossible_tests_of) reads whether it names race, and refuses a form it does not
# read. It is no answer to which files a build compiles - declared_tests asks go list that - so it
# reads neither `// +build` lines nor the file's name, and would read such a line inside a raw
# string too.
GO_BUILD_LINE = re.compile(r"^//go:build +(.+?) *$", re.M)
# The build a CI runner's go test compiles with no -tags and no -race: GOOS linux, cgo on (a native
# build on a GitHub runner, which has a C compiler) and the runner's GOARCH, which a caller names.
RUNNER_GOOS = "linux"
AMD64 = "amd64"  # ubuntu-24.04's GOARCH
ARM64 = "arm64"  # ubuntu-24.04-arm's GOARCH


def declared_tests(module, directories, names, arches, always=()) -> dict:
    """The tests each _test.go file of `directories` (each a package directory of `module`)
    declares that a runner of each GOARCH of `arches` compiles: per file, as a posix path, the
    GO_TEST_FUNC names of its code (go_code_only), TestMain apart. Which files a runner compiles is
    `go list -e -find` under GOOS linux, that GOARCH, CGO_ENABLED=1, no -tags and GOPROXY=off
    (go_build_tags.compiled), one listing per GOARCH over every directory, so a `//go:build linux`
    file and an `x_linux_test.go` count, and a `//go:build natslive` file, a `// +build darwin`
    file and an `x_darwin_test.go` do not; a file compiled on one GOARCH of `arches` and not on
    another is read as compiled on none. A file is read only when its text writes one of `names`,
    or `always` names it, since go_code_only walks a file character by character; a file the
    runners do not compile is read as declaring none. The one reader the holds below use."""
    directories = [Path(directory) for directory in directories]
    built = None
    for arch in arches:
        files = compiled(Path(module), RUNNER_GOOS, arch, [], directories, CGO_ENABLED="1", GOFLAGS="")
        built = files if built is None else built & files
    found = {}
    for directory in directories:
        for path in sorted(directory.glob("*_test.go")):
            here = path.as_posix()
            text = path.read_text(errors="replace")
            if here not in always and not any(name in text for name in names):
                continue
            found[here] = [] if str(path.resolve()) not in built else [
                m.group(1) for m in GO_TEST_FUNC.finditer(go_code_only(text)) if m.group(1) != "TestMain"]
    return found


# ---------------------------------------------------------------- the text checks
# The package each module of TEXT_CHECK_MODULES keeps the tests whose subject is text in: a guide's
# wording, a file copied from one tree to another, the imports a package may have. The
# text-check job runs those packages, and the product lanes leave them out of their
# own runs, so each of those tests runs once and in a job with no database. The name is written
# here once and every step of either side is built from it, so a package that moves cannot
# stay compiled into a lane that no longer means to run it.
TEXT_CHECK_PACKAGE = "internal/textcheck"


def has_go_files(directory: Path) -> bool:
    """Whether a `./<directory>/...` pattern names any package at all: a .go file under it, in a
    directory the go command does not pass over (go_skips_dir). `go list` answers a pattern that
    names none with a warning and no package, so packages_kept() leaves such a directory out."""
    for current, subdirs, names in os.walk(directory):
        here = Path(current)
        subdirs[:] = sorted(s for s in subdirs if not go_skips_dir(here, s))
        if any(n.endswith(".go") for n in names):
            return True
    return False


def packages_kept(root: str, pattern: str, under: str = ".") -> list:
    """The `go list` patterns that together name the packages a step's `go list ./... | grep -Ev
    '<pattern>'` hands go test in the module at `root`. The pattern is tried as that grep tries
    it: against each import path `go list ./...` prints, which is the module path the root's
    go.mod declares, then the package's directory under the root, for every directory `./...`
    walks (a .go file in it, nothing go_skips_dir passes over on the way). A directory under
    which the pattern takes out no package is one `/...` pattern; one that holds a package it
    takes out is its own package, where it has one the pattern keeps, and then its children in
    turn. So the Run standing for such a step names what the step tests, read from the step's
    own pattern, rather than the superset `./...` or a list kept by hand beside it: the closure of
    `./...` carries a dropped package's test files and RULES - the files only its tests read -
    onto this job's filter, and a change to one of them would go on starting a job that does not
    run the test that reads it (dispatch://INFRA-1413)."""
    base = Path(root)
    # A step that lists a subtree rather than the module (`go list ./<under>/... | grep -Ev`,
    # database-skips.sh's ./internal/cipher/...) passes it as `under`; "." is the module's ./....
    start = base / under
    module = next(line.split()[1] for line in (base / "go.mod").read_text().splitlines()
                  if line.startswith("module "))
    dropped = []
    for current, subdirs, names in os.walk(start):
        here = Path(current)
        subdirs[:] = sorted(s for s in subdirs if not go_skips_dir(here, s))
        rel = here.relative_to(base).as_posix()
        if any(n.endswith(".go") for n in names) and re.search(pattern, module if rel == "." else f"{module}/{rel}"):
            dropped.append(here)
    if not dropped:
        raise ValueError(f"`grep -Ev '{pattern}'` takes no package of {root} out of `go list ./{under}/...`, so no "
                         "lane is leaving one out; follow the package, or drop the grep")
    found = []

    def walk(here: Path):
        if here not in dropped and any(entry.name.endswith(".go") for entry in here.iterdir() if entry.is_file()):
            found.append("./" if here == base else f"./{here.relative_to(base).as_posix()}/")
        for name in sorted(d.name for d in here.iterdir() if d.is_dir() and not go_skips_dir(here, d.name)):
            child = here / name
            if any(d.is_relative_to(child) for d in dropped):
                walk(child)
            elif has_go_files(child):
                found.append(f"./{child.relative_to(base).as_posix()}/...")

    walk(start)
    return found


globals().update(load_gate_files(globals(), symbols=("INFRA_PLAIN_STEP", "INFRA_PLAIN_PATTERN", "INFRA_RACE_UNIT_SCRIPT"),
                                 paths=(".github/ci-gates/envoy-infra-build.py",)))
# ci-caches.yaml's fills that compile a race step's script, each (fill job, script, the directory
# the fill runs it in, the one line it runs it with): ci_workflow_rules.py's check_race_fill_scripts
# holds each job to that line and to no race build of its own.
RACE_FILL_SCRIPTS = [("envoy-infra", INFRA_RACE_UNIT_SCRIPT, INFRA, "scripts/race-unit.sh compile")]


def hold_infra_race_unit_script():
    """Refuse a race-unit.sh whose EXCLUDE is not INFRA_PLAIN_PATTERN. The step's Run below claims
    the packages that pattern keeps, so a script dropping another package would leave the claim
    naming a package the step no longer runs, with every check green."""
    text = Path(INFRA_RACE_UNIT_SCRIPT).read_text()
    found = re.findall(r"^EXCLUDE='(.*)'$", text, re.M)
    if found != [INFRA_PLAIN_PATTERN]:
        raise ValueError(f"{INFRA_RACE_UNIT_SCRIPT}'s EXCLUDE is {found}, and INFRA_PLAIN_PATTERN here is "
                         f"'{INFRA_PLAIN_PATTERN}': make them one pattern, the packages envoy-infra-build's unit "
                         f"step leaves to the text-check job")


hold_infra_race_unit_script()


globals().update(load_gate_files(globals(), symbols=("DAEMON_RACE_PACKAGES",),
                                 paths=(".github/ci-gates/daemon-go.py",)))
# The job of ci-caches.yaml whose race build fills the cache the race step restores, and which
# ci_workflow_rules.py's check_race_fill_packages holds to that list: a race build of any other
# job of that file fills another family.
DAEMON_RACE_FILL_JOB = "daemon"
globals().update(load_gate_files(globals(), symbols=("DAEMON_RACE_STEP", "DAEMON_PLAIN_JOB", "DAEMON_RACE_JOB",
                                                   "DAEMON_RACE_LEGS_JOB", "DAEMON_LEGS"),
                                 paths=(".github/ci-gates/daemon-go.py",)))


def legs_key_problems(entry: dict, plain_job: str, race_job: str, where: str, extra=(), jobs=()) -> list:
    """What keeps a module's go-legs.yaml entry from having exactly the keys its legs run under:
    its plain job, its race job and `jobs` (envoy's single-package race jobs), whose legs `where`
    runs, beside `elsewhere`, `unlisted` and `extra` (envoy's `twice`); and from naming the plain
    job under `unlisted`, since the last leg of that job runs a package no place names and a race
    leg would run it under the detector, which its tests may not build for. A package filed under
    another key passes every leg, which sees only its own job, and runs in no job. The one check
    both holds below make."""
    problems = []
    keys = set(entry)
    beside = sorted({go_legs.ELSEWHERE, go_legs.UNLISTED, *extra})
    ran_by = [plain_job, race_job, *jobs]
    wanted = {*ran_by, *beside}
    if keys != wanted:
        problems.append(f"its keys are {', '.join(sorted(keys))}, and the jobs whose legs run are "
                        f"{', '.join(ran_by[:-1])} and {ran_by[-1]} ({where}), beside {', '.join(beside[:-1])} and "
                        f"{beside[-1]}: a package under {', '.join(sorted(keys - wanted)) or 'a missing key'} runs in "
                        f"no job, so file it under one of those")
    if entry.get(go_legs.UNLISTED) != plain_job:
        problems.append(f"its {go_legs.UNLISTED} is {entry.get(go_legs.UNLISTED)!r}, and the job whose last leg runs a "
                        f"package no place names is {plain_job}, which runs a package plain: a race leg would run it "
                        f"under the detector, which its tests may not build for")
    return problems


def leg_run_packages(entry: dict, job: str, packages: list) -> list:
    """Every package a job's legs run: the packages its legs list (go_legs.job_packages), and, for
    the job the entry's `unlisted` names, each of `packages` - the module's packages as `go list
    ./...` prints them - that no place names, which that job's last leg runs (go_legs.unlisted). A
    gate's Run over the legs names these, so a change to an unlisted package's test files starts
    the job that runs them."""
    found = go_legs.job_packages(entry.get(job))
    return found + (go_legs.unlisted(entry, packages) if entry.get(go_legs.UNLISTED) == job else [])


def hold_daemon_legs(entry: dict) -> None:
    """Refuse a go-legs.yaml entry for packages/daemon that a leg of ci-job-daemon-go.yaml would not
    run as written. go_legs.py, in each leg, holds the whole entry to `go list ./...` and the
    running job's legs to its matrix, but it sees only its own job: a package filed under a job key
    no matrix job runs (a typo, a job since renamed) is in the file once, passes every leg, and
    runs in no job. So the entry's keys and its `unlisted` are what legs_key_problems() asks of
    them; the race legs run the race packages, each once, the set the gates and
    ci-caches.yaml's race fill read from DAEMON_RACE_PACKAGES; and the text checks, the
    text-check job's, are the one package no leg runs. check-ci-filters.sh imports this table in
    the changes and ci-filters jobs, so a refusal here fails the run that brings the entry.

    A package several legs of one job run a group of the tests of (`- internal/daemon: 1`) is one
    package here, as go_legs.job_packages counts it: those legs together run it once."""
    problems = legs_key_problems(entry, DAEMON_PLAIN_JOB, DAEMON_RACE_JOB, job_file(DAEMON_PLAIN_JOB))
    race = sorted(go_legs.job_packages(entry.get(DAEMON_RACE_JOB) or {}))
    if race != sorted(DAEMON_RACE_PACKAGES):
        problems.append(f"its {DAEMON_RACE_JOB} legs run {race}, and DAEMON_RACE_PACKAGES here is "
                        f"{sorted(DAEMON_RACE_PACKAGES)}: make them one set, each package once")
    # job_packages counts a package once however many legs name it, which is what the gate wants
    # of a package split by test; `each package once` is held here on the entries themselves, so a
    # whole package in two legs fails in the changes job rather than in every leg 90 s in.
    whole = [package for leg in (entry.get(DAEMON_RACE_JOB) or {}).values() for package, group in
             (go_legs.item(written) for written in leg or []) if group is None]
    if len(whole) != len(set(whole)):
        twice = sorted({package for package in whole if whole.count(package) > 1})
        problems.append(f"its {DAEMON_RACE_JOB} legs run {', '.join(twice)} whole in more than one leg, so each "
                        f"would run in every one of them: keep a whole package in one leg, or split it by test")
    if entry.get(go_legs.ELSEWHERE) != {TEXT_CHECK_PACKAGE: "text-checks"}:
        problems.append(f"it runs packages elsewhere as {entry.get(go_legs.ELSEWHERE)}, and the one package no leg "
                        f"runs is {TEXT_CHECK_PACKAGE}, the text-checks job's")
    if problems:
        raise ValueError(f"{GO_LEGS}'s entry for {DAEMON}: " + "; ".join(problems))


hold_daemon_legs(DAEMON_LEGS)
globals().update(load_gate_files(globals(), symbols=("DAEMON_PLAIN_PACKAGES",),
                                 paths=(".github/ci-gates/daemon-go.py",)))


def names_pattern(names):
    """The anchored alternation of whole test names a step's -run or -skip writes, quoted for the
    shell: `'^(Name|Name|…)$'`, the names sorted."""
    return f"'^({'|'.join(sorted(names))})$'"


globals().update(load_gate_files(globals(), symbols=("PLUGIN_PACK_TESTS", "PLUGIN_PACK_PACKAGE", "PLUGIN_PACK_PATTERN"),
                                 paths=(".github/ci-gates/plugin-pack.py",)))
# The skip belongs to the step that would otherwise run these tests, so the two lists are held
# together here rather than by a reader noticing: a package moved out of the race step while the
# pack tests stayed in it would run them twice and read the lockfile in both jobs.
if PLUGIN_PACK_PACKAGE not in DAEMON_RACE_PACKAGES:
    raise ValueError(f"the plugin-pack tests are in {PLUGIN_PACK_PACKAGE}, which no race step runs, so "
                     f"nothing skips them there; name that package's step here, or move the -skip to the step that "
                     f"runs them")


globals().update(load_gate_files(globals(), symbols=("PLUGIN_PACK_SOURCE", "PLUGIN_PACK_WHOLE_FILE"),
                                 paths=(".github/ci-gates/plugin-pack.py",)))


def hold_plugin_pack_tests():
    """Refuse a PLUGIN_PACK_TESTS that is no longer the truth about internal/daemon's tests: a
    name this list holds that no test of the package declares, and a test of
    agentmodels_omp_test.go this list does not hold. Held to nothing, both pass every other check
    green while a test leaves this job: the -run matches the names that are left, the -skip stops
    naming the test, so the daemon-go race step runs it - and daemon_go_tests' filter names
    neither skills/** nor scripts/pi-plugin-prepack.sh, whose reads are declared on the
    plugin-pack gate below and keyed on these test names, so a skill edit runs that test in no job
    at all. The second rule is agentmodels_omp_test.go's alone, because that whole file moved into
    this job and the gate's declaration therefore speaks for the file however it grows.
    promptreferences_omp_test.go is not such a file - only its pack test moved, and its other
    test, TestThePromptReferenceProbeOnTheRealOhMyPi, runs in the daemon-go race step and reads no
    file of the repository - so widening the rule to it would refuse a test that belongs where it
    is. A test here is what `go test` runs as one and what the two steps' patterns therefore have
    to name: every top-level Test, Fuzz or Example of GO_TEST_FUNC, whatever its signature and
    however many lines it is written over, less TestMain, which is the package's entry point. A
    Fuzz is one of them because a plain run runs its seed corpus, and every Example is counted,
    since a plain run checks one that has an output comment and counting the rest only refuses
    on the safe side. A declaration counts only where the plugin-pack job's runner
    (ubuntu-24.04, amd64) compiles its file with no -tags (declared_tests): neither step passes
    -tags, so a name behind a tag is one the -run cannot reach and the -skip need not skip, and a
    listed name left only in such a file is refused by the first rule below. A `//go:build linux`
    file, which an older reading of this rule took for a tagged one, is compiled and counts.
    What this guard does not see is a new test elsewhere in the package that packs a plugin
    (packedPlugin): it would run in the race step with none of this gate's reads on that job's
    filter, and a reader of such a test moves it here. Nor does it see a subtest - t.Run names no
    declaration, and both patterns match a top-level test whole - or a tagged test some other
    step's own -tags run compiles, which is that step's to declare. The files are read as text
    (declared_tests: GO_TEST_FUNC over go_code_only, so a `func Test…` in a comment or a string
    counts for nothing). A file of the package that writes none of these names and is not the
    whole-file one can declare none of them, so it is not scanned: the package's tests are 3.8 MB
    and go_code_only walks a file character by character."""
    # A file neither step compiles declares no name either step can use, so it is read as
    # declaring none - the whole-file one included, whose listed tests the first rule then
    # reports as gone.
    files = declared_tests(DAEMON, [PLUGIN_PACK_SOURCE], PLUGIN_PACK_TESTS, (AMD64,), always=(PLUGIN_PACK_WHOLE_FILE,))
    declared = {name for names in files.values() for name in names}
    whole_file = files.get(PLUGIN_PACK_WHOLE_FILE)
    gone = ", ".join(name for name in sorted(PLUGIN_PACK_TESTS) if name not in declared)
    if gone:
        raise ValueError(f"PLUGIN_PACK_TESTS names {gone}, which no file of {PLUGIN_PACK_SOURCE} that the runner's "
                         f"linux/amd64 build compiles declares as a test `go test` runs (a top-level `func Test…`, "
                         f"`func Fuzz…` or `func Example…`, TestMain apart): the -run matches nothing of that name, "
                         f"and the -skip skips nothing, so a test renamed out of this list runs in the daemon-go race "
                         f"step with none of this gate's reads on that job's filter. Neither step passes -tags, so a "
                         f"declaration in a file that build leaves out, behind a tag or for another platform, is none "
                         f"here. Follow the rename, move the test to a file that build compiles, or take the name out "
                         f"and give the test's reads back to //ci:reads lines of the file it is in")
    if whole_file is None:
        raise ValueError(f"PLUGIN_PACK_TESTS is the whole truth about {PLUGIN_PACK_WHOLE_FILE}, which is not there "
                         f"to read; follow the file here, or, where its tests have moved out of this job, take "
                         f"them out of this list and give their reads back to //ci:reads lines of the files they "
                         f"are in now")
    unnamed = ", ".join(name for name in sorted(whole_file) if name not in PLUGIN_PACK_TESTS)
    if unnamed:
        raise ValueError(f"{PLUGIN_PACK_WHOLE_FILE} declares {unnamed}, which PLUGIN_PACK_TESTS does not name: "
                         f"this job took that file whole, so the plugin-pack gate's reads are all of the file's "
                         f"reads only while this list names every test of it - every top-level Test, Fuzz and "
                         f"Example a plain `go test` runs, a Fuzz for its seed corpus and an Example for its "
                         f"output comment. A test of it this list leaves out runs in the daemon-go race step "
                         f"instead, whose filter names neither skills/** nor scripts/pi-plugin-prepack.sh. Add "
                         f"the name to this list, or move the test to a file of its own and give its reads "
                         f"//ci:reads lines of that file")


hold_plugin_pack_tests()




globals().update(load_gate_files(globals(), symbols=("SESSION_CLIENT_LEFT_TESTS", "SESSION_CLIENT_LEFT_PACKAGE",
                                                   "SESSION_CLIENT_LEFT_SOURCE", "SESSION_CLIENT_LEFT_LEG",
                                                   "SESSION_CLIENT_LEFT_STEP"),
                                 paths=(".github/ci-gates/daemon-go.py",)))
# The skip belongs to the step that would otherwise run this test, and the step that runs it by
# name to the leg that runs its package, so both are held here rather than by a reader noticing:
# the package moved into a race leg would run the test there too, since only the plain step skips
# it, and moved to another plain leg it would leave this step compiling the package's test build
# again in a leg whose plain step compiles none of it.
if SESSION_CLIENT_LEFT_PACKAGE not in [p.package for p in go_legs.places(DAEMON_LEGS)[0] if p.job == DAEMON_PLAIN_JOB
                                       and str(p.leg) == SESSION_CLIENT_LEFT_LEG and p.group is None]:
    raise ValueError(f"the session client's left-setting test is in {SESSION_CLIENT_LEFT_PACKAGE}, which leg "
                     f"{SESSION_CLIENT_LEFT_LEG} of {DAEMON_PLAIN_JOB} in {GO_LEGS} does not run whole, while "
                     f"{job_file(DAEMON_PLAIN_JOB)}'s step \"{SESSION_CLIENT_LEFT_STEP}\" runs the test in that leg "
                     f"alone (`if: matrix.leg == {SESSION_CLIENT_LEFT_LEG}`): in a race leg the package's step would "
                     f"run the test a second time, since only the plain step skips it, and in another plain leg this "
                     f"step would compile the package's test build again. Put the package back in leg "
                     f"{SESSION_CLIENT_LEFT_LEG}, or move the step's `if:` and SESSION_CLIENT_LEFT_LEG to the plain leg "
                     f"that runs it")


def hold_session_client_left_tests():
    """Refuse a SESSION_CLIENT_LEFT_TESTS that is no longer the truth about internal/ompsessions'
    tests: a name this list holds that no file of the package that the daemon-go legs' runner
    compiles declares as a test `go test` runs.
    Held to nothing, a rename passes every other check green: the left-setting step's -run matches
    nothing, which is a pass, and the plain step's -skip then skips nothing, so the renamed test runs
    in the plain step without -v, where its summary line reaches no log, while the step named for it
    runs no test at all. A test is what hold_supervise_table_tests() reads one as (declared_tests),
    and only in a file the two steps' runner (daemon-go-legs, ubuntu-24.04, amd64) compiles with no
    -tags, since neither step passes -tags. As that hold does, it reads only the package's files
    that write one of these names, and it does not see a test of one of these names that another
    package of the module declares, which the plain step's -skip, the module's, would skip and this
    step's -run of ./internal/ompsessions/ would not run: go-test-step-expansion.py's unrun verdict
    is what finds that."""
    files = declared_tests(DAEMON, [SESSION_CLIENT_LEFT_SOURCE], SESSION_CLIENT_LEFT_TESTS, (AMD64,))
    declared = {name for names in files.values() for name in names}
    gone = ", ".join(name for name in sorted(SESSION_CLIENT_LEFT_TESTS) if name not in declared)
    if gone:
        raise ValueError(f"SESSION_CLIENT_LEFT_TESTS names {gone}, which no file of {SESSION_CLIENT_LEFT_SOURCE} that "
                         f"the daemon-go legs' linux/amd64 build compiles declares as a test `go test` runs (a "
                         f"top-level `func Test…`, `func Fuzz…` or `func Example…`, TestMain apart): the step "
                         f"\"{SESSION_CLIENT_LEFT_STEP}\"'s -run matches nothing of that name and passes green, and "
                         f"the plain step's -skip skips nothing, so the test runs in the plain step without -v, where "
                         f"its summary line reaches no log. Neither step passes -tags, so a declaration in a file that "
                         f"build leaves out, behind a tag or for another platform, is none here. Follow the rename, or "
                         f"move the test to a file that build compiles")


hold_session_client_left_tests()


globals().update(load_gate_files(globals(), symbols=("SUPERVISE_TABLE_TESTS", "SUPERVISE_TABLE_PACKAGE",
                                                   "SUPERVISE_TABLE_SOURCE"),
                                 paths=(".github/ci-gates/text-checks.py",)))
# The skip belongs to the step that would otherwise run these tests, so the two lists are held
# together here rather than by a reader noticing: the plain legs' step skips them, and this package
# moved out of the plain legs, into a race leg or the text checks, while these tests stayed here
# would run them in that step too.
if SUPERVISE_TABLE_PACKAGE not in DAEMON_PLAIN_PACKAGES:
    raise ValueError(f"the table pins are in {SUPERVISE_TABLE_PACKAGE}, which no plain leg of {GO_LEGS} runs, so "
                     f"nothing skips them there; name that package's step here, or move the -skip to the step "
                     f"that runs them")


def hold_supervise_table_tests():
    """Refuse a SUPERVISE_TABLE_TESTS that is no longer the truth about internal/supervise's tests:
    a name this list holds that no file of the package that the text-checks runner compiles declares
    as a test `go test` runs.
    Held to nothing, a rename passes every other check green - a -run that matches nothing is a
    pass, and the -skip then skips nothing - so the text-checks step would go on saying it runs
    these pins while it ran no test at all, and the gate's pinned texts would agree with each other
    about a name neither step could reach. A test is what hold_plugin_pack_tests() reads one as:
    every top-level Test, Fuzz or Example of GO_TEST_FUNC, TestMain apart (declared_tests), and
    only in a file the -run step's runner (text-checks, ubuntu-24.04-arm, arm64) compiles with no
    -tags (declared_tests), since neither step passes -tags and a name behind a tag is one the -run
    cannot reach and the -skip need not skip.
    hold_plugin_pack_tests()'s second rule - that its list name every test of the one file that job
    took whole - is not ported here, because this list is part of a file's tests rather than all of
    them. That rule holds a gate whose reads are keyed on test names: the plugin-pack gate declares
    the lockfile, skills/ and the prepack because those three tests read them, so a test of that file
    left out of the list would run in the daemon-go race step, whose filter names none of them. These
    two pins read source alone - the package's own, and the source of everything it imports, which
    their type-checker reads from source too (`packages/daemon/internal/supervise/table_test.go#readSealedSet`)
    and which of this repository is packages/daemon's own packages - and both jobs' filters
    already carry it: text_checks through packages/daemon/**/*.go and daemon_go_tests through the
    module's own closure - so no read moves with a name here, and a test of table_test.go this
    list does not name runs in the plain step, which is where every test of this module runs
    unless something takes it out. Demanding the whole file would refuse exactly the arrangement
    this list exists to make.
    What this guard does not see is a test of one of these names declared by another package of the
    module: the plain step's -skip is the module's, while this job's -run names ./internal/supervise/
    alone, so such a test would be skipped in the one step and not run in the other.
    go-test-step-expansion.py's unrun verdict is what finds that, as it finds every hole a -skip
    leaves. The package's own files are what is scanned, and of those only the ones that write one of
    these names, because the module's test files are 14 MB and go_code_only walks a file character by
    character."""
    files = declared_tests(DAEMON, [SUPERVISE_TABLE_SOURCE], SUPERVISE_TABLE_TESTS, (ARM64,))
    declared = {name for names in files.values() for name in names}
    gone = ", ".join(name for name in sorted(SUPERVISE_TABLE_TESTS) if name not in declared)
    if gone:
        raise ValueError(f"SUPERVISE_TABLE_TESTS names {gone}, which no file of {SUPERVISE_TABLE_SOURCE} that the "
                         f"text-checks runner's linux/arm64 build compiles declares as a test `go test` runs (a "
                         f"top-level `func Test…`, `func Fuzz…` or `func Example…`, TestMain apart): the text-checks "
                         f"step's -run matches nothing of that name and passes green, and the daemon-go plain step's "
                         f"-skip skips nothing, so the two steps say between them that a test runs in a job where it "
                         f"does not. Neither step passes -tags, so a declaration in a file that build leaves out, "
                         f"behind a tag or for another platform, is none here. Follow the rename, move the test to a "
                         f"file that build compiles, or take the name out and leave the test to the plain step")


hold_supervise_table_tests()


# ---------------------------------------------------------------- the envoy race lane
# The jobs that run packages/envoy's concurrent packages under the race detector, declared
# once: each job's step name, its -timeout, and the packages the step names, in the order it names
# them. Everything the lane decides is built from this list or held to it - those steps' own
# texts, the race legs' packages and the unit legs' (hold_envoy_legs: the race legs run every
# package of the lane, each package under a tree's directory among them, and the unit legs run
# none of those but the packages whose skips they count and those ENVOY_RACE_AND_PLAIN names; a
# package added under a tree with no line in the race legs fails the hold, since `unlisted` would
# run it plain), and the -run lists of
# the plain step that runs what a race build cannot (`.github/ci-gates/envoy-go.py#RACE_IMPOSSIBLE_SCRIPT`) - and
# check-ci-filters.sh fails when ci.yaml's text for any of them differs from the text built here,
# so a package added to the lane reaches all of them or the check goes red. internal/dispatch/pmdoc
# is not in the lane: it runs plain only.
class RacePackage(NamedTuple):

    name: str
    tree: bool = False


class RaceJob(NamedTuple):

    job: str
    step: str
    timeout: str
    packages: tuple


# The expectations are independent of actual leg placement. Parent job ids sort before their
# specialised jobs, preserving the lane's package order without a second job roster.
ENVOY_RACE_LANE = tuple(sorted(
    (job for fragment in load_gate_files(globals(), metadata=("RACE_LANE",))[0] for job in fragment.values()),
    key=lambda job: job.job))
RACE_JOBS = {job.job: job for job in ENVOY_RACE_LANE}


def race_pkgs(job):
    return [f"./{p.name}/..." if p.tree else f"./{p.name}/" for p in job.packages]


def race_lane_packages(root, jobs=None) -> list:
    """Every package directory the lane's steps run (or those of `jobs`, some of its jobs), in the
    order its steps name them: a package alone for an exact entry, and for a tree its directory
    and every directory with .go files under it, passing over what go passes over (go_skips_dir,
    the rule pattern_dirs walks a `/...` pattern by). Each is (the path under `root`, the
    directory). The plain run's derivation reads the lane's packages so, and so does
    hold_envoy_legs, which holds every one of envoy-go-race's to a race leg. The lane is read when
    the walk runs, not when it was defined, so a reader that swaps ENVOY_RACE_LANE (the harness's
    fixtures) walks the lane it swapped in."""
    root, seen, found = Path(root), set(), []
    for job in ENVOY_RACE_LANE if jobs is None else jobs:
        for package in job.packages:
            base = root / package.name
            if not base.is_dir():
                raise ValueError(f"the race lane names {package.name}, which is no directory under {root}")
            directories = [base]
            if package.tree:
                for current, subdirs, names in os.walk(base):
                    here = Path(current)
                    subdirs[:] = sorted(s for s in subdirs if not go_skips_dir(here, s))
                    if here != base and any(n.endswith(".go") for n in names):
                        directories.append(here)
            for directory in directories:
                under = directory.relative_to(root).as_posix()
                if under not in seen:
                    seen.add(under)
                    found.append((under, directory))
    return found


# The job of ci-caches.yaml whose race build fills go-envoy-race, the cache every leg of the lane
# restores: it compiles every job's packages of the lane, in the lane's order.
ENVOY_RACE_FILL_JOB = "envoy-race"

# ci-caches.yaml's race builds that name a lane's packages inline, each (fill job, the name of the
# constant naming it, the package words its race build must name, the name of the list they come
# from, the step that restores the cache, the jobs that restore it, and the clause saying which
# steps follow that list): ci_workflow_rules.py's check_race_fill_packages holds each fill job's race build to its
# words, so the fill and the lane cannot name other packages with nothing failing.
RACE_FILLS = [
    (DAEMON_RACE_FILL_JOB, "DAEMON_RACE_FILL_JOB", [f"./{p}/" for p in DAEMON_RACE_PACKAGES], "DAEMON_RACE_PACKAGES",
     f"{CI}'s race step", CI, f"{CI}'s two race steps follow it already"),
    (ENVOY_RACE_FILL_JOB, "ENVOY_RACE_FILL_JOB", [word for job in ENVOY_RACE_LANE for word in race_pkgs(job)],
     "ENVOY_RACE_LANE", "the envoy race lane's steps", "the envoy race lane",
     "envoy-go-race-api's step follows it already (RACE_API_SCRIPT), envoy-go-race's legs are held to it "
     "(hold_envoy_legs refuses race legs whose packages are not the lane's, every package under a tree "
     "among them), and envoy-go-race-docs' line is RACE_DOCS_SCRIPT's, written by hand, so a change to the "
     "lane's docs entry changes that line too"),
]


globals().update(load_gate_files(globals(), symbols=("NOTE_AND_SPEC_PACKAGES", "LISTENERWIRE_PACKAGES"),
                                 paths=(".github/ci-gates/envoy-go-build.py",)))

globals().update(load_gate_files(globals(), symbols=("ADOPTER_PACKAGES",),
                                 paths=(".github/ci-gates/envoy-go.py",)))

# The packages whose skips envoy-go's unit step counts: each leg runs its packages through
# packages/envoy/scripts/database-skips.sh --count-table, one `go test -json`, and the script
# counts the skips of the packages of its default table (DEFAULT_PACKAGES there) among them: the
# broker's tree, internal/cipher and every package under it, its command, cmd/cipherd, and
# DATABASE_SKIPS_PACKAGES, each the package alone: the writer hold's client, internal/holdrecord,
# whose journal tests run on the broker's own routes over its Postgres. It fails on any skip there
# as on any failed test in the run. They ran in a step of their own after the unit step
# until INFRA-1075: cmd/cipherd alone, 714 s, held that step at 15.3 minutes, in which its four -p
# slots ran 1,817 s of package time, half what they had, while the unit step, 14.8 minutes, ran
# before it (merge-group run 45048924209, job 137290624677); in one go test the two share the
# slots, and now each leg's packages share its own. The script's own DEFAULT_EXCEPT, a `grep -Ev`
# over that table's import paths, leaves out
# DATABASE_SKIPS_RACE_ONLY: race lane packages under the tree that open no database, which the
# lane's race job runs, where counting them would add them to the run, each one's second in the
# same CI run, and would count nothing. It names none today. The auth service's natscallout is in
# the lane, and its hold rows open the broker's Postgres and skip without it, so a unit leg runs it
# too, its second run in CI, for the count of its skips (`.github/go-legs.yaml#twice`).
# DATABASE_SKIPS_PATTERN is built from the lane's declaration of those packages.
# hold_database_skips_packages() below refuses a script whose table is not this list, or whose
# DEFAULT_EXCEPT is not that pattern.
DATABASE_SKIPS_TREE = "internal/cipher"
DATABASE_SKIPS_COMMAND = "cmd/cipherd"
DATABASE_SKIPS_PACKAGES = ["internal/holdrecord"]
DATABASE_SKIPS_PKGS = ([f"./{DATABASE_SKIPS_TREE}/...", f"./{DATABASE_SKIPS_COMMAND}/"]
                       + [f"./{p}/" for p in DATABASE_SKIPS_PACKAGES])
DATABASE_SKIPS_SCRIPT = "packages/envoy/scripts/database-skips.sh"
DATABASE_SKIPS_RACE_ONLY: list = []
_lane_under_tree = {p.name: p for job in ENVOY_RACE_LANE for p in job.packages
                    if p.name == DATABASE_SKIPS_TREE or p.name.startswith(f"{DATABASE_SKIPS_TREE}/")}
if any(name not in _lane_under_tree for name in DATABASE_SKIPS_RACE_ONLY):
    raise ValueError(f"DATABASE_SKIPS_RACE_ONLY names {DATABASE_SKIPS_RACE_ONLY}, and only race lane packages under "
                     f"{DATABASE_SKIPS_TREE} ({sorted(_lane_under_tree)}) can be left to the race job")
DATABASE_SKIPS_PATTERN = "|".join(
    f"/{p.name}($|/)" if p.tree else f"/{p.name}$" for p in _lane_under_tree.values() if p.name in DATABASE_SKIPS_RACE_ONLY)
globals().update(load_gate_files(globals(), symbols=("BACKEND_COUNT_TESTS",),
                                 paths=(".github/ci-gates/envoy-go.py",)))




def hold_database_skips_packages():
    """Refuse a database-skips.sh whose default table is not DATABASE_SKIPS_PKGS, or whose
    DEFAULT_EXCEPT is not DATABASE_SKIPS_PATTERN. The unit step counts that table's skips less
    DATABASE_SKIPS_RACE_ONLY, and runs every package of the table it counts, so a package the
    script added without this list would be counted by nothing here that declares it, one it
    dropped would run uncounted, and a lane package this list leaves to the race job that the
    script kept would be added to the unit step's run, its second in the CI run, with every check
    green."""
    text = Path(DATABASE_SKIPS_SCRIPT).read_text()
    found = re.findall(r"^DEFAULT_PACKAGES=\((.*)\)$", text, re.M)
    if found != [" ".join(DATABASE_SKIPS_PKGS)]:
        raise ValueError(f"{DATABASE_SKIPS_SCRIPT}'s DEFAULT_PACKAGES is {found}, and DATABASE_SKIPS_PKGS here is "
                         f"{DATABASE_SKIPS_PKGS}: make them one list, the packages whose skips the unit step "
                         f"counts")
    excepted = re.findall(r"^DEFAULT_EXCEPT='(.*)'$", text, re.M)
    if excepted != [DATABASE_SKIPS_PATTERN]:
        raise ValueError(f"{DATABASE_SKIPS_SCRIPT}'s DEFAULT_EXCEPT is {excepted}, and DATABASE_SKIPS_PATTERN here, "
                         f"the race lane's packages under {DATABASE_SKIPS_TREE} that DATABASE_SKIPS_RACE_ONLY leaves to "
                         f"the race job, is '{DATABASE_SKIPS_PATTERN}': make them one pattern, so the count adds no "
                         f"package this list leaves to the lane's race job")


hold_database_skips_packages()

globals().update(load_gate_files(globals(), symbols=("ENVOY_PLAIN_JOB",),
                                 paths=(".github/ci-gates/envoy-go.py",)))
globals().update(load_gate_files(globals(), symbols=("ENVOY_RACE_JOB",),
                                 paths=(".github/ci-gates/envoy-go-race.py",)))
globals().update(load_gate_files(globals(), symbols=("ENVOY_GO_FILE",),
                                 paths=(".github/ci-gates/envoy-go.py",)))
globals().update(load_gate_files(globals(), symbols=("ENVOY_RACE_FILE",),
                                 paths=(".github/ci-gates/envoy-go-race.py",)))
globals().update(load_gate_files(globals(), symbols=("ENVOY_SKIPS_JOB", "ENVOY_NATSLIVE_JOB"),
                                 paths=(".github/ci-gates/envoy-go.py",)))
# The package envoy-go-natslive's integration step tests, which no leg runs.
ENVOY_INTEGRATION_PACKAGE = "internal/integration"
ENVOY_LEGS = go_legs.module_entry(ENVOY, Path(GO_LEGS))
globals().update(load_gate_files(globals(), symbols=("UNIT_TEST_STEP",),
                                 paths=(".github/ci-gates/envoy-go.py",)))


def within(package, lane_package):
    return package == lane_package.name or (lane_package.tree and package.startswith(f"{lane_package.name}/"))


def database_skips_table():
    found = [DATABASE_SKIPS_COMMAND] + DATABASE_SKIPS_PACKAGES
    for current, subdirs, names in os.walk(Path(ENVOY) / DATABASE_SKIPS_TREE):
        subdirs[:] = sorted(s for s in subdirs if not go_skips_dir(Path(current), s))
        if any(n.endswith(".go") for n in names):
            found.append(Path(current).relative_to(ENVOY).as_posix())
    race_only = [p for p in _lane_under_tree.values() if p.name in DATABASE_SKIPS_RACE_ONLY]
    return [p for p in found if not any(within(p, lane) for lane in race_only)]


# The race legs' packages a plain leg runs too for a reason other than the count of their skips
# (`.github/go-legs.yaml#twice`). internal/testnats, the test NATS servers: its reload tests fail
# only under the race detector, which its race leg runs them under, and envoy-go-natslive's
# natslive step takes its -run from envoy-go's untagged run of the package (TAG_RUNS), so a plain
# leg runs it too.
ENVOY_RACE_AND_PLAIN = ["internal/testnats"]


def hold_envoy_legs(entry: dict, root=ENVOY) -> None:
    """Refuse a go-legs.yaml entry for packages/envoy that the legs would not run as the jobs
    around them are built. go_legs.py, in each leg, holds the whole entry to `go list ./...` and
    the running job's legs to its matrix, but it sees only its own job, and nothing of why a
    package is where it is. So: the entry's keys and its `unlisted` are what legs_key_problems()
    asks of them, `twice` among the keys and the race lane's two single-package jobs
    (envoy-go-race-api and envoy-go-race-docs, a group of its one package's tests per leg) among
    the jobs; each single-package job's legs run that job's lane package and nothing else; the
    race legs run the packages of ENVOY_RACE_LANE's envoy-go-race and nothing else, each tree's
    root among them, and every package each tree holds under `root` (race_lane_packages, the walk
    of `./<tree>/...` the plain run's derivation reads the lane by) - a package added under a tree
    with no line would otherwise run plain in envoy-go's last leg, which `unlisted` sends it to,
    and lose the detector the tree's `./<tree>/...` gave it on main; a plain leg runs
    no package the lane runs under the detector but those `twice` names; `twice` names exactly the
    race legs' packages whose skips the unit legs count (database_skips_table) and those
    ENVOY_RACE_AND_PLAIN names, so each of those runs plain too, and no other runs twice; and
    `elsewhere` is exactly the
    packages other jobs' steps are built here to run, each with that job: envoy-go-natslive's
    integration suite, the text checks, envoy-go-build's (NOTE_AND_SPEC_PACKAGES,
    LISTENERWIRE_PACKAGES) and envoy-go-skips' route adopter (ADOPTER_PACKAGES). With go_legs.py's
    own check, every package of the module then runs
    once in the job it is built for, and every package of the counter's table in a plain leg,
    which counts its skips. check-ci-filters.sh imports this table in the changes and ci-filters
    jobs, so a refusal here fails the run that brings the entry, the pull request that adds a
    package under a tree among them."""
    single = {job.job: job for job in ENVOY_RACE_LANE if job.job != ENVOY_RACE_JOB}
    problems = legs_key_problems(entry, ENVOY_PLAIN_JOB, ENVOY_RACE_JOB,
                                 f"{ENVOY_GO_FILE}, {ENVOY_RACE_FILE} and the race lane's single-package jobs' files",
                                 extra=(go_legs.TWICE,), jobs=tuple(sorted(single)))
    for name, job in single.items():
        ran = go_legs.job_packages(entry.get(name))
        if ran != [p.name for p in job.packages]:
            problems.append(f"its {name} legs run {', '.join(ran) or 'nothing'}, and ENVOY_RACE_LANE's {name} is "
                            f"{', '.join(p.name for p in job.packages)}: give the job's legs that package alone, a "
                            f"group of its tests each")
    plain = go_legs.job_packages(entry.get(ENVOY_PLAIN_JOB))
    race = go_legs.job_packages(entry.get(ENVOY_RACE_JOB))
    twice = sorted(entry.get(go_legs.TWICE) or {})
    lane = RACE_JOBS[ENVOY_RACE_JOB].packages
    stray = [p for p in race if not any(within(p, l) for l in lane)]
    if stray:
        problems.append(f"its {ENVOY_RACE_JOB} legs run {', '.join(stray)}, which ENVOY_RACE_LANE's {ENVOY_RACE_JOB} "
                        f"does not name: add the package to the lane, or move it to a plain leg")
    missing = [l.name for l in lane if l.name not in race]
    if missing:
        problems.append(f"ENVOY_RACE_LANE's {ENVOY_RACE_JOB} names {', '.join(missing)}, which no {ENVOY_RACE_JOB} leg "
                        f"runs: put each in a race leg, or take it out of the lane")
    named = {l.name for l in lane}
    unraced = [under for under, _ in race_lane_packages(root, (RACE_JOBS[ENVOY_RACE_JOB],))
               if under not in named and under not in race]
    if unraced:
        problems.append(f"the race lane's trees hold {', '.join(unraced)}, which no {ENVOY_RACE_JOB} leg lists: "
                        f"{go_legs.UNLISTED} would run each plain in {ENVOY_PLAIN_JOB}'s last leg, with no race "
                        f"detector, where its tree's packages run under it; put each in the race leg of its tree")
    detected = [p for p in plain if p not in twice and any(within(p, l) for job in ENVOY_RACE_LANE for l in job.packages)]
    if detected:
        problems.append(f"its {ENVOY_PLAIN_JOB} legs run {', '.join(detected)}, which the race lane runs under the "
                        f"detector: take each out of the plain legs, or, where its skips must be counted or "
                        f"ENVOY_RACE_AND_PLAIN names it, name it under {go_legs.TWICE}")
    table = database_skips_table()
    counted = sorted(p for p in race if p in table)
    both = sorted(counted + [p for p in ENVOY_RACE_AND_PLAIN if p in race])
    if twice != both:
        problems.append(f"its {go_legs.TWICE} names {', '.join(twice) or 'nothing'}, and the race legs' packages whose "
                        f"skips the unit legs count ({DATABASE_SKIPS_SCRIPT}'s table) or that ENVOY_RACE_AND_PLAIN "
                        f"names are {', '.join(both) or 'none'}: make them one set, so each of those runs plain too, "
                        f"and no other runs twice")
    elsewhere = {ENVOY_INTEGRATION_PACKAGE: ENVOY_NATSLIVE_JOB, TEXT_CHECK_PACKAGE: "text-checks"}
    elsewhere.update({p: "envoy-go-build" for p in NOTE_AND_SPEC_PACKAGES + LISTENERWIRE_PACKAGES})
    elsewhere.update({p: ENVOY_SKIPS_JOB for p in ADOPTER_PACKAGES})
    if (entry.get(go_legs.ELSEWHERE) or {}) != elsewhere:
        problems.append(f"it runs packages elsewhere as {entry.get(go_legs.ELSEWHERE)}, and the packages other jobs' "
                        f"steps are built here to run are {elsewhere}")
    if problems:
        raise ValueError(f"{GO_LEGS}'s entry for {ENVOY}: " + "; ".join(problems))


hold_envoy_legs(ENVOY_LEGS)
globals().update(load_gate_files(globals(), symbols=("ENVOY_UNIT_PACKAGES",),
                                 paths=(".github/ci-gates/envoy-go.py",)))



globals().update(load_gate_files(globals(), symbols=("WEB_FIXTURE_TESTS", "WEB_FIXTURE_PACKAGE", "WEB_FIXTURE_SOURCE"),
                                 paths=(".github/ci-gates/envoy-go-build.py",)))
# The skip belongs to the step that would otherwise run these tests, so the two are held together
# here rather than by a reader noticing: the unit legs run the packages envoy-go.py's LEG_ENTRIES
# lists under envoy-go, and pmdoc taken out of them - moved into the race lane, say - while the skip stayed
# here would skip the test in a step that no longer runs it, and the step that did run it would
# write the committed fixture unchecked.
if WEB_FIXTURE_PACKAGE not in ENVOY_UNIT_PACKAGES:
    raise ValueError(f"the display-tree fixture tests are in {WEB_FIXTURE_PACKAGE}, which no {ENVOY_PLAIN_JOB} leg of "
                     f"{GO_LEGS} runs, so the unit step does not run them and the -skip below skips nothing; name "
                     f"the step that runs that package now and move the -skip to it")
# The backend count's tests of cmd/cipher and internal/cipher/api (BACKEND_COUNT_TESTS above) are
# skipped here by the same rule, and held to this step the same way.
for backend_package in BACKEND_COUNT_TESTS:
    if backend_package not in ENVOY_UNIT_PACKAGES:
        raise ValueError(f"the backend count's tests of {backend_package} are skipped by the unit step, and no "
                         f"{ENVOY_PLAIN_JOB} leg of {GO_LEGS} runs that package, so the -skip below skips nothing; "
                         f"name the step that runs that package now and move the skip to it")
globals().update(load_gate_files(globals(), symbols=("UNIT_ALONE_TESTS",),
                                 paths=(".github/ci-gates/envoy-go.py",)))


def hold_unit_alone_tests(alone=None, packages=None, module=ENVOY):
    """Refuse a UNIT_ALONE_TESTS (`alone`, each package of `module` to its names) that the legs
    would not run as it says, over `packages`, the unit legs' packages: a package no unit leg runs
    (its tests would then run nowhere, the legs' -skip and the alone step's -run both naming them
    in vain), a name no file the runner builds declares as a test in its package (the alone
    step's -run would match nothing and pass, and the test would run in no job), and a name a test
    file of another package of the unit legs declares too (the legs' -skip, read in every package
    a leg runs, would leave that test out there, where no alone step runs it). A test is what
    hold_plugin_pack_tests() reads one as (declared_tests), in a file the alone step's runner
    (ubuntu-24.04-arm, arm64) compiles with no -tags (declared_tests): a `//go:build linux` file
    and an `x_linux_test.go` do, and a `//go:build natslive` file and an `x_darwin_test.go` do
    not. check-ci-filters.test.sh holds the refusals on a fixture module."""
    alone = UNIT_ALONE_TESTS if alone is None else alone
    packages = ENVOY_UNIT_PACKAGES if packages is None else packages
    wanted = {name for names in alone.values() for name in names}
    problems = []
    declared = {}
    for path, names in declared_tests(module, [Path(module) / package for package in packages], wanted,
                                      (ARM64,)).items():
        package = Path(path).parent.relative_to(Path(module)).as_posix()
        for name in set(names) & wanted:
            declared.setdefault(name, set()).add(package)
    for package, names in alone.items():
        if package not in packages:
            problems.append(f"{package}, which no {ENVOY_PLAIN_JOB} leg of {GO_LEGS} runs")
            continue
        for name in names:
            where = declared.get(name, set())
            if package not in where:
                problems.append(f"{name}, which no _test.go file of {module}/{package} that the runner's "
                                f"linux/arm64 build compiles declares as a test `go test` runs (neither the alone "
                                f"step nor the legs pass -tags, so a declaration in a file that build leaves out, "
                                f"behind a tag or for another platform, is none)")
            elif len(where) > 1:
                problems.append(f"{name}, which {', '.join(sorted(where - {package}))} declare(s) too, where the "
                                f"legs' -skip would leave it out and no alone step runs it")
    if problems:
        raise ValueError("UNIT_ALONE_TESTS names " + "; ".join(problems))


hold_unit_alone_tests()


def hold_web_fixture_tests():
    """Refuse a WEB_FIXTURE_TESTS that is no longer the truth about internal/dispatch/pmdoc's
    tests: a name this list holds that no file of the package that the fixture step's runner
    compiles declares as a test `go test` runs. Held to nothing, a rename passes every other check
    green - a -run that
    matches nothing is a pass, and the -skip then skips nothing - so the fixture step would go on
    saying it checks the committed display tree while it ran no test at all, and the renamed test
    would run in the unit step instead, where no `-args --check` reaches it: there it writes the
    committed fixture and asserts nothing, so the one check standing between a changed display
    reading and a stale fixture the web app's view tests draw would be gone with every step
    green. A test is what hold_plugin_pack_tests() reads one as: every top-level Test, Fuzz or
    Example of GO_TEST_FUNC, TestMain apart (declared_tests), and only in a file the -run step's
    runner (envoy-go-build, ubuntu-24.04, amd64) compiles with no -tags (declared_tests), since
    neither step passes -tags and a name behind a tag is one the -run cannot reach and the -skip
    need not skip.
    Of that precedent's two rules this ports the first and not the second - that its list name
    every test of the one file the job took whole - as hold_supervise_table_tests() does not,
    for that guard's reason and one of this list's own. Its reason: the whole-file rule holds a
    gate whose reads are keyed on test names, the plugin-pack gate declaring the lockfile,
    skills/ and the prepack because those three tests read them, while this gate's reads are
    keyed on the package - the fixture step's Run is ./internal/dispatch/pmdoc/ and
    envoy-go-build's filter carries packages/envoy/** - so no read moves with a name here. Its
    own: what this list takes out of the unit step is one test's second run rather than a file's
    tests, and every other test of web_fixtures_test.go runs in the unit step, which is where
    every test of this module runs unless something takes it out, so demanding the whole file
    would refuse the very arrangement this list makes.
    What this guard does not see is a test of this name declared by another package of the
    module: the unit step's -skip is the module's, while the fixture step's -run names
    ./internal/dispatch/pmdoc/ alone, so such a test would be skipped in the one step and run in
    neither. Nor does it see a second test of this package that comes to write the same fixture,
    which runs unchecked in the unit step until a reader names it here, where the -run then runs
    it under --check and the -skip takes it out of that step. go-test-step-expansion.py's two
    verdicts are what find both, as they find every hole a -skip leaves. The package's own files
    are what is scanned, and of those only the ones that write one of these names, because this
    package's tests are about a megabyte over dozens of files and go_code_only walks a file character by
    character."""
    files = declared_tests(ENVOY, [WEB_FIXTURE_SOURCE], WEB_FIXTURE_TESTS, (AMD64,))
    declared = {name for names in files.values() for name in names}
    gone = ", ".join(name for name in sorted(WEB_FIXTURE_TESTS) if name not in declared)
    if gone:
        raise ValueError(f"WEB_FIXTURE_TESTS names {gone}, which no file of {WEB_FIXTURE_SOURCE} that the "
                         f"envoy-go-build runner's linux/amd64 build compiles declares as a test `go test` runs (a "
                         f"top-level `func Test…`, `func Fuzz…` or `func Example…`, TestMain apart): the fixture "
                         f"step's -run matches nothing of that name and passes green, and the unit step's -skip skips "
                         f"nothing, so the committed fixture is written by a run carrying no --check and checked by no "
                         f"run at all. Neither step passes -tags, so a declaration in a file that build leaves out, "
                         f"behind a tag or for another platform, is none here. Follow the rename, move the test to a "
                         f"file that build compiles, or, where the fixture check has gone, take the name out and "
                         f"leave the test to the unit step")


hold_web_fixture_tests()


# Every top-level function declaration, test or not: a gofmt'd file puts the `func` of one in
# column 0. Where its body ends is not a line pattern - a one-line body writes no closing brace
# in column 0 - so go_top_level_spans() counts braces from the declaration's own `{`.
GO_TOP_FUNC = re.compile(r"^func\b", re.M)
GO_BRACE = re.compile(r"[{}]")
RACE_ENABLED = re.compile(r"\braceEnabled\b")
RACE_ENABLED_DECLARATION = re.compile(r"^const +raceEnabled\b|^\t*raceEnabled +=", re.M)


def go_top_level_spans(code: str, path) -> list:
    """Each top-level function declaration of `code` as (start, end): the offset of its `func`,
    and the offset of the `}` closing its own body, counted forward from the first `{` of the
    declaration. `code` has been through go_code_only, so no brace of a comment, a string or a
    rune literal is counted, and a one-line body ends on its own line rather than running to the
    next closing brace in column 0. A declaration with no body - no `{` before the next
    declaration, as an assembly stub has - has no span, so nothing is attributed to it. A
    declaration whose braces never balance raises: the rest of the file is not its body, and a
    file this cannot parse must make ci-filters red rather than be guessed at."""
    starts = [m.start() for m in GO_TOP_FUNC.finditer(code)]
    spans = []
    for i, start in enumerate(starts):
        limit = starts[i + 1] if i + 1 < len(starts) else len(code)
        opened = code.find("{", start, limit)
        if opened < 0:
            continue
        depth = 0
        for brace in GO_BRACE.finditer(code, opened):
            depth += 1 if brace.group() == "{" else -1
            if depth == 0:
                spans.append((start, brace.start()))
                break
        else:
            raise ValueError(f"{path}:{code.count(chr(10), 0, start) + 1}: the braces of this top-level "
                             "declaration never balance, so ci_job_reads.py cannot find where its body ends; "
                             "the file is not one race_impossible_tests_of() can read")
    return spans


globals().update(load_gate_files(globals(), symbols=("TEXT_CHECK_TESTS",),
                                 paths=(".github/ci-gates/text-checks.py",)))

globals().update(load_gate_files(globals(), symbols=("CLAIM_MODEL_TESTS",),
                                 paths=(".github/ci-gates/envoy-go-claim-model.py",)))
# Every file whose tests a job of their own runs by name, and which therefore names no test of the
# plain step: the text-check job's and the claim model job's.
BY_NAME_TESTS = {**TEXT_CHECK_TESTS, **CLAIM_MODEL_TESTS}


def by_name_list(path: Path) -> str:
    return "CLAIM_MODEL_TESTS" if path.as_posix() in CLAIM_MODEL_TESTS else "TEXT_CHECK_TESTS"


def by_name_job(path: Path) -> str:
    return "the envoy-go-claim-model job" if path.as_posix() in CLAIM_MODEL_TESTS else "the text-check job"


globals().update(load_gate_files(globals(), symbols=("PG_STAT_STATEMENTS_TESTS", "PG_STAT_STATEMENTS_URL"),
                                 paths=(".github/ci-gates/envoy-go.py",)))


def pg_stat_statements_packages() -> dict:
    packages = {}
    for path, names in PG_STAT_STATEMENTS_TESTS.items():
        under = Path(path).parent.relative_to(ENVOY).as_posix()
        packages[under] = packages.get(under, set()) | names
    return packages


def race_impossible_tests_of(path: Path) -> set:
    """The tests of one _test.go file that only a plain run covers: every test of a file the race
    build does not compile (`//go:build !race`), and every test whose body reads raceEnabled, the
    constant behind which a test runs smaller under the detector, so the plain run is its full-size
    one. The constant's own declaration, and any mention of it in a comment or a string, count for
    nothing. Raises on a //go:build that names race in a form this does not read, on a file whose
    braces go_top_level_spans() cannot balance, and on a raceEnabled no top-level test encloses:
    the read is attributed to the top-level function whose body - its own, up to the brace that
    closes it - holds it, and only when that function is itself a test, so a read in a helper,
    at package level or in a function literal outside any declaration - which a later test may be
    the one caller of - makes ci-filters red rather than giving a test that does not run smaller
    the plain run and dropping the one that does. A file BY_NAME_TESTS names is the exception:
    it names no test here, since a job of its own runs its tests by name (the text-check job, or
    the claim model's), and it is refused unless it carries the tag and its tests are exactly the
    names that list holds for it. A file PG_STAT_STATEMENTS_TESTS names keeps its tests here, and
    is refused on the same two counts, since race_impossible_script() runs the names that list
    holds on another Postgres."""
    text = path.read_text()
    found = GO_BUILD_LINE.search(text)
    constraint = found.group(1) if found else ""
    if constraint not in ("", "race", "!race") and re.search(r"\brace\b", constraint):
        raise ValueError(f"{path}: `//go:build {constraint}` names race in a form ci_job_reads.py does not read; "
                         "teach race_impossible_tests_of() the form, or the plain step loses the file's tests")
    exempt = BY_NAME_TESTS.get(path.as_posix())
    if exempt is not None and constraint != "!race":
        raise ValueError(f"{path}: {by_name_list(path)} leaves this file's tests out of the plain step because "
                         f"{by_name_job(path)} runs them by name, but the file does not carry `//go:build !race`, "
                         "so the race build still compiles and runs them; restore the tag, or drop the row")
    preloaded = PG_STAT_STATEMENTS_TESTS.get(path.as_posix())
    if preloaded is not None and constraint != "!race":
        raise ValueError(f"{path}: PG_STAT_STATEMENTS_TESTS runs this file's tests in the plain step on a Postgres "
                         "that preloads pg_stat_statements, but the file does not carry `//go:build !race`, so the "
                         "plain step does not run them; restore the tag, or drop the row")
    # A file the race build compiles and that nowhere writes raceEnabled, in code or in a comment,
    # names no test here and refuses nothing, so it never reaches the blanking pass below. That is
    # almost every file of the lane: 610 of them, 10.9 MB, which this guard takes from 3.0 s to
    # 0.56 s on each import of this module, one per check-ci-filters.sh run and five more per run
    # of its test.
    if constraint != "!race" and not RACE_ENABLED.search(text):
        return set()
    code = go_code_only(text)
    # A file the race build alone compiles has no test a plain run can name, so every raceEnabled
    # of it but the declaration is unattributable, as the empty list below makes it.
    tests = [] if constraint == "race" else [(m.start(), m.group(1)) for m in GO_TEST_FUNC.finditer(code)
                                             if m.group(1) != "TestMain"]
    names = {name for _, name in tests} if constraint == "!race" else set()
    enclosing = dict(tests)
    spans = go_top_level_spans(code, path)
    # Each declaration's own line, read from the declaration rather than from the use, so a file
    # that declares the constant and also reads it in a test has that read attributed, not passed
    # over.
    declarations = [(m.start(), code.find("\n", m.start())) for m in RACE_ENABLED_DECLARATION.finditer(code)]
    for use in RACE_ENABLED.finditer(code):
        if any(start <= use.start() < (len(code) if end < 0 else end) for start, end in declarations):
            continue
        holder = next((start for start, end in spans if start <= use.start() <= end), None)
        if holder not in enclosing:
            raise ValueError(f"{path}:{code.count(chr(10), 0, use.start()) + 1}: raceEnabled is read where no "
                             "top-level test encloses it, so ci_job_reads.py cannot say which test runs smaller "
                             "under the detector; move the read into the test that runs smaller for it, or teach "
                             "race_impossible_tests_of() the idiom")
        names.add(enclosing[holder])
    if exempt is not None:
        unnamed = ", ".join(sorted(names - exempt))
        stale = ", ".join(sorted(exempt - names))
        if unnamed or stale:
            raise ValueError(f"{path}: {by_name_list(path)} does not name this file's tests exactly - "
                             f"in the file and not in the list: {unnamed or 'none'}; in the list and not in the "
                             f"file: {stale or 'none'}. A test {by_name_job(path)} does not run by name "
                             "belongs in the plain step, so name it in both places or in neither")
        return set()
    if preloaded is not None and names != preloaded:
        raise ValueError(f"{path}: PG_STAT_STATEMENTS_TESTS does not name this file's tests exactly - in the file "
                         f"and not in the list: {', '.join(sorted(names - preloaded)) or 'none'}; in the list and "
                         f"not in the file: {', '.join(sorted(preloaded - names)) or 'none'}. A test of the file runs "
                         "on the Postgres that preloads pg_stat_statements only where the list names it, so name it "
                         "in both places or in neither")
    return names


def race_impossible_tests(root, packages=None) -> dict:
    """Per package under `root`, in the order `packages` lists them, the tests only a plain run
    covers (race_impossible_tests_of). `packages` is each (path under `root`, directory) to read,
    and the envoy lane's (race_lane_packages) when it is not given. A package that has none is left
    out. A file BY_NAME_TESTS or PG_STAT_STATEMENTS_TESTS names under `root` that this walk never
    reads is refused: the row would otherwise go on exempting a file that has moved out of the lane,
    or been deleted, and say nothing."""
    found, read = {}, set()
    for under, directory in race_lane_packages(root) if packages is None else packages:
        names = set()
        for path in sorted(directory.glob("*_test.go")):
            read.add(path.as_posix())
            names |= race_impossible_tests_of(path)
        if names:
            found[under] = names
    gone = sorted(f for f in BY_NAME_TESTS if f.startswith(f"{root}/") and f not in read)
    if gone:
        raise ValueError(f"{', '.join(sorted({by_name_list(Path(f)) for f in gone}))} names {', '.join(gone)}, "
                         f"which the lane's walk of {root} does not read: the file moved out of the lane or is "
                         "gone, and its row now exempts nothing; follow the file, or drop the row")
    gone = sorted(f for f in PG_STAT_STATEMENTS_TESTS if f.startswith(f"{root}/") and f not in read)
    if gone:
        raise ValueError(f"PG_STAT_STATEMENTS_TESTS names {', '.join(gone)}, which the lane's walk of {root} does "
                         "not read: the file moved out of the lane or is gone, and its row now runs nothing on the "
                         "Postgres that preloads pg_stat_statements; follow the file, or drop the row")
    return found


def race_impossible_script(packages, preloaded=None, pool=None) -> str:
    """A plain run of the tests the detector makes impossible: one `go test` per package
    of `packages` (race_impossible_tests), each naming that package's own tests, anchored and
    sorted, in its -run, under a 10-minute timeout. A package of CLEANUP_DETECTOR_PACKAGES runs
    under the cleanup detector, with -v and the verbose gotestsum format so the job log shows
    the document service's TestMain count of services left alive and the xid window rig's logs
    of which branch a load test reached (xid_window_load_linux_test.go,
    xid_window_ownps_linux_test.go), as the job previously did for the package's plain run
    under the detector. `preloaded` maps a package to its tests that run on PG_STAT_STATEMENTS_URL
    (pg_stat_statements_packages): they have their own `go test` with DISPATCH_TEST_DATABASE_URL
    naming that Postgres.

    `pool` is the path to the harness pool from the step's working directory. Pass it when none
    of the tests holds a bound on the wall clock, so the commands can run beside each other.
    The pool's wait is the step's verdict and names each command that failed.
    """
    preloaded = preloaded or {}
    lines = []
    for under, names in packages.items():
        own = names & preloaded.get(under, set())
        detector = under in CLEANUP_DETECTOR_PACKAGES
        for selected, database in ((names - own, ""), (own, f"DISPATCH_TEST_DATABASE_URL='{PG_STAT_STATEMENTS_URL}' ")):
            if selected:
                name = "race-impossible-" + under.replace("/", "-")
                if database:
                    name += "-pg-stat"
                start = f"{pool} start {name} " if pool else ""
                lines.append(f"{database}{CLEANUP_DETECTOR + ' ' if detector else ''}{start}"
                             f"{gotestsum_prefix(name, verbose=detector)}{' -v' if detector else ''} -count=1 -timeout 10m "
                             f"-run '^({'|'.join(sorted(selected))})$' ./{under}")
    if pool:
        lines.append(f"exec {pool} wait")
    return "\n".join(lines)


globals().update(load_gate_files(globals(), symbols=("RACE_IMPOSSIBLE_ALONE_PREFIX", "RACE_IMPOSSIBLE_ALONE_PACKAGES",
                                                   "RACE_IMPOSSIBLE_ALONE_TESTS"),
                                 paths=(".github/ci-gates/envoy-go.py",)))


def race_impossible_alone(under, name):
    return (name.startswith(RACE_IMPOSSIBLE_ALONE_PREFIX) or under in RACE_IMPOSSIBLE_ALONE_PACKAGES
            or name in RACE_IMPOSSIBLE_ALONE_TESTS.get(under, ()))


globals().update(load_gate_files(globals(), symbols=("RACE_IMPOSSIBLE_ALL",),
                                 paths=(".github/ci-gates/envoy-go.py",)))
# A name RACE_IMPOSSIBLE_ALONE_TESTS holds that the run does not hold would move nothing and say
# nothing: refused, as is a package of RACE_IMPOSSIBLE_ALONE_PACKAGES the run has no test of.
_alone_gone = ([f"{under} {name}" for under, names in RACE_IMPOSSIBLE_ALONE_TESTS.items() for name in names
                if name not in RACE_IMPOSSIBLE_ALL.get(under, set())]
               + [under for under in RACE_IMPOSSIBLE_ALONE_PACKAGES if under not in RACE_IMPOSSIBLE_ALL])
if _alone_gone:
    raise ValueError(f"RACE_IMPOSSIBLE_ALONE_TESTS and RACE_IMPOSSIBLE_ALONE_PACKAGES name {', '.join(_alone_gone)}, "
                     f"which the plain run the race build cannot make does not hold: follow the test, or drop the row")


def daemon_race_packages() -> list:
    found = []
    for under in DAEMON_RACE_PACKAGES:
        directory = Path(DAEMON) / under
        if not directory.is_dir():
            raise ValueError(f"the daemon-go race step names {under}, which is no directory under {DAEMON}")
        found.append((under, directory))
    return found









RUN_SERVER = "packages/dispatch/e2e/run-server.sh"
BUILD_BINARIES = "docs/site/scripts/build-binaries.sh"
DISPATCH_SERVER_BUILD = "flock ./.dispatch-e2e.lock go build -o ./dispatch-e2e ./cmd/dispatch"
# The commands of the real broker's harness rows, and the Dispatch server with them: the
# binaries job of dispatch-browser.yaml builds them all, since the shard and alone jobs run
# them in a container and so run no go command of their own (that file says why).
BROKER_PKGS = ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./internal/cipher/ciphertest/requestseed"]
# The bus the alone job's chromium-bus leg starts for its stack (packages/dispatch/e2e/harness-bus.ts),
# built in the same job for the same reason.
BUS_PKGS = ["./internal/testnats/cmd/natsd"]
# The steps of .github/workflows/dispatch-browser.yaml this table cites by name.
BROWSER_BINARIES_STEP = "Build the binaries the browser suite runs"
BROWSER_BINARIES_SCRIPT = """\
mkdir -p "$RUNNER_TEMP/dispatch-e2e-bin"
CGO_ENABLED=0 go build -ldflags='-s -w' -o "$RUNNER_TEMP/dispatch-e2e-bin/" ./cmd/dispatch ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed ./internal/testnats/cmd/natsd
CGO_ENABLED=0 go build -ldflags='-s -w' -o "$RUNNER_TEMP/dispatch-e2e-bin/broker" ./cmd/cipherd"""
BROWSER_DASHBOARD_STEP = "Build dispatch dashboard"
# The steps that read the stacks' connection limit before a browser step starts its stacks
# (e2e/harness-postgres.ts takes it as DISPATCH_E2E_PG_CONNECTIONS): the binaries job's, for the
# shard and alone jobs, whose containers have no Go, and the visual, multiprocess, embedder and
# two-build jobs' own, outside their browser steps' budgets. One script; a name per job, since the
# check finds a step by name across the workflow. Pinned whole, since `go run` is not a form the
# simple form reduces.
BROWSER_CONNECTIONS_STEP = "Read the connections each stack's Postgres must allow"
BROWSER_VISUAL_CONNECTIONS_STEP = "Read the connections the visual stack's Postgres must allow"
BROWSER_MP_CONNECTIONS_STEP = "Read the connections the multiprocess stack's Postgres must allow"
BROWSER_EMBEDDER_CONNECTIONS_STEP = "Read the connections the embedder stack's Postgres must allow"
BROWSER_CONNECTIONS_SCRIPT = """\
connections=$(go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"; exit 1; }
echo "connections=$connections" >> "$GITHUB_OUTPUT\""""
# ci-caches.yaml's fill of the go-browser-binaries family, which rule 25 of check-ci-filters.sh
# holds: each entry is (the fill's job, the workflow and the job whose restore it fills, the
# directory both run in, and the step pairs, each (the reader's step, the fill's step, the text
# both run)). The texts are the ones the binaries job's own Exact entries (the dispatch_browser
# gate's pinned_step calls below) pin, so the fill and the job run one text, which the cache keys
# of the objects both make are computed from.
BINARIES_FILL_JOB = "browser-binaries"
BINARIES_FILLS = [(BINARIES_FILL_JOB, BROWSER_SITE, BROWSER_BINARIES, ENVOY, [
    (BROWSER_BINARIES_STEP, f"{BROWSER_BINARIES_STEP}, as the binaries job does", BROWSER_BINARIES_SCRIPT),
    (BROWSER_CONNECTIONS_STEP, f"{BROWSER_CONNECTIONS_STEP}, as the binaries job does", BROWSER_CONNECTIONS_SCRIPT),
])]
BROWSER_SHARD_SPECS = "Browser-test dispatch dashboard (shard ${{ matrix.shard }} of ${{ strategy.job-total }})"
BROWSER_ALONE_SPECS = "Browser-test dispatch dashboard (${{ matrix.project }})"
BROWSER_MP_SPECS = "Browser-test dispatch dashboard against two server processes"
BROWSER_MP_SIGNIN = "Browser-test a sign-in across two server processes"
# The multiprocess job's two-builds rows against the previous release's web dist, and the steps that
# resolve, build and pair that release before them.
BROWSER_MP_TWO_BUILDS = "Browser-test the two-builds rows against the previous release's dashboard"
BROWSER_MP_RESOLVE = "Resolve the previous build's commit"
BROWSER_MP_PREVIOUS = "Build the previous build"
BROWSER_MP_RETENTION = "Find the retention pair the roll rows need"
BROWSER_EMBEDDER_SPECS = "Browser-test the bar's two tiers against a counting embedder"
BROWSER_MP_BUILD = "Build the Dispatch server"
BROWSER_EMBEDDER_BUILD = "Build the Dispatch server for the embedder lane"
BROWSER_MERGE_STEP = "Merge the legs' blob reports into one report"
BROWSER_SELECT_STEP = "Take the newest attempt of each leg's blob report"
BROWSER_READ_ONE_STEP = "Reading one, the rows"
# The merge job's three other readings and its verdict, each a step running a script of its own.
BROWSER_READ_TWO_STEP = "Reading two, the flake rate"
BROWSER_READ_THREE_STEP = "Reading three, the leg exits with no failed row"
BROWSER_READ_FOUR_STEP = "Reading four, the row durations"
BROWSER_VERDICT_STEP = "Fail when a leg failed or the merged report holds a failed row"
BROWSER_BLOBS_REFUSED_STEP = "Report a refused blob download as a refused read"
BROWSER_PG_STEP = "Read the lanes' PostgreSQL and time its provider"
BROWSER_WAIT_STORE_STEP = "Wait for the S3-compatible server"
BROWSER_STORE_CHECK_STEP = "Check that no write grew the file store"
# One name, two steps: the shard job's and the alone job's second read of the binaries artifact.
BROWSER_FETCH_STEP = "Download the binaries again, after a first attempt that did not complete"
BROWSER_DASHBOARD_FETCH_STEP = "Download the dashboard again, after a first attempt that did not complete"
# One name, two steps: the shard job's and the alone job's, each running a script of its own,
# since the shard job's machine also runs the file store whose log that job collects.
BROWSER_RECORD_STEP = "What the run left behind"
# The visual job's own step, which runs e2e/visual-run.sh: that script seeds on the host, where
# `packages/dispatch/e2e/run-server.sh#go build` of the Dispatch server has already run, and then runs Playwright
# in the pinned container. That build compiles ./cmd/dispatch, which the multiprocess job's
# pinned build step in the gate below names already, so this job adds no command of its own.
BROWSER_VISUAL_SPECS = "Browser-test dispatch dashboard against its baselines"
# The steps that run the browser suite, named together wherever a Run or a read cites the
# whole suite: one list, so a step renamed above reaches every citation of it. It is declared
# here, below their names, rather than beside the first of them.
BROWSER_SUITE_STEPS = (
    f"{at_browser(BROWSER_SHARD_SPECS)}, {at_browser(BROWSER_ALONE_SPECS, BROWSER_ALONE)}, "
    f"{at_browser(BROWSER_MP_TWO_BUILDS, BROWSER_MP)}, "
    f"{at_browser(BROWSER_MP_SPECS, BROWSER_MP)}, {at_browser(BROWSER_MP_SIGNIN, BROWSER_MP)}, "
    f"{at_browser(BROWSER_EMBEDDER_SPECS, BROWSER_EMBEDDER)} and "
    f"{at_browser(BROWSER_VISUAL_SPECS, BROWSER_VISUAL)}"
)
# The step that waits for the script harnesses a job queued through .github/scripts/harness-pool.sh
# and is the verdict on them; envoy-go-checks, the test job and envoy-session-stall each have one.
HARNESS_POOL_WAIT_STEP = "Wait for the script harnesses and judge them"
# The two steps that open and close a job's CPU record, in each Go job of ENVOY_GO_FILE and in
# envoy-go-checks (.github/ci-notes/ci-job-envoy-go.md#the-cpu-time-of-each-envoy-go-test-binary).
GO_CPU_START = "Record the runner's facts and start its CPU sample"
GO_CPU_REPORT = "Report the CPU time of each test binary"


def go_cpu_reads(job, workflow=""):
    """The CPU record's two actions, and the script both run, in `job`'s two steps of them."""
    start, report = at(job, GO_CPU_START, workflow), at(job, GO_CPU_REPORT, workflow)
    return reads(
        (".github/actions/go-cpu-start/**", start),
        (".github/actions/go-cpu-report/**", report),
        (".github/scripts/go-cpu-runner.py", f"{start} and {report} run it through their actions"),
    )


EDITED_MIGRATIONS_BASE = ".github/scripts/edited-migrations-base.sh"
globals().update(load_gate_files(globals(), symbols=("GUIDES_STEP",),
                                 paths=(".github/ci-gates/tooling-checks.py",)))
TOOL_FAULT_STEP = "Start the fault in front of GitHub's release assets"
# Both jobs name their report step alike, so one constant cites it in both gates.
TOOL_REPORT_STEP = "Report what this job ran on"
globals().update(load_gate_files(globals(), symbols=("SESSIONS_JOB",),
                                 paths=(".github/ci-gates/sessions-script.py",)))

# ------------------------------------------------- the test job's script harnesses, one gate each
# Each `*.test.sh` step of the test job tests one script of this repository, and runs behind a
# filter of its own naming that harness and that script, which the step reads out of the changes
# job's one list of the filters that matched (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates).
# Before this table one pattern, `.github/scripts/*`, stood for all of them on the job's own
# filter, so a change to any one script ran every harness - and, while the daemon's Go suite was
# in the same job, 1,083 s (median) of Go tests with them (dispatch://INFRA-1413). The job's
# filter now takes what these gates read, as it takes every step gate's reads
# (ci_filter_coverage.gate_read_sets), so a change to a harness or its subject selects the job
# and exactly that step's filter is in the list it reads.
#
# Every harness sources test-lib.sh for its `check`, `is` and `summary`, so each of those gates
# reads it and a change to it runs them all.
SCRIPTS = ".github/scripts"
TEST_LIB = f"{SCRIPTS}/test-lib.sh"


def harness(filter, step, harness_script, subjects, lib=True):
    """A gate for one harness step of the test job: the harness itself, test-lib.sh where the
    harness sources it, and `subjects`, the (path, why) pairs of what else that step reads - the
    script it tests first among them. The gate is the step's, so its `if:` must read this filter
    out of the list and no other (rule 2)."""
    entries = [(harness_script, at("test", step))]
    if lib:
        entries.append((TEST_LIB, f"{harness_script} sources it for check/is/summary"))
    return gate(filter, "test", step=step,
                reads=reads(*entries, *subjects))




globals().update(load_gate_files(globals(), symbols=("GUIDE_LAYOUT_READS",),
                                 paths=(".github/ci-gates/tooling-checks.py",)))

# docs-pages.yaml builds and publishes main's site in a workflow of its own (its header says why),
# so its on.push.paths stands in for the docs filter on main.
PUSH_WORKFLOWS = {name: path for fragment in load_gate_files({}, metadata=("PUSH_WORKFLOWS",))[0]
                  for name, path in fragment.items()}


def browser_gate(filter, job):
    """The gate of ci.yaml's dispatch-browser or dispatch-browser-pr job, two of ci.yaml's three
    callers of dispatch-browser.yaml (dispatch-references is the third). Every caller runs the
    same file, whose jobs carry ids of their own rather than one named for any caller, so each job
    of it runs under every caller (ci_filter_coverage.called_job_owners) and each gate reads all
    of it, the jobs a lane skips by its `lane` input among them: which jobs run is a literal each
    caller passes, not a gate."""
    # The browser suite, every row of it: the binaries job, the shard legs, the three `-alone`
    # projects and the bus project's leg, the two-process job, the visual job and the merge job,
    # all in dispatch-browser.yaml, which ci.yaml's dispatch-browser, dispatch-browser-pr and
    # dispatch-references jobs and the nightly call (at_browser cites their steps).
    #
    # ci_filter_coverage.py's check_table reads a gate whose ci.yaml job calls a local workflow
    # over the jobs of that workflow, so dispatch-browser.yaml's go commands, `env:` blocks and
    # `shell:` keys are held here exactly as a job's own steps are: the binaries job's build
    # step and the multiprocess job's are the exact entries below, and a name outside
    # ENV_ALLOWED, or a `shell:`, in either job or in the file around it drops that step out of
    # the check's reduction, which then counts it as reading every Go file of the repository.
    # The gate keeps `workflow=CI`, as the docs gate does and for the same reason:
    # dispatch-browser.yaml carries job ids of its own (binaries, shard, alone, multiprocess,
    # merge) rather than one named for the caller, so ci.yaml is the file that holds a job named
    # for the caller, and each citation names the browser job it is in.
    #
    # This gate lists no script Run, and cannot: a Run pinned to a script's text is reduced only
    # where nothing around the ci.yaml job can move what the script compiles, and around_job
    # reads that over every job of the called workflow. The shard and alone jobs run in a
    # container (dispatch://INFRA-1443), which shell_reason counts as exactly such a thing, so a
    # script Run here would fall to reading every Go file of the repository. It costs this
    # filter nothing. Those two jobs run no go command at all - run-server.sh and run-broker.sh
    # execute the binaries the first entry below builds - and the scripts the multiprocess job
    # and the visual job still start compile closures this filter already carries:
    # run-server.sh, which both of them start, builds ./cmd/dispatch, which the multiprocess
    # job's own pinned build step below names, and run-signin-issuer.sh builds
    # ./cmd/dev-oidc-issuer, which that first entry names. No job's e2e/harness-postgres.ts runs
    # a go command in CI: each job that starts stacks there hands it the connection limit that
    # a pinned step below reads.
    gate_ = gate(filter, job, exact=[
        # The commands the shard and alone jobs' scripts run, built once in the binaries job and
        # downloaded by both: those the shard and alone jobs built before those jobs moved into a
        # container, and natsd, the bus of the alone job's chromium-bus leg. This is the closure
        # that build compiles and no other. The step names an output (-o) and pins
        # CGO_ENABLED on the line, neither of which the simple form reduces, so the step is
        # pinned whole; the Run carries that CGO_ENABLED, since the closure go lists without
        # cgo is the one this build compiles.
        pinned_step(BROWSER_BINARIES, BROWSER_BINARIES_STEP, ENVOY, BROWSER_BINARIES_SCRIPT, [
            (ENVOY, ["./cmd/dispatch"] + BROKER_PKGS + BUS_PKGS,
             "CGO_ENABLED=0 go build of the Dispatch server, the real broker, its dev OIDC issuer, the seeding step and natsd",
             {"mode": "build", "env": {"CGO_ENABLED": "0"}}),
        ], workflow=BROWSER_SITE),
        # The stacks' connection limit, read on the host for the shard and alone jobs, whose
        # containers have no Go, and in the visual, multiprocess and embedder jobs before their
        # timed browser steps.
        *[pinned_step(job, step, ENVOY, BROWSER_CONNECTIONS_SCRIPT, [
            (ENVOY, ["./internal/dispatch/store/cmd/connections"],
             "go run ./internal/dispatch/store/cmd/connections, which prints testlimits.ServerConnections",
             {"mode": "build"}),
        ], workflow=BROWSER_SITE)
          for job, step in ((BROWSER_BINARIES, BROWSER_CONNECTIONS_STEP),
                            (BROWSER_VISUAL, BROWSER_VISUAL_CONNECTIONS_STEP),
                            (BROWSER_MP, BROWSER_MP_CONNECTIONS_STEP),
                            (BROWSER_EMBEDDER, BROWSER_EMBEDDER_CONNECTIONS_STEP))],
        # The multiprocess job builds the server once, so its two processes find it current and
        # start in seconds rather than waiting out run-server.sh's own build in each boot wait.
        # The line has an `-o`, which is no form this check reduces, so the entry pins the whole
        # script and names the one package it compiles - which is the closure run-server.sh
        # compiles in that same job.
        pinned_step(BROWSER_MP, BROWSER_MP_BUILD, ENVOY, "go build -o ./dispatch-e2e ./cmd/dispatch", [
            (ENVOY, ["./cmd/dispatch"], "go build -o ./dispatch-e2e ./cmd/dispatch", {"mode": "build"}),
        ], workflow=BROWSER_SITE),
        # The embedder job builds it once for the same reason, and names its step for its own
        # lane because this check looks a step up by name across the workflow.
        pinned_step(BROWSER_EMBEDDER, BROWSER_EMBEDDER_BUILD, ENVOY, "go build -o ./dispatch-e2e ./cmd/dispatch", [
            (ENVOY, ["./cmd/dispatch"], "go build -o ./dispatch-e2e ./cmd/dispatch", {"mode": "build"}),
        ], workflow=BROWSER_SITE),
    ], reads=reads(
        ("packages/dispatch/**", f"{BROWSER_SUITE_STEPS} run the suite, "
         f"{at_browser(BROWSER_DASHBOARD_STEP, BROWSER_DASHBOARD)} builds the SPA the rows read, and "
         f"{at_browser(BROWSER_MERGE_STEP, BROWSER_MERGE)} merges their reports, in packages/dispatch"),
        ("packages/proof-editor/**", "build:web bundles the sources `packages/proof-editor/package.json#exports` names, and the upstream modules the tarball beside it installs"),
        # packages/contracts/src is no read of this table's either: the filter's listed block holds
        # the modules dispatch_ui's tsc programs compile and the dispatch command's bundle loads,
        # which check-ts-filters.sh writes, and ci_ts_programs.py's LISTED says why this suite
        # loads those and no other; each job's `Build contracts for dispatch e2e` step runs
        # `build:dispatch`, whose entries compile nothing outside dispatch_ui's.
        ("packages/envoy-client/bin/dispatch.ts", "`packages/dispatch/e2e/inbox-cli.e2e.ts#runDispatch` runs it through `packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry`"),
        (f"{FIX}/priority-ids.json", "`packages/dispatch/e2e/priorities.e2e.ts#idFixture` reads the shared list of the priority "
                                     "id rule's cases by path"),
        (f"{ENVOY}/internal/dispatch/pmdoc/schema/blocks.json", "`packages/dispatch/e2e/engine-reading.ts#blockSchema`"),
        (f"{ENVOY}/internal/dispatch/api/testdata/visual-shot-reads.json",
         "read at module load by packages/dispatch/e2e/visual-guard.ts (SHOT_READS_FILE), which "
         f"e2e/visual.e2e.ts and e2e/visual-guard.e2e.ts import: {at_browser(BROWSER_VISUAL_SPECS, BROWSER_VISUAL)} "
         f"holds each visual row's reads and live views to it, and {at_browser(BROWSER_SHARD_SPECS)} runs the guard's own row"),
        ("packages/contracts/schemas/dispatch-openapi.json",
         "read at module load by packages/dispatch/e2e/visual-guard.ts (OPENAPI_FILE), which "
         f"e2e/visual.e2e.ts and e2e/visual-guard.e2e.ts import: {at_browser(BROWSER_VISUAL_SPECS, BROWSER_VISUAL)} "
         "resolves each visual row's read to the route the table serves it by"),
        (f"{ENVOY}/internal/dispatch/pmdoc/testdata/fixtures.json", "read at `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts#pmdocFixtures` and `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts#TABLE_PATH`, from the new URL TABLE_PATH holds, in the module the browser rows of the seven markdown parity families it holds import; the web unit tests that read the same table run in dispatch-ui, which declares it too"),
        (f"{ENVOY}/internal/dispatch/api/testdata/text-refusals.json", "read at `packages/dispatch/e2e/artifact-dry-run.e2e.ts#rows` and `packages/dispatch/e2e/artifact-dry-run.e2e.ts#textRefusalsFile`, from the new URL textRefusalsFile holds, for that spec's rows, which are the list's rows in each combination the spec runs"),
        (f"{ENVOY}/scripts/build-dispatch-build.sh",
         f"{at_browser(BROWSER_MP_RESOLVE, BROWSER_MP)} resolves the previous release with it, the "
         f"restore after it keys that release's entry on its hash, and "
         f"{at_browser(BROWSER_MP_PREVIOUS, BROWSER_MP)} builds the release whose web dist "
         f"{at_browser(BROWSER_MP_TWO_BUILDS, BROWSER_MP)} serves as B; "
         f"`packages/dispatch/e2e/tools/retention-pair.ts#defaultBuilder`, which "
         f"{at_browser(BROWSER_MP_RETENTION, BROWSER_MP)} runs, builds each candidate with it"),
        ("packages/dispatch/e2e/tools/retention-pair.ts",
         f"{at_browser(BROWSER_MP_RETENTION, BROWSER_MP)} runs it for the retention build "
         f"{at_browser(BROWSER_MP_TWO_BUILDS, BROWSER_MP)} rolls over where the given pair lacks a witness"),
        ("scripts/e2e/lib/held-port.py", "`packages/dispatch/e2e/run-server.sh#held_port` holds each stack's server port through it"),
        (f"{ENVOY}/scripts/lib/pg-url.sh", "`packages/dispatch/e2e/run-broker.sh#$e2e_dir/../../envoy/scripts/lib/pg-url.sh` sources it, and `packages/dispatch/e2e/harness-listeners.ts#realBrokerListeners` "
                                           f"starts that script in a one-process run on the fake broker: {at_browser(BROWSER_SHARD_SPECS)} and "
                                           f"{at_browser(BROWSER_ALONE_SPECS, BROWSER_ALONE)}"),
        (".github/scripts/install-frozen-bun.sh", at_browser("Run bun install --frozen-lockfile", BROWSER_DASHBOARD)),
        (".github/scripts/dispatch-browser-samples.sh",
         f"{at_browser(BROWSER_SHARD_SPECS)} and {at_browser(BROWSER_ALONE_SPECS, BROWSER_ALONE)} "
         "start it and read its two summaries"),
        (".github/scripts/dispatch-browser-postgres.sh",
         f"{at_browser(BROWSER_PG_STEP)} and {at_browser(BROWSER_PG_STEP, BROWSER_ALONE)} "
         "run it for the reading of the image's PostgreSQL their stacks start"),
        (".github/scripts/dispatch-browser-latest-blobs.sh", at_browser(BROWSER_SELECT_STEP, BROWSER_MERGE)),
        (".github/scripts/dispatch-browser-fetch-artifact.sh",
         f"{at_browser(BROWSER_FETCH_STEP)} and {at_browser(BROWSER_FETCH_STEP, BROWSER_ALONE)} retry the binaries; "
         + ", ".join(at_browser(BROWSER_DASHBOARD_FETCH_STEP, job) for job in
                     (BROWSER_SHARD, BROWSER_ALONE, BROWSER_MP, BROWSER_EMBEDDER, BROWSER_VISUAL))
         + " retry the dashboard when the first download did not complete"),
        (".github/scripts/dispatch-browser-run-reads.sh",
         f"{at_browser(BROWSER_READ_ONE_STEP, BROWSER_MERGE)} runs its jobs mode over this run's "
         f"own attempt's jobs, and {at_browser(BROWSER_BLOBS_REFUSED_STEP, BROWSER_MERGE)} its "
         "blobs-refused mode, which prints the line for a blob download actions/download-artifact "
         "could not complete"),
        (".github/scripts/dispatch-browser-wait-for-store.sh",
         f"{at_browser(BROWSER_WAIT_STORE_STEP)} runs it to wait for the file store the step "
         "before it started, which it grows one collection of before any write, makes a bucket in, "
         "writes, reads back and deletes one object in, and checks no write grew"),
        (".github/scripts/dispatch-browser-shard-suite.sh",
         f"{at_browser(BROWSER_SHARD_SPECS)} runs it for this leg's share of the lane's row time"),
        (".github/scripts/dispatch-browser-shard-record.sh",
         f"{at_browser(BROWSER_RECORD_STEP)} runs it to print and collect the file store's log "
         "and the stacks' own logs"),
        (".github/scripts/dispatch-browser-alone-suite.sh",
         f"{at_browser(BROWSER_ALONE_SPECS, BROWSER_ALONE)} runs it for this leg's one "
         "unsharded project"),
        (".github/scripts/dispatch-browser-alone-record.sh",
         f"{at_browser(BROWSER_RECORD_STEP, BROWSER_ALONE)} runs it to print and collect the "
         "stack's own logs, there being no file store on that machine"),
        (".github/scripts/dispatch-browser-visual-suite.sh",
         f"{at_browser(BROWSER_VISUAL_SPECS, BROWSER_VISUAL)} runs it for the stack and the "
         "e2e/visual-run.sh the comparison against the baselines needs"),
        (".github/scripts/dispatch-browser-merge-reports.sh",
         f"{at_browser(BROWSER_MERGE_STEP, BROWSER_MERGE)} runs it to join the legs' blob "
         "reports into the one HTML and JSON report of the run"),
        (".github/scripts/dispatch-browser-reading-rows.sh",
         f"{at_browser(BROWSER_READ_ONE_STEP, BROWSER_MERGE)} runs it for the rows each leg's "
         "log printed against the rows the merged report holds, for the legs that owed a "
         "blob report and uploaded none, and for the shard legs' row lists held against each other"),
        (".github/scripts/dispatch-browser-reading-flake-rate.sh",
         f"{at_browser(BROWSER_READ_TWO_STEP, BROWSER_MERGE)} runs it for the count and the "
         "percentage of the rows that passed on a retry"),
        (".github/scripts/dispatch-browser-reading-leg-exits.sh",
         f"{at_browser(BROWSER_READ_THREE_STEP, BROWSER_MERGE)} runs it to name every leg that "
         "concluded anything but success beside what its own blob report holds"),
        (".github/scripts/dispatch-browser-reading-row-durations.sh",
         f"{at_browser(BROWSER_READ_FOUR_STEP, BROWSER_MERGE)} runs it for the row count, the "
         "median and the 95th percentile of each layer's passing rows"),
        (".github/scripts/dispatch-browser-verdict.sh",
         f"{at_browser(BROWSER_VERDICT_STEP, BROWSER_MERGE)} runs it to fail the job on an "
         "upstream result that is neither success nor skipped and on a failed row in the "
         "merged report"),
        (".github/scripts/gh-read.sh",
         "`.github/scripts/dispatch-browser-run-reads.sh#$script_dir/gh-read.sh` sources it, so the merge job's read of its own attempt's "
         "jobs takes its retry ladder, and the blobs-refused mode makes no request"),
        (f"{ENVOY}/internal/tests3/one-collection.sh",
         f"`.github/scripts/dispatch-browser-wait-for-store.sh#packages/envoy/internal/tests3/one-collection.sh`, which {at_browser(BROWSER_WAIT_STORE_STEP)} runs, "
         f"and {at_browser(BROWSER_STORE_CHECK_STEP)} run it on the file store the shard job starts"),
        # The container the shard and alone jobs run in, and what decides which bytes it is.
        # No step reads these three: the `container:` key does, before the first step runs, so
        # the citation is the two jobs that carry that key rather than a step of either.
        (".github/ci-images.yaml",
         "dispatch-browser.yaml's shard and alone jobs run in the image at the digest the "
         "one `built:` row of this file carries, so a row that moves moves what those two jobs "
         "run inside"),
        (".github/docker/browser.Dockerfile",
         "the Dockerfile that image is built from: its bytes are the browsers, their host "
         "packages and the PostgreSQL the lanes of dispatch-browser.yaml's shard and alone jobs "
         "start"),
        (".github/workflows/browser-image.yaml",
         "the build that publishes that image: its labels, platforms and action pins decide the "
         "bytes of the image dispatch-browser.yaml's shard and alone jobs pin"),
        ("scripts/third-party-notices.ts", "`packages/dispatch/web/vite.config.ts#thirdPartyNotices` (build:web writes dist/THIRD_PARTY_NOTICES.txt)"),
    ) + envoy_client_dep("imported by packages/envoy-client/bin/dispatch.ts, which "
                         "`packages/dispatch/e2e/inbox-cli.e2e.ts#runDispatch` runs")
      + setup_go(BROWSER_BINARIES, f"{ENVOY}/go.mod", BROWSER_SITE)
      + setup_go(BROWSER_MP, f"{ENVOY}/go.mod", BROWSER_SITE) + bun_job(BROWSER_SHARD, BROWSER_SITE)
      + CI_SELF + BROWSER_SITE_SELF, workflow=CI)
    # Three package trees the suite's filter named by hand before the filters were computed,
    # beyond what the gate's reads above select: both callers' filters keep them, each tree's
    # tests aside.
    return with_reads(gate_, [
        Read(f"{ENVOY}/internal/dispatch/delivery/**", f"filter {filter} held it by hand before the filters were computed", but=("**/*_test.go",)),
        Read(f"{ENVOY}/internal/dispatch/pmdoc/**", f"filter {filter} held it by hand before the filters were computed", but=("**/*_test.go",)),
        Read(f"{ENVOY}/internal/cipher/policy/**", f"filter {filter} held it by hand before the filters were computed", but=("**/*_test.go",)),
    ])


# ---------------------------------------------------------------- the gates and the rules
def with_reads(gate_, extra):
    return dataclasses.replace(gate_, reads=tuple(gate_.reads) + tuple(extra))


def refgen_api_reads(why):
    return [Read(path, why) for directory in REFGEN_API for path in files_but_tests(directory)]


def model_validation_reads(why):
    """Read the generated model inputs, including parents of deleted or renamed paths."""
    try:
        globs = Path("tests/models/reads.txt").read_text(encoding="utf-8").splitlines()
        if not globs or globs != sorted(set(globs)):
            raise ValueError("expected a sorted, nonempty list of distinct model reads")
        found = []
        for glob in globs:
            if glob == "**":
                return [Read("**", why)]
            spelling = glob.removesuffix("/**")
            parts = spelling.split("/")
            if any(part in ("", ".", "..") for part in parts):
                raise ValueError("expected a repository-relative path or directory glob")
            path = Path(spelling)
            for i, part in enumerate(parts):
                if not re.fullmatch(r"[\w. -]+", part):
                    # A glob cannot spell this component. Keep its whole safe parent directory.
                    path = Path(*parts[:i])
                    if not path.is_dir():
                        path = next(parent for parent in path.parents if parent.is_dir())
                    break
            if not path.exists():
                path = next(parent for parent in path.parents if parent.is_dir())
            if path == Path("."):
                return [Read("**", why)]
            found.append(Read(f"{path}/**" if path.is_dir() else path.as_posix(), why))
    except (OSError, ValueError, StopIteration):
        # A malformed list must not hide any input. The Go test reports the stale list.
        return [Read("**", why)]
    return found


# The sets a //ci:reads-set line of a test file names: each computed from the tree, or shared
# with gates that declare the same read, so it is written once.
READ_SETS = {
    "model_validation": model_validation_reads,
    "envoy_client_dep": envoy_client_dep,
    "refgen_api": refgen_api_reads,
}

# Each gate is a file of .github/ci-gates, each TAG_RUNS entry bound in the gate file of its tag
# step's job, and each RULES row the //ci: lines of the test file it was keyed on
# (ci_filter_sources.py). Read last, so a file of either names any helper above; the loader
# refuses a module that still binds the old tables' names, which a branch made before they moved
# keeps when it merges main.
GATES, EXCLUDED, TAG_RUNS = load_gate_files(globals())
RULES, DIRECTIVES = load_directives(list(repository_files()), READ_SETS)
