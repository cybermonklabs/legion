// The hold a Codex session keeps on the plugin version it runs (`../src/codex/codex-version-hold`):
// a recursive removal by the files' owner removes nothing of a held version, a sweep lets a
// version go once no live codex process holds it, and a version Codex moved aside with the whole
// plugin directory goes back while a session holds it. The rows lay out installs as Codex does,
// at `<home>/plugins/cache/<marketplace>/<plugin>/<version>`, and stand a live `sleep` in for each
// codex process. tests/codex-real.test.ts runs the hold against the real `codex plugin add`.

import { afterEach, describe, expect, spyOn, test } from "bun:test"
import * as childProcess from "node:child_process"
import * as fs from "node:fs"
import {
  chmodSync,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
} from "node:fs"
import * as fsPromises from "node:fs/promises"
import { rm } from "node:fs/promises"
import { dirname, join, relative, resolve } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { withSharedCodexMutation } from "../src/codex/codex-owner"
import { maintainPluginVersions } from "../src/codex/codex-server"
import { codexProcessId } from "../src/codex/codex-session-record"
import {
  type CodexProcess,
  holdCodexPluginVersion,
  sweepAfterCodexExits,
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

/** The cross-process lock the holds and sweeps of `pluginData` share. */
const holdLock = (pluginData: string): string => join(pluginData, "version-hold-mutations")

/** The waiters' tickets in `lock`, the holder's included. */
const tickets = (lock: string): number =>
  existsSync(lock) ? readdirSync(lock).filter((name) => /^\d+\.json$/.test(name)).length : 0

/** Another process that holds the lock of `pluginData` until `release`. */
async function lockHolder(pluginData: string): Promise<{ readonly release: () => Promise<void> }> {
  const ownerModule = resolve(import.meta.dir, "..", "src", "codex", "codex-owner.ts")
  const worker = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
      import { withSharedCodexMutation } from ${JSON.stringify(ownerModule)};
      await withSharedCodexMutation(${JSON.stringify(holdLock(pluginData))}, async () => {
        process.stdout.write("locked\\n");
        await Bun.stdin.text();
      });
    `,
    ],
    {
      env: { ...process.env, ...NO_TRANSPILER_CACHE },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  holders.push(worker)
  const reader = worker.stdout.getReader()
  expect(new TextDecoder().decode((await reader.read()).value)).toBe("locked\n")
  reader.releaseLock()
  return {
    release: async () => {
      worker.stdin.end()
      expect(await worker.exited).toBe(0)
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
  return writable.sort()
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
  ])(
    "goes once no session holds it and Codex has installed a newer version (%s, then %s)",
    async (held, later) => {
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
    },
  )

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

  // Publication and release share one cross-process lock, so a session whose hold is queued
  // behind another process writes nothing until it has the lock, and a sweep queued after it sees
  // its hold.
  test("a hold queued behind the lock publishes nothing until it has it, and a sweep queued after it keeps the version", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "1.0.1")
    const ended = liveHolder()
    await holdCodexPluginVersion(root, pluginData, ended, ignore)
    await ended.end()
    const late = liveHolder()
    const lock = await lockHolder(pluginData)
    const holding = holdCodexPluginVersion(root, pluginData, late, ignore)
    await until(
      "the hold's ticket behind the other process",
      () => tickets(holdLock(pluginData)) === 2,
    )
    // Same-process callers queue in call order before they take a ticket (`withSharedCodexMutation`),
    // so the sweep runs after the hold.
    const sweeping = sweepCodexPluginVersions(pluginData)
    expect(holdFiles(pluginData)).toEqual([`${ended.pid}-1.0.0.json`])
    await lock.release()
    await holding
    await sweeping
    expect(existsSync(join(root, "dist", "codex-tool-hook.js"))).toBe(true)
    expect(writableDirectories(root)).toEqual([])
    expect(holdFiles(pluginData)).toEqual([`${late.pid}-1.0.0.json`])
  })

  test("a sweep queued before a hold of the same process id releases the ended record, and the hold then publishes its own", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    // The record an earlier process with the same id left, which has ended.
    const file = join(versionHoldsDirectory(pluginData), `${holder.pid}-1.0.0.json`)
    const stale = JSON.stringify({ ...JSON.parse(readFileSync(file, "utf8")), started: "previous" })
    writeFileSync(file, `${stale}\n`)
    const lock = await lockHolder(pluginData)
    const sweeping = sweepCodexPluginVersions(pluginData)
    await until(
      "the sweep's ticket behind the other process",
      () => tickets(holdLock(pluginData)) === 2,
    )
    // Queued in call order behind the sweep, which waits on the other process.
    const holding = holdCodexPluginVersion(root, pluginData, holder, ignore)
    expect(readFileSync(file, "utf8")).toBe(`${stale}\n`)
    await lock.release()
    await sweeping
    await holding
    expect(JSON.parse(readFileSync(file, "utf8")).started).toBe(holder.started)
    expect(writableDirectories(root)).toEqual([])
  })

  test("never treats an arbitrary path in a hold record as an installed version", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const file = join(versionHoldsDirectory(pluginData), `${holder.pid}-1.0.0.json`)
    const elsewhere = join(home, "unrelated")
    mkdirSync(elsewhere)
    const unrelated = join(elsewhere, "1.0.0")
    mkdirSync(unrelated)
    mkdirSync(join(elsewhere, "2.0.0"))
    writeFileSync(join(unrelated, "keep.txt"), "not a plugin")
    const identity = lstatSync(unrelated, { bigint: true })
    writeFileSync(
      file,
      JSON.stringify({
        ...JSON.parse(readFileSync(file, "utf8")),
        root: unrelated,
        device: String(identity.dev),
        inode: String(identity.ino),
        birthtime: String(identity.birthtimeNs),
      }),
    )
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(readFileSync(join(unrelated, "keep.txt"), "utf8")).toBe("not a plugin")
  })

  test("does not collect a different plugin named in a hold record", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const unrelated = join(dirname(plugin(home)), "another-plugin", "1.0.0")
    mkdirSync(unrelated, { recursive: true })
    mkdirSync(join(dirname(unrelated), "2.0.0"))
    writeFileSync(join(unrelated, "keep.txt"), "another plugin")
    const file = join(versionHoldsDirectory(pluginData), `${holder.pid}-1.0.0.json`)
    const identity = lstatSync(unrelated, { bigint: true })
    writeFileSync(
      file,
      JSON.stringify({
        ...JSON.parse(readFileSync(file, "utf8")),
        root: unrelated,
        device: String(identity.dev),
        inode: String(identity.ino),
        birthtime: String(identity.birthtimeNs),
      }),
    )
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(readFileSync(join(unrelated, "keep.txt"), "utf8")).toBe("another plugin")
  })

  test("uses the codex ancestor rather than an intervening hook shell", () => {
    const shell = process.ppid
    const codex = shell + 100_000
    expect(
      codexProcessId(
        (pid) => (pid === codex ? "codex" : "sh"),
        (pid) => (pid === shell ? codex : undefined),
      ),
    ).toBe(codex)
  })

  test("uses ps command names and parents when the proc filesystem cannot be read", () => {
    const shell = process.ppid
    const codex = shell + 100_000
    const read = fs.readFileSync
    const reads = spyOn(fs, "readFileSync").mockImplementation(((...args) => {
      if (/^\/proc\/\d+\/(comm|stat)$/.test(String(args[0])))
        throw Object.assign(new Error("no proc filesystem"), { code: "ENOENT" })
      return read(...args)
    }) as typeof fs.readFileSync)
    const spawn = childProcess.spawnSync
    const commands = spyOn(childProcess, "spawnSync").mockImplementation(((...args) => {
      const argv = args[1]
      if (args[0] !== "ps" || !Array.isArray(argv)) return Reflect.apply(spawn, childProcess, args)
      const pid = Number(argv[3])
      const stdout =
        argv[1] === "comm="
          ? pid === codex
            ? "/Applications/Codex App/bin/codex\n"
            : "/bin/sh\n"
          : pid === shell
            ? `${codex}\n`
            : "1\n"
      return { pid: 0, output: [null, stdout, ""], stdout, stderr: "", status: 0, signal: null }
    }) as typeof childProcess.spawnSync)
    try {
      expect(codexProcessId()).toBe(codex)
    } finally {
      reads.mockRestore()
      commands.mockRestore()
    }
  })

  test("never seals or sweeps through a symlinked plugin parent", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const external = scratch("external")
    mkdirSync(join(external, "1.0.0", "dist"), { recursive: true })
    writeFileSync(join(external, "1.0.0", "dist", "keep.txt"), "outside the cache")
    mkdirSync(dirname(plugin(home)), { recursive: true })
    symlinkSync(external, plugin(home), "dir")
    const holder = liveHolder()
    await holdCodexPluginVersion(join(plugin(home), "1.0.0"), pluginData, holder, ignore)
    expect(writableDirectories(join(external, "1.0.0"))).toEqual([".", "dist"])
    expect(holdFiles(pluginData)).toEqual([])
  })

  test("treats a linked Codex home and its real path as the same held version", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "2.0.0")
    const linkedHome = join(scratch("person"), ".codex")
    symlinkSync(home, linkedHome, "dir")
    const ended = liveHolder()
    const living = liveHolder()
    await holdCodexPluginVersion(root, pluginData, ended, ignore)
    await holdCodexPluginVersion(join(plugin(linkedHome), "1.0.0"), pluginData, living, ignore)
    await ended.end()
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(join(root, "dist", "codex-tool-hook.js"))).toBe(true)
    expect(writableDirectories(root)).toEqual([])
    expect(holdFiles(pluginData)).toEqual([`${living.pid}-1.0.0.json`])
  })

  test("does not unseal or remove an unheld replacement at the recorded path", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const backup = join(dirname(plugin(home)), "plugin-backup-Replaced", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    const replacement = install(home, "1.0.0")
    install(home, "2.0.0")
    const before = contents(replacement)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(contents(replacement)).toEqual(before)
    expect(existsSync(dirname(backup))).toBe(false)
  })

  test("does not collect a held inode moved into another plugin's cache entry", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const elsewhere = join(dirname(plugin(home)), "other-plugin", "1.0.0")
    mkdirSync(dirname(elsewhere), { recursive: true })
    chmodSync(root, lstatSync(root).mode | 0o200)
    renameSync(root, elsewhere)
    chmodSync(elsewhere, lstatSync(elsewhere).mode & ~0o222)
    const before = contents(elsewhere)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(contents(elsewhere)).toEqual(before)
  })

  test("does not trust an inode whose recorded birth time belongs to an earlier directory", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "2.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const file = join(versionHoldsDirectory(pluginData), `${holder.pid}-1.0.0.json`)
    writeFileSync(
      file,
      JSON.stringify({
        ...JSON.parse(readFileSync(file, "utf8")),
        birthtime: "0",
      }),
    )
    const before = contents(root)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(contents(root)).toEqual(before)
    expect(writableDirectories(root)).toEqual([])
  })

  test("collects only its own entry inside a Codex backup", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const backup = join(dirname(plugin(home)), "plugin-backup-Shared", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    const unrelated = join(dirname(backup), "recovery.txt")
    writeFileSync(unrelated, "not part of this plugin")
    install(home, "1.0.1")
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(join(root, "dist", "codex-tool-hook.js"))).toBe(true)
    expect(readFileSync(unrelated, "utf8")).toBe("not part of this plugin")
  })

  test("does not seal a version mounted from another filesystem", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    // A mount needs privileges; expose the kernel's differing device identity at the I/O seam.
    const realLstat = fsPromises.lstat
    const reads = spyOn(fsPromises, "lstat").mockImplementation((async (...args) => {
      const stats = await realLstat(...args)
      if (String(args[0]) === root)
        return Object.assign(stats, {
          dev: typeof stats.dev === "bigint" ? stats.dev + 1n : stats.dev + 1,
        })
      return stats
    }) as typeof fsPromises.lstat)
    try {
      await holdCodexPluginVersion(root, pluginData, holder, ignore)
      expect(writableDirectories(root)).toEqual([
        ".",
        ".codex-plugin",
        "dist",
        "skills",
        "skills/dispatch-first",
      ])
      expect(holdFiles(pluginData)).toEqual([])
    } finally {
      reads.mockRestore()
    }
  })

  test("does not sweep into a mounted directory inside a held version", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "2.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    await holder.end()
    const realLstat = fsPromises.lstat
    const reads = spyOn(fsPromises, "lstat").mockImplementation((async (...args) => {
      const stats = await realLstat(...args)
      if (String(args[0]) === join(root, "dist"))
        return Object.assign(stats, {
          dev: typeof stats.dev === "bigint" ? stats.dev + 1n : stats.dev + 1,
        })
      return stats
    }) as typeof fsPromises.lstat)
    try {
      await sweepCodexPluginVersions(pluginData)
      expect(existsSync(join(root, "dist", "codex-tool-hook.js"))).toBe(true)
      expect(writableDirectories(root)).toEqual([])
    } finally {
      reads.mockRestore()
    }
  })

  test("reseals a retained copy when restoring its original path fails", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const backup = join(dirname(plugin(home)), "plugin-backup-Restore", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "1.0.1")
    const moved = join(backup, "1.0.0")
    const realRename = fsPromises.rename
    const failRestore = spyOn(fsPromises, "rename").mockImplementation(async (from, to) => {
      if (String(from) === moved)
        throw Object.assign(new Error("restore refused"), { code: "EACCES" })
      await realRename(from, to)
    })
    try {
      await expect(sweepCodexPluginVersions(pluginData)).rejects.toThrow("restore refused")
      expect(writableDirectories(moved)).toEqual([])
      expect(existsSync(join(moved, "dist", "codex-tool-hook.js"))).toBe(true)
    } finally {
      failRestore.mockRestore()
    }
  })

  test("releases other copies and hold records when a detached copy contains a mount", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const first = liveHolder()
    await holdCodexPluginVersion(root, pluginData, first, ignore)
    const backup = join(dirname(plugin(home)), "plugin-backup-Mounted", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "1.0.0")
    install(home, "2.0.0")
    // The mount is there from the start: every sweep, the second session's included, meets it.
    const mounted = join(backup, "1.0.0", "dist")
    const realLstat = fsPromises.lstat
    const reads = spyOn(fsPromises, "lstat").mockImplementation((async (...args) => {
      const stats = await realLstat(...args)
      if (String(args[0]) === mounted)
        return Object.assign(stats, {
          dev: typeof stats.dev === "bigint" ? stats.dev + 1n : stats.dev + 1,
        })
      return stats
    }) as typeof fsPromises.lstat)
    try {
      const second = liveHolder()
      await holdCodexPluginVersion(root, pluginData, second, ignore)
      await first.end()
      await second.end()
      await sweepCodexPluginVersions(pluginData)
      expect(existsSync(join(mounted, "codex-tool-hook.js"))).toBe(true)
      expect(existsSync(root)).toBe(false)
      expect(holdFiles(pluginData)).toEqual([])
    } finally {
      reads.mockRestore()
    }
  })

  test("does not abort a sweep when an ended record becomes invalid JSON", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    await holder.end()
    const file = join(versionHoldsDirectory(pluginData), `${holder.pid}-1.0.0.json`)
    await sweepCodexPluginVersions(pluginData, () => {
      writeFileSync(file, "{")
      return false
    })
    expect(existsSync(root)).toBe(true)
    expect(readFileSync(file, "utf8")).toBe("{")
  })

  test("cancels a hold and a sweep queued behind another mutation", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    let rejected: Promise<boolean[]> | undefined
    await withSharedCodexMutation(join(pluginData, "version-hold-mutations"), async () => {
      const stopping = new AbortController()
      const holding = holdCodexPluginVersion(root, pluginData, holder, ignore, stopping.signal)
      const sweeping = sweepCodexPluginVersions(pluginData, undefined, stopping.signal)
      rejected = Promise.all([
        holding.then(
          () => false,
          () => true,
        ),
        sweeping.then(
          () => false,
          () => true,
        ),
      ])
      stopping.abort(new Error("session start stopped waiting"))
    })
    expect(await rejected).toEqual([true, true])
    expect(holdFiles(pluginData)).toEqual([])
  })

  test("finishes resealing a moved version before aborted sweep work settles", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const backup = join(dirname(plugin(home)), "plugin-backup-Stopping", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "1.0.1")
    const moved = join(backup, "1.0.0")
    const reached = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const realRename = fsPromises.rename
    const paused = spyOn(fsPromises, "rename").mockImplementation(async (from, to) => {
      if (String(from) === moved) {
        reached.resolve()
        await release.promise
      }
      await realRename(from, to)
    })
    const stopping = new AbortController()
    let finished = false
    const work = sweepCodexPluginVersions(pluginData, undefined, stopping.signal).finally(() => {
      finished = true
    })
    try {
      await reached.promise
      expect(writableDirectories(moved)).toEqual(["."])
      stopping.abort()
      expect(finished).toBe(false)
      release.resolve()
      await work
      expect(writableDirectories(root)).toEqual([])
    } finally {
      release.resolve()
      await work
      paused.mockRestore()
    }
  })

  test("gives back write bits when the filesystem provides no directory birth time", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    const realLstat = fsPromises.lstat
    const reads = spyOn(fsPromises, "lstat").mockImplementation((async (...args) => {
      const stats = await realLstat(...args)
      if (String(args[0]) === root && typeof stats.dev === "bigint")
        return Object.assign(stats, { birthtimeNs: 0n })
      return stats
    }) as typeof fsPromises.lstat)
    try {
      await holdCodexPluginVersion(root, pluginData, holder, ignore)
      await holder.end()
      await sweepCodexPluginVersions(pluginData)
      expect(writableDirectories(root)).toEqual([
        ".",
        ".codex-plugin",
        "dist",
        "skills",
        "skills/dispatch-first",
      ])
      expect(holdFiles(pluginData)).toEqual([])
    } finally {
      reads.mockRestore()
    }
  })

  test("waits for another process's mutation before sweeping a held tree", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "1.0.1")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    await holder.end()
    const lock = await lockHolder(pluginData)
    let finished = false
    const pending = sweepCodexPluginVersions(pluginData).then(() => {
      finished = true
    })
    // The other process holds one ticket; the second is the sweep's, read before anything else
    // queues, so an unlocked sweep cannot borrow another waiter's ticket.
    await until(
      "the sweep's ticket behind the other process",
      () => tickets(holdLock(pluginData)) === 2 || finished,
    )
    const queued = withSharedCodexMutation(holdLock(pluginData), async () => "after sweep")
    expect(finished).toBe(false)
    expect(writableDirectories(root)).toEqual([])
    await lock.release()
    await pending
    expect(await queued).toBe("after sweep")
    expect(existsSync(root)).toBe(false)
  })

  // Where Codex moves the plugin's directory to replace it on a second install of the version
  // installed: `plugin-backup-*/<plugin>` beside it on 0.153.1 to 0.178.0, `.plugin-backup-*/entry`
  // on later Codex (codex-rs/plugin-materialization/src/store.rs, `detach`). It then removes the
  // moved directory, which stops at the held version.
  test.each([
    ["0.153.1 to 0.178.0", "plugin-backup-AbC123/codex-envoy"],
    ["later Codex", ".plugin-backup-AbC123/entry"],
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

  test("stays whole when a reinstall replaces the version its session runs, and goes once it ends", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const before = contents(root)
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const backup = join(dirname(plugin(home)), "plugin-backup-Own123", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "1.0.0")
    await sweepCodexPluginVersions(pluginData)
    expect(contents(root)).toEqual(before)
    expect(writableDirectories(root)).toEqual([])
    await holder.end()
    install(home, "2.0.0")
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(root)).toBe(false)
    expect(existsSync(dirname(backup))).toBe(false)
    expect(holdFiles(pluginData)).toEqual([])
  })

  test("brings back two versions held by two sessions from one backup, and lets each go on its own", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const first = install(home, "1.0.0")
    const second = install(home, "2.0.0")
    const firstBefore = contents(first)
    const secondBefore = contents(second)
    const one = liveHolder()
    const two = liveHolder()
    await holdCodexPluginVersion(first, pluginData, one, ignore)
    await holdCodexPluginVersion(second, pluginData, two, ignore)
    const backup = join(dirname(plugin(home)), "plugin-backup-Two123", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "3.0.0")
    await sweepCodexPluginVersions(pluginData)
    expect(contents(first)).toEqual(firstBefore)
    expect(contents(second)).toEqual(secondBefore)
    expect(existsSync(dirname(backup))).toBe(false)
    await one.end()
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(first)).toBe(false)
    expect(contents(second)).toEqual(secondBefore)
    expect(writableDirectories(second)).toEqual([])
  })

  test("neither restores nor removes a sealed directory in a backup that is not the held one", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const decoy = join(dirname(plugin(home)), "plugin-backup-Decoy1", "codex-envoy", "1.0.0")
    mkdirSync(join(decoy, "dist"), { recursive: true })
    writeFileSync(join(decoy, "dist", "codex-tool-hook.js"), "// not the held version\n")
    chmodSync(join(decoy, "dist"), 0o555)
    chmodSync(decoy, 0o555)
    const decoyBefore = contents(decoy)
    // The held version leaves the cache altogether, so only the decoy is there to find.
    chmodSync(root, 0o755)
    renameSync(root, join(scratch("away"), "1.0.0"))
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(root)).toBe(false)
    expect(contents(decoy)).toEqual(decoyBefore)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(contents(decoy)).toEqual(decoyBefore)
  })

  // Codex's semver orders build metadata too (`compare_plugin_versions`), which Bun's does not:
  // a sweep cannot tell which of two such versions Codex runs, so it removes neither.
  test("keeps both of two versions that differ only in build metadata", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const held = install(home, "1.0.0+build.10")
    const other = install(home, "1.0.0+build.2")
    const holder = liveHolder()
    await holdCodexPluginVersion(held, pluginData, holder, ignore)
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(join(held, "dist", "codex-tool-hook.js"))).toBe(true)
    expect(existsSync(join(other, "dist", "codex-tool-hook.js"))).toBe(true)
    expect(holdFiles(pluginData)).toEqual([])
  })

  // Where Codex moves the plugin's directory to uninstall it: `.plugin-backup-*/entry` on later
  // Codex, `.plugin-remove-*/entry` on 0.178.0 (`detach_plugin`), both under the cache. While its
  // session lives, a reinstall may still move the copy back, so it stays; once none does, it goes.
  test.each([
    [".plugin-backup-XyZ789", true],
    [".plugin-remove-XyZ789", true],
  ])(
    "after an uninstall into %s, keeps the held copy while its session lives (%p), and removes it once none does",
    async (removal, keptWhileHeld) => {
      const home = scratch("home")
      const pluginData = scratch("data")
      const root = install(home, "1.0.0")
      const holder = liveHolder()
      await holdCodexPluginVersion(root, pluginData, holder, ignore)
      const backup = join(home, "plugins", "cache", removal, "entry")
      mkdirSync(dirname(backup), { recursive: true })
      renameSync(plugin(home), backup)
      await sweepCodexPluginVersions(pluginData)
      expect(existsSync(plugin(home))).toBe(false)
      expect(existsSync(join(backup, "1.0.0", "dist", "codex-tool-hook.js"))).toBe(keptWhileHeld)
      await holder.end()
      await sweepCodexPluginVersions(pluginData)
      expect(existsSync(dirname(backup))).toBe(false)
      expect(holdFiles(pluginData)).toEqual([])
    },
  )

  // The last sweep of a codex process that is ending (`ending`) removes an uninstall's copy at
  // once only when no other live session holds that version: another session may still get it
  // back from a reinstall.
  test("an ending session's last sweep keeps an uninstall's copy another live session holds, which a reinstall then moves back", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const before = contents(root)
    const first = liveHolder()
    const second = liveHolder()
    await holdCodexPluginVersion(root, pluginData, first, ignore)
    await holdCodexPluginVersion(root, pluginData, second, ignore)
    const removal = join(home, "plugins", "cache", ".plugin-remove-Two789", "entry")
    mkdirSync(dirname(removal), { recursive: true })
    renameSync(plugin(home), removal)
    await sweepCodexPluginVersions(pluginData, undefined, undefined, { ending: first })
    expect(existsSync(join(removal, "1.0.0", "dist", "codex-tool-hook.js"))).toBe(true)
    install(home, "2.0.0")
    await sweepCodexPluginVersions(pluginData)
    expect(contents(root)).toEqual(before)
    expect(writableDirectories(root)).toEqual([])
  })

  test("the last sweep of the only session that holds an uninstall's copy removes it", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const removal = join(home, "plugins", "cache", ".plugin-remove-One789", "entry")
    mkdirSync(dirname(removal), { recursive: true })
    renameSync(plugin(home), removal)
    await sweepCodexPluginVersions(pluginData, undefined, undefined, { ending: holder })
    expect(existsSync(dirname(removal))).toBe(false)
  })

  test("moves a held version back without sealing into a mount inside it", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    install(home, "1.0.1")
    const backup = join(dirname(plugin(home)), "plugin-backup-Mnt123", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "1.0.1")
    // `dist` stands for a filesystem mounted inside the moved version, with modes of its own.
    const mounted = join(backup, "1.0.0", "dist")
    chmodSync(mounted, 0o755)
    const realLstat = fsPromises.lstat
    const reads = spyOn(fsPromises, "lstat").mockImplementation((async (...args) => {
      const stats = await realLstat(...args)
      if (String(args[0]) === join(root, "dist") || String(args[0]) === mounted)
        return Object.assign(stats, {
          dev: typeof stats.dev === "bigint" ? stats.dev + 1n : stats.dev + 1,
        })
      return stats
    }) as typeof fsPromises.lstat)
    try {
      await sweepCodexPluginVersions(pluginData)
    } finally {
      reads.mockRestore()
    }
    expect(existsSync(join(root, "dist", "codex-tool-hook.js"))).toBe(true)
    expect(writableDirectories(root)).toEqual(["dist"])
  })

  test("finishes moving back a held version whose restore stopped after it got its write bit back", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const before = contents(root)
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    install(home, "1.0.1")
    const backup = join(dirname(plugin(home)), "plugin-backup-Cut123", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "1.0.1")
    // The state a restore leaves when it is killed between giving the copy its write bit and the
    // rename that moves it back.
    const moved = join(backup, "1.0.0")
    chmodSync(moved, lstatSync(moved).mode | 0o200)
    await sweepCodexPluginVersions(pluginData)
    expect(contents(root)).toEqual(before)
    expect(writableDirectories(root)).toEqual([])
  })

  // A rollback Codex refused leaves the older version beside the held newer one; a second install
  // of the older version then moves the whole plugin aside, and the sweep moves the held newer
  // version back for its session. Once that session ends, the newer version goes, so Codex runs
  // the version the person installed.
  test("lets a newer version it moved back for a session go once that session ends, even where Codex would run it", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const newer = install(home, "2.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(newer, pluginData, holder, ignore)
    install(home, "1.0.0")
    const backup = join(dirname(plugin(home)), "plugin-backup-Back12", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    install(home, "1.0.0")
    await sweepCodexPluginVersions(pluginData)
    expect(readdirSync(plugin(home)).sort()).toEqual(["1.0.0", "2.0.0"])
    await holder.end()
    await sweepCodexPluginVersions(pluginData)
    expect(readdirSync(plugin(home)).sort()).toEqual(["1.0.0"])
    expect(holdFiles(pluginData)).toEqual([])
  })

  test("the sweep left behind at a server's stop lets the version go once its codex process ends", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const old = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(old, pluginData, holder, ignore)
    install(home, "2.0.0")
    const sweeping = sweepAfterCodexExits(pluginData, holder)
    // It waits while the codex process runs.
    expect(existsSync(join(old, "dist", "codex-tool-hook.js"))).toBe(true)
    await holder.end()
    await sweeping
    expect(existsSync(old)).toBe(false)
    expect(holdFiles(pluginData)).toEqual([])
  })

  // Codex's rollback install renames a fresh copy into place without the hold lock: when that
  // lands between the sweep's check and its rename, the folder the release moved aside is the
  // fresh copy, which goes back.
  test("moves a fresh copy back when it lands at the version's path just as the release moves it aside", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "2.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    await holder.end()
    const realRename = fsPromises.rename
    const renames = spyOn(fsPromises, "rename").mockImplementation((async (from, to) => {
      if (String(from) === root && String(to).includes(".codex-envoy-release-")) {
        fs.chmodSync(root, 0o755)
        renameSync(root, join(scratch("codex-took"), "1.0.0"))
        install(home, "1.0.0")
        writeFileSync(join(root, "fresh"), "the copy Codex put back\n")
      }
      return realRename(from, to)
    }) as typeof fsPromises.rename)
    try {
      await sweepCodexPluginVersions(pluginData)
    } finally {
      renames.mockRestore()
    }
    expect(readFileSync(join(root, "fresh"), "utf8")).toBe("the copy Codex put back\n")
    expect(
      readdirSync(dirname(plugin(home))).filter((name) => name.startsWith(".codex-envoy-release-")),
    ).toEqual([])
  })

  test("removes a writable release folder a killed release left, and only the held one", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    install(home, "2.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    await holder.end()
    // The state a release killed between its rename and its removal leaves.
    const marketplace = dirname(plugin(home))
    chmodSync(root, 0o755)
    const left = join(marketplace, ".codex-envoy-release-killed")
    renameSync(root, left)
    const other = join(marketplace, ".codex-envoy-release-other")
    mkdirSync(join(other, "dist"), { recursive: true })
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(left)).toBe(false)
    expect(existsSync(join(other, "dist"))).toBe(true)
    expect(holdFiles(pluginData)).toEqual([])
  })

  // A stopping server leaves a sweep behind for its codex process: one with a 60 s limit for a
  // codex process of its own, and one with no limit for a shared app server, which may run on
  // after its last thread. The plugin's bundle here only records how it was started.
  test.each([
    ["a codex process of its own", true, "60000"],
    ["a shared app server", false, "none"],
  ])("a stopping server leaves a sweep behind for %s", async (_kind, sweepAfterExit, limit) => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    writeFileSync(
      join(root, "dist", "envoy-channel.js"),
      'require("node:fs").writeFileSync(process.argv[5] + "/spawned.json", JSON.stringify({ argv: process.argv.slice(2), env: Object.keys(process.env) }))\n',
    )
    const holder = liveHolder()
    const stopping = new AbortController()
    process.env["ENVOY_TEST_HELD_SECRET"] = fixtureSecret("sweep")
    try {
      const versions = maintainPluginVersions(
        root,
        pluginData,
        holder,
        ignore,
        stopping.signal,
        sweepAfterExit,
      )
      await until(
        "the hold the server takes at its start",
        () => writableDirectories(root).length === 0,
      )
      stopping.abort()
      await versions.stopped()
    } finally {
      delete process.env["ENVOY_TEST_HELD_SECRET"]
    }
    const spawned = join(pluginData, "spawned.json")
    await until("the sweep the server left behind", () => existsSync(spawned))
    const started = JSON.parse(readFileSync(spawned, "utf8"))
    expect(started.argv).toEqual([
      "--codex-version-sweep",
      String(holder.pid),
      holder.started,
      pluginData,
      limit,
    ])
    expect(started.env).not.toContain("ENVOY_TEST_HELD_SECRET")
  })

  // A shared app server's MCP children and its standby each leave a waiter behind as they stop:
  // one waits, without a time limit, and the rest leave at once.
  test("one waiter waits for a codex process, with no time limit, and a second one leaves at once", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const old = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(old, pluginData, holder, ignore)
    install(home, "2.0.0")
    let firstDone = false
    const first = sweepAfterCodexExits(pluginData, holder, Number.POSITIVE_INFINITY).then(() => {
      firstDone = true
    })
    await until("the first waiter's marker", () =>
      existsSync(join(versionHoldsDirectory(pluginData), `${holder.pid}.waiter`)),
    )
    await sweepAfterCodexExits(pluginData, holder, Number.POSITIVE_INFINITY)
    expect(firstDone).toBe(false)
    expect(existsSync(join(old, "dist", "codex-tool-hook.js"))).toBe(true)
    await holder.end()
    await first
    expect(existsSync(old)).toBe(false)
    expect(holdFiles(pluginData)).toEqual([])
  })

  // Codex moves the plugin's directory into a backup, installs, and moves the backup back if the
  // install fails: while the plugin's directory is missing, the rest of the backup is Codex's.
  test("removes a released copy from a reinstall's backup, but leaves the rest while the install has not put the plugin back", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const old = install(home, "1.0.0")
    install(home, "1.0.1")
    const holder = liveHolder()
    await holdCodexPluginVersion(old, pluginData, holder, ignore)
    await holder.end()
    const backup = join(dirname(plugin(home)), "plugin-backup-Mid123", "codex-envoy")
    mkdirSync(dirname(backup), { recursive: true })
    renameSync(plugin(home), backup)
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(join(backup, "1.0.0"))).toBe(false)
    expect(existsSync(join(backup, "1.0.1", "dist", "codex-tool-hook.js"))).toBe(true)
    // Codex's rollback.
    renameSync(backup, plugin(home))
    expect(readdirSync(plugin(home))).toEqual(["1.0.1"])
  })

  test.skipIf(asRoot)(
    "gives back the write bits the version had, not only the owner's",
    async () => {
      const home = scratch("home")
      const pluginData = scratch("data")
      const root = install(home, "1.0.0")
      const walk = (directory: string): string[] => [
        directory,
        ...readdirSync(directory, { withFileTypes: true })
          .filter((entry) => entry.isDirectory())
          .flatMap((entry) => walk(join(directory, entry.name))),
      ]
      for (const directory of walk(root)) chmodSync(directory, 0o775)
      const holder = liveHolder()
      await holdCodexPluginVersion(root, pluginData, holder, ignore)
      expect(writableDirectories(root)).toEqual([])
      await holder.end()
      await sweepCodexPluginVersions(pluginData)
      expect(walk(root).map((directory) => lstatSync(directory).mode & 0o777)).toEqual(
        walk(root).map(() => 0o775),
      )
    },
  )

  test("removes what is left of the plugin in an old Codex backup with nothing held in it, and keeps a young one", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const holder = liveHolder()
    await holdCodexPluginVersion(root, pluginData, holder, ignore)
    const marketplace = dirname(plugin(home))
    const partial = join(marketplace, "plugin-backup-Old123", "codex-envoy", "3.0.0", "dist")
    mkdirSync(partial, { recursive: true })
    writeFileSync(join(partial, "envoy-channel.js"), "// what a cut-short removal left\n")
    const young = join(marketplace, "plugin-backup-New123", "codex-envoy", "3.0.0")
    mkdirSync(young, { recursive: true })
    const longAgo = new Date(Date.now() - 20 * 60_000)
    utimesSync(join(marketplace, "plugin-backup-Old123"), longAgo, longAgo)
    await sweepCodexPluginVersions(pluginData)
    expect(existsSync(join(marketplace, "plugin-backup-Old123"))).toBe(false)
    expect(existsSync(young)).toBe(true)
    expect(existsSync(join(root, "dist", "codex-tool-hook.js"))).toBe(true)
  })

  test("the SessionStart hook holds the version Codex runs it from, for the codex process", async () => {
    const home = scratch("home")
    const pluginData = scratch("data")
    const root = install(home, "1.0.0")
    const hook = Bun.spawn(
      [process.execPath, resolve(import.meta.dir, "..", "hooks", "codex-hook.ts"), "session-start"],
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
