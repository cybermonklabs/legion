import { resolve } from "node:path"

const packageRoot = resolve(import.meta.dir, "..")

/**
 * Builds this tree's plugin into `out`, a directory outside the repository, as the release does:
 * `scripts/build.ts --out` for the Claude Code plugin, `--codex-out` for the Codex one. It runs on
 * the Bun running the test, from the package's root, and throws with the build's stderr when the
 * build fails. A test that runs a real Claude Code or Codex loads what this builds, never the
 * package's own directory: nothing commits dist/, so a checkout holds none or an old one.
 */
export function buildPlugin(out: string, flag: "--out" | "--codex-out" = "--out"): void {
  const build = Bun.spawnSync([process.execPath, "scripts/build.ts", flag, out], {
    cwd: packageRoot,
    stderr: "pipe",
  })
  if (build.exitCode !== 0) {
    throw new Error(`scripts/build.ts ${flag} failed: ${build.stderr.toString()}`)
  }
}
