import { expect, test } from "bun:test"
import { exists, lstat, mkdtemp, readdir, readFile, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { ROLE_SKILL_ROWS, roleSkills } from "@legion/pi-shared/role-skills"
import { buildLegionPlugins, claudeAgent } from "../scripts/build"

// The daemon's boot requires legion/roles/<role>/.claude-plugin/plugin.json under
// LEGION_CLAUDE_PLUGIN_DIR (packages/daemon/internal/daemon/tools.go), and a Claude Code pane
// loads the role's own directory with --plugin-dir (claudelaunch.RolePluginDir). Each is generated
// from the repository's skills/, the pinned community packages and pi-legion's agents, and nothing
// commits them, so the test below reads a fresh generation.
test("each role gets a plugin named legion holding the skills of its row, and no other role's", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-legion-"))
  try {
    await buildLegionPlugins(scratch)
    expect((await readdir(join(scratch, "roles"))).sort()).toEqual([...ROLE_SKILL_ROWS].sort())
    for (const row of ROLE_SKILL_ROWS) {
      const root = join(scratch, "roles", row)
      const manifest = JSON.parse(
        await readFile(join(root, ".claude-plugin", "plugin.json"), "utf8"),
      ) as { readonly name: string }
      // Named `legion` in every row, so a prompt's `skill://<name>` is `legion:<name>` whatever
      // the role and whichever package ships the skill.
      expect(manifest.name).toBe("legion")
      const skills = Object.values(roleSkills(row)).flat().sort()
      expect((await readdir(join(root, "skills"))).sort()).toEqual(skills)
      for (const skill of skills) {
        expect((await lstat(join(root, "skills", skill))).isDirectory()).toBe(true)
        expect((await lstat(join(root, "skills", skill, "SKILL.md"))).isFile()).toBe(true)
      }
    }
    // Only the architect's row holds brainstorming, and the tester's holds ce-dogfood whole.
    expect(await exists(join(scratch, "roles", "architect", "skills", "brainstorming"))).toBe(true)
    expect(await exists(join(scratch, "roles", "tester", "skills", "brainstorming"))).toBe(false)
    expect(
      await exists(
        join(scratch, "roles", "tester", "skills", "ce-dogfood", "references", "phases.md"),
      ),
    ).toBe(true)
    // Nothing of a community package's own plugin: no extension, no hook, no command of theirs,
    // so neither its start text nor its code reaches a role. The hooks are Legion's own.
    const hooks = JSON.parse(
      await readFile(join(scratch, "roles", "tester", "hooks", "hooks.json"), "utf8"),
    ) as { readonly description: string }
    expect(hooks.description).toContain("Legion")
    for (const stray of [".pi", "hooks/session-start", "commands", "node_modules"]) {
      expect(await exists(join(scratch, "roles", "tester", stray))).toBe(false)
    }
    // The reviewer's pair ships in this package, not in the generated plugin, so its agents must
    // name the rubric as claude-envoy:<skill>: a legion:<skill> there resolves to nothing.
    for (const agent of ["thermonuclear-deep-review", "thermonuclear-code-quality"]) {
      const text = await readFile(
        join(scratch, "roles", "reviewer", "agents", `${agent}.md`),
        "utf8",
      )
      expect(text).toContain(`skills: [claude-envoy:${agent}]`)
    }
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
}, 120_000)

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
