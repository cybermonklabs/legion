import { resolve } from "node:path"

const packageRoot = resolve(import.meta.dir, "..")

export function buildPlugin(out: string, flag: "--out" | "--codex-out" = "--out"): void {
  const build = Bun.spawnSync([process.execPath, "scripts/build.ts", flag, out], {
    cwd: packageRoot,
    stderr: "pipe",
  })
  if (build.exitCode !== 0) {
    throw new Error(`scripts/build.ts ${flag} failed: ${build.stderr.toString()}`)
  }
}
