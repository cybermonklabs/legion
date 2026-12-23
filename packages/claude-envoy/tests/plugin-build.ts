import { mkdirSync } from "node:fs"
import { join, resolve } from "node:path"

const packageRoot = resolve(import.meta.dir, "..")

export function buildPlugin(out: string, flag: "--out" | "--codex-out" = "--out"): void {
  const built = process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]
  if (built !== undefined) {
    const runfiles = process.env["TEST_SRCDIR"]
    if (runfiles === undefined) throw new Error("the declared plugin archive needs TEST_SRCDIR")
    const archive = join(runfiles, built, "claude-envoy-host-plugins.tar")
    const member = flag === "--out" ? "claude-envoy" : "codex-envoy"
    mkdirSync(out, { recursive: true })
    const unpack = Bun.spawnSync(
      ["tar", "-xf", archive, "-C", out, "--strip-components=1", member],
      { stderr: "pipe" },
    )
    if (unpack.exitCode !== 0) {
      throw new Error(`extracting ${member} from ${archive} failed: ${unpack.stderr.toString()}`)
    }
    return
  }
  const build = Bun.spawnSync([process.execPath, "scripts/build.ts", flag, out], {
    cwd: packageRoot,
    stderr: "pipe",
  })
  if (build.exitCode !== 0) {
    throw new Error(`scripts/build.ts ${flag} failed: ${build.stderr.toString()}`)
  }
}
