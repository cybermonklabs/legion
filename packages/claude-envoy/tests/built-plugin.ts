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

/**
 * Where code Bun runs may live: `tmpdir()`, unless its path holds a `?` or a `\`, then the nearest
 * directory above it whose path holds neither. A plugin built there runs: its hooks and its MCP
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
 */
function runnableTmpdir(): string {
  let directory = tmpdir()
  while (directory.includes("?") || directory.includes("\\")) directory = dirname(directory)
  return directory
}

/**
 * The plugin the real-binary rows load into Claude Code: a fresh `scripts/build.ts --out` build of
 * this tree, whose `legion/` is the generated plugin tree and whose `dist/` holds the built hooks
 * and MCP server. The first case that asks builds it, once for every file of the run, and
 * `removeBuiltPlugin` removes it after the last (`built-plugin-preload.ts`). Neither `dist/`
 * nor `legion/` is committed: a row run on the package directory fails in a fresh checkout and
 * can run old hooks where an earlier build remains. A hand-written copy of either would prove
 * nothing. The build writes outside the repository, as `build.ts` requires, under
 * `runnableTmpdir()`.
 */
export function builtPlugin(): Promise<string> {
  if (removing !== undefined) return removing.then(() => builtPlugin())
  build ??= (async () => {
    cancelled = false
    scratch = await mkdtemp(join(runnableTmpdir(), "claude-envoy-plugin-"))
    if (cancelled) throw new Error("plugin build was stopped by cleanup")
    const out = join(scratch, "plugin")
    const script = join(PACKAGE, "scripts", "build.ts")
    child = Bun.spawn([process.execPath, script, "--out", out], {
      cwd: runnableTmpdir(),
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
