import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, relative, resolve, sep } from "node:path"
import { gitBinary } from "@legion/test-fixtures/version-control-tools"
import type { BuildReads } from "../scripts/build"
import { inside } from "../scripts/inside"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")

/** `command` run in `cwd`; its stdout, or an error naming the command and its stderr when it fails. */
async function run(command: string[], cwd: string, env?: Record<string, string>): Promise<string> {
  const child = Bun.spawn(command, {
    cwd,
    ...(env === undefined ? {} : { env }),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  if (exitCode !== 0) {
    throw new Error(`${command.join(" ")} exited ${exitCode}: ${stderr.trim()}`)
  }
  return stdout
}

/** Where scripts/build.ts --out writes the record of what the build read when --reads names this
 *  file. bun_test_build_inputs puts there the record of //packages/claude-envoy:built, the build of
 *  the tree it tests. */
const buildReads = join(packageRoot, ".cache", "build-reads.json")

/** Every file the build reads, repository-relative, from the build's own record: both halves of the
 *  build report what they read, so a source either of them starts reading is covered here without
 *  this test listing any of them itself. The row runs no build: a build is CPU work that takes as
 *  long as the machine's load makes it, and what it reads does not depend on that. */
async function filesTheBuildReads(): Promise<string[]> {
  let record: string
  try {
    record = await readFile(buildReads, "utf8")
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error
    throw new Error(
      `no record of what the build reads at ${buildReads}; make it from packages/claude-envoy with ` +
        `bun scripts/build.ts --out "$(mktemp -d)" --reads .cache/build-reads.json`,
    )
  }
  const { bundles: bundleInputs, legion: legionInputs }: BuildReads = JSON.parse(record)
  // A record with a half that read nothing would pass every check below on nothing.
  expect(bundleInputs.length).toBeGreaterThan(0)
  expect(legionInputs.length).toBeGreaterThan(0)
  // The row makes each recorded path in its scratch repository as it stands (`join` below), so a
  // path in any form but build.ts's (relative to the root, normalized) could name a file outside it.
  const misrecorded = [...bundleInputs, ...legionInputs].filter((input) => {
    const path = resolve(repoRoot, input)
    return relative(repoRoot, path) !== input || !inside(path, repoRoot)
  })
  expect(misrecorded).toEqual([])

  // The node_modules and package-root probes below are about how Bun resolved and transpiled a
  // bundled source, so only the bundles' inputs go through them. `buildLegionPlugin` reads the
  // skills and agents as plain files, with no resolution or notices behind them, and probing their
  // package roots would demand packages/pi-legion/package.json and the like from the list for
  // files the build never reads. A community package's skills it copies are reported as the
  // lockfile and the manifest that pin them, which the list names.
  const probes = new Set<string>(legionInputs)
  const local = bundleInputs.filter((input) => !input.split(sep).includes("node_modules"))
  for (const input of local) probes.add(input)
  // A module under node_modules is whatever `bun install` put there, which the lockfile, the root
  // manifest and the patches it applies decide.
  if (local.length < bundleInputs.length) {
    const manifest = JSON.parse(await readFile(join(repoRoot, "package.json"), "utf8")) as {
      patchedDependencies?: Record<string, string>
    }
    probes.add("bun.lock")
    probes.add("package.json")
    for (const patch of Object.values(manifest.patchedDependencies ?? {})) probes.add(patch)
  }
  // The workspace package a source sits in: its manifest and tsconfig steer how Bun resolves and
  // transpiles the source, and a license or notice file at its top puts the package in the bundle's
  // notices. "LICENSE" and "NOTICE" are names scripts/third-party-notices.ts's unexported
  // LICENSE_FILE and NOTICE_FILE patterns match; a file that does not exist yet is probed too.
  for (const input of local) {
    let directory = dirname(input)
    while (directory !== "." && !existsSync(join(repoRoot, directory, "package.json"))) {
      directory = dirname(directory)
    }
    if (directory === ".") continue
    for (const name of ["package.json", "tsconfig.json", "LICENSE", "NOTICE"]) {
      probes.add(join(directory, name))
    }
  }
  return [...probes].sort()
}

async function buildInputPathspecs(): Promise<string[]> {
  const pathspecs = (await readFile(join(packageRoot, "scripts", "build-inputs.txt"), "utf8"))
    .split("\n")
    .filter((line) => line !== "" && !line.startsWith("#"))
  // With no pathspec at all, git would list every file and a check over them would pass on nothing.
  expect(pathspecs.length).toBeGreaterThan(0)
  return pathspecs
}

// scripts/build-inputs.txt is the statement of what can change this plugin's build, and
// release.yaml's $CLAUDE_ENVOY_VERSION_ARGS carries its package and content paths, so the list
// must match every file the build reads or a release would publish a build from a source no
// version was bumped for. Git does the matching, in a scratch repository holding an empty file at
// each path, so the workspace's own git or jj state plays no part, and it is the git binary that
// `git` on PATH runs (`gitBinary`), so no wrapper a machine puts first on PATH answers instead.
test("scripts/build-inputs.txt matches every file the build reads", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-build-inputs-"))
  try {
    const probes = await filesTheBuildReads()
    const pathspecs = await buildInputPathspecs()
    const repository = join(scratch, "repository")
    const git = await gitBinary(scratch)
    const env = { PATH: process.env["PATH"] ?? "", HOME: scratch, GIT_CONFIG_NOSYSTEM: "1" }
    await run([git, "init", "--quiet", repository], scratch, env)
    for (const probe of probes) {
      await mkdir(join(repository, dirname(probe)), { recursive: true })
      await writeFile(join(repository, probe), "")
    }
    const listed = new Set(
      (await run([git, "ls-files", "--others", "-z", "--", ...pathspecs], repository, env))
        .split("\0")
        .filter((path) => path !== ""),
    )
    expect(probes.filter((probe) => !listed.has(probe))).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})
