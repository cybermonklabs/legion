import { afterAll, beforeAll, expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { cp, mkdtemp, readFile, rm, stat } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { assertPinnedBun, buildBundles } from "../scripts/build"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const DISPATCH_TOKEN = fixtureSecret("dsp")
let distDirectory = join(packageRoot, "dist")
let builtHere = false

beforeAll(async () => {
  if (process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]) return
  distDirectory = await mkdtemp(join(tmpdir(), "claude-envoy-fresh-dist-"))
  builtHere = true
  await buildBundles(distDirectory)
}, 60_000)

afterAll(async () => {
  if (builtHere) await rm(distDirectory, { recursive: true, force: true })
})

test("the fresh bundle starts without node_modules and, with no envoy.json, says Envoy is off and exits 0 once stdin ends", async () => {
  const scratch = await mkdtemp(
    join(bunModuleRoot({ outsideRepository: true }), "claude-envoy-dist-"),
  )
  try {
    await cp(distDirectory, join(scratch, "dist"), { recursive: true })
    const run = Bun.spawn(
      [process.execPath, "--no-install", join(scratch, "dist", "envoy-channel.js")],
      {
        cwd: scratch,
        env: {
          PATH: process.env["PATH"] ?? "",
          HOME: scratch,
          ...NO_TRANSPILER_CACHE,
          CLAUDE_CODE_SESSION_ID: "test",
          CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
        },
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    const [exitCode, stderr] = await Promise.all([run.exited, new Response(run.stderr).text()])

    expect(stderr).toContain(
      `envoy-channel: no envoy.json at ${join(scratch, ".config", "legion", "envoy.json")}: Dispatch and Envoy are off`,
    )
    expect(exitCode).toBe(0)
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("with Envoy off the bundle still writes the session title the dispatch command stamps", async () => {
  const scratch = await mkdtemp(join(bunModuleRoot(), "claude-envoy-dist-"))
  try {
    await cp(distDirectory, join(scratch, "dist"), { recursive: true })
    const run = Bun.spawn([process.execPath, join(scratch, "dist", "envoy-channel.js")], {
      cwd: scratch,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: scratch,
        ...NO_TRANSPILER_CACHE,
        CLAUDE_CODE_SESSION_ID: "ses-off",
        CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
        DISPATCH_STATE_DIR: join(scratch, "dispatch-state"),
        DISPATCH_URL: "http://127.0.0.1:9",
        DISPATCH_TOKEN,
        ENVOY_SESSION_TITLE: "off but named",
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    })
    expect(await run.exited).toBe(0)
    expect(
      await readFile(join(scratch, "dispatch-state", "sessions", "ses-off", "title"), "utf8"),
    ).toBe("off but named")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("the bundle stamps nothing with Dispatch off, or under the QA override ENVOY_SESSION_ID", async () => {
  const scratch = await mkdtemp(join(bunModuleRoot(), "claude-envoy-dist-"))
  try {
    await cp(distDirectory, join(scratch, "dist"), { recursive: true })
    const start = (env: Record<string, string>) =>
      Bun.spawn([process.execPath, join(scratch, "dist", "envoy-channel.js")], {
        cwd: scratch,
        env: {
          PATH: process.env["PATH"] ?? "",
          HOME: scratch,
          ...NO_TRANSPILER_CACHE,
          CLAUDE_PLUGIN_DATA: join(scratch, "plugin-data"),
          DISPATCH_STATE_DIR: join(scratch, "dispatch-state"),
          ENVOY_SESSION_TITLE: "named",
          ...env,
        },
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      }).exited
    expect(await start({ CLAUDE_CODE_SESSION_ID: "ses-dispatch-off" })).toBe(0)
    expect(
      await start({
        CLAUDE_CODE_SESSION_ID: "ses-claude",
        ENVOY_SESSION_ID: "ses-override",
        DISPATCH_URL: "http://127.0.0.1:9",
        DISPATCH_TOKEN,
      }),
    ).toBe(0)
    expect(existsSync(join(scratch, "dispatch-state", "sessions"))).toBe(false)
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("with Envoy off and no session id the bundle still serves the Envoy-off server and exits 0", async () => {
  const scratch = await mkdtemp(join(bunModuleRoot(), "claude-envoy-dist-"))
  try {
    await cp(distDirectory, join(scratch, "dist"), { recursive: true })
    const run = Bun.spawn([process.execPath, join(scratch, "dist", "envoy-channel.js")], {
      cwd: scratch,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: scratch,
        ...NO_TRANSPILER_CACHE,
        DISPATCH_URL: "http://127.0.0.1:9",
        DISPATCH_TOKEN,
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    })
    expect(await run.exited).toBe(0)
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("bin/dispatch is executable and runs a fresh dist/dispatch.js without node_modules", async () => {
  const scratch = await mkdtemp(
    join(bunModuleRoot({ outsideRepository: true }), "claude-envoy-bin-"),
  )
  try {
    await cp(join(packageRoot, "bin"), join(scratch, "bin"), { recursive: true })
    await cp(distDirectory, join(scratch, "dist"), { recursive: true })
    const shim = join(scratch, "bin", "dispatch")
    expect((await stat(join(packageRoot, "bin", "dispatch"))).mode & 0o111).toBe(0o111)
    const run = Bun.spawn([shim, "--help"], {
      cwd: scratch,
      env: {
        PATH: `${dirname(process.execPath)}:${process.env["PATH"] ?? ""}`,
        HOME: scratch,
        BUN_OPTIONS: "--no-install",
        ...NO_TRANSPILER_CACHE,
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    const [exitCode, stdout, stderr] = await Promise.all([
      run.exited,
      new Response(run.stdout).text(),
      new Response(run.stderr).text(),
    ])

    expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" })
    expect(stdout).toStartWith("Usage: dispatch ")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("buildBundles refuses a Bun other than .bun-version pins", () => {
  expect(() => assertPinnedBun("1.4.2", "1.4.4")).toThrow(
    /refusing to build under Bun 1\.4\.2.*\.bun-version pins 1\.4\.4/s,
  )
})

test("a Bun matching .bun-version proceeds", () => {
  expect(() => assertPinnedBun("1.4.4", "1.4.4")).not.toThrow()
})
