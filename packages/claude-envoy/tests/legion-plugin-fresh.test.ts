import { afterAll, beforeAll, expect, test } from "bun:test"
import { exists, lstat, mkdtemp, readdir, readFile, rm, stat, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, relative, resolve } from "node:path"
import {
  LEGACY_LEGION_SKILLS,
  ROLE_SKILL_ROWS,
  roleSkills,
  SKILL_SOURCES,
} from "@legion/pi-shared/role-skills"
import { buildLegionPlugins, claudeAgent } from "../scripts/build"

// The daemon's boot requires legion/roles/<role>/<plugin>/.claude-plugin/plugin.json under
// LEGION_CLAUDE_PLUGIN_DIR (packages/daemon/internal/daemon/launchers.go), and a Claude Code pane
// loads the role's own three directories with --plugin-dir (claudelaunch.RolePluginDirs). Each is
// generated from the repository's skills/, the pinned community packages and pi-legion's agents,
// and nothing commits them, so the tests below read a fresh generation.
let scratch = ""

beforeAll(async () => {
  scratch = await mkdtemp(join(tmpdir(), "claude-envoy-legion-"))
  await buildLegionPlugins(scratch)
}, 120_000)

// Every role's plugins hold their own copy of their skills, some thousands of files in all, so the
// removal outlasts Bun's 5 s default on a loaded disk.
afterAll(async () => {
  await rm(scratch, { recursive: true, force: true })
}, 120_000)

test("legacy and rebuilt generated plugins expose only their selected catalogs", async () => {
  expect((await readdir(join(scratch, "skills"))).sort()).toEqual([...LEGACY_LEGION_SKILLS])
  const legacyAgents = await readdir(join(scratch, "agents"))
  expect(legacyAgents).toContain("plan-gap-analyst.md")
  expect(legacyAgents).not.toContain("spec-reviewer.md")
  // legion-retro, which both catalogs ship, starts task(agent="fresh-reader").
  expect(legacyAgents).toContain("fresh-reader.md")
  for (const row of ROLE_SKILL_ROWS) {
    const rebuiltAgents = await readdir(join(scratch, "roles", row, "legion", "agents"))
    expect(rebuiltAgents).toContain("spec-reviewer.md")
    expect(rebuiltAgents).toContain("fresh-reader.md")
    expect(rebuiltAgents).not.toContain("plan-gap-analyst.md")
    expect(rebuiltAgents).not.toContain("oracle.md")
    // The one skill both catalogs ship is legion-retro, which the implementer's row offers for
    // the retro; no other legacy skill reaches a rebuilt role.
    const legacy = roleSkills(row).legion.filter((name) => LEGACY_LEGION_SKILLS.includes(name))
    expect(legacy, row).toEqual(row === "implementer" ? ["legion-retro"] : [])
  }
})

test("each role gets one plugin per skill source, named as that source, holding the skills of its row and nothing of a community package but its skills and LICENSE", async () => {
  expect((await readdir(join(scratch, "roles"))).sort()).toEqual([...ROLE_SKILL_ROWS].sort())
  for (const row of ROLE_SKILL_ROWS) {
    const sources = (await readdir(join(scratch, "roles", row))).sort()
    expect(sources, row).toEqual([...SKILL_SOURCES].sort())
    for (const source of SKILL_SOURCES) {
      const root = join(scratch, "roles", row, source)
      const manifest = JSON.parse(
        await readFile(join(root, ".claude-plugin", "plugin.json"), "utf8"),
      ) as { readonly name: string; readonly version?: string }
      // Claude Code names a plugin's skill `<plugin>:<skill>`, and a community skill calls its
      // siblings by its package's own plugin name (`superpowers:writing-plans`).
      expect(manifest.name, `${row}/${source}`).toBe(source)
      const skills = roleSkills(row)[source]
      const entries =
        source === "legion" ? [".claude-plugin", "agents", "hooks"] : [".claude-plugin", "LICENSE"]
      if (skills.length > 0) entries.push("skills")
      expect((await readdir(root)).sort(), `${row}/${source}`).toEqual(entries.sort())
      if (source !== "legion") {
        // The package as this package installs it, at the release it pins.
        const upstream = resolve(import.meta.dir, "..", "node_modules", source)
        const pinned = JSON.parse(
          await readFile(join(upstream, ".claude-plugin", "plugin.json"), "utf8"),
        ) as { readonly version: string }
        expect(manifest.version).toBe(pinned.version)
        expect(await readFile(join(root, "LICENSE"), "utf8")).toBe(
          await readFile(join(upstream, "LICENSE"), "utf8"),
        )
      }
      if (skills.length === 0) continue
      expect((await readdir(join(root, "skills"))).sort(), `${row}/${source}`).toEqual([...skills])
      for (const skill of skills) {
        expect((await lstat(join(root, "skills", skill, "SKILL.md"))).isFile()).toBe(true)
      }
    }
  }
  // Only the architect's row holds brainstorming, and the tester's holds ce-dogfood whole.
  for (const row of ROLE_SKILL_ROWS) {
    const brainstorming = join(scratch, "roles", row, "superpowers", "skills", "brainstorming")
    expect(await exists(brainstorming), row).toBe(row === "architect")
  }
  const dogfood = join(scratch, "roles", "tester", "compound-engineering", "skills", "ce-dogfood")
  expect(await exists(join(dogfood, "references", "phases.md"))).toBe(true)
  // The hooks are Legion's own.
  const hooks = JSON.parse(
    await readFile(join(scratch, "roles", "tester", "legion", "hooks", "hooks.json"), "utf8"),
  ) as { readonly description: string }
  expect(hooks.description).toContain("Legion")
  // The reviewer's pair ships in this package, not in the generated plugin, so its agents must
  // name the rubric as claude-envoy:<skill>: a legion:<skill> there resolves to nothing.
  for (const agent of ["thermonuclear-deep-review", "thermonuclear-code-quality"]) {
    const text = await readFile(
      join(scratch, "roles", "reviewer", "legion", "agents", `${agent}.md`),
      "utf8",
    )
    expect(text).toContain(`skills: [claude-envoy:${agent}]`)
  }
}, 60_000)

// superpowers ships more executable files than the five a skill runs by its path
// (systematic-debugging's find-polluter.sh, brainstorming's start-server.sh among them), and each
// of those is run through its interpreter, so it is copied 0644 with every other file. The files
// the build writes itself take the builder's umask, which sets no execute bit.
test("only the scripts a skill runs by their path are executable, in the rows that hold that skill", async () => {
  const helpers = [
    "superpowers/skills/executing-plans/scripts/task-done",
    "superpowers/skills/executing-plans/scripts/task-start",
    "superpowers/skills/subagent-driven-development/scripts/review-package",
    "superpowers/skills/subagent-driven-development/scripts/sdd-workspace",
    "superpowers/skills/subagent-driven-development/scripts/task-brief",
  ]
  const executable: string[] = []
  const entries = await readdir(join(scratch, "roles"), { recursive: true, withFileTypes: true })
  for (const entry of entries) {
    if (entry.isDirectory()) continue
    const path = join(entry.parentPath, entry.name)
    const mode = (await stat(path)).mode & 0o7777
    if ((mode & 0o7111) !== 0) executable.push(`${relative(scratch, path)} ${mode.toString(8)}`)
  }
  const expected = ["architect", "implementer"].flatMap((row) =>
    helpers.map((helper) => `roles/${row}/${helper} 755`),
  )
  expect(executable.sort()).toEqual(expected.sort())
}, 60_000)

// executing-plans tells its reader to run scripts/task-start by its absolute path, and task-start
// runs subagent-driven-development's scripts/task-brief by its path in turn, so both must be
// executable where a role's plugin puts them.
test("the implementer's executing-plans task-start, run by its path, runs subagent-driven-development's task-brief by its path", async () => {
  const repo = await mkdtemp(join(tmpdir(), "claude-envoy-task-start-"))
  try {
    const env = { PATH: process.env["PATH"] ?? "", HOME: repo, GIT_CONFIG_NOSYSTEM: "1" }
    const git = async (...args: string[]) => {
      const identity = ["-c", "user.name=t", "-c", "user.email=t@example.com"]
      const run = Bun.spawn(["git", ...identity, ...args], {
        cwd: repo,
        env,
        stdout: "pipe",
        stderr: "pipe",
      })
      const [code, out, err] = await Promise.all([
        run.exited,
        new Response(run.stdout).text(),
        new Response(run.stderr).text(),
      ])
      if (code !== 0) throw new Error(`git ${args.join(" ")} exited ${code}: ${err}`)
      return out.trim()
    }
    await git("init", "-q")
    await writeFile(join(repo, "plan.md"), "# Plan\n\n### Task 1: Say hello\n\nRun `true`.\n")
    await git("add", "plan.md")
    await git("commit", "-q", "-m", "plan")
    const head = await git("rev-parse", "HEAD")
    const taskStart = join(
      scratch,
      "roles",
      "implementer",
      "superpowers",
      "skills",
      "executing-plans",
      "scripts",
      "task-start",
    )
    const run = Bun.spawn([taskStart, "plan.md", "1"], {
      cwd: repo,
      env,
      stdout: "pipe",
      stderr: "pipe",
    })
    const [code, stdout, stderr] = await Promise.all([
      run.exited,
      new Response(run.stdout).text(),
      new Response(run.stderr).text(),
    ])
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" })
    const printed = /^brief: (.+)\nbase: ([0-9a-f]{40})\n$/.exec(stdout)
    expect(printed?.[2]).toBe(head)
    expect(await readFile(printed?.[1] ?? "", "utf8")).toContain("### Task 1: Say hello")
  } finally {
    await rm(repo, { recursive: true, force: true })
  }
}, 30_000)

test("an agent's tools take Claude Code's names, and its autoloaded skills its skills field", () => {
  const source = [
    "---",
    "name: worker",
    "description: |",
    "  Two lines",
    "  of description.",
    "# a comment about the model role",
    'model: ["@deep"]',
    "tools: read, glob, grep, bash, edit, write, todo",
    "autoloadSkills: [legion-worker, simplify-settled-diff]",
    "color: cyan",
    "---",
    "",
    "The body, kept as it is: read, glob.",
    "",
  ].join("\n")
  expect(
    claudeAgent("worker.md", source, new Set(["legion-worker", "simplify-settled-diff"])),
  ).toBe(
    [
      "---",
      "name: worker",
      "description: |",
      "  Two lines",
      "  of description.",
      "tools: Read, Bash, Edit, Write",
      "skills: [legion:legion-worker, legion:simplify-settled-diff]",
      "color: cyan",
      "---",
      "",
      "The body, kept as it is: read, glob.",
      "",
    ].join("\n"),
  )
})

test("an agent naming a tool with no Claude Code mapping, or keeping none, is refused", () => {
  expect(() => claudeAgent("a.md", "---\nname: a\ntools: read, lsp\n---\n")).toThrow(
    "a.md lists the tool lsp, which CLAUDE_TOOL_NAMES does not map",
  )
  expect(() => claudeAgent("b.md", "---\nname: b\ntools: glob, grep\n---\n")).toThrow(
    "b.md keeps no tool Claude Code has",
  )
  expect(() => claudeAgent("c.md", "no frontmatter\n")).toThrow("c.md has no frontmatter")
})
