"""The Bun build steps and generated inputs of each image stage.
check-image-build-inputs.sh holds each stage's COPY lines to these tables. The script's header
says what it proves and what it leaves out.

Each entry of STAGES is (dockerfile, stage, root, step, builds):
  dockerfile  the Dockerfile, repository-relative; the repository root is its build context, as
              every workflow that builds these images gives it (`context: .`)
  stage       the stage's name, `FROM ... AS <stage>`
  root        where the stage puts the repository: a file `F` of the repository is where the build
              reads it when a COPY of the stage puts it at `<root>/F`
  step        words of the one RUN instruction of the stage that runs the build: the COPY lines of
              the stage above it are what the build can read
  builds      what the step bundles, each one of:
                ("bundle", directory, entry, args): `bun build <entry> <args>` run in `directory`
                    (repository-relative), whose metafile names every module the bundler loaded;
                    `args` repeat the step's own command where they change what it resolves (the
                    target, its conditions, the packages it leaves out)
                ("reported", directory, module, functions): each function of `module`
                    (relative to `directory`), called with a scratch directory, builds into it and
                    returns the absolute path of every file it read; for a build whose entries are
                    the build script's own constant, which a hand-kept list here would go stale on

The steps are few and kept by hand; what each build reads is derived. A new RUN that runs a Bun
build in any Dockerfile and is no step here fails the check until a row names it.

Each entry of STAGE_COPIES is (dockerfile, stage, from_stage, source, destination).
The stage must copy the exact source to the exact destination from from_stage before gen-api.ts.
"""

PI_PLUGIN_ARGS = ["--target", "bun"] + [
    word
    for package in ["@oh-my-pi/pi-ai", "@oh-my-pi/pi-coding-agent", "@oh-my-pi/pi-tui", "@oh-my-pi/pi-utils"]
    for word in ("--external", package)
]
PI_PLUGIN_NOTICES = ("bundle", ".", "scripts/third-party-notices.ts", ["--target", "bun"])

# pi-plugin-prepack.sh, which `bun pm pack` runs, builds the Envoy plugin's bundle
# (`scripts/pi-plugin-prepack.sh#bun build extensions/envoy.ts`), the dispatch command beside it
# (`packages/envoy-client/scripts/build-dispatch-cli.sh#dispatch.js`) and their notices.
PI_ENVOY_BUILDS = [
    ("bundle", "packages/pi-envoy", "extensions/envoy.ts", PI_PLUGIN_ARGS),
    ("bundle", "packages/envoy-client", "bin/dispatch.ts", ["--target", "bun"]),
    PI_PLUGIN_NOTICES,
]

PI_LEGION_BUILDS = [
    ("bundle", "packages/pi-legion", "extensions/legion.ts", PI_PLUGIN_ARGS),
    PI_PLUGIN_NOTICES,
]

# `bun scripts/build.ts --out` runs the script itself, its bundles (BUNDLE_ENTRYPOINTS, through
# buildBundles) and the Legion plugins it generates for each role (buildLegionPlugin, which reads
# the skills and the agents as files, and reports the lockfile and manifest that pin the community
# skills it copies). Both functions return what they read: tests/build-inputs.test.ts reads them
# the same way.
CLAUDE_ENVOY_BUILDS = [
    ("bundle", "packages/claude-envoy", "scripts/build.ts", ["--target", "bun"]),
    ("reported", "packages/claude-envoy", "scripts/build.ts", ["buildBundles", "buildLegionPlugin"]),
]

# The listener image's web stage builds the dashboard after generating its contract inputs.
# Vite and Bun resolve the same source files through the workspace packages' `browser` and
# `bun` export conditions. Each Web Worker the page starts with `new Worker(new URL(...))`
# is its own bundle, so each has a row. Vite also loads its config, with dependencies
# installed by `bun install`.
WEB_BUILDS = [
    ("bundle", "packages/dispatch", "web/src/main.tsx", ["--target", "browser", "--conditions", "bun"]),
    ("bundle", "packages/dispatch", "web/src/features/refs/markdown-parse.worker.ts",
     ["--target", "browser", "--conditions", "bun"]),
    ("bundle", "packages/dispatch", "web/src/features/refs/mermaid-render.worker.ts",
     ["--target", "browser", "--conditions", "bun"]),
    ("bundle", "packages/dispatch", "web/vite.config.ts", ["--target", "bun", "--packages", "external"]),
]

# Track the generator's Bun imports, without running a second emitter in this metadata check.
# The image trigger check covers the copied Go source, workspace and module manifests.
OPENAPI_GENERATOR = [
    ("bundle", "packages/contracts", "scripts/gen-api.ts", ["--target", "bun"]),
]
STAGES = [
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "/repo", "bun packages/contracts/scripts/gen-api.ts",
     OPENAPI_GENERATOR),
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "/repo", "dist/envoy.js", PI_ENVOY_BUILDS),
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "/repo", "dist/legion.js", PI_LEGION_BUILDS),
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "/repo", "scripts/build.ts --out", CLAUDE_ENVOY_BUILDS),
    ("packages/envoy/docker/Dockerfile", "web", "/repo", "bun run --cwd packages/contracts gen:go",
     [("bundle", "packages/contracts", "scripts/gen-go.ts", ["--target", "bun"])]),
    ("packages/envoy/docker/Dockerfile", "web", "/repo", "bun packages/contracts/scripts/gen-api.ts",
     OPENAPI_GENERATOR),
    ("packages/envoy/docker/Dockerfile", "web", "/repo", "bun run build:web", WEB_BUILDS),
]

STAGE_COPIES = [
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "openapi", "/out/", "packages/contracts/generated/"),
    ("packages/envoy/docker/Dockerfile", "web", "openapi", "/out/", "packages/contracts/generated/"),
]
