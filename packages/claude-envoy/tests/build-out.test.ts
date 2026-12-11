import { afterAll, beforeAll, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { existsSync } from "node:fs"
import { cp, lstat, mkdtemp, readdir, rm, stat, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { bunModuleDirectory } from "./channel-session-harness"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const buildScript = join(packageRoot, "scripts", "build.ts")

/** Runs scripts/build.ts on the Bun running this test (the pinned one), from outside the repo. */
async function build(...args: string[]): Promise<{ exitCode: number; stderr: string }> {
  const run = Bun.spawn([process.execPath, buildScript, ...args], {
    cwd: tmpdir(),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stderr] = await Promise.all([run.exited, new Response(run.stderr).text()])
  return { exitCode, stderr }
}

let scratch = ""
let out = ""

beforeAll(async () => {
  scratch = await mkdtemp(join(tmpdir(), "claude-envoy-build-out-"))
  out = join(scratch, "plugin")
  const result = await build("--out", out)
  expect(result).toMatchObject({ exitCode: 0 })
}, 120_000)

// The build writes a plugin for each role, each with its own copy of its skills, so the removal
// is of some thousands of files and outlasts Bun's 5 s default on a loaded disk.
afterAll(async () => {
  await rm(scratch, { recursive: true, force: true })
}, 120_000)

test("--out copies the skills as files, not links, and generates each role's plugins", async () => {
  expect((await lstat(join(out, "skills", "dispatch-first", "SKILL.md"))).isFile()).toBe(true)
  expect((await lstat(join(out, "skills", "dispatch-first"))).isDirectory()).toBe(true)
  for (const plugin of SKILL_SOURCES) {
    expect(
      existsSync(join(out, "legion", "roles", "tester", plugin, ".claude-plugin", "plugin.json")),
    ).toBe(true)
  }
})

test("--out keeps bin/dispatch executable, and it runs the built CLI", async () => {
  const shim = join(out, "bin", "dispatch")
  expect((await stat(shim)).mode & 0o111).toBe(0o111)
  // Bun runs the CLI the shim names, and `--out` refuses a directory inside the repository, where
  // `bunModuleDirectory` may make one: the shim runs from a copy of the build's bin/ and dist/.
  const copy = await bunModuleDirectory("claude-envoy-build-out-run-")
  try {
    for (const part of ["bin", "dist"]) {
      await cp(join(out, part), join(copy, part), { recursive: true })
    }
    const run = Bun.spawn([join(copy, "bin", "dispatch"), "--help"], {
      cwd: scratch,
      env: { PATH: process.env["PATH"] ?? "", HOME: scratch, ...NO_TRANSPILER_CACHE },
      stdout: "pipe",
      stderr: "pipe",
    })
    expect(await run.exited).toBe(0)
  } finally {
    await rm(copy, { recursive: true, force: true })
  }
}, 30_000)

// A shell profile may export CDPATH=.:<dirs>; a `cd` whose operand CDPATH resolves prints the
// directory it entered, which the shim's `$(cd … && pwd)` would then hold as well.
test("bin/dispatch started by a relative path from the plugin's directory runs under an exported CDPATH", async () => {
  const run = Bun.spawn(["sh", "-c", 'cd "$1" && bin/dispatch --help', "sh", out], {
    cwd: scratch,
    env: { PATH: process.env["PATH"] ?? "", HOME: scratch, CDPATH: "." },
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stdout, stderr] = await Promise.all([
    run.exited,
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
  ])
  expect({ exitCode, stderr, usage: stdout.startsWith("Usage: dispatch ") }).toEqual({
    exitCode: 0,
    stderr: "",
    usage: true,
  })
}, 30_000)

test("--out refuses a directory inside the repository and creates nothing", async () => {
  const inside = join(packageRoot, `build-out-${randomUUID()}`)
  try {
    const result = await build("--out", inside)
    expect(result.exitCode).not.toBe(0)
    expect(existsSync(inside)).toBe(false)
  } finally {
    await rm(inside, { recursive: true, force: true })
  }
}, 30_000)

test("--out refuses an existing directory that is not empty and leaves it as it was", async () => {
  const occupied = await mkdtemp(join(tmpdir(), "claude-envoy-build-out-occupied-"))
  try {
    await writeFile(join(occupied, "keep"), "")
    const result = await build("--out", occupied)
    expect(result.exitCode).not.toBe(0)
    expect(await readdir(occupied)).toEqual(["keep"])
  } finally {
    await rm(occupied, { recursive: true, force: true })
  }
}, 30_000)

test("with no mode, more than one, --out without a directory, or a mode that writes the package's own files the script exits 2", async () => {
  expect((await build()).exitCode).toBe(2)
  expect((await build("--check", "--out", join(scratch, "two-modes"))).exitCode).toBe(2)
  expect((await build("--out")).exitCode).toBe(2)
  expect((await build("--unknown")).exitCode).toBe(2)
  expect((await build("--in-place")).exitCode).toBe(2)
}, 30_000)
