import { afterAll, beforeAll, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { existsSync } from "node:fs"
import { cp, lstat, mkdtemp, readdir, rm, stat, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { withPathsServer } from "./channel-paths-server"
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
  await cp(out, copy, { recursive: true })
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

test("--out ships the Codex role server apart from the dist copied into codex-envoy", async () => {
  const bundle = "codex-role-server.js"
  const entry = join(copy, "legion", bundle)
  expect(existsSync(join(out, "dist", bundle))).toBe(false)
  const run = Bun.spawn([process.execPath, "--no-install", entry, "register"], {
    cwd: scratch,
    env: { ...NO_TRANSPILER_CACHE, HOME: scratch },
    stdout: "pipe",
    stderr: "pipe",
  })
  const [code, stdout, stderr] = await Promise.all([
    run.exited,
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
  ])
  expect(code).not.toBe(0)
  expect(stdout).toBe("")
  expect(stderr).toContain("LEGION_ROLE")
}, 30_000)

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

test.each([
  { path: "native", other: "relay" },
  { path: "relay", other: "native" },
] as const)("the built channel server dials the $path server as its token says", async (row) => {
  useRowGuard(30_000)
  const entry = join(copy, "dist", "envoy-channel.js")
  const answer = { envoy_path: row.path === "native" ? "native" : "legacy" }
  await withPathsServer({ entry, answer, hasNativeServer: true }, async (session) => {
    await session.untilServed("the dial", () => session[row.path].connects.length > 0)
    expect(session[row.other].connects).toEqual([])
  })
})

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

// If this test fails because it is brittle, delete it.
test("with no mode, more than one, --out without a directory, or a mode that writes the package's own files the script exits 2", async () => {
  expect((await build()).exitCode).toBe(2)
  expect((await build("--check", "--out", join(scratch, "two-modes"))).exitCode).toBe(2)
  expect((await build("--out")).exitCode).toBe(2)
  expect((await build("--unknown")).exitCode).toBe(2)
  expect((await build("--in-place")).exitCode).toBe(2)
}, 30_000)
