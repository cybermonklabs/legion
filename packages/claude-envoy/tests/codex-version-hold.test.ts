// The hold a Codex session keeps on the plugin version it runs (`../src/codex/codex-version-hold`):
// a recursive removal by the files' owner removes nothing of a held version, a sweep lets a
// version go once no live codex process holds it, and a version Codex moved aside with the whole
// plugin directory goes back while a session holds it. The rows lay out installs as Codex does,
// at `<home>/plugins/cache/<marketplace>/<plugin>/<version>`, and stand a live `sleep` in for each
// codex process. tests/codex-real.test.ts runs the hold against the real `codex plugin add`.

import { afterEach, describe, expect, test } from "bun:test"
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  writeFileSync,
} from "node:fs"
import { rm } from "node:fs/promises"
import { dirname, join, relative, resolve } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { Subprocess } from "bun"
import {
  type CodexProcess,
  holdCodexPluginVersion,
  sweepCodexPluginVersions,
  versionHoldsDirectory,
} from "../src/codex/codex-version-hold"
import { processStarted } from "../src/session-identity"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-version-hold")
/** File modes do not stop root, so the rows that remove as the owner skip under it. */
const asRoot = process.getuid?.() === 0

const holders: Subprocess[] = []
afterEach(async () => {
  for (const holder of holders.splice(0)) {
    holder.kill()
    await holder.exited
  }
})

/** A live process that stands in for a codex process. */
function liveHolder(): CodexProcess & { readonly end: () => Promise<void> } {
  const child = Bun.spawn(["sleep", "600"])
  holders.push(child)
  const started = processStarted(child.pid)
  if (started === undefined) throw new Error(`the start of process ${child.pid} cannot be read`)
  return {
    pid: child.pid,
    started,
    end: async () => {
      child.kill()
      await child.exited
    },
  }
}

const plugin = (home: string): string =>
  join(home, "plugins", "cache", "legion-plugins", "codex-envoy")

/** Installs version `version` as Codex lays an install out, and answers its root. */
function install(home: string, version: string): string {
  const root = join(plugin(home), version)
  const files: Record<string, string> = {
    ".codex-plugin/plugin.json": JSON.stringify({ name: "codex-envoy", version }),
    "dist/codex-tool-hook.js": `// the PostToolUse hook of ${version}\n`,
    "skills/dispatch-first/SKILL.md": "# dispatch-first\n",
  }
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true })
    writeFileSync(join(root, path), text)
  }
  return root
}

/** Every path under `root`, each file with what it holds. */
function contents(root: string): Record<string, string | null> {
  const found: Record<string, string | null> = {}
  const walk = (directory: string): void => {
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      const path = join(directory, entry.name)
      found[relative(root, path)] = entry.isDirectory() ? null : readFileSync(path, "utf8")
      if (entry.isDirectory()) walk(path)
    }
  }
  walk(root)
  return found
}

/** Every directory of `root`, itself included, with a write bit set. */
function writableDirectories(root: string): string[] {
  const writable: string[] = []
  const walk = (directory: string): void => {
    if ((lstatSync(directory).mode & 0o222) !== 0) writable.push(relative(root, directory) || ".")
    for (const entry of readdirSync(directory, { withFileTypes: true }))
      if (entry.isDirectory()) walk(join(directory, entry.name))
  }
  walk(root)
  return writable
}

function holdFiles(pluginData: string): string[] {
  const directory = versionHoldsDirectory(pluginData)
  return existsSync(directory) ? readdirSync(directory).sort() : []
}

const ignore = (): void => undefined

describe("a plugin version a Codex session holds", () => {
  test.skipIf(asRoot)(
    "loses nothing to a recursive removal by its owner; a checkout is never held",
    async () => {
      const home = scratch("home")
      const pluginData = scratch("data")
      const root = install(home, "1.0.0")
      const before = contents(root)
      const holder = liveHolder()
      await holdCodexPluginVersion(root, pluginData, holder, ignore)
      expect(writableDirectories(root)).toEqual([])
      expect(holdFiles(pluginData)).toEqual([`${holder.pid}-1.0.0.json`])
      await rm(root, { recursive: true, force: true }).catch(ignore)
      expect(contents(root)).toEqual(before)

      const checkout = scratch("checkout")
      mkdirSync(join(checkout, "dist"))
      const elsewhere = scratch("elsewhere-data")
      await holdCodexPluginVersion(checkout, elsewhere, holder, ignore)
      expect(writableDirectories(checkout)).toEqual([".", "dist"])
      expect(holdFiles(elsewhere)).toEqual([])
    },
  )

  test("stays held while one of its sessions lives; the hold of one that ended goes", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "1.0.1")
    const ended = liveHolder()
    const living = liveHolder()
    await holdCodexPluginVersion(root, pluginData, ended, ignore)
    await holdCodexPluginVersion(root, pluginData, living, ignore)
    await ended.end()
    await sweepCodexPluginVersions(pluginData)
    expect(writableDirectories(root)).toEqual([])
    expect(holdFiles(pluginData)).toEqual([`${living.pid}-1.0.0.json`])
  })

  // Codex orders versions by semver (`compare_plugin_versions`): 10.4.0 is newer than 6.10.0,
  // which text would put after it.
  test.each([
    ["1.0.0", "1.0.1"],
    ["6.10.0", "10.4.0"],
  ])("goes once no session holds it and Codex has installed a newer version (%s, then %s)", async (held, later) => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const old = install(home, held)
    const holder = liveHolder()
    await holdCodexPluginVersion(old, pluginData, holder, ignore)
    const newer = install(home, later)
    const installed = contents(newer)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(old)).toBe(false)
    expect(contents(newer)).toEqual(installed)
    expect(holdFiles(pluginData)).toEqual([])
  })

  test("stays, writable again, once no session holds it while it is the version Codex runs", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const older = install(home, "6.10.0")
    const root = install(home, "10.4.0")
    const before = contents(root)
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(contents(root)).toEqual(before)
    expect(writableDirectories(root)).toEqual([
      ".",
      ".codex-plugin",
      "dist",
      "skills",
      "skills/dispatch-first",
    ])
    expect(holdFiles(pluginData)).toEqual([])
    // A version no session held is Codex's to remove, at its next install.
    expect(existsSync(join(older, "dist", "codex-tool-hook.js"))).toBe(true)
  })

  test("stays held when a session holds it while a sweep is letting it go", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "1.0.1")
    const ended = liveHolder()
    await holdCodexPluginVersion(root, pluginData, ended, ignore)
    await ended.end()
    const late = liveHolder()
    const endedFile = join(versionHoldsDirectory(pluginData), `${ended.pid}-1.0.0.json`)
    const lateFile = join(versionHoldsDirectory(pluginData), `${late.pid}-1.0.0.json`)
    // The late session's hold lands once the sweep has read the ended one's, as a session that
    // starts during the sweep writes it.
    await sweepCodexPluginVersions(pluginData, (hold) => {
      if (hold.pid === ended.pid && !existsSync(lateFile)) {
        const recorded = JSON.parse(readFileSync(endedFile, "utf8"))
        writeFileSync(
          lateFile,
          JSON.stringify({ ...recorded, pid: late.pid, started: late.started }),
        )
      }
      return hold.pid === late.pid
    })
    expect(existsSync(join(root, "dist", "codex-tool-hook.js"))).toBe(true)
    expect(writableDirectories(root)).toEqual([])
    expect(holdFiles(pluginData)).toEqual([`${late.pid}-1.0.0.json`])
  })

  // Where Codex moves the plugin's directory to replace it on a second install of the version
  // installed: `plugin-backup-*/<plugin>` beside it on 0.154.0 to 0.171.0, `.plugin-backup-*/entry`
  // after (codex-rs/plugin-materialization/src/store.rs, `detach`). It then removes the moved
  // directory, which stops at the held version.
  test.each([
    ["0.171.0", "plugin-backup-AbC123/codex-envoy"],
    ["later releases", ".plugin-backup-AbC123/entry"],
  ])(
    "goes back, held, when a reinstall moves the plugin aside (%s); Codex's leftover goes once nothing held is in it",
    async (_release, moved) => {
      const home = scratch("home")
      const pluginData = scratch("data")
      const old = install(home, "1.0.0")
      const holder = liveHolder()
      await holdCodexPluginVersion(old, pluginData, holder, ignore)
      const before = contents(old)
      install(home, "1.0.1")
      const backup = join(dirname(plugin(home)), moved)
      mkdirSync(dirname(backup), { recursive: true })
      renameSync(plugin(home), backup)
      install(home, "1.0.1")
      await sweepCodexPluginVersions(pluginData)
      expect(contents(old)).toEqual(before)
      expect(writableDirectories(old)).toEqual([])
      expect(existsSync(dirname(backup))).toBe(false)
    },
  )

  test("after an uninstall, stays where Codex moved it until no session holds it, then goes", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const backup = join(home, "plugins", "cache", ".plugin-backup-XyZ789", "entry")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(plugin(home))).toBe(false)
    expect(existsSync(join(backup, "1.0.0", "dist", "codex-tool-hook.js"))).toBe(true)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(dirname(backup))).toBe(false)
    expect(holdFiles(pluginData)).toEqual([])
  })

  test("the SessionStart hook holds the version Codex runs it from, for the codex process", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const hook = Bun.spawn(
      ["bun", resolve(import.meta.dir, "..", "hooks", "codex-hook.ts"), "session-start"],
      {
        env: {
          PATH: process.env["PATH"] ?? "",
          HOME: scratch("person"),
          PLUGIN_DATA: pluginData,
          PLUGIN_ROOT: root,
          ...NO_TRANSPILER_CACHE,
        },
        stdin: new TextEncoder().encode(JSON.stringify({ session_id: "s-1", cwd: home })),
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    expect(await hook.exited).toBe(0)
    // Without a process named codex above it, the hook takes its parent, this test, as the codex
    // process (`codexProcessId`).
    expect(holdFiles(pluginData)).toEqual([`${process.pid}-1.0.0.json`])
    expect(writableDirectories(root)).toEqual([])
  })
})
