import { afterAll, beforeAll, expect, test } from "bun:test"
import { cp, mkdir, mkdtemp, readdir, readlink, rm, symlink } from "node:fs/promises"
import { join, resolve } from "node:path"
import { memoryRoot } from "@legion/test-fixtures/temporary-directories"

// What the first tarball of this package held: no package/skills member at all. skills/<name> is
// a link into the repository's skills/, `bun pm pack` packs a link as nothing, and so every
// install lost all eight skills and the dispatch-first hook hooks/hooks.json runs on every
// session threw on the SKILL.md it reads under the plugin root. scripts/pack-skills.sh is the
// prepack that resolves the links and the postpack that puts them back, and
// scripts/check-packed-skills.sh is what release.yaml's claude_envoy_build reads out of the
// tarball it hands the publish job. Both are exercised here over a real `bun pm pack`.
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
/** The packed package, as <scratch>/packed/…/claude-envoy: what the release's pack runs over. */
let packageCopy = ""
let tarball = ""
let skillNames: string[] = []
const requiredSkills = [
  "agent-secrets",
  "asd-ste100",
  "dispatch",
  "dispatch-first",
  "dispatch-writing-specs",
  "envoy",
  "outside-message",
  "owner-proxy",
  "plain-words",
  "thermonuclear-code-quality",
  "thermonuclear-deep-review",
]

function expectCommittedSkills(
  names: readonly string[],
  targets: Readonly<Record<string, string | null>>,
): void {
  expect(names).toEqual(requiredSkills)
  for (const name of requiredSkills) expect(targets[name]).toBe(`../../../skills/${name}`)
}

/** A copy of this package at <scratch>/<name>/repository/packages/claude-envoy: the committed
 *  package.json and prepack, the links as the checkout holds them, and a skills/ of the
 *  repository's own, so a pack over it is the release's.
 *
 *  A pack runs in a copy, never in the checkout: the prepack writes into skills/, and jj records
 *  whatever a test writes into the working copy. The copy keeps the layout the links need —
 *  <repository>/packages/claude-envoy — with the repository's own skills/ behind them, so what
 *  they resolve to is what a release packs. */
async function copyPackage(name: string): Promise<string> {
  const copy = join(scratch, name, "repository", "packages", "claude-envoy")
  await mkdir(join(copy, "scripts"), { recursive: true })
  await symlink(join(repoRoot, "skills"), join(scratch, name, "repository", "skills"))
  // The committed manifest, its `files` and its prepack as they are, less the devDependencies:
  // a pack outside the workspace cannot resolve their `workspace:*`, and nothing about them
  // decides what is packed.
  const manifest = JSON.parse(await Bun.file(join(packageRoot, "package.json")).text()) as Record<
    string,
    unknown
  >
  delete manifest["devDependencies"]
  await Bun.write(join(copy, "package.json"), `${JSON.stringify(manifest, null, 2)}\n`)
  await cp(join(packageRoot, "scripts", "pack-skills.sh"), join(copy, "scripts", "pack-skills.sh"))
  await mkdir(join(copy, "skills"))
  for (const skill of skillNames) {
    await symlink(await readlink(join(packageRoot, "skills", skill)), join(copy, "skills", skill))
  }
  return copy
}

/** Every entry of <copy>/skills by name, each with what it links to, and null where it is no
 *  link but the directory a prepack staged. */
async function links(copy: string): Promise<Record<string, string | null>> {
  const found: Record<string, string | null> = {}
  for (const name of (await readdir(join(copy, "skills"))).sort()) {
    found[name] = await readlink(join(copy, "skills", name)).catch(() => null)
  }
  return found
}

/** What every entry of a checkout's skills/ links to: the tracked links, as they stand there. */
function tracked(): Record<string, string> {
  return Object.fromEntries(skillNames.map((name) => [name, `../../../skills/${name}`]))
}

// The scratch makes about 16,300 entries (two listings of 8,000 files each, `longListing`), so it
// goes on the memory root (`memoryRoot`): on the shared disk of a loaded dev box one of those
// listings once took 203.7 s against its row's 60 s. One run held at most 5,032 KiB there, so it
// asks for six runs of 6 MiB, the runs that may share a host, as the dispatch e2e scratch does;
// with less free it stays under `TMPDIR`. A run killed before its afterAll leaves its 5 MiB there.
beforeAll(async () => {
  scratch = await mkdtemp(
    join(memoryRoot({ need: 6 * 6 * 2 ** 20 }), "claude-envoy-packed-skills-"),
  )
  skillNames = (await readdir(join(packageRoot, "skills"))).sort()
  packageCopy = await copyPackage("packed")
  // As a checkout and a pack under umask 0002 leave them, the umask a systemd user unit runs
  // with: every file of the copy group-writable, the repository's skills the prepack copies in
  // among them (a copy of its own here, so the checkout's are not touched), and the pack's own
  // writes too. The modes the tarball carries then come from the prepack's normalization alone.
  const repositorySkills = join(scratch, "packed", "repository", "skills")
  await rm(repositorySkills)
  await cp(join(repoRoot, "skills"), repositorySkills, { recursive: true })
  await ran(["chmod", "-R", "g+w", join(scratch, "packed")], scratch)
  await ran(["bash", "-c", 'umask 0002 && exec "$0" pm pack', process.execPath], packageCopy)
  const packed = (await readdir(packageCopy)).filter((entry) => entry.endsWith(".tgz"))
  expect(packed).toHaveLength(1)
  tarball = join(packageCopy, packed[0] as string)
}, 60_000)

// The rm of every copy and tarball takes seconds on a loaded host (619 to 3,251 ms at a load of
// 1,298), past Bun's 5 s default for a hook when this file runs alone. Its verdict is the rm's own
// success; 60 s is the package script's --timeout, here a hang guard that decides no verdict.
afterAll(async () => {
  await rm(scratch, { recursive: true, force: true })
}, 60_000)

/** The tarball's members, one name a line. */
async function members(tar: string): Promise<string[]> {
  const listed = await ran(["tar", "-tzf", tar], scratch)
  return listed.stdout.split("\n").filter((line) => line.length > 0)
}

/** <dir>/package packed as a tarball of its own, for the tarballs the check must refuse. */
async function packDirectory(name: string): Promise<string> {
  const tar = join(scratch, `${name}.tgz`)
  await ran(["tar", "-czf", tar, "-C", join(scratch, name), "package"], scratch)
  return tar
}

// What the check below cannot make of a tarball on its own: that every one of the links the
// package tracks is in it. The check reads the tarball's own members, and a pack that resolved
// none of them would carry no skills/<name> for it to find fault with.
test("the pack resolves every skills link into the skill's own files", async () => {
  expectCommittedSkills(skillNames, await links(packageRoot))
  const packed = await members(tarball)
  expect(skillNames.filter((name) => !packed.includes(`package/skills/${name}/SKILL.md`))).toEqual(
    [],
  )
})

test("the skill inventory catches a removed owner skill and a misdirected committed link", () => {
  const correct = Object.fromEntries(
    requiredSkills.map((name) => [name, `../../../skills/${name}`]),
  )
  expect(() =>
    expectCommittedSkills(
      requiredSkills.filter((name) => name !== "owner-proxy"),
      correct,
    ),
  ).toThrow()
  expect(() =>
    expectCommittedSkills(requiredSkills, {
      ...correct,
      "owner-proxy": "../../../skills/dispatch",
    }),
  ).toThrow()
  expectCommittedSkills(requiredSkills, correct)
})

test("the packed owner skill and reference are the repository's bytes", async () => {
  for (const name of ["SKILL.md", "references/never-decide.md"]) {
    const member = `package/skills/owner-proxy/${name}`
    const packed = await Bun.$`tar -xOf ${tarball} ${member}`.quiet().arrayBuffer()
    expect(new Uint8Array(packed)).toEqual(
      new Uint8Array(await Bun.file(join(repoRoot, "skills", "owner-proxy", name)).arrayBuffer()),
    )
  }
})

test("the pack puts the links back, leaving the package as it found it", async () => {
  expect(await links(packageCopy)).toEqual(tracked())
})

// The tarball keeps each member's mode as the disk had it, so the published modes would be the
// packer's umask's: a pack from a umask 0002 checkout shipped package.json and every staged skill
// file group-writable. No member may be writable by group or others, whatever umask packed it.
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

/** A tarball whose listing is far longer than a pipe holds, with `first` packed ahead of the rest:
 *  the members every lookup of the two checks below finds, then 8,000 padding files of 200-byte
 *  names, about 1.7 MB of listing. A lookup written `printf '%s\n' "$members" | grep -qxF …` finds
 *  its member in the first lines and exits while printf still has most of the listing to write,
 *  so printf dies of SIGPIPE and, under pipefail, the lookup reads as a member the tarball lacks.
 *  The release's 127-name listing lost that race about once in a thousand runs; this one loses
 *  it on every run, so the case fails on the old form every time rather than now and then. */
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

// release.yaml's claude_envoy_build step runs .github/scripts/release-claude-envoy-check-packed.sh
// over the tarball it hands the publish job, and that script looks two members up in the listing
// before it runs the check above. It reads packages/claude-envoy/*.tgz from the repository root,
// so it runs here from a root of its own, which holds the three scripts it runs and the tarball.
test("the release's check of the packed tarball passes a listing longer than a pipe holds", async () => {
  const version = "9.9.9"
  const url = (
    await ran(
      ["bash", join(repoRoot, ".github", "scripts", "repo-paths.sh"), "repository_url"],
      scratch,
    )
  ).stdout.trim()
  const manifest = (extra: Record<string, unknown>) => JSON.stringify({ version, ...extra })
  const tar = await longListing("release-long-listing", {
    "package/dist/envoy-channel.js": "",
    "package/legion/.claude-plugin/plugin.json": "{}",
    "package/skills/dispatch-first/SKILL.md": "---\nname: dispatch-first\n---\n",
    "package/package.json": manifest({ repository: { type: "git", url } }),
    "package/.claude-plugin/plugin.json": manifest({}),
    "package/.omp-plugin/plugin.json": manifest({}),
  })
  const root = join(scratch, "release-root")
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
  expect({ exitCode, stderr, stdout: stdout.includes("::error::") }).toEqual({
    exitCode: 0,
    stderr: "",
    stdout: false,
  })
}, 60_000)

// The two ways a pack can stop with the links already swapped. The links are tracked files, so
// what the prepack leaves behind is what the working copy holds: jj's next command would record
// eight deleted links and eight copied skill trees.
test("a prepack refused by one entry leaves every link as it found it", async () => {
  const copy = await copyPackage("wrong-target")
  // The last name, so the entries before it are the ones a loop that swapped as it checked would
  // have left staged.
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
  // A chmod first on PATH that fails: the prepack's last step, after every link is swapped.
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
  // A destination that is a file, not a directory: bun runs the prepack, then fails writing the
  // tarball, and runs no postpack — which is what leaves the staged directories behind.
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

// What the advice must judge before it gives itself: --restore rm -rf's every entry, so it puts
// back a skills/ whose entries are all staged copies of the repository's skills and holds
// nothing of its own, and would delete anything else among them. The reviewer's reproduction is
// the case: a prepack, an edit to one staged entry, and a second prepack. The edited entry is
// the last by name — agent-secrets sorts ahead of it — so a judgement that stopped at the first
// entry that is no link would call the whole of skills/ a staged copy and send the person to
// --restore, which would take the edit with it.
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
