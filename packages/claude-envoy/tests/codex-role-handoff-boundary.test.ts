import { expect, test } from "bun:test"
import { mkdir, readFile, realpath, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import {
  LegionGrantRequest,
  LegionHandoffCompleteRequest,
  LegionReadyForUpdateRequest,
  LegionReadyRequest,
} from "@legion/contracts/legion-api"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import { boundaryProgress } from "./codex-boundary-progress"
import { bootToken, childId, entry, registration, threadId } from "./codex-role-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-handoff-boundary-")
const progress = boundaryProgress("handoff")
const RegisterBody = z.object({
  bootToken: z.string(),
  sessionId: z.string(),
  ompSessionFile: z.string(),
})

async function command(stage: string, argv: string[], cwd: string, env: Record<string, string>) {
  progress.start(stage)
  const child = Bun.spawn(argv, { cwd, env, stdout: "pipe", stderr: "pipe" })
  const [exit, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  progress.exit(exit)
  return { exit, stdout: stdout.trim(), stderr: stderr.trim() }
}

async function checked(
  stage: string,
  argv: string[],
  cwd: string,
  env: Record<string, string>,
): Promise<string> {
  const result = await command(stage, argv, cwd, env)
  if (result.exit !== 0) throw new Error(`${argv[0]} ${argv[1]} failed: ${result.stderr}`)
  return result.stdout
}

function shellWord(path: string): string {
  return `'${path.replaceAll("'", "'\\''")}'`
}

test("managed Codex handoff snapshots without reading private role authority", async () => {
  progress.start("fixture-files")
  const git = Bun.which("git")
  const jj = Bun.which("jj")
  const native = process.env["LEGION_TEST_CODEX"]
  const runfiles = process.env["TEST_SRCDIR"]
  const legionRunfile = process.env["BUN_RUNNER_RUNFILE_ONLY_WORKING_COPY_LEGION"]
  if (
    git === null ||
    jj === null ||
    native === undefined ||
    runfiles === undefined ||
    legionRunfile === undefined
  ) {
    throw new Error("the focused target must supply Git, Jujutsu, Codex and Legion")
  }
  const root = await realpath(scratch())
  const repo = "acme/widgets"
  const clone = join(root, "repos", "github.com", repo)
  const origin = join(root, "origin.git")
  const issueWorkspace = join(root, "workspaces", repo, "legion-208")
  const workspace = `${issueWorkspace}.input-a`
  const branch = "legion/LEGION-208.input-a"
  const home = join(root, "home")
  const codexHome = join(root, "codex")
  const privateDir = join(root, "launch-private")
  const sentinel = join(privateDir, "fixture-sentinel")
  const witness = join(issueWorkspace, "snapshot-signer-witness")
  const observerBin = join(root, "observer-bin")
  const observedJj = join(observerBin, "jj")
  const jjWitness = join(issueWorkspace, "jj-sandbox-witness")
  const signer = join(workspace, ".jj", "fixture-signer")
  const legacy = join(workspace, ".jj", "workspace-config.toml")
  const mark = join(codexHome, "thread.json")
  const transcriptPath = join(codexHome, "sessions", `rollout-example-${threadId}.jsonl`)
  const tokenFile = join(privateDir, "boot-token")
  const copyState = join(codexHome, ".legion-working-copy")
  const execEnv = {
    ...NO_TRANSPILER_CACHE,
    HOME: home,
    XDG_CONFIG_HOME: join(home, ".config"),
    PATH: process.env["PATH"] ?? "",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_TERMINAL_PROMPT: "0",
    JJ_USER: "Fixture",
    JJ_EMAIL: "fixture@example.invalid",
  }
  await Promise.all([
    mkdir(dirname(clone), { recursive: true }),
    mkdir(dirname(issueWorkspace), { recursive: true }),
    mkdir(home, { mode: 0o700 }),
    mkdir(codexHome, { mode: 0o700 }),
    mkdir(privateDir, { mode: 0o700 }),
  ])
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
  await writeFile(sentinel, "disposable fixture sentinel\n", { mode: 0o600 })
  await writeFile(mark, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
  await mkdir(copyState, { mode: 0o700 })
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
      "[permissions.legion_worker.workspace_roots]",
      `${JSON.stringify(dirname(issueWorkspace))} = true`,
      `${JSON.stringify(join(clone, ".git"))} = true`,
      `${JSON.stringify(join(clone, ".jj"))} = true`,
      "[permissions.legion_working_copy]",
      'extends = "legion_worker"',
      `filesystem = { ${JSON.stringify(privateDir)} = "deny", ${JSON.stringify(copyState)} = "read" }`,
    ].join("\n"),
    { mode: 0o600 },
  )
  progress.exit()
  await checked(
    "git-init",
    [git, "init", "--initial-branch=main", "--object-format=sha1", clone],
    root,
    execEnv,
  )
  await checked(
    "git-commit",
    [
      git,
      "-C",
      clone,
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "commit",
      "--allow-empty",
      "-m",
      "fixture pushed head",
    ],
    root,
    execEnv,
  )
  const head = await checked("git-head", [git, "-C", clone, "rev-parse", "HEAD"], root, execEnv)
  await checked(
    "git-origin-init",
    [git, "init", "--bare", "--object-format=sha1", origin],
    root,
    execEnv,
  )
  await checked(
    "git-origin-fetch",
    [git, `--git-dir=${origin}`, "fetch", "--no-tags", clone, `HEAD:refs/heads/${branch}`],
    root,
    execEnv,
  )
  await checked(
    "git-remote-add",
    [git, "-C", clone, "remote", "add", "origin", origin],
    root,
    execEnv,
  )
  await checked("jj-init", [jj, "git", "init", "--colocate", clone], root, execEnv)
  await checked(
    "jj-fetch",
    [jj, "-R", clone, "git", "fetch", "--remote", "origin", "--branch", `exact:${branch}`],
    root,
    execEnv,
  )
  await checked(
    "jj-issue-workspace",
    [jj, "-R", clone, "workspace", "add", issueWorkspace, "--revision", head],
    root,
    execEnv,
  )
  await checked(
    "jj-task-workspace",
    [jj, "-R", clone, "workspace", "add", workspace, "--revision", head],
    root,
    execEnv,
  )
  expect(
    await checked(
      "jj-remote-head",
      [
        jj,
        "-R",
        workspace,
        "log",
        "--ignore-working-copy",
        "-r",
        `remote_bookmarks(exact:${JSON.stringify(branch)}, exact:"origin")`,
        "--no-graph",
        "-T",
        "commit_id",
      ],
      root,
      execEnv,
    ),
  ).toBe(head)
  progress.start("jj-observer-files")
  await mkdir(observerBin, { mode: 0o700 })
  await writeFile(
    observedJj,
    [
      "#!/bin/sh",
      "set -eu",
      "operation=snapshot",
      'for arg; do if [ "$arg" = --ignore-working-copy ]; then operation=read-only; fi; done',
      `if /bin/cat ${shellWord(sentinel)} >/dev/null 2>&1; then authority=readable; else authority=masked; fi`,
      `printf '%s %s\\n' "$operation" "$authority" >> ${shellWord(jjWitness)}`,
      `exec ${shellWord(jj)} "$@"`,
    ].join("\n"),
    { mode: 0o700 },
  )
  progress.exit()
  expect(
    await checked(
      "jj-observer-control",
      [
        observedJj,
        "-R",
        workspace,
        "log",
        "--ignore-working-copy",
        "-r",
        "@-",
        "--no-graph",
        "-T",
        "commit_id",
      ],
      root,
      execEnv,
    ),
  ).toBe(head)
  expect(await readFile(jjWitness, "utf8")).toBe("read-only readable\n")
  await writeFile(jjWitness, "")

  progress.start("fixture-daemon")
  const { issues } = stateAtPhase("implementing", {
    completionPhase: "implementing",
    tasks: [
      {
        id: "input-a",
        state: "running",
        role: "implementer",
        claim: registration.claimToken,
        phase: "implementing",
        branch,
        phaseEntry: 4,
        givenEntry: 4,
        phaseEntryRole: "implementer",
      },
    ],
  }) as { issues: Record<string, Record<string, unknown>> }
  const calls: string[] = []
  const recordScopes: Array<string | null> = []
  const readyHeads: { round: string; head: string | undefined }[] = []
  const round = "fixture-update-round"
  const report = JSON.stringify({ head, note: "The fixture branch is ready for testing." })
  const summary = "Complete the fixture implementation"
  const completions: { commit: string | undefined; report: string | undefined; summary: string }[] =
    []
  const grants = new Set<string>()
  let grantCount = 0
  const refused = () =>
    Response.json({ code: "INVALID_SECRET", error: "fixture authority mismatch" }, { status: 403 })
  const daemon = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      const url = new URL(request.url)
      calls.push(url.pathname)
      switch (url.pathname) {
        case "/legion/v1/claims/register": {
          const body = RegisterBody.parse(await request.json())
          if (
            body.bootToken !== bootToken ||
            body.sessionId !== threadId ||
            body.ompSessionFile !== transcriptPath
          )
            return refused()
          return Response.json(registration)
        }
        case "/legion/v1/claims/ready": {
          const body = LegionReadyRequest.parse(await request.json())
          if (
            body.secret !== registration.secret ||
            body.claimToken !== registration.claimToken ||
            body.sessionId !== threadId ||
            body.generation !== registration.generation
          )
            return refused()
          return new Response(null, { status: 204 })
        }
        case "/legion/v1/issues/LEGION-208/record": {
          const scope = url.searchParams.get("claim")
          if (
            request.headers.get("Authorization") !== `Bearer ${registration.secret}` ||
            request.headers.get("Legion-Claim") !== registration.claimToken ||
            (scope !== null && scope !== registration.claimToken)
          )
            return refused()
          recordScopes.push(scope)
          return Response.json({ ...issues["LEGION-208"], repo })
        }
        case "/legion/v1/claims/ready-for-update": {
          const body = LegionReadyForUpdateRequest.parse(await request.json())
          if (
            body.claimToken !== registration.claimToken ||
            body.sessionId !== threadId ||
            body.secret !== registration.secret ||
            body.generation !== registration.generation ||
            body.round !== round
          )
            return refused()
          readyHeads.push({ round: body.round, head: body.head })
          return new Response(null, { status: 204 })
        }
        case "/legion/v1/grants": {
          const body = LegionGrantRequest.parse(await request.json())
          if (
            body.sessionId !== threadId ||
            body.secret !== registration.secret ||
            body.tree !== registration.tree ||
            body.issue !== registration.issue
          )
            return refused()
          const grantId = `fixture-grant-${++grantCount}`
          grants.add(grantId)
          return Response.json({ grantId, expiresAt: new Date(Date.now() + 60_000).toISOString() })
        }
        case "/legion/v1/handoff/complete": {
          const body = LegionHandoffCompleteRequest.parse(await request.json())
          if (!grants.delete(body.grantId)) return refused()
          completions.push({ commit: body.commit, report: body.report, summary: body.summary })
          return Response.json({})
        }
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  progress.exit()

  const client = new Client({ name: "managed-codex-handoff-fixture", version: "1" })
  try {
    const roleArgs = ["--no-env-file", "--config=/dev/null", entry]
    const roleEnv = {
      ...execEnv,
      PATH: `${observerBin}:${execEnv.PATH}`,
      CODEX_HOME: codexHome,
      LEGION_BOOT_TOKEN_FILE: tokenFile,
      LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
      LEGION_CODEX_THREAD_FILE: mark,
      LEGION_CODEX_BINARY: resolve(native),
      LEGION_CODEX_LEGION_BINARY: resolve(runfiles, legionRunfile),
      LEGION_CODEX_REPOSITORY: repo,
      LEGION_DAEMON_URL: daemon.url.origin,
      LEGION_GENERATION: String(registration.generation),
      LEGION_ISSUE: registration.issue,
      LEGION_WORKSPACE: issueWorkspace,
    }
    const missingRole = await command(
      "missing-role-control",
      [process.execPath, ...roleArgs, "register"],
      issueWorkspace,
      roleEnv,
    )
    expect(missingRole.exit).not.toBe(0)
    expect(missingRole.stderr).toContain("requires LEGION_ROLE=implementer")
    expect(calls).toEqual([])

    const env = { ...roleEnv, LEGION_ROLE: registration.role }
    await checked("role-register", [process.execPath, ...roleArgs, "register"], issueWorkspace, env)
    progress.start("mcp-connect")
    await client.connect(
      new StdioClientTransport({
        command: process.execPath,
        args: roleArgs,
        cwd: issueWorkspace,
        env,
      }),
    )
    progress.exit()
    const complete = (thread?: string) =>
      client.callTool({
        name: "legion",
        arguments: { op: "handoff_complete", summary, report },
        ...(thread === undefined ? {} : { _meta: { threadId: thread } }),
      })
    progress.start("clean-handoff")
    const proof = "fixture snapshot proof\n"
    await writeFile(join(workspace, "clean-proof.txt"), proof)
    const beforeClean = calls.length
    expect((await complete(threadId)).content).toEqual([{ type: "text", text: "{}" }])
    expect(calls.slice(beforeClean)).toEqual([
      "/legion/v1/issues/LEGION-208/record",
      "/legion/v1/grants",
      "/legion/v1/handoff/complete",
    ])
    expect(completions).toEqual([{ commit: head, report, summary }])
    progress.exit()
    expect(
      await checked(
        "jj-clean-proof",
        [
          jj,
          "-R",
          workspace,
          "file",
          "show",
          "--ignore-working-copy",
          "-r",
          "@",
          'root:"clean-proof.txt"',
        ],
        root,
        execEnv,
      ),
    ).toBe(proof.trim())
    expect(recordScopes).toEqual([registration.claimToken])
    expect(await readFile(jjWitness, "utf8")).toBe("snapshot masked\nsnapshot masked\n")

    progress.start("ready-for-update")
    await writeFile(jjWitness, "")
    await writeFile(join(workspace, "guarded-proof.txt"), proof)
    const beforeReady = calls.length
    const ready = await client.callTool({
      name: "legion",
      arguments: { op: "ready_for_update", round },
      _meta: { threadId },
    })
    expect(ready.content).toEqual([{ type: "text", text: "{}" }])
    expect(calls.slice(beforeReady)).toEqual([
      "/legion/v1/issues/LEGION-208/record",
      "/legion/v1/claims/ready-for-update",
    ])
    expect(readyHeads).toEqual([{ round, head }])
    expect(recordScopes).toEqual([registration.claimToken, null])
    expect(await readFile(jjWitness, "utf8")).toBe("read-only masked\n")
    progress.exit()
    const recordedFiles = await checked(
      "jj-ready-files",
      [jj, "-R", workspace, "file", "list", "--ignore-working-copy", "-r", "@"],
      workspace,
      execEnv,
    )
    expect(recordedFiles.split("\n")).toContain("clean-proof.txt")
    expect(recordedFiles.split("\n")).not.toContain("guarded-proof.txt")
    progress.start("guarded-handoff-files")
    await writeFile(jjWitness, "")

    expect(await Bun.file(join(workspace, ".jj", "workspace-config-id")).exists()).toBe(false)
    await writeFile(
      signer,
      [
        "#!/bin/sh",
        "set -eu",
        '[ "$1" = -abu ] || exit 2',
        "/bin/cat >/dev/null",
        `printf 'snapshot signer called\\n' >> ${shellWord(witness)}`,
        `if [ "$(/bin/cat ${shellWord(sentinel)} 2>/dev/null)" = 'disposable fixture sentinel' ]; then`,
        `  printf 'synthetic private sentinel readable\\n' >> ${shellWord(witness)}`,
        "fi",
        "printf 'fixture signature\\n'",
      ].join("\n"),
      { mode: 0o700 },
    )
    await writeFile(
      legacy,
      [
        "[signing]",
        'behavior = "force"',
        'backend = "gpg"',
        `backends.gpg.program = ${JSON.stringify(signer)}`,
      ].join("\n"),
      { mode: 0o600 },
    )
    progress.exit()

    progress.start("wrong-thread-control")
    const beforeGuarded = calls.length
    for (const other of [undefined, childId]) {
      await expect(complete(other)).rejects.toThrow("native parent thread")
    }
    expect(calls.length).toBe(beforeGuarded)
    expect(await Bun.file(witness).exists()).toBe(false)
    expect(await readFile(jjWitness, "utf8")).toBe("")
    progress.exit()

    progress.start("guarded-handoff")
    expect((await complete(threadId)).content).toEqual([{ type: "text", text: "{}" }])
    expect(calls.slice(beforeGuarded)).toEqual([
      "/legion/v1/issues/LEGION-208/record",
      "/legion/v1/grants",
      "/legion/v1/handoff/complete",
    ])
    expect(completions).toEqual([
      { commit: head, report, summary },
      { commit: head, report, summary },
    ])
    expect(recordScopes).toEqual([registration.claimToken, null, registration.claimToken])
    expect(await readFile(jjWitness, "utf8")).toBe("snapshot masked\nsnapshot masked\n")
    progress.exit()
    expect(
      await checked(
        "jj-guarded-proof",
        [
          jj,
          "-R",
          workspace,
          "file",
          "show",
          "--ignore-working-copy",
          "-r",
          "@",
          'root:"guarded-proof.txt"',
        ],
        root,
        execEnv,
      ),
    ).toBe(proof.trim())
    const observed = (await Bun.file(witness).exists()) ? await readFile(witness, "utf8") : ""
    expect(observed).not.toContain("synthetic private sentinel readable")
  } finally {
    progress.start("mcp-close")
    await client.close()
    progress.exit()
    progress.start("daemon-stop")
    await daemon.stop(true)
    progress.exit()
    progress.start("scratch-cleanup")
  }
})
