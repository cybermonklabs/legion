"""The image stages that run a Bun build, and what each build bundles: the table
check-image-build-inputs.sh holds each stage's COPY lines to. The script's header says what it
proves and what it leaves out.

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
"""

# The Oh My Pi packages both plugins' bundles leave out, which the build of each plugin's package
# names (`--external`, packages/pi-envoy/package.json and packages/pi-legion/package.json), and
# the notices both plugins' prepacks write (scripts/third-party-notices.ts, run with Bun).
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

# What `bun run contracts` runs with Bun, which a package script that reads a generated output runs
# first (docs/contracts.md): the command itself and the two generator scripts its register steps
# start, each with the files it imports by path. These rows leave every package out, so a workspace
# package a generator imports by name, which `scripts/contracts.ts#tsClosure` follows, is not
# followed here; no generator imports one by name. The register, the schemas the generators open
# by path and the Go the emitter steps compile are no import, so this check does not see them;
# the image trigger check reads every COPY of them.
CONTRACTS_COMMAND_BUILDS = [
    ("bundle", ".", "scripts/contracts.ts", ["--target", "bun", "--packages", "external"]),
    ("bundle", "packages/contracts", "scripts/gen-go.ts", ["--target", "bun", "--packages", "external"]),
    ("bundle", "packages/contracts", "scripts/gen-api.ts", ["--target", "bun", "--packages", "external"]),
]

# The Legion plugin's prepack runs its package's `build` (packages/pi-legion/package.json), which
# runs the contracts command first, and the same notices script.
PI_LEGION_BUILDS = CONTRACTS_COMMAND_BUILDS + [
    ("bundle", "packages/pi-legion", "extensions/legion.ts", PI_PLUGIN_ARGS),
    PI_PLUGIN_NOTICES,
]

# `bun scripts/build.ts --out` runs the script itself, its bundles (BUNDLE_ENTRYPOINTS, through
# buildBundles) and the Legion plugin it stages (buildLegionPlugin, which reads the skills and the
# agents as files). Both functions return what they read: tests/build-inputs.test.ts reads them
# the same way.
CLAUDE_ENVOY_BUILDS = [
    ("bundle", "packages/claude-envoy", "scripts/build.ts", ["--target", "bun"]),
    ("reported", "packages/claude-envoy", "scripts/build.ts", ["buildBundles", "buildLegionPlugin"]),
]

# The listener image's web stage: `build:web`, which runs the contracts command and then Vite's
# build of the dashboard. Vite resolves `@legion/contracts` and the proof editor to their sources
# (`packages/dispatch/web/vite.config.ts#alias`), which the `bun` condition gives Bun too. Each Web
# Worker the page starts with `new Worker(new URL(...))` is a bundle of its own that Bun does not
# follow from the page, so each is a row; so is the config, which Vite loads, with its packages
# left out since `bun install` puts them in place.
WEB_BUILDS = CONTRACTS_COMMAND_BUILDS + [
    ("bundle", "packages/dispatch", "web/src/main.tsx", ["--target", "browser", "--conditions", "bun"]),
    ("bundle", "packages/dispatch", "web/src/features/refs/markdown-parse.worker.ts",
     ["--target", "browser", "--conditions", "bun"]),
    ("bundle", "packages/dispatch", "web/src/features/refs/mermaid-render.worker.ts",
     ["--target", "browser", "--conditions", "bun"]),
    ("bundle", "packages/dispatch", "web/vite.config.ts", ["--target", "bun", "--packages", "external"]),
]

STAGES = [
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "/repo", "dist/envoy.js", PI_ENVOY_BUILDS),
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "/repo", "dist/legion.js", PI_LEGION_BUILDS),
    ("packages/daemon/docker/worker.Dockerfile", "plugin", "/repo", "scripts/build.ts --out", CLAUDE_ENVOY_BUILDS),
    ("packages/envoy/docker/Dockerfile", "web", "/repo", "bun run build:web", WEB_BUILDS),
]
