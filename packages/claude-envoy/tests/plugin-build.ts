import { cpSync } from "node:fs"
import { resolve } from "node:path"

const packageRoot = resolve(import.meta.dir, "..")

export function copyBuiltPlugin(out: string, host: "claude" | "codex"): boolean {
  if (process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"] === undefined) return false
  cpSync(resolve(packageRoot, ".cache", "host-plugins", host), out, { recursive: true })
  return true
}

export function buildPlugin(out: string, flag: "--out" | "--codex-out" = "--out"): void {
  if (copyBuiltPlugin(out, flag === "--out" ? "claude" : "codex")) return
  const build = Bun.spawnSync([process.execPath, "scripts/build.ts", flag, out], {
    cwd: packageRoot,
    stderr: "pipe",
  })
  if (build.exitCode !== 0) {
    throw new Error(`scripts/build.ts ${flag} failed: ${build.stderr.toString()}`)
  }
}
