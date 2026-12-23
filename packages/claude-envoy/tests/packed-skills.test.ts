import { afterAll, beforeAll, expect, test } from "bun:test"
import { cp, mkdir, mkdtemp, readdir, readlink, rm, symlink } from "node:fs/promises"
import { join, resolve } from "node:path"
import { ROLE_SKILL_ROWS, SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { memoryRoot } from "@legion/test-fixtures/memory-root"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")
const checkScript = join(packageRoot, "scripts", "check-packed-skills.sh")

type Run = { readonly exitCode: number; readonly stdout: string; readonly stderr: string }

async function run(command: string[], cwd: string): Promise<Run> {
  const child = Bun.spawn(command, { cwd, stdout: "pipe", stderr: "pipe" })
  const [exitCode, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  return { exitCode, stdout, stderr }
}

async function ran(command: string[], cwd: string): Promise<Run> {
  const result = await run(command, cwd)
  if (result.exitCode !== 0) {
    throw new Error(`${command.join(" ")} exited ${result.exitCode}: ${result.stderr.trim()}`)
  }
  return result
}

let scratch = ""
let packageCopy = ""
let tarball = ""
let skillNames: string[] = []

async function copyPackage(name: string): Promise<string> {
  const copy = join(scratch, name, "repository", "packages", "claude-envoy")
  await mkdir(join(copy, "scripts"), { recursive: true })
  await symlink(join(repoRoot, "skills"), join(scratch, name, "repository", "skills"))
  const manifest = JSON.parse(await Bun.file(join(packageRoot, "package.json")).text()) as Record<
    string,
    unknown
  >
  delete manifest["devDependencies"]
  await Bun.write(join(copy, "package.json"), `${JSON.stringify(manifest, null, 2)}\n`)
  await cp(join(packageRoot, "scripts", "pack-skills.sh"), join(copy, "scripts", "pack-skills.sh"))
  await mkdir(join(copy, "skills"))
  for (const skill of skillNames) {
    await symlink(join("..", "..", "..", "skills", skill), join(copy, "skills", skill))
  }
  return copy
}

async function links(copy: string): Promise<Record<string, string | null>> {
  const found: Record<string, string | null> = {}
  for (const name of (await readdir(join(copy, "skills"))).sort()) {
    found[name] = await readlink(join(copy, "skills", name)).catch(() => null)
  }
  return found
}

function tracked(): Record<string, string> {
  return Object.fromEntries(skillNames.map((name) => [name, `../../../skills/${name}`]))
}

beforeAll(async () => {
  scratch = await mkdtemp(
    join(memoryRoot({ need: 6 * 6 * 2 ** 20 }), "claude-envoy-packed-skills-"),
  )
  skillNames = (await readdir(join(packageRoot, "skills"))).sort()
  packageCopy = await copyPackage("packed")
  const repositorySkills = join(scratch, "packed", "repository", "skills")
  await rm(repositorySkills)
  await cp(join(repoRoot, "skills"), repositorySkills, { recursive: true })
  await ran(["chmod", "-R", "g+w", join(scratch, "packed")], scratch)
  await ran(["bash", "-c", 'umask 0002 && exec "$0" pm pack', process.execPath], packageCopy)
  const packed = (await readdir(packageCopy)).filter((entry) => entry.endsWith(".tgz"))
  expect(packed).toHaveLength(1)
  tarball = join(packageCopy, packed[0] as string)
}, 60_000)

afterAll(async () => {
  await rm(scratch, { recursive: true, force: true })
}, 60_000)

async function members(tar: string): Promise<string[]> {
  const listed = await ran(["tar", "-tzf", tar], scratch)
  return listed.stdout.split("\n").filter((line) => line.length > 0)
}

async function packDirectory(name: string): Promise<string> {
  const tar = join(scratch, `${name}.tgz`)
  await ran(["tar", "-czf", tar, "-C", join(scratch, name), "package"], scratch)
  return tar
}

test("the pack resolves every skills link into the skill's own files", async () => {
  expect(skillNames).toContain("dispatch-first")
  expect(skillNames).toContain("using-dispatch")
  expect(skillNames).toContain("asking-well")
  const packed = await members(tarball)
  expect(skillNames.filter((name) => !packed.includes(`package/skills/${name}/SKILL.md`))).toEqual(
    [],
  )
})

test("the pack puts the links back, leaving the package as it found it", async () => {
  expect(await links(packageCopy)).toEqual(tracked())
})

test("no packed member is writable by group or others, though the copy was packed under umask 0002", async () => {
  const listed = (await ran(["tar", "-tvzf", tarball], scratch)).stdout.split("\n")
  expect(listed.filter((line) => /^.{5}w|^.{8}w/.test(line))).toEqual([])
  expect(listed.find((line) => line.endsWith(" package/package.json"))).toStartWith("-rw-r--r-- ")
})

test("the check passes a tarball the pack made, naming what it carries", async () => {
  const result = await ran(["bash", checkScript, tarball], scratch)
  expect(result.stdout.trim()).toBe(
    `check-packed-skills.sh: ${tarball} carries ${skillNames.length} skills as real files`,
  )
})

test("the check refuses a tarball with no dispatch-first skill", async () => {
  const other = join(scratch, "no-dispatch-first", "package", "skills", "envoy")
  await mkdir(other, { recursive: true })
  await Bun.write(join(other, "SKILL.md"), "---\nname: envoy\n---\n")
  const result = await run(["bash", checkScript, await packDirectory("no-dispatch-first")], scratch)
  expect(result.exitCode).toBe(1)
  expect(result.stderr).toContain("holds no package/skills/dispatch-first/SKILL.md")
})

test("the check refuses a tarball whose skills hold a link", async () => {
  const skills = join(scratch, "a-link", "package", "skills")
  await mkdir(join(skills, "dispatch-first"), { recursive: true })
  await Bun.write(join(skills, "dispatch-first", "SKILL.md"), "---\nname: dispatch-first\n---\n")
  await symlink(join("..", "..", "..", "skills", "envoy"), join(skills, "envoy"))
  const result = await run(["bash", checkScript, await packDirectory("a-link")], scratch)
  expect(result.exitCode).toBe(1)
  expect(result.stderr).toContain("packs a link under package/skills")
})

test("the check refuses a skill packed without its SKILL.md", async () => {
  const skills = join(scratch, "half-staged", "package", "skills")
  await mkdir(join(skills, "dispatch-first"), { recursive: true })
  await Bun.write(join(skills, "dispatch-first", "SKILL.md"), "---\nname: dispatch-first\n---\n")
  await mkdir(join(skills, "envoy", "references"), { recursive: true })
  await Bun.write(join(skills, "envoy", "references", "topics.md"), "topics\n")
  const result = await run(["bash", checkScript, await packDirectory("half-staged")], scratch)
  expect(result.exitCode).toBe(1)
  expect(result.stderr).toContain("packs package/skills/envoy with no SKILL.md")
})

async function longListing(name: string, files: Record<string, string>): Promise<string> {
  const root = join(scratch, name)
  for (const [member, body] of Object.entries(files)) {
    await mkdir(join(root, member, ".."), { recursive: true })
    await Bun.write(join(root, member), body)
  }
  const pad = join(root, "package", "pad")
  await mkdir(pad, { recursive: true })
  for (let i = 0; i < 8000; i++) {
    await Bun.write(join(pad, `${String(i).padStart(4, "0")}-${"x".repeat(195)}`), "")
  }
  const tar = join(scratch, `${name}.tgz`)
  await ran(["tar", "-czf", tar, "-C", root, ...Object.keys(files), "package/pad"], scratch)
  return tar
}

test("the check passes a listing longer than a pipe holds, whose skill comes first", async () => {
  const tar = await longListing("long-listing", {
    "package/skills/dispatch-first/SKILL.md": "---\nname: dispatch-first\n---\n",
  })
  expect((await members(tar))[0]).toBe("package/skills/dispatch-first/SKILL.md")
  const result = await run(["bash", checkScript, tar], scratch)
  expect({ exitCode: result.exitCode, stderr: result.stderr }).toEqual({ exitCode: 0, stderr: "" })
  expect(result.stdout.trim()).toBe(`check-packed-skills.sh: ${tar} carries 1 skills as real files`)
}, 60_000)

async function releaseCheck(
  label: string,
  members: readonly string[],
): Promise<{ exitCode: number; stdout: string; stderr: string }> {
  const version = "9.9.9"
  const url = (
    await ran(
      ["bash", join(repoRoot, ".github", "scripts", "repo-paths.sh"), "repository_url"],
      scratch,
    )
  ).stdout.trim()
  const manifest = (extra: Record<string, unknown>) => JSON.stringify({ version, ...extra })
  const tar = await longListing(label, {
    ...Object.fromEntries(members.map((member) => [member, member.endsWith(".json") ? "{}" : ""])),
    "package/skills/dispatch-first/SKILL.md": "---\nname: dispatch-first\n---\n",
    "package/package.json": manifest({ repository: { type: "git", url } }),
    "package/.claude-plugin/plugin.json": manifest({}),
    "package/.omp-plugin/plugin.json": manifest({}),
  })
  const root = join(scratch, `${label}-root`)
  await mkdir(join(root, ".github", "scripts"), { recursive: true })
  await mkdir(join(root, "packages", "claude-envoy", "scripts"), { recursive: true })
  for (const script of ["release-claude-envoy-check-packed.sh", "repo-paths.sh"]) {
    await cp(join(repoRoot, ".github", "scripts", script), join(root, ".github", "scripts", script))
  }
  await cp(checkScript, join(root, "packages", "claude-envoy", "scripts", "check-packed-skills.sh"))
  await cp(tar, join(root, "packages", "claude-envoy", "claude-envoy-9.9.9.tgz"))
  const child = Bun.spawn(["bash", ".github/scripts/release-claude-envoy-check-packed.sh"], {
    cwd: root,
    env: { ...process.env, VERSION: version },
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  return { exitCode, stdout, stderr }
}

const generated = [
  "package/dist/envoy-channel.js",
  ...ROLE_SKILL_ROWS.flatMap((role) =>
    SKILL_SOURCES.map(
      (plugin) => `package/legion/roles/${role}/${plugin}/.claude-plugin/plugin.json`,
    ),
  ),
]

test("the release's check of the packed tarball passes a listing longer than a pipe holds", async () => {
  const result = await releaseCheck("release-long-listing", generated)
  expect({ ...result, stdout: result.stdout.includes("::error::") }).toEqual({
    exitCode: 0,
    stderr: "",
    stdout: false,
  })
}, 60_000)

test("the release's check refuses a tarball missing one role's generated plugin, naming it", async () => {
  const missing = "package/legion/roles/merger/superpowers/.claude-plugin/plugin.json"
  const result = await releaseCheck(
    "release-no-merger",
    generated.filter((member) => member !== missing),
  )
  expect(result.exitCode).toBe(1)
  expect(result.stdout).toContain(`::error::the packed tarball holds no ${missing}`)
}, 60_000)

test("a prepack refused by one entry leaves every link as it found it", async () => {
  const copy = await copyPackage("wrong-target")
  const last = skillNames[skillNames.length - 1] as string
  await rm(join(copy, "skills", last))
  await symlink(join("..", "..", "..", "skills", "nowhere"), join(copy, "skills", last))
  const packed = await run([process.execPath, "pm", "pack"], copy)
  expect(packed.exitCode).not.toBe(0)
  expect(packed.stderr).toContain(`skills/${last} points at ../../../skills/nowhere`)
  expect(await links(copy)).toEqual({ ...tracked(), [last]: "../../../skills/nowhere" })
})

test("a prepack refused by a files pattern it cannot set the modes of leaves every link as it found it", async () => {
  const copy = await copyPackage("files-pattern")
  const manifest = JSON.parse(await Bun.file(join(copy, "package.json")).text()) as {
    files: string[]
  }
  manifest.files.push("dist/*.js")
  await Bun.write(join(copy, "package.json"), `${JSON.stringify(manifest, null, 2)}\n`)
  const packed = await run([process.execPath, "pm", "pack"], copy)
  expect(packed.exitCode).not.toBe(0)
  expect(packed.stderr).toContain('files entry "dist/*.js" is a pattern')
  expect(await links(copy)).toEqual(tracked())
})

test("a prepack whose chmod fails after the swap puts every link back", async () => {
  const copy = await copyPackage("chmod-fails")
  const shims = join(scratch, "chmod-fails-shims")
  await mkdir(shims)
  await Bun.write(join(shims, "chmod"), "#!/bin/sh\necho planted chmod failure >&2\nexit 1\n")
  await ran(["/bin/chmod", "0755", join(shims, "chmod")], scratch)
  const child = Bun.spawn([process.execPath, "pm", "pack"], {
    cwd: copy,
    env: { ...process.env, PATH: `${shims}:${process.env["PATH"] ?? ""}` },
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()])
  expect(exitCode).not.toBe(0)
  expect(stderr).toContain("planted chmod failure")
  expect(await links(copy)).toEqual(tracked())
})

test("a pack that fails after its prepack is repaired by --restore, which the refusal names", async () => {
  const copy = await copyPackage("pack-fails")
  const destination = join(scratch, "pack-fails-destination")
  await Bun.write(destination, "")
  const packed = await run([process.execPath, "pm", "pack", "--destination", destination], copy)
  expect(packed.exitCode).not.toBe(0)
  expect(await links(copy)).toEqual(Object.fromEntries(skillNames.map((name) => [name, null])))
  const again = await run(["bash", join(copy, "scripts", "pack-skills.sh")], copy)
  expect(again.exitCode).toBe(1)
  for (const name of skillNames) {
    expect(again.stderr).toContain(`skills/${name} is a staged copy of`)
  }
  expect(again.stderr).toContain("bash scripts/pack-skills.sh --restore")
  await ran(["bash", join(copy, "scripts", "pack-skills.sh"), "--restore"], copy)
  expect(await links(copy)).toEqual(tracked())
})

test("an edited staged entry is refused by the prepack and by --restore, neither touching it", async () => {
  const copy = await copyPackage("edited-staged-copy")
  await ran(["bash", join(copy, "scripts", "pack-skills.sh")], copy)
  const staged = Object.fromEntries(skillNames.map((name) => [name, null]))
  expect(await links(copy)).toEqual(staged)
  const name = skillNames[skillNames.length - 1] as string
  expect(skillNames[0]).not.toBe(name)
  const edited = join(copy, "skills", name, "SKILL.md")
  const mine = `${await Bun.file(edited).text()}\nthe line a developer wrote into the staged copy\n`
  await Bun.write(edited, mine)

  const again = await run(["bash", join(copy, "scripts", "pack-skills.sh")], copy)
  expect(again.exitCode).toBe(1)
  expect(again.stderr).toContain(`skills/${name} is neither a link nor a staged copy of`)
  expect(again.stderr).toContain(`it must be the link ../../../skills/${name}`)
  expect(again.stderr).not.toContain("--restore")

  const restore = await run(["bash", join(copy, "scripts", "pack-skills.sh"), "--restore"], copy)
  expect(restore.exitCode).toBe(1)
  expect(restore.stderr).toContain(`skills/${name} is neither a link nor a staged copy of`)
  expect(await Bun.file(edited).text()).toBe(mine)
  expect(await links(copy)).toEqual(staged)
  for (const other of skillNames.filter((entry) => entry !== name)) {
    const same = await run(
      ["diff", "-r", join(repoRoot, "skills", other), join(copy, "skills", other)],
      scratch,
    )
    expect({ name: other, ...same }).toEqual({ name: other, exitCode: 0, stdout: "", stderr: "" })
  }
})
