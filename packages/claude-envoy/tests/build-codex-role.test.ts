import { afterAll, beforeAll, expect, test } from "bun:test"
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { basename, join, resolve } from "node:path"
import { ROLE_SKILL_ROWS, roleSkills, SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { buildCodexPlugin, buildLegionPlugin } from "../scripts/build"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")
const agentSource = join(repoRoot, "packages", "pi-legion", "agents")

type Frontmatter = { readonly body: string; readonly fields: Record<string, unknown> }

async function shippedAgent(file: string): Promise<Frontmatter> {
  const text = await readFile(join(agentSource, file), "utf8")
  const match = /^---\n([\s\S]*?)\n---\n/.exec(text)
  if (match === null) throw new Error(`${file} has no frontmatter`)
  return {
    body: text.slice(match[0].length).trim(),
    fields: Bun.YAML.parse(match[1] as string) as Record<string, unknown>,
  }
}

async function agentFiles(): Promise<string[]> {
  return (await readdir(agentSource)).filter((file) => file.endsWith(".md")).sort()
}

let scratch = ""
let legion = ""
let published = ""

beforeAll(async () => {
  scratch = await mkdtemp(join(tmpdir(), "codex-role-build-"))
  legion = join(scratch, "legion")
  published = join(scratch, "codex-envoy")
  const dist = join(scratch, "dist")
  await mkdir(dist)
  await writeFile(join(dist, "envoy-channel.js"), "")
  await buildLegionPlugin(legion)
  await buildCodexPlugin(published, dist)
}, 300_000)

afterAll(async () => {
  await rm(scratch, { recursive: true, force: true })
}, 60_000)

test("every role's Codex agents directory holds one agent role file per packages/pi-legion/agents definition", async () => {
  const shipped = await agentFiles()
  expect(shipped.length).toBeGreaterThan(0)
  const expected = shipped.map((file) => `${basename(file, ".md")}.toml`)
  for (const row of ROLE_SKILL_ROWS) {
    expect((await readdir(join(legion, "roles", row, "codex", "agents"))).sort()).toEqual(expected)
  }
})

test("each Codex agent role file carries the name, description and instructions of the file that owns it", async () => {
  for (const file of await agentFiles()) {
    const { body, fields } = await shippedAgent(file)
    // Bun parses TOML on import, and each build writes the file under a fresh scratch path.
    const role = (
      await import(
        join(legion, "roles", "architect", "codex", "agents", `${basename(file, ".md")}.toml`)
      )
    ).default as Record<string, unknown>
    expect(role["name"]).toBe(fields["name"])
    expect(role["description"]).toBe((fields["description"] as string).trim())
    const instructions = role["developer_instructions"] as string
    expect(instructions.startsWith(body)).toBe(true)
    for (const skill of (fields["autoloadSkills"] as string[] | undefined) ?? []) {
      expect(instructions.slice(body.length)).toContain(skill)
    }
    expect(Object.keys(role).sort()).toEqual(["description", "developer_instructions", "name"])
  }
})

test("each role's Codex skills are its own row's, as SKILL.md files Codex reads", async () => {
  for (const row of ROLE_SKILL_ROWS) {
    const skills = roleSkills(row)
    const names = SKILL_SOURCES.flatMap((source) => skills[source]).sort()
    const directory = join(legion, "roles", row, "codex", "skills")
    expect((await readdir(directory)).sort()).toEqual(names)
    for (const name of names) {
      const text = await readFile(join(directory, name, "SKILL.md"), "utf8")
      expect(/^---\n[\s\S]*?\n---\n/.test(text)).toBe(true)
      expect(text).not.toContain("disable-model-invocation")
    }
  }
})

test("a session started from the published Codex package sees no Legion agent and no role skill", async () => {
  const entries = await readdir(published, { recursive: true })
  expect(entries.filter((entry) => entry.endsWith(".toml"))).toEqual([])
  const shipped = (await agentFiles()).map((file) => basename(file, ".md"))
  const own = (await readdir(join(packageRoot, "skills"))).sort()
  expect((await readdir(join(published, "skills"))).sort()).toEqual(own)
  const rows = ROLE_SKILL_ROWS.flatMap((row) => {
    const skills = roleSkills(row)
    return SKILL_SOURCES.flatMap((source) => skills[source])
  })
  for (const name of [...new Set([...shipped, ...rows])].filter((name) => !own.includes(name))) {
    expect(entries.some((entry) => entry.split("/").includes(name))).toBe(false)
  }
})
