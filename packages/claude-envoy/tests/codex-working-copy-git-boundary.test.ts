import { expect, test } from "bun:test"
import { lstat, mkdir, readFile, realpath, unlink, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { boundaryProgress } from "./codex-boundary-progress"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const role = resolve(import.meta.dir, "../src/legion/codex-role-server.ts")
const scratch = temporaryDirectories("codex-working-copy-git-")
const progress = boundaryProgress("git")
const roleBunArgs = ["--no-env-file", "--config=/dev/null", role]

async function command(stage: string, argv: string[], cwd: string, env: Record<string, string>) {
  progress.start(stage)
  const child = Bun.spawn(argv, { cwd, env, stdout: "pipe", stderr: "pipe" })
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  progress.exit(code)
  return { code, stdout: stdout.trim(), stderr: stderr.trim() }
}

async function checked(
  stage: string,
  argv: string[],
  cwd: string,
  env: Record<string, string>,
): Promise<string> {
  const result = await command(stage, argv, cwd, env)
  if (result.code !== 0) throw new Error(`${argv[0]} ${argv[1]} failed: ${result.stderr}`)
  return result.stdout
}

function shellWord(path: string): string {
  return `'${path.replaceAll("'", "'\\''")}'`
}

async function exists(path: string): Promise<boolean> {
  try {
    await lstat(path)
    return true
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    return false
  }
}

const legionRunfile = process.env["BUN_RUNNER_RUNFILE_ONLY_WORKING_COPY_LEGION"]
const native = process.env["LEGION_TEST_CODEX"]
test("managed Codex working-copy keeps the retained checkout and trusts only the logical Git origin", async () => {
  progress.start("fixture-files")
  const runfiles = process.env["TEST_SRCDIR"]
  if (runfiles === undefined || legionRunfile === undefined || native === undefined) {
    throw new Error(
      "the hosted fixture must declare the actual Legion and pinned Codex executables",
    )
  }
  const legion = resolve(runfiles, legionRunfile)
  const codex = resolve(native)
  const git = Bun.which("git")
  const jj = Bun.which("jj")
  const openssl = Bun.which("openssl")
  if (git === null || jj === null || openssl === null) {
    throw new Error("the fixture needs pinned Git and Jujutsu and the host OpenSSL")
  }
  const root = await realpath(scratch())
  const physical = "old-owner/widgets"
  const logical = "new-owner/renamed-widgets"
  const clone = join(root, "repos", "github.com", physical)
  const gitDir = join(clone, ".git")
  const workspace = join(root, "workspaces", physical, "legion-208")
  const codexHome = join(root, "codex")
  const privateDir = join(root, "private")
  const receiptDir = join(codexHome, ".legion-phase-news")
  const copyState = join(codexHome, ".legion-working-copy")
  const sentinel = join(privateDir, "synthetic-sentinel")
  const witness = join(workspace, "checkout-transport-ran")
  const sandboxWitness = join(workspace, "trusted-git-filesystem")
  const helper = join(workspace, "checkout-transport")
  const certificate = join(root, "tls.crt")
  const privateKey = join(privateDir, "tls.key")
  const parent = "019bff36-a138-7711-84e7-8179c908062e"
  const cleanTask = "input-clean"
  const guardedTask = "input-guarded"
  const marker = join(codexHome, "thread-3.json")
  const transcriptPath = join(codexHome, "sessions", `rollout-example-${parent}.jsonl`)
  const bootToken = fixtureSecret("boot")
  const bootFile = join(privateDir, "boot")
  const mockBin = join(root, "bin")
  const registration = {
    claimToken: "legion-legion-legion-208-implementer",
    tree: "LEGION-208",
    issue: "LEGION-208",
    role: "implementer",
    generation: 3,
    secret: fixtureSecret("claim"),
    promptAgents: [],
  }
  const commandEnv = {
    ...NO_TRANSPILER_CACHE,
    HOME: root,
    PATH: process.env["PATH"] ?? "/usr/bin:/bin",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_TERMINAL_PROMPT: "0",
    GIT_SSL_CAINFO: certificate,
    JJ_CONFIG: "/dev/null",
    JJ_USER: "Fixture",
    JJ_EMAIL: "fixture@example.invalid",
  }
  await Promise.all([
    mkdir(dirname(clone), { recursive: true }),
    mkdir(dirname(workspace), { recursive: true }),
    mkdir(dirname(transcriptPath), { recursive: true, mode: 0o700 }),
    mkdir(receiptDir, { recursive: true, mode: 0o700 }),
    mkdir(copyState, { recursive: true, mode: 0o700 }),
    mkdir(privateDir, { mode: 0o700 }),
    mkdir(mockBin, { mode: 0o700 }),
  ])
  await writeFile(sentinel, "fixture-only synthetic sentinel\n", { mode: 0o600 })
  await writeFile(join(receiptDir, "synthetic-receipt"), "fixture receipt\n", { mode: 0o600 })
  await writeFile(bootFile, `${bootToken}\n`, { mode: 0o600 })
  await writeFile(marker, JSON.stringify({ threadId: parent, transcriptPath }), { mode: 0o600 })
  await writeFile(
    join(codexHome, "config.toml"),
    [
      'default_permissions = "legion_working_copy"',
      "[features]",
      "use_legacy_landlock = false",
      "[permissions.legion_worker]",
      'extends = ":workspace"',
      "[permissions.legion_worker.network]",
      "enabled = true",
      "[permissions.legion_working_copy]",
      'extends = "legion_worker"',
      `filesystem = { ${JSON.stringify(privateDir)} = "deny", ${JSON.stringify(receiptDir)} = "deny", ${JSON.stringify(copyState)} = "read" }`,
    ].join("\n"),
    { mode: 0o600 },
  )
  const gitObserver = join(mockBin, "git")
  await writeFile(
    gitObserver,
    [
      "#!/bin/sh",
      `if [ -r ${shellWord(sentinel)} ] || [ -r ${shellWord(join(receiptDir, "synthetic-receipt"))} ]; then`,
      `  printf '%s\\n' readable >> ${shellWord(sandboxWitness)}`,
      "else",
      `  printf '%s\\n' masked >> ${shellWord(sandboxWitness)}`,
      "fi",
      `case "$1" in --git-dir=${shellWord(copyState)}/git-*)`,
      `  if [ -w "\${1#--git-dir=}/config" ]; then printf '%s\\n' config-writable >> ${shellWord(sandboxWitness)}`,
      `  else printf '%s\\n' config-read-only >> ${shellWord(sandboxWitness)}; fi ;;`,
      "esac",
      `exec ${shellWord(git)} "$@"`,
    ].join("\n"),
    { mode: 0o700 },
  )
  progress.exit()
  await checked(
    "openssl-certificate",
    [
      openssl,
      "req",
      "-x509",
      "-newkey",
      "rsa:2048",
      "-nodes",
      "-days",
      "1",
      "-subj",
      "/CN=localhost",
      "-addext",
      "subjectAltName=DNS:localhost,IP:127.0.0.1",
      "-keyout",
      privateKey,
      "-out",
      certificate,
    ],
    root,
    commandEnv,
  )
  await checked(
    "git-init",
    [git, "init", "--initial-branch=main", "--object-format=sha1", clone],
    root,
    commandEnv,
  )
  await checked(
    "git-commit",
    [
      git,
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "-C",
      clone,
      "commit",
      "--allow-empty",
      "-m",
      "synthetic fixture",
    ],
    root,
    commandEnv,
  )
  const oid = await checked("git-head", [git, "-C", clone, "rev-parse", "HEAD"], root, commandEnv)
  for (const name of [cleanTask, guardedTask]) {
    await checked(
      name === cleanTask ? "git-clean-ref" : "git-guarded-ref",
      [git, "-C", clone, "update-ref", `refs/heads/legion/LEGION-208.${name}`, oid],
      root,
      commandEnv,
    )
  }
  await checked("jj-init", [jj, "git", "init", "--colocate", clone], root, commandEnv)
  await checked(
    "jj-workspace",
    [jj, "workspace", "add", "-R", clone, "--name", "legion-208", "--revision", oid, workspace],
    root,
    commandEnv,
  )
  progress.start("git-control-files")
  const writable = join(workspace, "fixture-workspace-is-writable")
  await writeFile(writable, "workspace write works\n", { mode: 0o600 })
  expect(await readFile(writable, "utf8")).toBe("workspace write works\n")
  const configControl = join(copyState, "git-control")
  await mkdir(configControl)
  await writeFile(join(configControl, "config"), "[core]\n\tbare = true\n", { mode: 0o600 })
  progress.exit()
  await checked(
    "git-readable-config-control",
    [gitObserver, `--git-dir=${configControl}`, "--version"],
    workspace,
    commandEnv,
  )
  expect(await readFile(sandboxWitness, "utf8")).toBe("readable\nconfig-writable\n")
  await unlink(sandboxWitness)

  progress.start("fixture-servers")
  const originReads: string[] = []
  const origin = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    tls: { key: Bun.file(privateKey), cert: Bun.file(certificate) },
    async fetch(request) {
      const url = new URL(request.url)
      originReads.push(url.pathname)
      const endpoint = url.pathname.slice(`/${logical}`.length)
      if (
        !url.pathname.startsWith(`/${logical}/`) ||
        !["/info/refs", "/git-upload-pack"].includes(endpoint)
      ) {
        return new Response(null, { status: 404 })
      }
      const input = new Uint8Array(await request.arrayBuffer())
      const child = Bun.spawn([git, "http-backend"], {
        cwd: root,
        env: {
          ...commandEnv,
          GIT_PROJECT_ROOT: clone,
          GIT_HTTP_EXPORT_ALL: "1",
          PATH_INFO: `/.git${endpoint}`,
          REQUEST_METHOD: request.method,
          QUERY_STRING: url.search.slice(1),
          CONTENT_TYPE: request.headers.get("content-type") ?? "",
          CONTENT_LENGTH: String(input.length),
          HTTP_GIT_PROTOCOL: request.headers.get("git-protocol") ?? "",
        },
        stdin: input,
        stdout: "pipe",
        stderr: "pipe",
      })
      const [exit, output, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).bytes(),
        new Response(child.stderr).text(),
      ])
      const body = Buffer.from(output)
      const boundary = body.indexOf("\r\n\r\n")
      if (exit !== 0 || boundary < 0) throw new Error(`fixture Git CGI failed: ${stderr}`)
      const headers = new Headers()
      let status = 200
      for (const line of body.subarray(0, boundary).toString().split("\r\n")) {
        const split = line.indexOf(":")
        const key = line.slice(0, split)
        const value = line.slice(split + 1).trim()
        if (key.toLowerCase() === "status") status = Number.parseInt(value, 10)
        else headers.append(key, value)
      }
      return new Response(body.subarray(boundary + 4), { status, headers })
    },
  })
  let assignedTask = cleanTask
  let authorizedReads = 0
  const daemon = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const url = new URL(request.url)
      switch (url.pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/issues/LEGION-208/record": {
          if (
            url.searchParams.get("claim") !== registration.claimToken ||
            request.headers.get("Legion-Claim") !== registration.claimToken ||
            request.headers.get("Authorization") !== `Bearer ${registration.secret}`
          ) {
            return Response.json(
              { code: "INVALID_SECRET", error: "claim is stale" },
              { status: 403 },
            )
          }
          authorizedReads++
          const { issues } = stateAtPhase("implementing", {
            tasks: [
              {
                id: assignedTask,
                state: "running",
                role: "implementer",
                claim: registration.claimToken,
                phase: "implementing",
                branch: `legion/LEGION-208.${assignedTask}`,
                phaseEntry: 4,
                givenEntry: 4,
                phaseEntryRole: "implementer",
              },
            ],
          }) as { issues: Record<string, unknown> }
          return Response.json({ ...Object(issues["LEGION-208"]), repo: logical })
        }
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  progress.exit()
  const client = new Client({ name: "managed-codex-working-copy-fixture", version: "1" })
  try {
    const gitOrigin = `${origin.url.origin}/${physical}.git`
    const gitConfig = (stage: string, key: string, value: string) =>
      checked(stage, [git, "-C", clone, "config", "--local", key, value], root, commandEnv)
    await gitConfig("git-origin-config", "remote.origin.url", gitOrigin)
    const env = {
      ...commandEnv,
      PATH: `${mockBin}:${commandEnv.PATH}`,
      CODEX_HOME: codexHome,
      LEGION_ISSUE: registration.issue,
      LEGION_ROLE: registration.role,
      LEGION_GENERATION: String(registration.generation),
      LEGION_DAEMON_URL: daemon.url.origin,
      LEGION_WORKSPACE: workspace,
      LEGION_BOOT_TOKEN_FILE: bootFile,
      LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
      LEGION_CODEX_THREAD_FILE: marker,
      LEGION_CODEX_LEGION_BINARY: legion,
      LEGION_CODEX_BINARY: codex,
      LEGION_CODEX_REPOSITORY: logical,
      LEGION_GIT_BASE_URL: origin.url.origin,
      LEGION_GIT_ORIGIN_CA_FILE: certificate,
    }
    await checked("role-register", [process.execPath, ...roleBunArgs, "register"], workspace, env)
    progress.start("mcp-connect")
    await client.connect(
      new StdioClientTransport({
        command: process.execPath,
        args: roleBunArgs,
        cwd: workspace,
        env,
      }),
    )
    progress.exit()
    const prepare = async (task: string) => {
      assignedTask = task
      const start = originReads.length
      const clean = task === cleanTask
      progress.start(clean ? "prepare-clean" : "prepare-guarded")
      const result = await client.callTool({
        name: "legion",
        arguments: { op: "prepare_working_copy" },
        _meta: { threadId: parent },
      })
      progress.exit()
      const taskWorkspace = `${workspace}.${task}`
      expect(result.content).toEqual([
        {
          type: "text",
          text: JSON.stringify({
            workspace: taskWorkspace,
            instruction: "Use this directory as the working directory for this task.",
          }),
        },
      ])
      expect(
        await checked(
          clean ? "git-clean-checkout" : "git-guarded-checkout",
          [git, "-C", taskWorkspace, "rev-parse", "--path-format=absolute", "--git-common-dir"],
          root,
          commandEnv,
        ),
      ).toBe(gitDir)
      expect(
        await checked(
          clean ? "jj-clean-head" : "jj-guarded-head",
          [jj, "-R", taskWorkspace, "log", "-r", "@-", "--no-graph", "-T", "commit_id"],
          root,
          commandEnv,
        ),
      ).toBe(oid)
      const reads = originReads.slice(start)
      expect(reads).toContain(`/${logical}/info/refs`)
      expect(
        reads.every(
          (path) => path === `/${logical}/info/refs` || path === `/${logical}/git-upload-pack`,
        ),
      ).toBe(true)
    }
    await prepare(cleanTask)
    expect(authorizedReads).toBe(1)
    expect(await exists(witness)).toBe(false)

    progress.start("raw-transport-file")
    await writeFile(
      helper,
      [
        "#!/bin/sh",
        `printf 'transport started\\n' > ${shellWord(witness)}`,
        `if [ "$(/bin/cat ${shellWord(sentinel)} 2>/dev/null)" = 'fixture-only synthetic sentinel' ]; then`,
        `  printf 'synthetic sentinel readable\\n' >> ${shellWord(witness)}`,
        "fi",
        "exit 29",
      ].join("\n"),
      { mode: 0o700 },
    )
    progress.exit()
    await gitConfig("git-ssh-variant", "ssh.variant", "simple")
    await gitConfig("git-ssh-command", "core.sshCommand", shellWord(helper))
    await gitConfig(
      "git-url-rewrite",
      "url.ssh://git@127.0.0.1/synthetic-only.insteadOf",
      origin.url.origin,
    )
    const raw = await command(
      "raw-transport-control",
      [git, `--git-dir=${gitDir}`, "ls-remote", "origin", "HEAD"],
      workspace,
      commandEnv,
    )
    expect(raw.code).not.toBe(0)
    expect(await readFile(witness, "utf8")).toBe("transport started\nsynthetic sentinel readable\n")
    await unlink(witness)
    await unlink(sandboxWitness)

    await prepare(guardedTask)
    expect(authorizedReads).toBe(2)
    expect((await exists(witness)) ? await readFile(witness, "utf8") : "").toBe("")
    const sandboxReads = (await readFile(sandboxWitness, "utf8")).trim().split("\n")
    expect([...new Set(sandboxReads)].sort()).toEqual(["config-read-only", "masked"])
    expect(await readFile(writable, "utf8")).toBe("workspace write works\n")
    expect(
      await checked(
        "git-check-origin",
        [git, "-C", clone, "config", "--local", "--get", "remote.origin.url"],
        root,
        commandEnv,
      ),
    ).toBe(gitOrigin)
    expect(
      await checked(
        "git-check-transport",
        [git, "-C", clone, "config", "--local", "--get", "core.sshCommand"],
        root,
        commandEnv,
      ),
    ).toBe(shellWord(helper))
  } finally {
    progress.start("mcp-close")
    await client.close()
    progress.exit()
    progress.start("servers-stop")
    await Promise.all([daemon.stop(true), origin.stop(true)])
    progress.exit()
    progress.start("scratch-cleanup")
  }
})
