import { lstatSync, readdirSync } from "node:fs"
import { chmod, cp, lstat, mkdir, readdir, readFile, realpath, writeFile } from "node:fs/promises"
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path"
import { CODEX_EXPLICIT_SKILLS } from "../../../scripts/codex-skill-transform"

export { CODEX_EXPLICIT_SKILLS }

import { pluginSkills } from "../../../scripts/plugin-skills"
import { thirdPartyNotices } from "../../../scripts/third-party-notices"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")
const pinnedBunVersion = (await readFile(join(repoRoot, ".bun-version"), "utf8")).trim()

export const BUNDLE_ENTRYPOINTS = {
  "envoy-channel": "bin/envoy-channel.ts",
  "fallback-server": "bin/fallback-server.ts",
  "session-hook": "hooks/session-hook.ts",
  "prompt-notice-hook": "hooks/prompt-notice-hook.ts",
  "session-title-hook": "hooks/session-title-hook.ts",
  "codex-hook": "hooks/codex-hook.ts",
  "codex-prompt-hook": "hooks/codex-prompt-hook.ts",
  "codex-tool-hook": "hooks/codex-tool-hook.ts",
  dispatch: "../envoy-client/bin/dispatch.ts",
} as const

export function assertPinnedBun(running: string, pinned: string): void {
  if (running === pinned) return
  throw new Error(
    `refusing to build under Bun ${running}: .bun-version pins ${pinned}, and the bundler's ` +
      `output depends on the exact Bun build (LEGION-568). Invoke the pinned binary's own path ` +
      `directly — not "bun run", which resolves "bun" from PATH — when a version manager's ` +
      "default differs from the pin.",
  )
}

export async function buildBundles(outdir: string): Promise<void> {
  assertPinnedBun(Bun.version, pinnedBunVersion)
  const target = resolve(outdir)
  const callerDirectory = process.cwd()
  process.chdir(packageRoot)
  try {
    await bundleFromPackageRoot(target)
  } finally {
    process.chdir(callerDirectory)
  }
}

async function bundleFromPackageRoot(outdir: string): Promise<void> {
  const result = await Bun.build({
    entrypoints: Object.values(BUNDLE_ENTRYPOINTS).map((entry) => join(packageRoot, entry)),
    outdir,
    target: "bun",
    minify: false,
    sourcemap: "none",
    naming: "[name].[ext]",
    metafile: true,
  })
  if (!result.success) {
    throw new AggregateError(result.logs, "bundle build failed")
  }
  if (!result.metafile) throw new Error("Bun.build returned no metafile")
  const inputs = Object.keys(result.metafile.inputs)
  await writeFile(join(outdir, "THIRD_PARTY_NOTICES"), await thirdPartyNotices(inputs, packageRoot))
}

const PLUGIN_SOURCES = [
  ".claude-plugin",
  ".mcp.json",
  ".omp-plugin",
  "bin",
  "hooks",
  "package.json",
] as const

export function shippedSkills(
  plugin: "claude-envoy" | "codex-envoy",
  linked = join(packageRoot, "skills"),
  repoSkills = join(repoRoot, "skills"),
): [string, string][] {
  const sources = new Map(readdirSync(linked).map((name) => [name, join(linked, name)]))
  for (const name of pluginSkills(repoSkills, plugin)) {
    const entry = sources.get(name)
    if (entry !== undefined && lstatSync(entry).isSymbolicLink()) {
      throw new Error(
        `skills/${name} is a link, and the front matter of ${join(repoSkills, name, "SKILL.md")} names ${plugin} too: delete the link, since the front matter ships it`,
      )
    }
    if (entry !== undefined) {
      throw new Error(
        `skills/${name} is a copy that a pack staged and its postpack never removed: run bash scripts/pack-skills.sh --restore`,
      )
    }
    sources.set(name, join(repoSkills, name))
  }
  return [...sources.keys()].sort().map((name) => [name, sources.get(name) as string])
}

async function resolvedPath(path: string): Promise<string> {
  let existing = resolve(path)
  const missing: string[] = []
  for (;;) {
    try {
      return join(await realpath(existing), ...missing)
    } catch (error) {
      const parent = dirname(existing)
      if ((error as NodeJS.ErrnoException).code !== "ENOENT" || parent === existing) throw error
      missing.unshift(basename(existing))
      existing = parent
    }
  }
}

function inside(path: string, root: string): boolean {
  const fromRoot = relative(root, path)
  return fromRoot !== ".." && !fromRoot.startsWith(`..${sep}`) && !isAbsolute(fromRoot)
}

async function outRefusal(mode: Mode): Promise<string | null> {
  const out = mode.dir
  const [target, root] = await Promise.all([resolvedPath(out), realpath(repoRoot)])
  if (inside(target, root)) {
    return `${out} is inside the repository (${root}); a pull request never commits a build`
  }
  try {
    if ((await readdir(target)).length > 0) return `${out} exists and is not empty`
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code
    if (code === "ENOTDIR") return `${out} exists and is not a directory`
    if (code !== "ENOENT") throw error
  }
  return null
}

async function buildOut(out: string): Promise<void> {
  await mkdir(out, { recursive: true })
  for (const source of PLUGIN_SOURCES) {
    await cp(join(packageRoot, source), join(out, source), { recursive: true, dereference: true })
  }
  await mkdir(join(out, "skills"))
  for (const [name, source] of shippedSkills("claude-envoy")) {
    await cp(source, join(out, "skills", name), { recursive: true, dereference: true })
  }
  await buildBundles(join(out, "dist"))
}

const CODEX_SOURCES = [".codex-plugin", "bin", "hooks", "package.json", "README.md"] as const

export function codexSkill(
  name: string,
  source: string,
): { readonly skill: string; readonly openaiYaml: string | null } {
  const match = /^---\n([\s\S]*?)\n---\n/.exec(source)
  if (match === null) throw new Error(`skill ${name} has no frontmatter`)
  const lines = (match[1] as string).split("\n")
  const field = lines.find((line) => /^disable-model-invocation\s*:/.test(line))
  if (field === undefined) return { skill: source, openaiYaml: null }
  const value = field.slice(field.indexOf(":") + 1).trim()
  if (value !== "true" && value !== "false") {
    throw new Error(`skill ${name} sets disable-model-invocation to ${value}, not true or false`)
  }
  const kept = lines.filter((line) => line !== field)
  const skill = `---\n${kept.join("\n")}\n---\n${source.slice(match[0].length)}`
  if (value === "false") return { skill, openaiYaml: null }
  const shown = CODEX_EXPLICIT_SKILLS[name]
  if (shown === undefined) {
    throw new Error(
      `skill ${name} sets disable-model-invocation: true, so CODEX_EXPLICIT_SKILLS must describe it`,
    )
  }
  const openaiYaml = [
    "interface:",
    `  display_name: ${JSON.stringify(shown.displayName)}`,
    `  short_description: ${JSON.stringify(shown.shortDescription)}`,
    "policy:",
    "  allow_implicit_invocation: false",
    "",
  ].join("\n")
  return { skill, openaiYaml }
}

export async function buildCodexPlugin(out: string, dist?: string): Promise<void> {
  await mkdir(out, { recursive: true })
  for (const source of CODEX_SOURCES) {
    await cp(join(packageRoot, "codex", source), join(out, source), { recursive: true })
  }
  for (const [name, source] of shippedSkills("codex-envoy")) {
    const { skill, openaiYaml } = codexSkill(name, await readFile(join(source, "SKILL.md"), "utf8"))
    const target = resolve(out, "skills", name)
    const skillFile = join(target, "SKILL.md")
    const agents = join(target, "agents")
    const openaiFile = join(agents, "openai.yaml")
    await mkdir(openaiYaml === null ? target : agents, { recursive: true })
    await cp(source, target, {
      recursive: true,
      dereference: true,
      filter: (_source, dest) => dest !== skillFile && (openaiYaml === null || dest !== openaiFile),
    })
    await writeFile(skillFile, skill, { flag: "wx" })
    if (openaiYaml !== null) await writeFile(openaiFile, openaiYaml, { flag: "wx" })
  }
  if (dist === undefined) await buildBundles(join(out, "dist"))
  else await cp(dist, join(out, "dist"), { recursive: true })
  const staticOutputs = CODEX_SOURCES.map((source) => join(out, source))
  const dispatchShim = join(out, "bin", "dispatch")
  for (const path of [
    out,
    ...(await readdir(out, { recursive: true })).map((entry) => join(out, entry)),
  ]) {
    const entry = await lstat(path)
    if (entry.isSymbolicLink()) continue
    if (staticOutputs.some((root) => path === root || path.startsWith(`${root}${sep}`))) {
      await chmod(path, entry.isDirectory() || path === dispatchShim ? 0o755 : 0o644)
      continue
    }
    const mode = entry.mode & 0o7777
    const runnable = entry.isDirectory() || (mode & 0o100) !== 0
    await chmod(path, (mode & ~0o022) | 0o444 | (runnable ? 0o111 : 0))
  }
}

const USAGE =
  "usage: bun scripts/build.ts --out <dir> | --codex-out <dir> [--dist <built " +
  "dist/>]. dist/ is generated, never committed: release.yaml's claude_envoy_build " +
  "builds it and packs it into the tarballs it publishes to npm."

type Mode =
  | { readonly kind: "out"; readonly dir: string }
  | { readonly kind: "codex-out"; readonly dir: string; readonly dist?: string }

export function parseMode(args: readonly string[]): Mode | null {
  const isValue = (value: string | undefined): value is string =>
    value !== undefined && !value.startsWith("--")
  const [first, second, third, fourth, ...rest] = args
  if (rest.length > 0 || !isValue(second)) return null
  if (first === "--out" && third === undefined) return { kind: "out", dir: second }
  if (first !== "--codex-out") return null
  if (third === undefined) return { kind: "codex-out", dir: second }
  if (third === "--dist" && isValue(fourth)) return { kind: "codex-out", dir: second, dist: fourth }
  return null
}

if (import.meta.main) {
  assertPinnedBun(Bun.version, pinnedBunVersion)
  const mode = parseMode(process.argv.slice(2))
  if (mode === null) {
    process.stderr.write(`${USAGE}\n`)
    process.exit(2)
  }
  const refusal = await outRefusal(mode)
  if (refusal !== null) {
    process.stderr.write(`refusing --${mode.kind}: ${refusal}\n`)
    process.exit(1)
  }
  if (mode.kind === "out") {
    await buildOut(mode.dir)
    process.stdout.write(`built the Claude Envoy plugin into ${resolve(mode.dir)}\n`)
  } else {
    await buildCodexPlugin(mode.dir, mode.dist)
    process.stdout.write(`built the Codex Envoy plugin into ${resolve(mode.dir)}\n`)
  }
}
