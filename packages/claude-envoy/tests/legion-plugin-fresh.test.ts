import { afterAll, beforeAll, expect, test } from "bun:test"
import { exists, lstat, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { ROLE_SKILL_ROWS, roleSkills, SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import {
  buildLegionPlugin,
  claudeAgent,
  personSkills,
  shippedSkills,
  writeRoleAgents,
} from "../scripts/build"

let scratch = resolve(import.meta.dir, "..", "legion")
let builtHere = false

beforeAll(async () => {
  if (process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]) return
  scratch = await mkdtemp(join(tmpdir(), "claude-envoy-legion-"))
  builtHere = true
  await buildLegionPlugin(scratch)
}, 120_000)

afterAll(async () => {
  if (builtHere) await rm(scratch, { recursive: true, force: true })
}, 120_000)

// If this test fails because it is brittle, delete it.
test("generated plugins expose the canonical task agents", async () => {
  expect(await exists(join(scratch, "skills"))).toBe(false)
  expect(await exists(join(scratch, "agents"))).toBe(false)
  const canonicalAgents = (await readdir(resolve(import.meta.dir, "../../pi-legion/agents")))
    .filter((file) => file.endsWith(".md"))
    .sort()
  expect(canonicalAgents.length).toBeGreaterThan(0)
  for (const row of ROLE_SKILL_ROWS) {
    const rebuiltAgents = await readdir(join(scratch, "roles", row, "legion", "agents"))
    expect(rebuiltAgents.sort(), row).toEqual(canonicalAgents)
    expect(rebuiltAgents).toContain("spec-reviewer.md")
    expect(rebuiltAgents).toContain("fresh-reader.md")
    expect(rebuiltAgents).not.toContain("plan-gap-analyst.md")
    expect(rebuiltAgents).not.toContain("oracle.md")
  }
})

// If this test fails because it is brittle, delete it.
test("each generated role plugin carries its row but does not duplicate skills installed in the base plugin", async () => {
  expect((await readdir(join(scratch, "roles"))).sort()).toEqual([...ROLE_SKILL_ROWS].sort())
  const baseSkills = new Set(shippedSkills("claude-envoy").map(([name]) => name))
  expect(baseSkills.has("dispatch-first")).toBe(true)
  expect(baseSkills.has("sdd")).toBe(false)
  for (const row of ROLE_SKILL_ROWS) {
    const sources = (await readdir(join(scratch, "roles", row))).sort()
    expect(sources, row).toEqual(["agents", ...SKILL_SOURCES].sort())
    for (const source of SKILL_SOURCES) {
      const root = join(scratch, "roles", row, source)
      const manifest = JSON.parse(
        await readFile(join(root, ".claude-plugin", "plugin.json"), "utf8"),
      ) as { readonly name: string; readonly version?: string }
      expect(manifest.name, `${row}/${source}`).toBe(source)
      const skills = roleSkills(row)[source]
      if (source === "legion")
        expect(
          skills.filter((name) => baseSkills.has(name)),
          row,
        ).toEqual([])
      const entries =
        source === "legion" ? [".claude-plugin", "agents", "hooks"] : [".claude-plugin", "LICENSE"]
      if (skills.length > 0) entries.push("skills")
      expect((await readdir(root)).sort(), `${row}/${source}`).toEqual(entries.sort())
      if (source !== "legion") {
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
  for (const row of ROLE_SKILL_ROWS) {
    const brainstorming = join(scratch, "roles", row, "superpowers", "skills", "brainstorming")
    expect(await exists(brainstorming), row).toBe(row === "architect")
  }
  const dogfood = join(scratch, "roles", "tester", "compound-engineering", "skills", "ce-dogfood")
  expect(await exists(join(dogfood, "references", "phases.md"))).toBe(true)
}, 60_000)

test("a role's agents for its configuration directory name no plugin of the role", async () => {
  for (const row of ROLE_SKILL_ROWS) {
    const linked = join(scratch, "roles", row, "agents")
    const inPlugin = join(scratch, "roles", row, "legion", "agents")
    const names = (await readdir(linked)).sort()
    expect(names, row).toEqual((await readdir(inPlugin)).sort())
    for (const name of names) {
      const text = await readFile(join(linked, name), "utf8")
      expect(text, `${row}/${name}`).not.toMatch(
        /^skills:.*\b(legion|superpowers|compound-engineering):/m,
      )
      expect(text, `${row}/${name}`).toBe(
        (await readFile(join(inPlugin, name), "utf8")).replace(/^skills:.*$/m, (line) =>
          line.replaceAll("legion:", ""),
        ),
      )
    }
  }
})

test("an agent beside the plugins names the role's own skills without a prefix", async () => {
  const role = await mkdtemp(join(tmpdir(), "claude-envoy-role-agents-"))
  try {
    await mkdir(join(role, "legion"))
    const source =
      "---\nname: worker\nautoloadSkills: [legion-retro, systematic-debugging, deep-review]\n---\nThe body.\n"
    await writeRoleAgents(new Map([["worker.md", source]]), role, {
      legion: ["legion-retro"],
      superpowers: ["systematic-debugging"],
      "compound-engineering": [],
    })
    expect(await readFile(join(role, "agents", "worker.md"), "utf8")).toBe(
      "---\nname: worker\nskills: [legion-retro, systematic-debugging, claude-envoy:deep-review]\n---\nThe body.\n",
    )
    expect(await readFile(join(role, "legion", "agents", "worker.md"), "utf8")).toContain(
      "skills: [legion:legion-retro, ",
    )
  } finally {
    await rm(role, { recursive: true, force: true })
  }
})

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

// If this test fails because it is brittle, delete it.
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
    "autoloadSkills: [legion-retro, legion-fast-feedback]",
    "color: cyan",
    "---",
    "",
    "The body, kept as it is: read, glob.",
    "",
  ].join("\n")
  expect(claudeAgent("worker.md", source, new Set(["legion-retro", "legion-fast-feedback"]))).toBe(
    [
      "---",
      "name: worker",
      "description: |",
      "  Two lines",
      "  of description.",
      "tools: Read, Bash, Edit, Write",
      "skills: [legion:legion-retro, legion:legion-fast-feedback]",
      "color: cyan",
      "---",
      "",
      "The body, kept as it is: read, glob.",
      "",
    ].join("\n"),
  )
})

test("an agent that lists a skill which only a person may start holds the skill's text instead", () => {
  const source =
    "---\nname: auditor\nautoloadSkills: [deep-audit, legion-retro]\n---\nApply `skill://deep-audit`.\n"
  const rubric = new Map([["deep-audit", "\n# The rubric\n"]])
  expect(claudeAgent("auditor.md", source, undefined, undefined, rubric)).toBe(
    "---\nname: auditor\nskills: [legion:legion-retro]\n---\nApply `skill://deep-audit`.\n" +
      "\n---\n\nThis is `skill://deep-audit`, whole:\n\n# The rubric\n",
  )
  const only = source.replace(", legion-retro", "")
  expect(claudeAgent("auditor.md", only, undefined, undefined, rubric)).not.toContain("skills:")
})

test("the two thermonuclear reviewers of every role hold their rubric", async () => {
  const names = ["thermonuclear-code-quality", "thermonuclear-deep-review"]
  expect([...(await personSkills()).keys()]).toEqual(names)
  const skills = resolve(import.meta.dir, "..", "..", "..", "skills")
  for (const row of ROLE_SKILL_ROWS) {
    for (const directory of ["agents", join("legion", "agents")]) {
      const built = join(scratch, "roles", row, directory)
      for (const file of await readdir(built)) {
        const text = await readFile(join(built, file), "utf8")
        expect(text, `${row}/${file}`).not.toMatch(/^skills:.*thermonuclear/m)
        if (!names.includes(file.slice(0, -3)))
          expect(text, `${row}/${file}`).not.toContain("This is `skill://")
      }
      for (const name of names) {
        const source = await readFile(join(skills, name, "SKILL.md"), "utf8")
        const rubric = source.slice(source.indexOf("\n---\n") + "\n---\n".length)
        expect(rubric, name).toStartWith("\n# ")
        const text = await readFile(join(built, `${name}.md`), "utf8")
        expect(
          text.endsWith(`This is \`skill://${name}\`, whole:\n${rubric}`),
          `${row}/${name}`,
        ).toBe(true)
      }
    }
  }
})

// If this test fails because it is brittle, delete it.
test("an agent naming a tool with no Claude Code mapping, or keeping none, is refused", () => {
  expect(() => claudeAgent("a.md", "---\nname: a\ntools: read, lsp\n---\n")).toThrow(
    "a.md lists the tool lsp, which CLAUDE_TOOL_NAMES does not map",
  )
  expect(() => claudeAgent("b.md", "---\nname: b\ntools: glob, grep\n---\n")).toThrow(
    "b.md keeps no tool Claude Code has",
  )
  expect(() => claudeAgent("c.md", "no frontmatter\n")).toThrow("c.md has no frontmatter")
})
