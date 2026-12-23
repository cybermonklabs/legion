import { afterAll, beforeAll, expect, test } from "bun:test"
import { cp, mkdir, mkdtemp, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"

const repoRoot = resolve(import.meta.dir, "..", "..", "..")
const script = join(".github", "scripts", "release-claude-envoy-manifest-repository.sh")
const repoPaths = join(".github", "scripts", "repo-paths.sh")
const packageJson = "packages/claude-envoy/package.json"
const manifests = [packageJson, "packages/claude-envoy/codex/package.json"]
const committed = {
  name: "@sjawhar/claude-envoy",
  repository: { type: "git", url: "https://github.com/cybermonklabs/legion" },
}
const committedText = `${JSON.stringify(committed, null, 2)}\n`
const publishing = "Acme/widgets"

type Run = { readonly exitCode: number; readonly stdout: string; readonly stderr: string }

let scratch = ""

beforeAll(async () => {
  scratch = await mkdtemp(join(tmpdir(), "claude-envoy-release-repository-"))
})

afterAll(async () => {
  await rm(scratch, { recursive: true, force: true })
})

async function releaseRoot(name: string, texts: Record<string, string>): Promise<string> {
  const root = join(scratch, name)
  for (const file of [script, repoPaths]) {
    await mkdir(join(root, dirname(file)), { recursive: true })
    await cp(join(repoRoot, file), join(root, file))
  }
  for (const manifest of manifests) {
    await mkdir(join(root, dirname(manifest)), { recursive: true })
    await Bun.write(join(root, manifest), texts[manifest] ?? committedText)
  }
  return root
}

async function pointManifests(root: string): Promise<Run> {
  const child = Bun.spawn(["bash", script], {
    cwd: root,
    env: { ...process.env, GITHUB_REPOSITORY: publishing },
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

test("the publishing repository's url is written into both manifests", async () => {
  const root = await releaseRoot("valid", {})
  const { exitCode, stderr } = await pointManifests(root)
  const written: unknown[] = await Promise.all(
    manifests.map(async (manifest) => JSON.parse(await Bun.file(join(root, manifest)).text())),
  )
  const pointed = {
    ...committed,
    repository: { ...committed.repository, url: `https://github.com/${publishing}` },
  }
  expect({ exitCode, stderr, written }).toEqual({
    exitCode: 0,
    stderr: "",
    written: manifests.map(() => pointed),
  })
})

test("a manifest jq cannot parse fails the step before the next manifest is written", async () => {
  const root = await releaseRoot("unparsable", { [packageJson]: "not json\n" })
  const { exitCode, stderr } = await pointManifests(root)
  const others = await Promise.all(
    manifests.slice(1).map((manifest) => Bun.file(join(root, manifest)).text()),
  )
  expect({ failed: exitCode !== 0, parseError: /parse error/.test(stderr), others }).toEqual({
    failed: true,
    parseError: true,
    others: manifests.slice(1).map(() => committedText),
  })
})
