import { afterAll, beforeAll, expect, test } from "bun:test"
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { buildLegionPlugin, claudeAgent } from "../scripts/build"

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

test("an agent naming a tool with no Claude Code mapping, or keeping none, is refused", () => {
  expect(() => claudeAgent("a.md", "---\nname: a\ntools: read, lsp\n---\n")).toThrow(
    "a.md lists the tool lsp, which CLAUDE_TOOL_NAMES does not map",
  )
  expect(() => claudeAgent("b.md", "---\nname: b\ntools: glob, grep\n---\n")).toThrow(
    "b.md keeps no tool Claude Code has",
  )
  expect(() => claudeAgent("c.md", "no frontmatter\n")).toThrow("c.md has no frontmatter")
})
