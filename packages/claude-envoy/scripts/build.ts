// Bundle the plugin's executables into self-contained files the Claude Code
// plugin cache can run: the cache holds the published package's tree with no
// node_modules, so every dependency (workspace packages included) is inlined
// here, with `THIRD_PARTY_NOTICES` beside the bundles holding the license of
// every third-party package they inline. The same build generates `legion/`, the plugins each
// role's Claude Code pane loads beside this one (`buildLegionPlugins`).
//
// `dist/` and `legion/` are generated, never committed: release.yaml's
// claude_envoy_build builds them with scripts/verify-build.sh and packs them
// into the tarball it publishes to npm, and no mode writes them into the
// package. The one mode builds only on the Bun the repo-root `.bun-version`
// pins, because bundler output depends on the exact Bun build (LEGION-568):
//   --out <dir>  make <dir>, a new or empty directory outside the repository, a
//                runnable copy of the plugin built from this tree, whose package.json
//                and bundles declare the tree's daemon API contract (`pluginManifest`).
//
// scripts/build-inputs.txt must name every file this build reads, since
// release.yaml's $CLAUDE_ENVOY_VERSION_ARGS covers that list and a build input missing from it is
// one no release bumps a version for. tests/build-inputs.test.ts checks it against what
// buildBundles and buildLegionPlugins report reading; a file this script reads by path or
// imports from outside the listed packages (.bun-version, scripts/third-party-notices.ts, the
// scripts it runs) is listed by hand.
import { existsSync } from "node:fs"
import {
  chmod,
  cp,
  lstat,
  mkdir,
  readdir,
  readFile,
  realpath,
  stat,
  writeFile,
} from "node:fs/promises"
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path"
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract"
import { LEGACY_ONLY_AGENTS, type RoleProfile } from "@legion/pi-shared/role-profile"
import {
  COMMUNITY_PACKAGES,
  type CommunityPackage,
  LEGACY_LEGION_SKILLS,
  ROLE_SKILL_ROWS,
  type RoleSkillRow,
  roleSkills,
  type SkillSource,
} from "@legion/pi-shared/role-skills"
import { thirdPartyNotices } from "../../../scripts/third-party-notices"
import { PHASE_HOOK_TOOL_NAME } from "../src/legion-phase-hook"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")
/** Read once, here, rather than wherever it is needed: every caller below compares against the
 *  same string for the same process, and `assertPinnedBun`'s test already covers the comparison
 *  itself without needing a real file on disk. */
const pinnedBunVersion = (await readFile(join(repoRoot, ".bun-version"), "utf8")).trim()

/** The package's manifest as the plugin carries it: the committed one with this tree's daemon API
 *  contract as `legion.daemonApiVersion` (`daemonContract`), the number the daemon's boot gate
 *  holds the installed manifest to. The committed manifest names none; where the package's
 *  manifest holds one, as release.yaml's claude_envoy_build writes it before it builds
 *  (.github/scripts/release-claude-envoy-version.sh), that one is kept. `--out` writes this as the
 *  plugin's package.json, and every bundle inlines it in place of the committed one, so the code a
 *  pane runs states the contract its manifest declares. */
async function pluginManifest(): Promise<PluginManifest> {
  const manifest = JSON.parse(
    await readFile(join(packageRoot, "package.json"), "utf8"),
  ) as PluginManifest
  return {
    ...manifest,
    legion: { ...manifest.legion, daemonApiVersion: daemonContract(manifest, packageRoot) },
  }
}

/** Output name -> source entrypoint, relative to the package root. `dispatch` is the `dispatch`
 *  CLI that `bin/dispatch` runs, built from the shared library's entry. `session-title-hook` is a
 *  bundle of its own rather than a mode of `session-hook`, because Claude Code blocks the user's
 *  prompt on it: an ESM entrypoint evaluates its whole module graph before it reads `argv`, so
 *  sharing one would make every prompt pay for zod and the Dispatch client. */
export const BUNDLE_ENTRYPOINTS = {
  "envoy-channel": "bin/envoy-channel.ts",
  "session-hook": "hooks/session-hook.ts",
  "session-title-hook": "hooks/session-title-hook.ts",
  // The Codex CLI's hooks: `codex-tool-hook` runs after every tool call, so it is a
  // bundle of its own that imports the inbox alone, as `session-title-hook` is for each prompt.
  "codex-hook": "hooks/codex-hook.ts",
  "codex-tool-hook": "hooks/codex-tool-hook.ts",
  dispatch: "../envoy-client/bin/dispatch.ts",
} as const

/** Oh My Pi's tool names, as pi-legion's agents list them, to Claude Code's. A tool this Claude
 *  Code build lacks maps to nothing: it has no Glob or Grep tool (an agent searches with `rg` or
 *  `fd` through Bash where it has Bash), and its own task list stands in for `todo`. A name in
 *  neither list is refused, so a new tool is mapped on purpose. `web_search` reads no file, and
 *  it is here because an agent that must read no file of the repository still needs one tool
 *  Claude Code has: `claudeAgent` refuses a definition whose every tool maps to nothing. */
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

/** One pi-legion agent file in Claude Code's agent format. The frontmatter keeps `name`,
 *  `description` and `color`; `tools` is mapped through `CLAUDE_TOOL_NAMES`; `autoloadSkills`
 *  becomes `skills`, each namespaced by the plugin that ships it — `legion:<skill>` for one the
 *  generated plugin stages, `claude-envoy:<skill>` for one this package ships, since a phase
 *  worker installs both and Claude Code resolves a namespaced name in its own plugin alone;
 *  `model` (an Oh My Pi model
 *  role, which Claude Code does not read, so the agent runs on the pane's model) and every
 *  comment are dropped. The body is kept as it is. No shipped agent declares `blocking`
 *  (`packages/pi-legion/src/shipped-agents.test.ts`), so nothing here reads it. */
export function claudeAgent(file: string, source: string, legionSkills?: Set<string>): string {
  const match = /^---\n([\s\S]*?)\n---\n/.exec(source)
  if (match === null) throw new Error(`${file} has no frontmatter`)
  const lines: string[] = []
  let dropping = false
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
  return `---\n${lines.join("\n")}\n---\n${source.slice(match[0].length)}`
}

/** The phase reminder's hook entries (INFRA-220): the events Claude Code fires at a phase
 *  worker, each an `mcp_tool` hook on the pane's own Legion MCP server, which `claude` registers
 *  as the bare name `legion` (packages/daemon/internal/runtime/tmux/claude.go), and on the tool
 *  `legion_phase_hook` that server offers (packages/claude-envoy/src/legion-phase-hook.ts).
 *  Claude Code substitutes each `${…}` as a string, which the endpoint parses.
 *
 *  They belong to the Legion plugin alone, never to `hooks/hooks.json`: `@sjawhar/claude-envoy`
 *  is also installed as a plain Claude Code plugin, where `--mcp-config` registers no `legion`
 *  server and every one of these would be a hook error on every turn. A Legion pane loads both
 *  plugin directories, so its worker still gets them. */
// biome-ignore-start lint/suspicious/noTemplateCurlyInString: Claude Code substitutes each `${…}`
// into the hook's input before it calls the tool; they are its syntax, not this file's.
const LEGION_HOOKS: readonly {
  readonly event: string
  readonly input: Readonly<Record<string, string>>
  readonly timeout: number
}[] = [
  {
    event: "Stop",
    input: {
      event: "Stop",
      lastAssistantMessage: "${last_assistant_message}",
      stopHookActive: "${stop_hook_active}",
      // The session's own background tasks, each `{ id, type, status, description, command }`,
      // rendered as JSON text: a turn that ends with one still running is a worker waiting to be
      // woken by it rather than a stalled one, and earns no reminder.
      backgroundTasks: "${background_tasks}",
    },
    // The `Stop` answer waits on two daemon calls, each bounded at 3 s: the reminder's owed check
    // (OWED_READ_BOUND_MS, packages/pi-shared/src/phase-reminder.ts) and the activity report
    // (ACTIVITY_REPORT_BOUND_MS, packages/pi-shared/src/session-activity.ts). The others answer
    // from memory and the state file alone.
    timeout: 30,
  },
  {
    event: "StopFailure",
    input: { event: "StopFailure", lastAssistantMessage: "${last_assistant_message}" },
    timeout: 10,
  },
  {
    event: "PostToolUse",
    input: { event: "PostToolUse", toolName: "${tool_name}", agentId: "${agent_id}" },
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

/** The directory of each skill `names` holds of `source`: a Legion skill's under the
 *  repository's `skills/`, a community package's under this package's own installed copy of the
 *  release it pins, which is the release `@sjawhar/pi-legion` bundles. A skill that is not there is
 *  refused, naming it and the path: a role would otherwise launch without a skill its prompt names. */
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

/** One skill's entry of `SKILL_EXECUTABLES`: the scripts it runs by their path, and the sibling
 *  skills whose scripts it runs. */
interface SkillScripts {
  readonly scripts: readonly string[]
  readonly siblings: readonly string[]
}

/** The scripts of a community skill that the skills of the rows run by their path rather than
 *  through an interpreter, by package and skill, each relative to its skill's directory, with the
 *  sibling skills whose scripts that skill runs in turn. At superpowers 7.0.2, executing-plans
 *  tells its reader to run its own scripts/task-start and scripts/task-done, and
 *  subagent-driven-development's scripts/sdd-workspace and scripts/review-package, each by its
 *  absolute path; task-start runs subagent-driven-development's scripts/task-brief by its path,
 *  and task-done that skill's scripts/sdd-workspace. Every other script of the rows' skills is run
 *  through `bash` or a Python interpreter by the text or the script that names it.
 *
 *  In a role's plugin these keep their execute bits and every other copied file is 0644, so a
 *  script a skill runs by its path runs, and nothing else of a package is executable. A pinned
 *  release that moves one of them or ships it without its execute bit fails the build, and so does
 *  a row that gives one of these skills without the siblings it names. `.github/scripts/
 *  release-push.sh` check-built accepts an executable file of a build at these paths alone (its
 *  `skill_scripts` and `skill_siblings`), so a change here is a change there. */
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

/** The skills of a community package that Legion's role prompts load and that the pinned release
 *  keeps for a person's command, by package: their frontmatter says `disable-model-invocation:
 *  true`, which Claude Code's `Skill` tool takes to refuse the model the skill unless a person typed
 *  its command that turn, and no person types in a role. A row's copy of each drops that one line
 *  (`allowModelInvocation`) and keeps every other byte of the release. At compound-engineering
 *  3.39.0 the tester's and the architect's prompts load ce-dogfood. Only a row that holds the skill
 *  has the copy, so no other role finds it, and every other skill so marked keeps its mark. A
 *  release whose copy holds no such line fails the build, so an entry goes when its mark does. */
const MODEL_INVOKED: Partial<Record<CommunityPackage, readonly string[]>> = {
  "compound-engineering": ["ce-dogfood"],
}

/** The frontmatter line `MODEL_INVOKED` drops. */
const MODEL_INVOCATION_OFF = "disable-model-invocation: true\n"

/** Takes `MODEL_INVOCATION_OFF` out of the frontmatter of `file`, a skill's copied SKILL.md,
 *  leaving every other byte as it was, or refuses a file whose frontmatter holds no such line. */
async function allowModelInvocation(file: string): Promise<void> {
  const text = await readFile(file, "utf8")
  const end = text.startsWith("---\n") ? text.indexOf("\n---\n", 3) : -1
  const at = end < 0 ? -1 : text.slice(0, end + 1).indexOf(`\n${MODEL_INVOCATION_OFF}`)
  if (at < 0) {
    throw new Error(
      `${file}'s frontmatter holds no "${MODEL_INVOCATION_OFF.trim()}" line, and MODEL_INVOKED names its skill`,
    )
  }
  await writeFile(file, text.slice(0, at + 1) + text.slice(at + 1 + MODEL_INVOCATION_OFF.length))
}

/** Copies `names`, the skills of `source` in `row`, into `into`, made when there is one; returns
 *  the repository files it read for a Legion skill, as `buildLegionPlugins` reports them (a
 *  community skill's files come from node_modules, which the caller reports in their place). Each
 *  skill is copied whole, not linked: Claude Code resolves a component path inside the plugin root
 *  with every symlink followed, and a link to a sibling package directory escapes it. Each copied
 *  directory is 0755, each script `SKILL_EXECUTABLES` names 0755 and every other file 0644, and a
 *  skill `MODEL_INVOKED` names loses its `disable-model-invocation` line. */
async function copyRowSkills(
  row: RoleSkillRow,
  source: SkillSource,
  names: readonly string[],
  into: string,
): Promise<string[]> {
  const reads: string[] = []
  if (names.length > 0) await mkdir(into)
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
    for (const entry of await readdir(target, { recursive: true, withFileTypes: true })) {
      const path = join(entry.parentPath, entry.name)
      const executable = entry.isDirectory() || executables.has(relative(target, path))
      await chmod(path, executable ? 0o755 : 0o644)
    }
    if (source !== "legion" && MODEL_INVOKED[source]?.includes(name)) {
      await allowModelInvocation(join(target, "SKILL.md"))
    }
    if (source !== "legion") continue
    for (const entry of await readdir(dir, { recursive: true, withFileTypes: true })) {
      if (!entry.isDirectory()) reads.push(join(entry.parentPath, entry.name))
    }
  }
  return reads
}

/** The version of the pinned release of `source`, read off its own Claude Code plugin manifest,
 *  whose name is the one its skills call one another by (`superpowers:writing-plans`). That name
 *  must be `source`, the name the role skill table, the daemon's launch
 *  (claudelaunch.RolePluginDirs) and the role prompt's Claude Code part give it, so a release that
 *  renames its plugin is refused. */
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

/** `manifest` as the plugin manifest `root` holds. */
async function writePluginManifest(root: string, manifest: Record<string, string>): Promise<void> {
  await mkdir(join(root, ".claude-plugin"), { recursive: true })
  await writeFile(
    join(root, ".claude-plugin", "plugin.json"),
    `${JSON.stringify(manifest, null, 2)}\n`,
  )
}

/** One profile's task agents by file name, each with the path it is read from and its text. */
type ProfileAgents = ReadonlyMap<string, { readonly path: string; readonly text: string }>

/** The task agents of `profile`: pi-legion's `agents/`, and under rebuilt its
 *  `profiles/rebuilt/agents/` beside them, less `LEGACY_ONLY_AGENTS`. */
async function profileAgents(profile: RoleProfile): Promise<ProfileAgents> {
  const base = join(repoRoot, "packages", "pi-legion", "agents")
  const directories =
    profile === "rebuilt"
      ? [base, join(repoRoot, "packages", "pi-legion", "profiles", "rebuilt", "agents")]
      : [base]
  const sources = new Map<string, string>()
  for (const directory of directories) {
    for (const name of (await readdir(directory)).filter((file) => file.endsWith(".md")).sort()) {
      if (profile === "rebuilt" && LEGACY_ONLY_AGENTS.some((agent) => name === `${agent}.md`))
        continue
      sources.set(name, join(directory, name))
    }
  }
  const agents = new Map<string, { readonly path: string; readonly text: string }>()
  for (const [name, path] of sources) agents.set(name, { path, text: await readFile(path, "utf8") })
  return agents
}

/** Writes `agents` into `into`, made here, in Claude Code's format (`claudeAgent`); returns the
 *  path each was read from. */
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

/** The phase reminder's hooks (`LEGION_HOOKS`) as `root/hooks/hooks.json`. */
async function writeLegionHooks(root: string): Promise<void> {
  await mkdir(join(root, "hooks"))
  await writeFile(
    join(root, "hooks", "hooks.json"),
    `${JSON.stringify(
      {
        description:
          "Legion: tell a phase worker whose turn ends with its phase still open, through the legion_phase_hook tool on the pane's own Legion MCP server.",
        hooks: Object.fromEntries(
          LEGION_HOOKS.map(({ event, input, timeout }) => [
            event,
            [
              {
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

/** `legion/`, the generated plugins a Claude Code pane loads with `--plugin-dir` beside this one
 *  (packages/daemon/internal/claudelaunch). Under `role_profile: legacy`, the default, a pane loads
 *  `legion/` itself: the Legion plugin as releases before the role profiles built it, holding the
 *  legacy Legion catalog (`LEGACY_LEGION_SKILLS`), pi-legion's task agents in Claude Code's format
 *  and the phase reminder's hooks at `legion/hooks/hooks.json`. Under `role_profile: rebuilt`, it
 *  loads its row's plugins (RolePluginDirs): for each row of the role skill table
 *  (`@legion/pi-shared/role-skills`), one plugin for each skill source, at `roles/<row>/<source>`,
 *  each named for its source, so Claude Code names a skill `<source>:<skill>`, the name a community
 *  skill calls its siblings by (`superpowers:writing-plans`). Each holds the skills of that row and
 *  source alone, copied whole (`copyRowSkills`), since Claude Code loads every skill of a plugin it
 *  is given and a permission rule can deny a skill but not hide it, and a component path must stay
 *  inside the plugin root. Every plugin is written for every row, one with no skill holding no
 *  `skills/`.
 *
 *  A row's `legion` also holds pi-legion's task agents of the rebuilt profile in Claude Code's
 *  format (`claudeAgent`) and the phase reminder's hooks (`LEGION_HOOKS`) at
 *  `roles/<row>/legion/hooks/hooks.json`. A community package's plugin holds its manifest under
 *  the package's own plugin name and version, the skills, and the package's LICENSE, which every
 *  copy of its skills carries. No other file of a community package is copied — no extension, hook,
 *  command or agent — so neither its start text nor its code reaches a role. Generated, never
 *  edited by hand.
 *
 *  Returns, as `buildBundles` does, the absolute path of every repository file it read: each agent
 *  file, and the source each copied Legion skill file came from. A community package's files come
 *  from node_modules, which `bun install` fills from the lockfile and this package's manifest, so
 *  those two are reported in their place, as the bundles' node_modules inputs are.
 *  tests/build-inputs.test.ts checks the input list against it, so a source added here is one the
 *  list must name rather than one the test can miss. Callers that only want the output ignore the
 *  result. */
export async function buildLegionPlugins(outdir: string): Promise<string[]> {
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
      reads.push(...(await copyRowSkills(row, source, skills[source], join(root, "skills"))))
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
    reads.push(...(await copyRowSkills(row, "legion", skills.legion, join(root, "skills"))))
    // The Legion skills this row stages, so an agent's `autoloadSkills` entry that is not one of
    // them is namespaced to the package that does ship it (this one), which a phase worker
    // installs beside this plugin.
    const staged = new Set(skills.legion)
    rebuiltAgents ??= await profileAgents("rebuilt")
    reads.push(...(await writeAgents(rebuiltAgents, join(root, "agents"), staged)))
    await writeLegionHooks(root)
  }
  const legacy = outdir
  await writePluginManifest(legacy, {
    name: "legion",
    description:
      "Legion's skills and task agents for a phase worker running on Claude Code, generated from the repository's skills/ and packages/pi-legion/agents by packages/claude-envoy/scripts/build.ts.",
  })
  reads.push(
    ...(await copyRowSkills("controller", "legion", LEGACY_LEGION_SKILLS, join(legacy, "skills"))),
  )
  reads.push(
    ...(await writeAgents(
      await profileAgents("legacy"),
      join(legacy, "agents"),
      new Set(LEGACY_LEGION_SKILLS),
    )),
  )
  await writeLegionHooks(legacy)
  return [...new Set(reads)]
}

/**
 * `bun run verify-build` spawns a new "bun" process to run this file: package.json's script text
 * is a shell command, and Bun's own `run` resolves the "bun" in it from PATH rather than reusing
 * whichever binary the caller invoked `bun run` with. A devbox whose
 * default Bun (a version manager's active version, distinct from the one the caller meant to
 * invoke) differs from the repository's pin then silently bundles with that other build instead —
 * and the bundler's literal output depends on the exact Bun build (LEGION-568): confirmed directly
 * between a devbox and the CI runner, and between two Bun releases on one machine, same source,
 * same lockfile. This refuses rather than publish whatever that other build produced. Exported so
 * the test can check the message without installing a second real Bun.
 */
export function assertPinnedBun(running: string, pinned: string): void {
  if (running === pinned) return
  throw new Error(
    `refusing to build under Bun ${running}: .bun-version pins ${pinned}, and the bundler's ` +
      `output depends on the exact Bun build (LEGION-568). Invoke the pinned binary's own path ` +
      `directly — not "bun run", which resolves "bun" from PATH — when a version manager's ` +
      "default differs from the pin.",
  )
}

/** The bundles and their notices, built into `outdir`; returns the absolute path of every file the
 *  bundles read (the metafile's inputs), which tests/build-inputs.test.ts checks the input list
 *  against. Bun writes each inlined module's path into the bundle relative to the working
 *  directory (`// ../envoy-client/bin/dispatch.ts` from the package, `// packages/envoy-client/...`
 *  from the repository root), so the build runs from the package root whatever the caller's
 *  directory: the published bytes and every check of them then agree. */
export async function buildBundles(outdir: string): Promise<string[]> {
  assertPinnedBun(Bun.version, pinnedBunVersion)
  const target = resolve(outdir)
  const callerDirectory = process.cwd()
  process.chdir(packageRoot)
  try {
    return await bundleFromPackageRoot(target)
  } finally {
    process.chdir(callerDirectory)
  }
}

async function bundleFromPackageRoot(outdir: string): Promise<string[]> {
  const manifestPath = join(packageRoot, "package.json")
  const manifest = JSON.stringify(await pluginManifest())
  let manifestInlined = false
  const result = await Bun.build({
    entrypoints: Object.values(BUNDLE_ENTRYPOINTS).map((entry) => join(packageRoot, entry)),
    outdir,
    target: "bun",
    // Minification is off entirely, not case by case: disabling whitespace/identifier/syntax
    // minification individually (`{whitespace: false, identifiers: false, syntax: false}`) still
    // routes through Bun 1.3.14's minifying code-generation path, which picks a non-deterministic
    // CJS/ESM interop check on repeated builds of this exact module graph (observed directly: ten
    // rebuilds of one committed checkout, eight of them disagreeing byte for byte with each
    // other) — on top of the syntax minifier's own separate bug, truncating constant-folded
    // multi-operand string concatenation in CI builds, that made `syntax: false` necessary before
    // this. A plain `false` bypasses that whole path and reproducible across repeated builds was
    // the same ten rebuilds, now agreeing every time. Whitespace stays readable as a side effect,
    // so unrelated source changes still retain distinct bundle lines and merge cleanly.
    //
    // This is a separate, compounding cause from `assertPinnedBun` above: that guard stops a
    // wrong Bun *version* from running at all, on the identical pinned version this fixes a
    // non-determinism *within* one Bun build's own bundler. Either one alone could make
    // verify-build.sh's two-build comparison fail unpredictably; both were real.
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
  // The metafile's keys are relative to the working directory, the package root.
  const inputs = Object.keys(result.metafile.inputs)
  await writeFile(join(outdir, "THIRD_PARTY_NOTICES"), await thirdPartyNotices(inputs, packageRoot))
  return inputs.map((input) => resolve(packageRoot, input))
}

/** What `--out` copies from the package beside the built `dist/` and `legion/`: the plugin's
 *  manifests, its MCP and hook configuration, and the shim and skills they reach. */
const PLUGIN_SOURCES = [
  ".claude-plugin",
  ".mcp.json",
  ".omp-plugin",
  "bin",
  "hooks",
  "package.json",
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

/** Why `--out` may not write `out`, or null when it may: inside the repository its files would be
 *  ones a pull request could commit, and an existing file there would be mixed with the build. */
async function outRefusal(out: string): Promise<string | null> {
  const [target, root] = await Promise.all([resolvedPath(out), realpath(repoRoot)])
  const fromRoot = relative(root, target)
  if (fromRoot !== ".." && !fromRoot.startsWith(`..${sep}`) && !isAbsolute(fromRoot)) {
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

/** `out` as a runnable plugin directory: the package's plugin files, with each `skills/<name>`
 *  link to the repository's skill copied as the files it points at (file modes kept, so
 *  `bin/dispatch` stays executable) and its package.json as `pluginManifest()`, then a fresh
 *  `dist/` and `legion/`. */
async function buildOut(out: string): Promise<void> {
  await mkdir(out, { recursive: true })
  for (const source of PLUGIN_SOURCES) {
    await cp(join(packageRoot, source), join(out, source), { recursive: true, dereference: true })
  }
  await writeFile(join(out, "package.json"), `${JSON.stringify(await pluginManifest(), null, 2)}\n`)
  await buildBundles(join(out, "dist"))
  await buildLegionPlugins(join(out, "legion"))
}

/** What the Codex plugin, `@sjawhar/codex-envoy`, takes from `codex/`: its npm
 *  manifest, its plugin manifest, its hooks, its README, and `bin/dispatch`, the `dispatch`
 *  command a terminal runs (the manifest's npm `bin`), since the plugin's `dispatch` tool ends a
 *  command after 120 s and `dispatch login --device` waits longer for a person's approval. It is
 *  a package of its own because Codex's plugin rules and Claude Code's cannot both hold in one
 *  directory: Codex's validator (`validate_plugin.py` of the `plugin-creator` skill Codex
 *  installs) refuses a manifest that names its hooks file, so its hooks must sit at
 *  `hooks/hooks.json`, which is also where Claude Code reads its own, and an npm install of a
 *  plugin reads the package's root, never a subdirectory. Measured on Codex CLI 0.154.0 and
 *  Claude Code 2.1.325. */
const CODEX_SOURCES = [".codex-plugin", "bin", "hooks", "package.json", "README.md"] as const

/** Each skill Claude Code may not load on its own (`disable-model-invocation: true`) and what
 *  Codex shows for it. Codex's validator refuses that field; Codex's own form of it is the skill's
 *  `agents/openai.yaml` with `policy.allow_implicit_invocation: false`, which keeps the skill out
 *  of the model's context until a person names it as `$<skill>`, and that file needs a display
 *  name and a 25-64 character description. A skill that sets the field and is not listed here
 *  fails the build, so a new one is described on purpose. */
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

export async function buildCodexPlugin(out: string, dist?: string): Promise<void> {
  await mkdir(out, { recursive: true })
  for (const source of CODEX_SOURCES) {
    await cp(join(packageRoot, "codex", source), join(out, source), { recursive: true })
  }
  const skills = join(packageRoot, "skills")
  for (const name of (await readdir(skills)).sort()) {
    const target = join(out, "skills", name)
    await cp(join(skills, name), target, { recursive: true, dereference: true })
    const skillFile = join(target, "SKILL.md")
    const { skill, openaiYaml } = codexSkill(name, await readFile(skillFile, "utf8"))
    await writeFile(skillFile, skill)
    if (openaiYaml !== null) {
      await mkdir(join(target, "agents"), { recursive: true })
      await writeFile(join(target, "agents", "openai.yaml"), openaiYaml)
    }
  }
  if (dist === undefined) await buildBundles(join(out, "dist"))
  else await cp(dist, join(out, "dist"), { recursive: true })
  // The pack keeps each file's mode as the disk has it, and the copies and writes above take the
  // source's mode and the builder's umask: a build under umask 0002, which a systemd user unit
  // runs with, ships group-writable files. Every entry of `out` is shipped, so each loses group and
  // other write; every user keeps read, and search on each directory and execute on each file the
  // owner can run. The published modes are then the same whoever builds.
  for (const path of [
    out,
    ...(await readdir(out, { recursive: true })).map((entry) => join(out, entry)),
  ]) {
    const entry = await lstat(path)
    if (entry.isSymbolicLink()) continue
    const mode = entry.mode & 0o7777
    const runnable = entry.isDirectory() || (mode & 0o100) !== 0
    await chmod(path, (mode & ~0o022) | 0o444 | (runnable ? 0o111 : 0))
  }
}

const USAGE =
  "usage: bun scripts/build.ts --out <dir> | --codex-out <dir> [--dist <built dist/>]. dist/ " +
  "and legion/ are generated, never committed: release.yaml's claude_envoy_build builds them " +
  "and packs them into the tarballs it publishes to npm."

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
  // Checked before anything else touches the filesystem: --out's copy costs real work for a
  // build this process was always going to refuse.
  assertPinnedBun(Bun.version, pinnedBunVersion)
  const mode = parseMode(process.argv.slice(2))
  if (mode === null) {
    process.stderr.write(`${USAGE}\n`)
    process.exit(2)
  }
  const refusal = await outRefusal(mode.dir)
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
