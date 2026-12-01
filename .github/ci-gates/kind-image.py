# The kind filter's gate on the kind-image job, whose check run is `kind / image`: what the job
# reads. Its steps are ci.yaml's own (a checkout, .github/actions/kind/image and the report), so
# the gate names ci.yaml as the file they are in and reads it itself. It runs no go command. It
# builds packages/daemon/docker/worker.Dockerfile from the repository root as worker-image.yaml's
# build does, so it reads every file that build reads: the inputs .github/ci-gates/worker-image.py
# keeps by hand for worker_image, read out of that file here, so the two lists cannot drift apart,
# but for worker-image.yaml, which runs the other build and none of this one. That file's `!`
# patterns are what the build's .dockerignore and its COPY lines leave out of those roots, and
# each Read below leaves them out too. .github/scripts/check-image-trigger-paths.sh proves the
# kind filter covers every file this build reads that its walk lists, as it proves worker_image's.
# That walk (workflow_paths.walk) passes over a symlink to a directory, and the build copies each
# link of packages/claude-envoy/skills/ with what it leads to; the filter selects those links
# because the engine's file list keeps every symlink git tracks (ci_filter_coverage.repo_files),
# and ci-router-outputs.test.sh's kind rows hold one of them. The one input
# no Dockerfile line names, scripts/daemon-contract-order.sh, which the action's contract_order
# step runs, is read here by name: that check's COMPUTED_BUILD_INPUTS keys an entry on a job of a
# workflow, and an entry for ci.yaml's kind-image would refuse every fixture router of its
# harness, whose ci.yaml has no such job. The kind job's legs are the other gate of this filter
# (.github/ci-gates/kind.py), since ci.yaml gives each job a gate of its own.
WORKER_IMAGE_GATE = ".github/ci-gates/worker-image.py"
WORKER_IMAGE_SCOPE = dict(globals())
exec(compile(Path(WORKER_IMAGE_GATE).read_text(), WORKER_IMAGE_GATE, "exec"), WORKER_IMAGE_SCOPE)
WORKER_IMAGE_PATTERNS = WORKER_IMAGE_SCOPE["EXCLUDED"].patterns
WORKER_IMAGE_LEFT_OUT = tuple(p[1:] for p in WORKER_IMAGE_PATTERNS if p.startswith("!"))
KIND_IMAGE_BUILD = at("kind-image", "./.github/actions/kind/image", CI)
GATE = gate("kind", "kind-image", workflow=CI, reads=reads(
    (".github/actions/kind/image/**", KIND_IMAGE_BUILD),
    (WORKER_IMAGE_GATE, "the worker image's inputs this gate reads out of it, the Reads below"),
    ("scripts/daemon-contract-order.sh",
     f"{KIND_IMAGE_BUILD}: its contract_order step runs it over the built commit's history, and the build "
     "links what it prints into `legion` as LEGION_CONTRACT_ORDER"),
) + CI_SELF + [
    Read(pattern, f"{KIND_IMAGE_BUILD} builds packages/daemon/docker/worker.Dockerfile from the repository root, "
                  f"whose .dockerignore, COPY, ADD and bind mounts read it ({WORKER_IMAGE_GATE})",
         but=WORKER_IMAGE_LEFT_OUT)
    for pattern in WORKER_IMAGE_PATTERNS
    if not pattern.startswith("!") and pattern not in (".github/workflows/worker-image.yaml", WORKER_IMAGE_GATE, CI)
])
