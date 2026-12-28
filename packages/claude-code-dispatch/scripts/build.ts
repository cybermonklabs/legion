/**
 * Build script for the claude-code-dispatch plugin.
 * Bundles all entry points into dist/ as standalone Bun bundles.
 */
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")

const BUNDLE_ENTRYPOINTS = {
  "dispatch-server": "bin/dispatch-server.ts",
  "session-hook": "hooks/session-hook.ts",
  "session-title-hook": "hooks/session-title-hook.ts",
  dispatch: "../envoy-client/bin/dispatch.ts",
} as const

async function build(): Promise<void> {
  const outDir = resolve(packageRoot, "dist")
  await mkdir(outDir, { recursive: true })

  for (const [name, entry] of Object.entries(BUNDLE_ENTRYPOINTS)) {
    const entryPath = resolve(packageRoot, entry)
    const outFile = join(outDir, `${name}.js`)
    const result = await Bun.build({
      entrypoints: [entryPath],
      outdir: outDir,
      target: "bun",
      format: "esm",
      naming: `${name}.js`,
    })
    if (!result.success) {
      for (const message of result.logs) {
        console.error(message)
      }
      throw new Error(`Build failed for ${name}`)
    }
    console.log(`Built ${name} -> ${outFile}`)
  }
}

await build()
