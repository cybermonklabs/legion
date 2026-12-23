import { afterAll, beforeAll, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { existsSync } from "node:fs"
import { cp, lstat, mkdtemp, readdir, rm, stat, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const buildScript = join(packageRoot, "scripts", "build.ts")
const bunFirstPath = `${dirname(process.execPath)}:${process.env["PATH"] ?? ""}`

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
let copy = ""

beforeAll(async () => {
  scratch = await mkdtemp(join(tmpdir(), "claude-envoy-build-out-"))
  out = join(scratch, "plugin")
  const result = await build("--out", out)
  expect(result).toMatchObject({ exitCode: 0 })
  copy = await mkdtemp(
    join(bunModuleRoot({ outsideRepository: true }), "claude-envoy-build-out-run-"),
  )
  for (const part of ["bin", "dist"]) {
    await cp(join(out, part), join(copy, part), { recursive: true })
  }
}, 120_000)

afterAll(async () => {
  for (const directory of [scratch, copy]) {
    await rm(directory, { recursive: true, force: true })
  }
}, 120_000)

// If this test fails because it is brittle, delete it.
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
  const run = Bun.spawn([join(copy, "bin", "dispatch"), "--help"], {
    cwd: scratch,
    env: { PATH: bunFirstPath, HOME: scratch, ...NO_TRANSPILER_CACHE },
    stdout: "pipe",
    stderr: "pipe",
  })
  expect(await run.exited).toBe(0)
}, 30_000)

test("bin/dispatch started by a relative path from the plugin's directory runs under an exported CDPATH", async () => {
  const run = Bun.spawn(["sh", "-c", 'cd "$1" && bin/dispatch --help', "sh", copy], {
    cwd: scratch,
    env: { PATH: bunFirstPath, HOME: scratch, CDPATH: "." },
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

test("--out refuses a --reads path through a link to nothing and writes nothing through it", async () => {
  const parent = await mkdtemp(join(tmpdir(), "claude-envoy-build-out-link-"))
  try {
    const plugin = join(parent, "plugin")
    await symlink(plugin, join(parent, "alias"))
    const result = await build("--out", plugin, "--reads", join(parent, "alias", "package.json"))
    expect(result.exitCode).toBe(1)
    expect(existsSync(plugin)).toBe(false)
  } finally {
    await rm(parent, { recursive: true, force: true })
  }
}, 30_000)

test("an empty --reads is a usage error, and nothing is built", async () => {
  const plugin = join(scratch, "empty-reads")
  expect((await build("--out", plugin, "--reads", "")).exitCode).toBe(2)
  expect(existsSync(plugin)).toBe(false)
}, 30_000)

// If this test fails because it is brittle, delete it.
test("with no mode, more than one, --out without a directory, or a mode that writes the package's own files the script exits 2", async () => {
  expect((await build()).exitCode).toBe(2)
  expect((await build("--check", "--out", join(scratch, "two-modes"))).exitCode).toBe(2)
  expect((await build("--out")).exitCode).toBe(2)
  expect((await build("--unknown")).exitCode).toBe(2)
  expect((await build("--in-place")).exitCode).toBe(2)
}, 30_000)
