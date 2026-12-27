import { expect, test } from "bun:test"
import { createHash, generateKeyPairSync } from "node:crypto"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { ROLE_KEY_FILE } from "@legion/cipher-client/environment"
import { TOKEN_PATH } from "@legion/cipher-client/wire"
import { startFakeDispatch } from "@legion/envoy-client/test/fake-dispatch"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import { bootToken, childId, entry, registration, threadId } from "./codex-role-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-role-operations-")
const Tool = z.object({
  description: z.string(),
  inputSchema: z.object({
    properties: z.looseObject({ op: z.object({ enum: z.array(z.string()) }) }),
  }),
})
const Text = z.array(z.object({ type: z.literal("text"), text: z.string() })).length(1)

async function fixture(name: string): Promise<Record<string, unknown>> {
  const file = resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name)
  return JSON.parse(await readFile(file, "utf8"))
}

interface DaemonRequest {
  readonly path: string
  readonly claim: string | null
  readonly body?: unknown
}

async function codexRole(
  role: string,
  answers: Readonly<Record<string, unknown>> = {},
  extraEnv: Readonly<Record<string, string>> = {},
) {
  const home = scratch()
  const privateDir = join(home, "launch-private")
  await mkdir(privateDir, { mode: 0o700 })
  const marker = join(home, `thread-${registration.generation}.json`)
  const thread = { threadId, transcriptPath: join(home, "sessions", `${threadId}.jsonl`) }
  await writeFile(marker, JSON.stringify(thread), { mode: 0o600 })
  const tokenFile = join(privateDir, "boot-token")
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
  const claimFile = join(privateDir, "claim.json")
  const claimToken = `legion-legion-legion-208-${role}`
  const grant = await fixture("grant.json")
  const requests: DaemonRequest[] = []
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const path = new URL(request.url).pathname
      if (path === "/legion/v1/claims/register") {
        return Response.json({ ...registration, role, claimToken })
      }
      if (path === "/legion/v1/claims/ready") return new Response(null, { status: 204 })
      requests.push({
        path,
        claim: request.headers.get("Legion-Claim"),
        ...(request.method === "POST" ? { body: await request.json() } : {}),
      })
      if (path === "/legion/v1/grants") return Response.json(grant)
      const answer = answers[path]
      return answer === undefined
        ? new Response(null, { status: 404 })
        : Response.json(answer)
    },
  })
  const env = {
    ...NO_TRANSPILER_CACHE,
    PATH: process.env["PATH"] ?? "",
    HOME: home,
    CODEX_HOME: home,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_CODEX_CLAIM_FILE: claimFile,
    LEGION_CODEX_THREAD_FILE: marker,
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_GENERATION: String(registration.generation),
    LEGION_ROLE: role,
    ...(role === "controller" ? {} : { LEGION_ISSUE: registration.issue }),
    ...extraEnv,
  }
  const client = new Client({ name: "codex-app-server-fixture", version: "0" })
  return {
    requests,
    async register(): Promise<void> {
      const run = Bun.spawn([process.execPath, entry, "register"], {
        cwd: home,
        env,
        stdout: "ignore",
        stderr: "pipe",
      })
      const [code, stderr] = await Promise.all([run.exited, new Response(run.stderr).text()])
      expect({ code, stderr }).toEqual({ code: 0, stderr: "" })
    },
    async bind(bound: Readonly<Record<string, unknown>>): Promise<void> {
      const bootTokenHash = createHash("sha256").update(bootToken).digest("hex")
      await writeFile(
        claimFile,
        JSON.stringify({ marker: thread, bootTokenHash, registration: bound }),
        { mode: 0o600 },
      )
      await writeFile(
        `${marker}.role`,
        JSON.stringify({ threadId, claimToken: bound["claimToken"] }),
        { mode: 0o600 },
      )
    },
    async tool() {
      await client.connect(
        new StdioClientTransport({ command: process.execPath, args: [entry], cwd: home, env }),
      )
      const { tools } = await client.listTools()
      return Tool.parse(tools.find(({ name }) => name === "legion"))
    },
    async call(args: Record<string, unknown>, thread: string | null = threadId): Promise<string> {
      const answer = await client.callTool({
        name: "legion",
        arguments: args,
        ...(thread === null ? {} : { _meta: { threadId: thread } }),
      })
      return Text.parse(answer.content)[0]?.text ?? ""
    },
    async stop(): Promise<void> {
      await client.close()
      await daemon.stop(true)
    },
  }
}

const issueGrant = {
  path: "/legion/v1/grants",
  claim: null,
  body: {
    sessionId: threadId,
    secret: registration.secret,
    tree: registration.tree,
    issue: registration.issue,
  },
}

test("a Codex architect is offered its tree's operations, and its parent thread alone signs off", async () => {
  const architect = await codexRole("architect", {
    "/legion/v1/signoff": await fixture("signoff.json"),
  })
  try {
    await architect.register()
    const { description, inputSchema } = await architect.tool()
    const operations = inputSchema.properties.op.enum
    expect(operations).toContain("register_plan")
    expect(operations).toContain("sign_off")
    expect(operations).not.toContain("set_status")
    expect(inputSchema.properties).toHaveProperty("artifactId")
    expect(description).toContain("`sign_off (issue, task?)`")

    const signOff = { op: "sign_off", issue: "LEGION-209", task: "a" }
    for (const other of [childId, null]) {
      await expect(architect.call(signOff, other)).rejects.toThrow("native parent thread")
    }
    await expect(
      architect.call({ op: "set_status", issue: "LEGION-209", status: "todo", sequence: 4 }),
    ).rejects.toThrow("unavailable to the Codex architect")
    expect(architect.requests).toEqual([])

    expect(await architect.call(signOff)).toBe("{}")
    expect(architect.requests).toEqual([
      issueGrant,
      {
        path: "/legion/v1/signoff",
        claim: null,
        body: { grantId: "grant-for-one-command", issue: "LEGION-209", task: "a" },
      },
    ])
  } finally {
    await architect.stop()
  }
})

test("a Codex architect registers a plan it names by file, which the thread's own Dispatch credential finds", async () => {
  const plan = "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11"
  const accessToken = fixtureSecret("dispatch")
  const keys = scratch()
  const projected = join(keys, "projected-token")
  await writeFile(projected, `${fixtureSecret("proj")}\n`, { mode: 0o600 })
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
  await writeFile(join(keys, ROLE_KEY_FILE), privateKey.export({ type: "pkcs8", format: "pem" }), {
    mode: 0o600,
  })
  const traded: (string | null)[] = []
  const broker = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      if (new URL(request.url).pathname !== TOKEN_PATH) return new Response(null, { status: 404 })
      traded.push(new URLSearchParams(await request.text()).get("session"))
      return Response.json({
        access_token: accessToken,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        credential_id: "fixture-broker-credential",
      })
    },
  })
  const authorizations: (string | null)[] = []
  const dispatch = startFakeDispatch({
    handler({ headers, url }) {
      authorizations.push(headers.get("Authorization"))
      if (url.pathname !== "/api/v1/issues/LEGION-209") return new Response(null, { status: 404 })
      return Response.json({
        key: "LEGION-209",
        artifacts: [
          {
            id: plan,
            slug: "plan-md",
            name: "plan.md",
            kind: "doc",
            primary: false,
            approval: { state: "draft", latest_version: 4 },
          },
        ],
      })
    },
  })
  const taken = await fixture("plan-register.json")
  const architect = await codexRole(
    "architect",
    { "/legion/v1/plans/register": taken },
    {
      AGENT_SECRETS_KEY_DIR: keys,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
      AGENT_SECRETS_URL: broker.url.origin,
      DISPATCH_TOKEN_BROKER: "1",
      DISPATCH_URL: dispatch.url,
    },
  )
  try {
    await architect.register()
    await architect.tool()
    const registered = await architect.call({
      op: "register_plan",
      issue: "LEGION-209",
      artifactId: "plan.md",
      version: 4,
    })
    expect(JSON.parse(registered)).toEqual(taken)
    expect(architect.requests).toEqual([
      issueGrant,
      {
        path: "/legion/v1/plans/register",
        claim: null,
        body: {
          grantId: "grant-for-one-command",
          issue: "LEGION-209",
          artifactId: plan,
          version: 4,
        },
      },
    ])
    expect(traded).toEqual([threadId])
    expect(authorizations).toEqual([`DPoP ${accessToken}`])
  } finally {
    await architect.stop()
    dispatch.stop()
    await broker.stop(true)
  }
})

test("a Codex controller, launched with no issue, is offered the project's operations and acts on its bound claim", async () => {
  const controller = await codexRole("controller", {
    "/legion/v1/state": await fixture("state.json"),
    "/legion/v1/issues/status": await fixture("issue-status.json"),
  })
  const bound = {
    ...(await fixture("register-controller.json")),
    generation: registration.generation,
    secret: fixtureSecret("ctl"),
  }
  try {
    const { description, inputSchema } = await controller.tool()
    const operations = inputSchema.properties.op.enum
    expect(operations).toContain("read_state")
    expect(operations).toContain("set_status")
    expect(operations).not.toContain("sign_off")
    expect(operations).not.toContain("handoff_complete")
    expect(operations).not.toContain("prepare_working_copy")
    expect(inputSchema.properties).not.toHaveProperty("merged_head")
    expect(description).not.toContain("prepare_working_copy")

    await expect(controller.call({ op: "read_state" })).rejects.toThrow("no ready Legion claim")
    await controller.bind(bound)
    expect(await controller.call({ op: "read_state" })).toContain("\nLEGION-208 ")
    expect(
      await controller.call({
        op: "set_status",
        issue: "LEGION-208",
        status: "backlog",
        sequence: 41,
      }),
    ).toBe("{}")
    expect(controller.requests).toEqual([
      { path: "/legion/v1/state", claim: "legion-legion-controller" },
      {
        path: "/legion/v1/grants",
        claim: null,
        body: { sessionId: threadId, secret: bound.secret },
      },
      {
        path: "/legion/v1/issues/status",
        claim: null,
        body: {
          grantId: "grant-for-one-command",
          issue: "LEGION-208",
          status: "backlog",
          expectedSequence: 41,
        },
      },
    ])
  } finally {
    await controller.stop()
  }
})

test("a Codex merger reports the pull request GitHub merged", async () => {
  const merger = await codexRole("merger", { "/legion/v1/handoff/complete": {} })
  const head = "a".repeat(40)
  const mergeCommit = "b".repeat(40)
  try {
    await merger.register()
    const { inputSchema } = await merger.tool()
    expect(inputSchema.properties).toHaveProperty("merged_pull_request")
    expect(
      await merger.call({
        op: "handoff_complete",
        summary: "Merged the change.",
        merged_pull_request: {
          repo: "acme/widgets",
          number: 42,
          head,
          merge_commit: mergeCommit,
        },
      }),
    ).toBe("{}")
    expect(merger.requests).toEqual([
      issueGrant,
      {
        path: "/legion/v1/handoff/complete",
        claim: null,
        body: {
          grantId: "grant-for-one-command",
          summary: "Merged the change.",
          verdict: "",
          commit: head,
          mergedPullRequest: { repo: "acme/widgets", number: 42, mergeCommit },
        },
      },
    ])
  } finally {
    await merger.stop()
  }
})

test("a Codex reviewer posts its review, and is refused the architect's and the controller's operations", async () => {
  const posted = { reviewId: 3021984, head: "a".repeat(40) }
  const reviewer = await codexRole("reviewer", { "/legion/v1/reviews/submit": posted })
  const comments = [{ path: "src/a.ts", line: 3, body: "This branch never runs." }]
  try {
    await reviewer.register()
    const { inputSchema } = await reviewer.tool()
    const operations = inputSchema.properties.op.enum
    expect(operations).toContain("prepare_working_copy")
    for (const op of ["sign_off", "register_plan", "read_state", "set_status"]) {
      expect(operations).not.toContain(op)
      await expect(reviewer.call({ op, issue: "LEGION-208" })).rejects.toThrow(
        "unavailable to the Codex reviewer",
      )
    }
    expect(reviewer.requests).toEqual([])

    const answer = await reviewer.call({
      op: "submit_review",
      event: "request_changes",
      body: "The test misses the empty case.",
      comments,
      pull_request: { repo: "acme/widgets", number: 42 },
      head: posted.head,
    })
    expect(JSON.parse(answer)).toEqual(posted)
    expect(reviewer.requests.at(-1)?.body).toEqual({
      grantId: "grant-for-one-command",
      event: "request_changes",
      body: "The test misses the empty case.",
      head: posted.head,
      comments,
      pullRequest: { repo: "acme/widgets", number: 42 },
    })
  } finally {
    await reviewer.stop()
  }
})
