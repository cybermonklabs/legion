import { beforeAll, expect, test } from "bun:test"
import { mkdir, readdir, stat, symlink } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { STAND_IN_USER_CODE, stubDeviceLoginBroker } from "@legion/cipher-client/test/device-logins"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"

const packageRoot = resolve(import.meta.dir, "..")
const bunFirstPath = `${dirname(process.execPath)}:${process.env["PATH"] ?? ""}`

type Run = { readonly exitCode: number; readonly stdout: string; readonly stderr: string }

async function run(
  command: string[],
  cwd: string,
  env: Record<string, string | undefined> = process.env,
): Promise<Run> {
  const child = Bun.spawn(command, { cwd, env, stdout: "pipe", stderr: "pipe" })
  const [exitCode, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  return { exitCode, stdout, stderr }
}

const scratch = temporaryDirectory("codex-envoy-terminal", {
  root: bunModuleRoot({ outsideRepository: true }),
})
let installed = ""
let npmLink = ""

beforeAll(async () => {
  const out = join(scratch, "codex-envoy")
  const args = [process.execPath, join(packageRoot, "scripts", "build.ts"), "--codex-out", out]
  if (process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]) {
    args.push("--dist", join(packageRoot, "dist"))
  }
  const build = await run(args, scratch)
  expect({ exitCode: build.exitCode, stderr: build.stderr }).toEqual({ exitCode: 0, stderr: "" })
  const packed = join(scratch, "packed")
  await mkdir(packed)
  const pack = await run([process.execPath, "pm", "pack", "--destination", packed], out)
  expect(pack.exitCode).toBe(0)
  const tarballs = (await readdir(packed)).filter((entry) => entry.endsWith(".tgz"))
  expect(tarballs).toHaveLength(1)
  const modules = join(scratch, "prefix", "node_modules")
  installed = join(modules, "@sjawhar", "codex-envoy")
  await mkdir(installed, { recursive: true })
  const untar = await run(
    ["tar", "-xzpf", join(packed, tarballs[0] as string), "-C", installed, "--strip-components=1"],
    scratch,
    { PATH: process.env["PATH"] ?? "" },
  )
  expect(untar.exitCode).toBe(0)
  await mkdir(join(modules, ".bin"))
  npmLink = join(modules, ".bin", "dispatch")
  await symlink(join("..", "@sjawhar", "codex-envoy", "bin", "dispatch"), npmLink)
}, 180_000)

async function deviceLogin(name: string, command: string[]) {
  const home = join(scratch, `home-${name}`)
  await mkdir(home)
  const broker = stubDeviceLoginBroker({ polls: ["pending", "approve"] })
  try {
    const result = await run(
      [...command, "login", "--device", "--person", "ada@example.com"],
      home,
      {
        PATH: bunFirstPath,
        HOME: home,
        AGENT_SECRETS_URL: broker.url,
      },
    )
    const file = join(home, ".config", "legion", "device-login.json")
    return {
      exitCode: result.exitCode,
      stderr: result.stderr,
      stdout: result.stdout
        .replaceAll(broker.url, "<broker>")
        .replace(/\d{4}-\d\d-\d\dT[\d:.]+Z/g, "<time>"),
      authorizations: broker.authorizations.map((one) => one.form.get("scope")),
      polls: broker.polls.length,
      loginFileMode: await stat(file).then(
        (entry) => (entry.mode & 0o777).toString(8),
        () => "none",
      ),
    }
  } finally {
    broker.stop()
  }
}

test("the packed dispatch starts and keeps a device login, as the install text's bun dist/dispatch.js does", async () => {
  const viaNpmLink = await deviceLogin("npm-link", [npmLink])
  const viaPluginBin = await deviceLogin("plugin-bin", [join(installed, "bin", "dispatch")])
  const viaDistJs = await deviceLogin("dist-js", [
    process.execPath,
    join(installed, "dist", "dispatch.js"),
  ])
  expect({
    exitCode: viaNpmLink.exitCode,
    stderr: viaNpmLink.stderr,
    printsTheCode: viaNpmLink.stdout.includes(`and enter the code ${STAND_IN_USER_CODE}`),
    printsThePage: viaNpmLink.stdout.includes("open <broker>/credentials/machine"),
    approved: viaNpmLink.stdout.includes("dispatch login: approved."),
    authorizations: viaNpmLink.authorizations,
    polls: viaNpmLink.polls,
    loginFileMode: viaNpmLink.loginFileMode,
  }).toEqual({
    exitCode: 0,
    stderr: "",
    printsTheCode: true,
    printsThePage: true,
    approved: true,
    authorizations: ["machine"],
    polls: 2,
    loginFileMode: "600",
  })
  expect(viaPluginBin).toEqual(viaNpmLink)
  expect(viaDistJs).toEqual(viaNpmLink)
}, 60_000)

test("bin/dispatch started by a relative path from the package's directory runs under an exported CDPATH", async () => {
  const result = await run(
    ["sh", "-c", 'cd "$1" && bin/dispatch --help', "sh", installed],
    scratch,
    {
      PATH: bunFirstPath,
      HOME: scratch,
      CDPATH: ".",
    },
  )
  expect({
    exitCode: result.exitCode,
    stderr: result.stderr,
    usage: result.stdout.startsWith("Usage: dispatch "),
  }).toEqual({ exitCode: 0, stderr: "", usage: true })
}, 60_000)
