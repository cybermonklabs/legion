import { existsSync } from "node:fs"
import {
  chmod,
  cp,
  lstat,
  mkdir,
  readdir,
  readFile,
  realpath,
  rm,
  stat,
  writeFile,
} from "node:fs/promises"
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path"
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract"
import {
  allowModelInvocation,
  COMMUNITY_PACKAGES,
  type CommunityPackage,
  modelInvoked,
  ROLE_SKILL_ROWS,
  type RoleSkillRow,
  roleSkills,
  SKILL_SOURCES,
  type SkillSource,
} from "@legion/pi-shared/role-skills"
import { thirdPartyNotices } from "../../../scripts/third-party-notices"
import { PHASE_HOOK_TOOL_NAME } from "../src/legion-phase-hook"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")
const pinnedBunVersion = (await readFile(join(repoRoot, ".bun-version"), "utf8")).trim()

async function pluginManifest(): Promise<PluginManifest> {
  const manifest = JSON.parse(
    await readFile(join(packageRoot, "package.json"), "utf8"),
  ) as PluginManifest
  return {
    ...manifest,
    legion: { ...manifest.legion, daemonApiVersion: daemonContract(manifest, packageRoot) },
  }
}

export const BUNDLE_ENTRYPOINTS = {
  "envoy-channel": "bin/envoy-channel.ts",
  "session-hook": "hooks/session-hook.ts",
  "session-title-hook": "hooks/session-title-hook.ts",
  "codex-hook": "hooks/codex-hook.ts",
  "codex-tool-hook": "hooks/codex-tool-hook.ts",
  dispatch: "../envoy-client/bin/dispatch.ts",
} as const

export const CLAUDE_TOOL_NAMES: Readonly<Record<string, string | null>> = {
  read: "Read",
  bash: "Bash",
  edit: "Edit",
  write: "Write",
  web_search: "WebSearch",
  glob: null,
  grep: null,
  todo: null,
}

const LEGION_TOOL = "mcp__legion__legion"

export function claudeAgent(file: string, source: string, legionSkills?: Set<string>): string {
  const match = /^---\n([\s\S]*?)\n---\n/.exec(source)
  if (match === null) throw new Error(`${file} has no frontmatter`)
  const lines: string[] = []
  let dropping = false
  let listsTools = false
  for (const line of (match[1] as string).split("\n")) {
    if (line.startsWith("#")) continue
    const key = /^([A-Za-z]+):/.exec(line)?.[1]
    if (key === undefined) {
      if (!dropping) lines.push(line)
      continue
    }
    const value = line.slice(key.length + 1).trim()
    dropping = key === "model"
    if (dropping) continue
    if (key === "tools") {
      const tools = value.split(",").map((name) => {
        const tool = name.trim()
        const mapped = CLAUDE_TOOL_NAMES[tool]
        if (mapped === undefined) {
          throw new Error(`${file} lists the tool ${tool}, which CLAUDE_TOOL_NAMES does not map`)
        }
        return mapped
      })
      const claude = tools.filter((tool): tool is string => tool !== null)
      if (claude.length === 0) throw new Error(`${file} keeps no tool Claude Code has`)
      lines.push(`tools: ${claude.join(", ")}`)
      listsTools = true
    } else if (key === "autoloadSkills") {
      const skills = /^\[(.*)\]$/.exec(value)?.[1]
      if (skills === undefined) throw new Error(`${file}'s autoloadSkills is not a flow list`)
      const names = skills.split(",").map((skill) => {
        const name = skill.trim()
        const plugin =
          legionSkills === undefined || legionSkills.has(name) ? "legion" : "claude-envoy"
        return `${plugin}:${name}`
      })
      lines.push(`skills: [${names.join(", ")}]`)
    } else {
      lines.push(line)
    }
  }
  if (!listsTools) lines.push(`disallowedTools: ${LEGION_TOOL}`)
  return `---\n${lines.join("\n")}\n---\n${source.slice(match[0].length)}`
}

/**
 * Rewrites one `packages/pi-legion/agents` definition as the TOML agent role file Codex reads from
 * the `agents` directory of a configuration layer.
 */
export function codexAgent(file: string, source: string): string {
  const match = /^---\n([\s\S]*?)\n---\n/.exec(source)
  if (match === null) throw new Error(`${file} has no frontmatter`)
  const parsed = Bun.YAML.parse(match[1] as string)
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    throw new Error(`${file}'s frontmatter is no mapping`)
  }
  const { name, description, autoloadSkills } = parsed as Record<string, unknown>
  if (typeof name !== "string" || name.trim() === "") {
    throw new Error(`${file} gives no name, which every Codex agent role file must define`)
  }
  if (typeof description !== "string" || description.trim() === "") {
    throw new Error(`${file} gives no description, which Codex requires of a loaded agent role`)
  }
  const body = source.slice(match[0].length).trim()
  if (body === "") {
    throw new Error(
      `${file} has no prompt, and Codex refuses a discovered agent role file without developer_instructions`,
    )
  }
  const loaded = Array.isArray(autoloadSkills) ? autoloadSkills.map(String) : []
  const one = loaded.length === 1
  const instructions =
    loaded.length === 0
      ? body
      : `${body}\n\nRead the skill${one ? "" : "s"} ${loaded.join(", ")} in full before you start, and follow ${one ? "it" : "them"}.`
  return [
    `name = ${JSON.stringify(name.trim())}`,
    `description = ${JSON.stringify(description.trim())}`,
    `developer_instructions = ${JSON.stringify(instructions)}`,
    "",
  ].join("\n")
}

// biome-ignore-start lint/suspicious/noTemplateCurlyInString: Claude Code substitutes each `${…}`
const LEGION_HOOKS: readonly {
  readonly event: string
  readonly matcher?: string
  readonly input: Readonly<Record<string, string>>
  readonly timeout: number
}[] = [
  {
    event: "PreToolUse",
    matcher: LEGION_TOOL,
    input: { event: "PreToolUse", agentId: "${agent_id}" },
    timeout: 10,
  },
  {
    event: "Stop",
    input: {
      event: "Stop",
      lastAssistantMessage: "${last_assistant_message}",
      stopHookActive: "${stop_hook_active}",
      backgroundTasks: "${background_tasks}",
    },
    timeout: 30,
  },
  {
    event: "StopFailure",
    input: { event: "StopFailure", lastAssistantMessage: "${last_assistant_message}" },
    timeout: 10,
  },
  {
    event: "PostToolUse",
    input: {
      event: "PostToolUse",
      toolName: "${tool_name}",
      agentId: "${agent_id}",
      backgroundTaskId: "${tool_response.backgroundTaskId}",
      launchedAgentId: "${tool_response.agentId}",
      launchStatus: "${tool_response.status}",
      stoppedTaskId: "${tool_response.task_id}",
    },
    timeout: 10,
  },
  {
    event: "PostToolUseFailure",
    input: { event: "PostToolUseFailure", toolName: "${tool_name}", agentId: "${agent_id}" },
    timeout: 10,
  },
  {
    event: "UserPromptSubmit",
    input: { event: "UserPromptSubmit", prompt: "${prompt}" },
    timeout: 10,
  },
]
// biome-ignore-end lint/suspicious/noTemplateCurlyInString: the hook inputs end here.

function roleSkillDirectories(
  source: SkillSource,
  names: readonly string[],
): { name: string; dir: string }[] {
  return names.map((name) => {
    const dir =
      source === "legion"
        ? join(repoRoot, "skills", name)
        : join(packageRoot, "node_modules", source, "skills", name)
    if (!existsSync(join(dir, "SKILL.md"))) {
      throw new Error(
        `${source} skill "${name}", which the role skill table names, is not at ${join(dir, "SKILL.md")}`,
      )
    }
    return { name, dir }
  })
}

interface SkillScripts {
  readonly scripts: readonly string[]
  readonly siblings: readonly string[]
}

const SKILL_EXECUTABLES: Partial<Record<CommunityPackage, Record<string, SkillScripts>>> = {
  superpowers: {
    "executing-plans": {
      scripts: ["scripts/task-done", "scripts/task-start"],
      siblings: ["subagent-driven-development"],
    },
    "subagent-driven-development": {
      scripts: ["scripts/review-package", "scripts/sdd-workspace", "scripts/task-brief"],
      siblings: [],
    },
  },
}

type SkillHost = "claude" | "codex"

async function copyRowSkills(
  row: RoleSkillRow,
  source: SkillSource,
  names: readonly string[],
  into: string,
  host: SkillHost,
): Promise<string[]> {
  const reads: string[] = []
  if (names.length > 0) await mkdir(into, { recursive: true })
  for (const { name, dir } of roleSkillDirectories(source, names)) {
    const runs = source === "legion" ? undefined : SKILL_EXECUTABLES[source]?.[name]
    for (const sibling of runs?.siblings ?? []) {
      if (!names.includes(sibling)) {
        throw new Error(
          `the ${row}'s row gives the ${source} skill "${name}" without "${sibling}", whose scripts it runs by their path`,
        )
      }
    }
    const executables = new Set(runs?.scripts)
    for (const script of executables) {
      const info = await stat(join(dir, script)).catch(() => undefined)
      if (info === undefined || !info.isFile() || (info.mode & 0o100) === 0) {
        throw new Error(
          `${join(dir, script)} is no executable file of the pinned ${source} release, and its skill "${name}" is run by its path (SKILL_EXECUTABLES)`,
        )
      }
    }
    const target = join(into, name)
    await cp(dir, target, { recursive: true, dereference: true })
    await chmod(target, 0o755)
    for (const entry of await readdir(target, { recursive: true, withFileTypes: true })) {
      const path = join(entry.parentPath, entry.name)
      const executable = entry.isDirectory() || executables.has(relative(target, path))
      await chmod(path, executable ? 0o755 : 0o644)
    }
    if (modelInvoked(source, name)) {
      const file = join(target, "SKILL.md")
      await writeFile(file, allowModelInvocation(file, await readFile(file, "utf8")))
    }
    if (host === "codex") await writeCodexSkill(name, target)
    if (source !== "legion") continue
    for (const entry of await readdir(dir, { recursive: true, withFileTypes: true })) {
      if (!entry.isDirectory()) reads.push(join(entry.parentPath, entry.name))
    }
  }
  return reads
}

async function communityPluginVersion(source: CommunityPackage): Promise<string> {
  const path = join(packageRoot, "node_modules", source, ".claude-plugin", "plugin.json")
  const manifest = JSON.parse(await readFile(path, "utf8")) as { name?: unknown; version?: unknown }
  if (manifest.name !== source || typeof manifest.version !== "string") {
    throw new Error(
      `${path} names the plugin ${JSON.stringify(manifest.name)} at version ${JSON.stringify(manifest.version)}; Legion loads it as "${source}", the name its skills call one another by`,
    )
  }
  return manifest.version
}

async function writePluginManifest(root: string, manifest: Record<string, string>): Promise<void> {
  await mkdir(join(root, ".claude-plugin"), { recursive: true })
  await writeFile(
    join(root, ".claude-plugin", "plugin.json"),
    `${JSON.stringify(manifest, null, 2)}\n`,
  )
}

type ProfileAgents = ReadonlyMap<string, { readonly path: string; readonly text: string }>

async function shippedAgents(): Promise<ProfileAgents> {
  const directory = join(repoRoot, "packages", "pi-legion", "agents")
  const agents = new Map<string, { readonly path: string; readonly text: string }>()
  for (const name of (await readdir(directory)).filter((file) => file.endsWith(".md")).sort()) {
    const path = join(directory, name)
    agents.set(name, { path, text: await readFile(path, "utf8") })
  }
  return agents
}

async function writeAgents(
  agents: ProfileAgents,
  into: string,
  skills: Set<string>,
): Promise<string[]> {
  await mkdir(into)
  for (const [name, { text }] of agents) {
    await writeFile(join(into, name), claudeAgent(name, text, skills))
  }
  return [...agents.values()].map(({ path }) => path)
}

async function writeCodexAgents(agents: ProfileAgents, into: string): Promise<string[]> {
  await mkdir(into, { recursive: true })
  for (const [name, { text }] of agents) {
    await writeFile(join(into, `${basename(name, ".md")}.toml`), codexAgent(name, text))
  }
  return [...agents.values()].map(({ path }) => path)
}

async function writeLegionHooks(root: string): Promise<void> {
  await mkdir(join(root, "hooks"))
  await writeFile(
    join(root, "hooks", "hooks.json"),
    `${JSON.stringify(
      {
        description:
          "Legion: tell a phase worker whose turn ends with its phase still open, and keep the legion tool to the role's own agent, through the legion_phase_hook tool on the pane's own Legion MCP server.",
        hooks: Object.fromEntries(
          LEGION_HOOKS.map(({ event, matcher, input, timeout }) => [
            event,
            [
              {
                ...(matcher === undefined ? {} : { matcher }),
                hooks: [
                  {
                    type: "mcp_tool",
                    server: "legion",
                    tool: PHASE_HOOK_TOOL_NAME,
                    input,
                    timeout,
                  },
                ],
              },
            ],
          ]),
        ),
      },
      null,
      2,
    )}\n`,
  )
}

export async function buildLegionPlugin(outdir: string): Promise<string[]> {
  const reads: string[] = []
  let rebuiltAgents: ProfileAgents | undefined
  const versions = new Map<CommunityPackage, string>()
  for (const source of COMMUNITY_PACKAGES) {
    versions.set(source, await communityPluginVersion(source))
  }
  for (const row of ROLE_SKILL_ROWS) {
    const skills = roleSkills(row)
    for (const source of COMMUNITY_PACKAGES) {
      const root = join(outdir, "roles", row, source)
      const version = versions.get(source) as string
      await writePluginManifest(root, {
        name: source,
        version,
        description: `The ${source} skills of the ${row}'s row of Legion's role skill table, copied from ${source} ${version} by packages/claude-envoy/scripts/build.ts, unchanged but for the disable-model-invocation line of a skill Legion's prompts load, with no hook, command or agent of that package.`,
      })
      reads.push(
        ...(await copyRowSkills(row, source, skills[source], join(root, "skills"), "claude")),
      )
      await cp(join(packageRoot, "node_modules", source, "LICENSE"), join(root, "LICENSE"), {
        dereference: true,
      })
      await chmod(join(root, "LICENSE"), 0o644)
      reads.push(join(repoRoot, "bun.lock"), join(packageRoot, "package.json"))
    }
    const root = join(outdir, "roles", row, "legion")
    await writePluginManifest(root, {
      name: "legion",
      description: `Legion's skills, task agents and phase reminder for the ${row} on Claude Code, generated from the repository's skills/ and packages/pi-legion/agents by packages/claude-envoy/scripts/build.ts.`,
    })
    reads.push(
      ...(await copyRowSkills(row, "legion", skills.legion, join(root, "skills"), "claude")),
    )
    const staged = new Set(skills.legion)
    rebuiltAgents ??= await shippedAgents()
    reads.push(...(await writeAgents(rebuiltAgents, join(root, "agents"), staged)))
    await writeLegionHooks(root)
    const codex = join(outdir, "roles", row, "codex")
    await mkdir(join(codex, "skills"), { recursive: true })
    for (const source of SKILL_SOURCES) {
      reads.push(
        ...(await copyRowSkills(row, source, skills[source], join(codex, "skills"), "codex")),
      )
    }
    reads.push(...(await writeCodexAgents(rebuiltAgents, join(codex, "agents"))))
  }
  return [...new Set(reads)]
}

export function assertPinnedBun(running: string, pinned: string): void {
  if (running === pinned) return
  throw new Error(
    `refusing to build under Bun ${running}: .bun-version pins ${pinned}, and the bundler's ` +
      `output depends on the exact Bun build (LEGION-568). Invoke the pinned binary's own path ` +
      `directly — not "bun run", which resolves "bun" from PATH — when a version manager's ` +
      "default differs from the pin.",
  )
}

export async function buildBundles(
  outdir: string,
  entrypoints: readonly string[] = Object.values(BUNDLE_ENTRYPOINTS),
): Promise<string[]> {
  assertPinnedBun(Bun.version, pinnedBunVersion)
  const target = resolve(outdir)
  const callerDirectory = process.cwd()
  process.chdir(packageRoot)
  try {
    return await bundleFromPackageRoot(target, entrypoints)
  } finally {
    process.chdir(callerDirectory)
  }
}

async function bundleFromPackageRoot(
  outdir: string,
  entrypoints: readonly string[],
): Promise<string[]> {
  const manifestPath = join(packageRoot, "package.json")
  const manifest = JSON.stringify(await pluginManifest())
  let manifestInlined = false
  const result = await Bun.build({
    entrypoints: entrypoints.map((entry) => join(packageRoot, entry)),
    outdir,
    target: "bun",
    minify: false,
    sourcemap: "none",
    naming: "[name].[ext]",
    metafile: true,
    plugins: [
      {
        name: "plugin-manifest",
        setup(build) {
          build.onLoad({ filter: /[\\/]package\.json$/ }, async ({ path }) => {
            if (path !== manifestPath) {
              return { contents: await readFile(path, "utf8"), loader: "json" }
            }
            manifestInlined = true
            return { contents: manifest, loader: "json" }
          })
        },
      },
    ],
  })
  if (!result.success) {
    throw new AggregateError(result.logs, "bundle build failed")
  }
  if (!result.metafile) throw new Error("Bun.build returned no metafile")
  if (!manifestInlined) {
    throw new Error(`no bundle imported ${manifestPath}, so none states this tree's contract`)
  }
  const inputs = Object.keys(result.metafile.inputs)
  await writeFile(join(outdir, "THIRD_PARTY_NOTICES"), await thirdPartyNotices(inputs, packageRoot))
  return inputs.map((input) => resolve(packageRoot, input))
}

const PLUGIN_SOURCES = [
  ".claude-plugin",
  ".mcp.json",
  ".omp-plugin",
  "bin",
  "hooks",
  "skills",
] as const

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
  if (mode.kind === "out" && mode.reads !== undefined) {
    if (inside(await resolvedPath(mode.reads), target)) {
      return `--reads ${mode.reads} is inside ${out}, and the record of the build's reads is no file of the plugin`
    }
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

export interface BuildReads {
  readonly bundles: readonly string[]
  readonly legion: readonly string[]
}

async function buildOut(out: string, reads: string | undefined): Promise<void> {
  if (reads !== undefined) await rm(reads, { force: true })
  await mkdir(out, { recursive: true })
  for (const source of PLUGIN_SOURCES) {
    await cp(join(packageRoot, source), join(out, source), { recursive: true, dereference: true })
  }
  await writeFile(join(out, "package.json"), `${JSON.stringify(await pluginManifest(), null, 2)}\n`)
  const bundles = await buildBundles(join(out, "dist"))
  const legion = await buildLegionPlugin(join(out, "legion"))
  const codexRole = await buildBundles(join(out, "legion"), ["src/legion/codex-role-server.ts"])
  if (reads === undefined) return
  const record: BuildReads = {
    bundles: [...new Set([...bundles, ...codexRole])]
      .map((path) => relative(repoRoot, path))
      .sort(),
    legion: legion.map((path) => relative(repoRoot, path)).sort(),
  }
  await mkdir(dirname(reads), { recursive: true })
  await writeFile(reads, `${JSON.stringify(record, null, 2)}\n`)
}

const CODEX_SOURCES = [".codex-plugin", "bin", "hooks", "package.json", "README.md"] as const

export const CODEX_EXPLICIT_SKILLS: Readonly<
  Record<string, { readonly displayName: string; readonly shortDescription: string }>
> = {
  "thermonuclear-code-quality": {
    displayName: "Thermonuclear Code Quality",
    shortDescription: "Deep maintainability audit of a branch or PR diff",
  },
  "thermonuclear-deep-review": {
    displayName: "Thermonuclear Deep Review",
    shortDescription: "Deep correctness and security review of a diff",
  },
}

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

async function writeCodexSkill(name: string, target: string): Promise<void> {
  const file = join(target, "SKILL.md")
  const { skill, openaiYaml } = codexSkill(name, await readFile(file, "utf8"))
  await writeFile(file, skill)
  if (openaiYaml === null) return
  await mkdir(join(target, "agents"), { recursive: true })
  await writeFile(join(target, "agents", "openai.yaml"), openaiYaml)
}

export async function buildCodexPlugin(out: string, dist?: string): Promise<void> {
  await mkdir(out, { recursive: true })
  for (const source of CODEX_SOURCES) {
    await cp(join(packageRoot, "codex", source), join(out, source), { recursive: true })
  }
  const skills = join(packageRoot, "skills")
  for (const name of (await readdir(skills)).sort()) {
    const source = join(skills, name)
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
  "usage: bun scripts/build.ts --out <dir> [--reads <file>] | --codex-out <dir> [--dist <built " +
  "dist/>]. dist/ and legion/ are generated, never committed: release.yaml's claude_envoy_build " +
  "builds them and packs them into the tarballs it publishes to npm. --reads writes the record " +
  "of every file the build read, which tests/build-inputs.test.ts checks."

type Mode =
  | { readonly kind: "out"; readonly dir: string; readonly reads?: string }
  | { readonly kind: "codex-out"; readonly dir: string; readonly dist?: string }

export function parseMode(args: readonly string[]): Mode | null {
  const isValue = (value: string | undefined): value is string =>
    value !== undefined && !value.startsWith("--")
  const [first, second, third, fourth, ...rest] = args
  if (rest.length > 0 || !isValue(second)) return null
  if (first === "--out" && third === undefined) return { kind: "out", dir: second }
  if (first === "--out" && third === "--reads" && isValue(fourth)) {
    return { kind: "out", dir: second, reads: fourth }
  }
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
    await buildOut(mode.dir, mode.reads)
    process.stdout.write(`built the Claude Envoy plugin into ${resolve(mode.dir)}\n`)
  } else {
    await buildCodexPlugin(mode.dir, mode.dist)
    process.stdout.write(`built the Codex Envoy plugin into ${resolve(mode.dir)}\n`)
  }
}
