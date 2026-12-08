import { mkdirSync, mkdtempSync, rmdirSync } from "node:fs"
import { mkdtemp, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { killGroup } from "@legion/envoy-client/process-group"
import type { Subprocess } from "bun"

/** The package root, whose `scripts/build.ts` builds the plugin. */
const PACKAGE = resolve(import.meta.dir, "..")

let scratch: string | undefined
let build: Promise<string> | undefined
let child: Subprocess<"ignore", "ignore", "pipe"> | undefined
let removing: Promise<void> | undefined
let cancelled = false

/** Each `?` and `\` in a path: no directory a plugin is built in may hold either. */
const REFUSED = /[?\\]/g

/** The characters of {@link REFUSED} that `path` holds, each once. */
function refusedIn(path: string): string[] {
  return [...new Set(path.match(REFUSED) ?? [])]
}

/**
 * The closest directory above `directory`, below `/`, whose path holds neither a `?` nor a `\`, as
 * a list of none or one: none when `directory` holds neither itself, or when only `/` would.
 */
function cleanAncestor(directory: string): string[] {
  if (refusedIn(directory).length === 0) return []
  for (let parent = dirname(directory); parent !== dirname(parent); parent = dirname(parent)) {
    if (refusedIn(parent).length === 0) return [parent]
  }
  return []
}

/**
 * Matches `moduleRoot` in `@legion/test-fixtures/temporary-directories`: the root, its nearest
 * clean ancestor below `/`, then `/tmp`, with a creation/removal probe and `?` and `\` refused.
 *
 * Where code Bun runs may live: the first of these candidates whose path holds neither a `?` nor a
 * `\` and in which a directory can be made: `tmpdir()`; its closest ancestor below `/` that holds
 * neither, tried only where `tmpdir()` holds one; and `/tmp`. Each is tried once, in that order:
 * each but `tmpdir()` is made (mode 0700) where it is missing, and a directory is made in it and
 * removed at once. A candidate in which none can be made, such as an unwritable or missing
 * `tmpdir()`, passes to the next; a probe that cannot be removed throws, and so does a call that no
 * candidate answers, naming what each answered. A plugin built there runs: its hooks and its MCP
 * server are each `bun <file>` under the plugin's directory.
 * - Bun 1.4.4 reads a `?` as the start of a query in a module path, so `bun <file>` under it fails
 *   "Module not found" (seen for the built `dist/session-hook.js`, and for a `file:` URL with the
 *   `?` as `%3F`).
 * - Bun 1.4.4's module loader reads a `\` as a `/`: `bun <dir>/x.js` under `back\slash.X` failed
 *   `ENOENT reading "<dir>/back/slash.X/x.js"`, as did `bun x.js` run inside it and an `import()`
 *   of it, while `readFileSync` read the file. Claude Code 2.1.311 refuses a plugin path that holds
 *   one too: its `--debug` log says "Path escapes plugin directory: ./mod.ts (hooks) — its path
 *   contains a backslash, which is not resolved reliably on this platform" and "Plugin not
 *   available for MCP: plugin@inline - error type: path-traversal". A plugin built under such a
 *   `tmpdir()` started neither its MCP server nor a hook.
 *
 * Only the build moves: every other directory a row makes stays under `tmpdir()` as given, so
 * Claude Code still meets each character `tmpdir()` holds there.
 */
function runnableTmpdir(): string {
  const root = tmpdir()
  const answers: string[] = []
  for (const base of new Set([root, ...cleanAncestor(root), "/tmp"])) {
    const held = refusedIn(base)
    if (held.length > 0) {
      answers.push(`${base} holds ${held.map((char) => JSON.stringify(char)).join(" and ")}`)
      continue
    }
    let probe: string
    try {
      if (base !== root) mkdirSync(base, { recursive: true, mode: 0o700 })
      probe = mkdtempSync(join(base, "probe-"))
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error)
      answers.push(`${base} made no directory (${reason})`)
      continue
    }
    rmdirSync(probe)
    return dirname(probe)
  }
  throw new Error(
    `no candidate gives a directory whose path holds neither "?" nor "\\": ${answers.join("; ")}`,
  )
}

/**
 * The plugin the real-binary rows load into Claude Code: a fresh `scripts/build.ts --out` build of
 * this tree, whose `legion/` is the generated plugin tree and whose `dist/` holds the built hooks
 * and MCP server. The first case that asks builds it, once for every file of the run, and
 * `removeBuiltPlugin` removes it after the last (`built-plugin-preload.ts`). Neither `dist/`
 * nor `legion/` is committed: a row run on the package directory fails in a fresh checkout and
 * can run old hooks where an earlier build remains. A hand-written copy of either would prove
 * nothing. The build writes outside the repository, as `build.ts` requires, under
 * `runnableTmpdir()`, which each build asks once and also runs `build.ts` in.
 */
export function builtPlugin(): Promise<string> {
  if (removing !== undefined) return removing.then(() => builtPlugin())
  build ??= (async () => {
    cancelled = false
    const root = runnableTmpdir()
    scratch = await mkdtemp(join(root, "claude-envoy-plugin-"))
    if (cancelled) throw new Error("plugin build was stopped by cleanup")
    const out = join(scratch, "plugin")
    const script = join(PACKAGE, "scripts", "build.ts")
    child = Bun.spawn([process.execPath, script, "--out", out], {
      cwd: root,
      detached: true,
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    })
    const [exitCode, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()])
    if (exitCode !== 0) throw new Error(`scripts/build.ts --out exited ${exitCode}: ${stderr}`)
    return out
  })()
  return build
}

/** Stops and reaps any build in flight before removing its scratch; a later caller builds afresh. */
export function removeBuiltPlugin(): Promise<void> {
  if (removing !== undefined) return removing
  const pending = build
  if (pending === undefined) return Promise.resolve()
  cancelled = true
  if (child !== undefined && child.exitCode === null && child.signalCode === null) {
    killGroup(child.pid)
  }
  removing = (async () => {
    await pending.catch(() => undefined)
    const made = scratch
    scratch = undefined
    child = undefined
    build = undefined
    if (made !== undefined) await rm(made, { recursive: true, force: true })
  })().finally(() => {
    removing = undefined
  })
  return removing
}
