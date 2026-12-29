import { afterAll, beforeAll, expect, test } from "bun:test"
import { cp, mkdir, mkdtemp, readdir, readlink, rm, symlink } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"

const packageRoot = resolve(import.meta.dir, "..")
const repoRoot = resolve(packageRoot, "..", "..")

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

async function copySkillFixture(source: string, target: string): Promise<void> {
  await mkdir(target, { recursive: true })
  for (const entry of await readdir(source, { withFileTypes: true })) {
    const from = join(source, entry.name)
    const to = join(target, entry.name)
    if (entry.isDirectory()) {
      await copySkillFixture(from, to)
    } else {
      await cp(from, to, { verbatimSymlinks: true })
    }
  }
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
  scratch = await mkdtemp(join(tmpdir(), "claude-envoy-packed-skills-"))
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

test("the pack resolves every skills link into the skill's own files", async () => {
  expect(skillNames).toContain("dispatch-first")
  expect(skillNames).toContain("using-dispatch")
  expect(skillNames).toContain("asking-well")
  const packed = await members(tarball)
  expect(packed.filter((file) => file.startsWith("package/skills/sdd/"))).toEqual([])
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
  const repositorySkills = resolve(copy, "..", "..", "skills")
  await rm(repositorySkills)
  for (const skill of skillNames) {
    await copySkillFixture(join(repoRoot, "skills", skill), join(repositorySkills, skill))
  }
  await ran(["bash", join(copy, "scripts", "pack-skills.sh")], copy)
  const staged = Object.fromEntries(skillNames.map((name) => [name, null]))
  expect(await links(copy)).toEqual(staged)
  const name = skillNames[skillNames.length - 1] as string
  expect(skillNames[0]).not.toBe(name)
  const edited = join(copy, "skills", name, "SKILL.md")
  const mine = `${await Bun.file(edited).text()}\nthe line a developer wrote into the staged copy\n`
  await rm(edited)
  await Bun.write(edited, mine)

  const again = await run(["bash", join(copy, "scripts", "pack-skills.sh")], copy)
  expect(again.exitCode).toBe(1)
  const stagedPath = `skills/${name}`
  const paths = again.stderr.split(/[^\w./-]+/)
  expect(paths).toContain(stagedPath)
  expect(paths).toContain(`../../../${stagedPath}`)
  expect(again.stderr).not.toContain("--restore")
  expect(await Bun.file(edited).text()).toBe(mine)
  expect(await links(copy)).toEqual(staged)

  const restore = await run(["bash", join(copy, "scripts", "pack-skills.sh"), "--restore"], copy)
  expect(restore.exitCode).toBe(1)
  expect(restore.stderr.split(/[^\w./-]+/)).toContain(stagedPath)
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
