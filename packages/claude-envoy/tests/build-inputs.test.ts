import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, isAbsolute, join, relative, resolve, sep } from "node:path"
import { gitBinary } from "@legion/test-fixtures/version-control-tools"
import type { BuildReads } from "../scripts/build"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")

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

const buildReads = join(packageRoot, ".cache", "build-reads.json")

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
  expect(bundleInputs.length).toBeGreaterThan(0)
  expect(legionInputs.length).toBeGreaterThan(0)
  const outside = [...bundleInputs, ...legionInputs].filter((input) => {
    const fromRoot = relative(repoRoot, resolve(repoRoot, input))
    return isAbsolute(input) || fromRoot === ".." || fromRoot.startsWith(`..${sep}`)
  })
  expect(outside).toEqual([])

  const probes = new Set<string>(legionInputs)
  const local = bundleInputs.filter((input) => !input.split(sep).includes("node_modules"))
  for (const input of local) probes.add(input)
  if (local.length < bundleInputs.length) {
    const manifest = JSON.parse(await readFile(join(repoRoot, "package.json"), "utf8")) as {
      patchedDependencies?: Record<string, string>
    }
    probes.add("bun.lock")
    probes.add("package.json")
    for (const patch of Object.values(manifest.patchedDependencies ?? {})) probes.add(patch)
  }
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
  expect(pathspecs.length).toBeGreaterThan(0)
  return pathspecs
}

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
