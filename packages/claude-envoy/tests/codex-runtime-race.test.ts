import { afterAll, beforeEach, describe, expect, mock, test } from "bun:test"
import { readlinkSync } from "node:fs"
import * as promises from "node:fs/promises"
import { basename, join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"

const native = { ...promises }
let held: { readonly copy: string; readonly remade: boolean } | undefined
let moved = ""
mock.module("node:fs/promises", () => ({
  ...native,
  rename: async (from: string, to: string) => {
    if (held === undefined || from !== held.copy || !basename(to).startsWith(".gone-")) {
      return native.rename(from, to)
    }
    const { remade } = held
    held = undefined
    await holdCodexRuntime(from)
    process.chdir(from)
    moved = to
    await native.rename(from, to)
    if (remade) {
      const staging = `${from}.staging`
      await native.mkdir(staging)
      await native.cp(join(to, "dist"), join(staging, "dist"), { recursive: true })
      await native.cp(join(to, "package.json"), join(staging, "package.json"))
      await native.rename(staging, from)
    }
  },
}))
const { codexRuntime, holdCodexRuntime } = await import("../src/codex/codex-runtime")

const directory = process.cwd()
afterAll(() => {
  process.chdir(directory)
  mock.restore()
})
beforeEach(() => process.chdir(directory))

const makeDirectory = temporaryDirectories("codex-runtime-race")

async function deletionMeetsHold(remade: boolean): Promise<{ cwd: string; movedKept: boolean }> {
  const root = makeDirectory()
  const state = join(root, "state")
  const install = async (version: string): Promise<string> => {
    const path = join(root, version)
    await native.mkdir(join(path, "dist"), { recursive: true })
    await native.writeFile(join(path, "dist", "dispatch.js"), "dispatch")
    await native.writeFile(join(path, "package.json"), JSON.stringify({ version }))
    return path
  }
  const copy = await codexRuntime(await install("1.0.0"), state)
  await native.rm(join(copy, "users"), { recursive: true })
  const expired = new Date(Date.now() - 4 * 24 * 60 * 60 * 1000)
  await native.utimes(copy, expired, expired)
  held = { copy, remade }
  moved = ""
  await codexRuntime(await install("2.0.0"), state)
  const cwd = readlinkSync(`/proc/${process.pid}/cwd`)
  const movedKept = await native.stat(moved).then(
    () => true,
    () => false,
  )
  process.chdir(directory)
  return { cwd, movedKept }
}

describe("a deletion of a copy a starting server held meanwhile", () => {
  test("puts the copy back where it was", async () => {
    const { cwd, movedKept } = await deletionMeetsHold(false)
    expect(cwd).not.toEndWith(" (deleted)")
    expect(movedKept).toBe(false)
  })

  test("leaves the moved copy in place when another server made it again at its path", async () => {
    const { cwd, movedKept } = await deletionMeetsHold(true)
    expect(cwd).not.toEndWith(" (deleted)")
    expect(movedKept).toBe(true)
  })
})
