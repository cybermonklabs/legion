import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "../src/legion/codex-role-server.ts")
const scratch = temporaryDirectories("codex-working-copy-")

test("Codex prepares only the active parent claim’s assigned working copy", async () => {
  const root = scratch()
  const codexHome = join(root, "codex")
  const privateDir = join(root, "private")
  const workspace = join(root, "workspaces", "acme", "widgets", "legion-208")
  const taskWorkspace = `${workspace}.input-a`
  await mkdir(codexHome, { mode: 0o700 })
  await mkdir(privateDir, { mode: 0o700 })
  await mkdir(workspace, { recursive: true })
  await mkdir(taskWorkspace)
  const parent = "019bff36-a138-7711-84e7-8179c908062e"
  const child = "019bff36-a138-7711-84e7-8179c908062f"
  const marker = join(codexHome, "thread.json")
  const transcriptPath = join(codexHome, "sessions", `rollout-example-${parent}.jsonl`)
  await writeFile(marker, JSON.stringify({ threadId: parent, transcriptPath }), { mode: 0o600 })
  const tokenFile = join(privateDir, "boot-token")
  const bootToken = fixtureSecret("boot")
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
  const registration = {
    claimToken: "legion-legion-legion-208-implementer",
    tree: "LEGION-208",
    issue: "LEGION-208",
    role: "implementer",
    generation: 3,
    secret: fixtureSecret("claim"),
    promptAgents: [],
  }
  const task = {
    id: "input-a",
    state: "running",
    role: "implementer",
    claim: registration.claimToken,
    phase: "implementing",
    branch: "legion/LEGION-208.input-a",
    phaseEntry: 4,
    givenEntry: 4,
    phaseEntryRole: "implementer",
  }
  let tasks = [task]
  let stale = false
  let reads = 0
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const url = new URL(request.url)
      switch (url.pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/issues/LEGION-208/record": {
          reads += 1
          if (
            stale ||
            url.searchParams.get("claim") !== registration.claimToken ||
            request.headers.get("Legion-Claim") !== registration.claimToken ||
            request.headers.get("Authorization") !== `Bearer ${registration.secret}`
          ) {
            return Response.json(
              { code: "INVALID_SECRET", error: "claim is stale" },
              { status: 403 },
            )
          }
          const { issues } = stateAtPhase("implementing", { tasks }) as {
            issues: Record<string, unknown>
          }
          return Response.json(issues["LEGION-208"])
        }
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const legion = join(root, "legion-standin")
  const argvLog = join(root, "argv.log")
  const returnedDirectory = join(root, "working-copy")
  await writeFile(
    legion,
    `#!/bin/sh
[ "$PWD" = "$LEGION_WORKSPACE" ] || exit 2
[ -z "$LEGION_BOOT_TOKEN_FILE" ] && [ -z "$LEGION_CODEX_CLAIM_FILE" ] || exit 2
[ "$LEGION_CODEX_WORKING_COPY_REPOSITORY" = "acme/widgets" ] || exit 2
printf '%s\n' "$@" > "$HOME/argv.log"
cat "$HOME/working-copy"
`,
    { mode: 0o700 },
  )
  await writeFile(returnedDirectory, `${taskWorkspace}\n`)
  const env = {
    ...NO_TRANSPILER_CACHE,
    PATH: process.env["PATH"] ?? "/bin:/usr/bin",
    HOME: root,
    CODEX_HOME: codexHome,
    LEGION_ISSUE: registration.issue,
    LEGION_ROLE: registration.role,
    LEGION_GENERATION: "3",
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_WORKSPACE: workspace,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
    LEGION_CODEX_THREAD_FILE: marker,
    LEGION_CODEX_LEGION_BINARY: legion,
    LEGION_CODEX_REPOSITORY: "acme/widgets",
  }
  const client = new Client({ name: "codex-app-server-fixture", version: "0" })
  const call = (extra: Record<string, unknown> = {}, threadId: string | null = parent) =>
    client.callTool({
      name: "legion",
      arguments: { op: "prepare_working_copy", ...extra },
      ...(threadId === null ? {} : { _meta: { threadId } }),
    })
  try {
    const register = Bun.spawn([process.execPath, entry, "register"], { env, cwd: root })
    expect(await register.exited).toBe(0)
    await client.connect(
      new StdioClientTransport({ command: process.execPath, args: [entry], env }),
    )

    await expect(call({}, child)).rejects.toThrow("parent thread")
    await expect(call({}, null)).rejects.toThrow("parent thread")
    await expect(call({ branch: "legion/LEGION-999" })).rejects.toThrow("branch")
    await expect(call({ env: { LEGION_WORKSPACE: "/other" } })).rejects.toThrow("env")
    await expect(
      call({ from: "a".repeat(40), base: "main", merged_head: "b".repeat(40) }),
    ).rejects.toThrow("from cannot be used")
    await expect(call({ base: "main" })).rejects.toThrow()
    expect(reads).toBe(0)
    expect(existsSync(argvLog)).toBe(false)

    stale = true
    await expect(call()).rejects.toThrow("claim is stale")
    stale = false
    for (const rows of [
      [],
      [{ ...task, claim: "some-other-claim" }],
      [{ ...task, role: "tester" }],
      [{ ...task, state: "held" }],
      [task, { ...task, id: "another", branch: "legion/LEGION-208.input-b" }],
    ]) {
      tasks = rows
      await expect(call()).rejects.toThrow("one active implementer task")
      expect(existsSync(argvLog)).toBe(false)
    }
    tasks = [{ ...task, branch: "legion/LEGION-999" }]
    await expect(call()).rejects.toThrow("not a branch of legion/LEGION-208")
    expect(existsSync(argvLog)).toBe(false)

    tasks = [task]
    const existing = await call()
    expect(existing.content).toEqual([
      {
        type: "text",
        text: JSON.stringify({
          workspace: taskWorkspace,
          instruction: "Use this directory as the working directory for this task.",
        }),
      },
    ])
    expect(await readFile(argvLog, "utf8")).toBe(
      "working-copy\n--branch\nlegion/LEGION-208.input-a\n",
    )
    const start = "a".repeat(40)
    await call({ from: start })
    expect(await readFile(argvLog, "utf8")).toBe(
      `working-copy\n--branch\nlegion/LEGION-208.input-a\n--from\n${start}\n`,
    )

    await writeFile(returnedDirectory, `${workspace}\n`)
    await expect(call()).rejects.toThrow("assigned working copy")
    tasks = [{ ...task, branch: "legion/LEGION-208" }]
    const mergedHead = "b".repeat(40)
    await call({ base: "main", merged_head: mergedHead })
    expect(await readFile(argvLog, "utf8")).toBe(
      `working-copy\n--branch\nlegion/LEGION-208\n--base\nmain\n--merged-head\n${mergedHead}\n`,
    )
  } finally {
    await client.close()
    await daemon.stop(true)
  }
})
