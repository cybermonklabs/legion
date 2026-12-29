import { describe, expect, test } from "bun:test"
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  utimesSync,
  writeFileSync,
} from "node:fs"
import { basename, join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { processStarted } from "../src/codex/codex-process-reads"
import {
  codexRuntime,
  codexRuntimesDirectory,
  holdCodexRuntime,
  putBackInstall,
} from "../src/codex/codex-runtime"

const makeDirectory = temporaryDirectories("codex-runtime")

function scratch(): { root: string; state: string } {
  const root = makeDirectory()
  return { root, state: join(root, "state") }
}

function install(root: string, version: string, files: Record<string, string>): string {
  const installRoot = join(root, version)
  mkdirSync(join(installRoot, "dist"), { recursive: true })
  writeFileSync(
    join(installRoot, "package.json"),
    JSON.stringify({ name: "@sjawhar/codex-envoy", version }),
  )
  for (const [name, text] of Object.entries(files)) {
    writeFileSync(join(installRoot, "dist", name), text)
  }
  return installRoot
}

const DIST = { "dispatch.js": "dispatch", "envoy-channel.js": "channel" }
const DAY_MS = 24 * 60 * 60 * 1000

function leaseFrom(path: string, days: number): void {
  const at = new Date(Date.now() - days * DAY_MS)
  utimesSync(path, at, at)
}

function exitedPid(): number {
  return Bun.spawnSync(["true"]).pid
}

describe("codexRuntime", () => {
  test("copies a build once, under its version, and answers the same copy again", async () => {
    const { root, state } = scratch()
    const installRoot = install(root, "10.4.0", DIST)
    const copy = await codexRuntime(installRoot, state)
    expect(copy).toStartWith(join(codexRuntimesDirectory(state), "10.4.0-"))
    expect(readdirSync(join(copy, "dist")).sort()).toEqual(Object.keys(DIST).sort())
    expect(readFileSync(join(copy, "dist", "dispatch.js"), "utf8")).toBe("dispatch")
    expect(readFileSync(join(copy, "package.json"), "utf8")).toBe(
      readFileSync(join(installRoot, "package.json"), "utf8"),
    )
    const inode = statSync(join(copy, "dist", "dispatch.js")).ino

    expect(await codexRuntime(installRoot, state)).toBe(copy)
    expect(statSync(join(copy, "dist", "dispatch.js")).ino).toBe(inode)
    expect(readdirSync(codexRuntimesDirectory(state))).toEqual([basename(copy)])
  })

  test("gives another build of the same version a copy of its own", async () => {
    const { root, state } = scratch()
    const first = await codexRuntime(install(join(root, "a"), "1.0.0", DIST), state)
    const changed = { ...DIST, "dispatch.js": "dispatch, changed" }
    const second = await codexRuntime(install(join(root, "b"), "1.0.0", changed), state)
    expect(second).not.toBe(first)
    expect(readFileSync(join(second, "dist", "dispatch.js"), "utf8")).toBe("dispatch, changed")
    expect(readFileSync(join(first, "dist", "dispatch.js"), "utf8")).toBe("dispatch")
  })

  test("makes one whole copy when two starts race to place it at once", async () => {
    const { root, state } = scratch()
    const installRoot = install(root, "10.4.0", DIST)
    const [one, two] = await Promise.all([
      codexRuntime(installRoot, state),
      codexRuntime(installRoot, state),
    ])
    expect(one).toBe(two)
    expect(readdirSync(codexRuntimesDirectory(state))).toEqual([basename(one)])
  })

  // If this test fails because it is brittle, delete it.
  test("records the process that holds a copy, and renews its lease", async () => {
    const { root, state } = scratch()
    const copy = await codexRuntime(install(root, "10.4.0", DIST), state)
    expect(readFileSync(join(copy, "users", String(process.pid)), "utf8")).toBe(
      processStarted(process.pid) ?? "missing",
    )
    const gone = exitedPid()
    writeFileSync(join(copy, "users", String(gone)), "the start of a process that exited")
    leaseFrom(copy, 4)
    await holdCodexRuntime(copy)
    expect(readdirSync(join(copy, "users"))).toEqual([String(process.pid)])
    expect(Date.now() - statSync(copy).mtimeMs).toBeLessThan(DAY_MS)
  })

  test("deletes only the copies whose lease expired and that record no process still running", async () => {
    const { root, state } = scratch()
    const copies = {
      exited: await codexRuntime(install(join(root, "a"), "10.3.0", DIST), state),
      running: await codexRuntime(install(join(root, "b"), "10.3.1", { b: "b" }), state),
      recent: await codexRuntime(install(join(root, "c"), "10.3.2", { c: "c" }), state),
      unrecorded: await codexRuntime(install(join(root, "d"), "10.3.3", { d: "d" }), state),
    }
    rmSync(join(copies.exited, "users", String(process.pid)))
    writeFileSync(join(copies.exited, "users", String(exitedPid())), "an earlier start")
    rmSync(join(copies.recent, "users"), { recursive: true })
    rmSync(join(copies.unrecorded, "users"), { recursive: true })
    leaseFrom(copies.exited, 4)
    leaseFrom(copies.running, 4)
    leaseFrom(copies.recent, 2)
    leaseFrom(copies.unrecorded, 4)
    const own = install(join(root, "e"), "10.4.0", { e: "e" })
    const ownCopy = await codexRuntime(own, state)
    leaseFrom(ownCopy, 4)

    expect(await codexRuntime(own, state)).toBe(ownCopy)
    expect(readdirSync(codexRuntimesDirectory(state)).sort()).toEqual(
      [copies.running, copies.recent, ownCopy].map((path) => basename(path)).sort(),
    )
  })

  // If this test fails because it is brittle, delete it.
  test("refuses a build whose dist or manifest cannot be read, and leaves no copy", async () => {
    const { root, state } = scratch()
    await expect(codexRuntime(join(root, "10.4.0"), state)).rejects.toThrow("ENOENT")
    const noManifest = install(root, "10.4.1", DIST)
    rmSync(join(noManifest, "package.json"))
    await expect(codexRuntime(noManifest, state)).rejects.toThrow("ENOENT")
    expect(existsSync(state)).toBe(false)
  })
})

describe("putBackInstall", () => {
  async function deletedInstall() {
    const { root, state } = scratch()
    const installRoot = install(root, "10.4.0", DIST)
    mkdirSync(join(installRoot, "hooks"))
    writeFileSync(join(installRoot, "hooks", "hooks.json"), "{}")
    const files = readdirSync(installRoot, { recursive: true }).sort()
    const copy = await codexRuntime(installRoot, state)
    rmSync(installRoot, { recursive: true })
    return { copy, files, installRoot, root, state }
  }

  test("puts a deleted version back whole while a newer one is installed", async () => {
    const { copy, files, installRoot, root, state } = await deletedInstall()
    install(root, "10.10.0", DIST)

    await putBackInstall(copy, installRoot)

    expect(readdirSync(installRoot, { recursive: true }).sort()).toEqual(files)
    expect(readFileSync(join(installRoot, "dist", "dispatch.js"), "utf8")).toBe("dispatch")
    expect(readdirSync(codexRuntimesDirectory(state))).toEqual([basename(copy)])
  })

  test("leaves a version deleted when the newer one goes while the copy is made", async () => {
    const { copy, installRoot, root, state } = await deletedInstall()
    const newer = install(root, "10.10.0", DIST)
    const copying = () =>
      readdirSync(codexRuntimesDirectory(state)).some((name) => name.startsWith(".copy-"))

    const putBack = putBackInstall(copy, installRoot)
    while (!copying()) await new Promise(setImmediate)
    rmSync(newer, { recursive: true })
    await putBack

    expect(existsSync(installRoot)).toBe(false)
    expect(copying()).toBe(false)
  })

  test("leaves a version deleted where the plugin was uninstalled or rolled back to an older version", async () => {
    const { copy, installRoot, root } = await deletedInstall()
    await putBackInstall(copy, installRoot)
    expect(existsSync(installRoot)).toBe(false)

    install(root, "10.3.0", DIST)
    await putBackInstall(copy, installRoot)
    expect(existsSync(installRoot)).toBe(false)

    await putBackInstall(copy, join(root, "removed", "10.4.0"))
    expect(existsSync(join(root, "removed"))).toBe(false)
  })
})
