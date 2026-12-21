import { expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { captureEnvironment } from "@legion/test-fixtures/environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { awaitReader, GOAL_READER_LOCK, GOAL_READER_OUTCOME } from "../hooks/detached-reader"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("claude-goal-hook")
const entry = join(import.meta.dir, "../hooks/session-hook.ts")
const session = "claude-goal-session"
const issue = "GOAL-42"
const token = fixtureSecret("dsp")

async function hook(
  root: string,
  base: string,
  args: string[],
  event: string,
  extraEnv: Record<string, string> = {},
  extraInput: Record<string, unknown> = {},
  entryPath = entry,
) {
  const run = Bun.spawn([process.execPath, entryPath, ...args], {
    cwd: root,
    env: {
      ...NO_TRANSPILER_CACHE,
      HOME: root,
      CLAUDE_CONFIG_DIR: root,
      DISPATCH_URL: base,
      DISPATCH_TOKEN: token,
      DISPATCH_STATE_DIR: root,
      ...extraEnv,
    },
    stdin: Buffer.from(
      JSON.stringify({ session_id: session, hook_event_name: event, ...extraInput }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  try {
    const [code, output, errors] = await settled(
      `Claude's ${args[0]} hook`,
      Promise.all([run.exited, new Response(run.stdout).text(), new Response(run.stderr).text()]),
    )
    expect(code, errors).toBe(0)
    return output
  } finally {
    if (run.exitCode === null) run.kill()
    await run.exited
  }
}

test("only a Claude SessionStart reads and returns the current goal", async () => {
  const root = scratch()
  const goal = {
    goal_id: "goal-hook-42",
    issue,
    holder: { kind: "session", session_id: session },
    ended_at: null,
    objective: {
      title: 'Objective with "quotes" and 🧪',
      spec: { link: "/spec", version: 2 },
      plan_link: "/plan",
    },
  }
  const paths: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const { pathname } = new URL(request.url)
      paths.push(pathname)
      if (request.headers.get("authorization") !== `Bearer ${token}`)
        return new Response(null, { status: 401 })
      if (pathname === `/api/v2/sessions/${session}/goals`)
        return Response.json({ goals: [{ goal, relation: "holder", item_ids: [] }] })
      if (pathname === `/api/v2/issues/${issue}/items`)
        return Response.json({ goal, items: [], closed: { done: 0, dropped: 0 } })
      return new Response(null, { status: 404 })
    },
  })
  try {
    expect(await hook(root, server.url.origin, ["goal-context"], "SubagentStart")).toBe("")
    expect(
      await hook(root, server.url.origin, ["goal-context", "--host", "codex"], "SessionStart"),
    ).toBe("")
    expect(paths).toEqual([])
    const expected = {
      hookSpecificOutput: {
        hookEventName: "SessionStart",
        additionalContext: expect.stringContaining('GOAL-42: Objective with "quotes" and 🧪'),
      },
    }
    const routes = [`/api/v2/sessions/${session}/goals`, `/api/v2/issues/${issue}/items`]
    expect(
      JSON.parse(await hook(root, server.url.origin, ["goal-context"], "SessionStart")),
    ).toEqual(expected)
    expect(paths.splice(0)).toEqual(routes)

    await writeFile(
      join(root, "envoy.json"),
      JSON.stringify({ dispatch: { serverUrl: server.url.origin, token: `!printf ${token}` } }),
    )
    const fromReader = await hook(root, server.url.origin, ["goal-context"], "SessionStart", {
      DISPATCH_TOKEN: "",
    })
    expect(JSON.parse(fromReader)).toEqual(expected)
    expect(paths).toEqual(routes)
    const lock = join(sessionDirectory({ DISPATCH_STATE_DIR: root }, session), GOAL_READER_LOCK)
    await writeFile(lock, String(process.pid))
    const fallback = await hook(root, server.url.origin, ["goal-context"], "SessionStart", {
      DISPATCH_TOKEN: "",
    })
    expect(fallback).toContain("(stale)")
    expect(fallback).toContain("Objective with")
    expect(fallback).toContain("had not finished")
  } finally {
    await server.stop(true)
  }
})

test("a newer Claude hook rejects a detached result whose goal read began earlier", async () => {
  const root = scratch()
  const restore = captureEnvironment(["DISPATCH_STATE_DIR"])
  process.env["DISPATCH_STATE_DIR"] = root
  const directory = sessionDirectory(process.env, session)
  const lock = join(directory, GOAL_READER_LOCK)
  const file = join(directory, GOAL_READER_OUTCOME)
  const url = "http://dispatch.test"
  const since = Date.now()
  try {
    await mkdir(directory, { recursive: true })
    await writeFile(lock, String(process.pid))
    await writeFile(
      file,
      JSON.stringify({
        goal_started_at: 0,
        finished_at: Date.now(),
        dispatch_url: url,
        text: "older read",
      }),
    )
    const result = await awaitReader({
      entry,
      session,
      cwd: root,
      host: "claude",
      leaveTree: false,
      dispatchUrl: url,
      since,
      by: performance.now() + 5000,
      goalDeadline: since + 5000,
      what: "the goal reader",
      pause: () => {
        rmSync(lock, { force: true })
        return 0
      },
      start: async () => {
        await writeFile(
          file,
          JSON.stringify({
            goal_started_at: Date.now(),
            finished_at: Date.now(),
            dispatch_url: url,
            text: "new read",
          }),
        )
        return process.pid
      },
    })
    expect(result).toMatchObject({ outcome: { text: "new read" } })
  } finally {
    restore()
  }
})

test("an architect retries a missing startup goal on real prompts until it can read it", async () => {
  const root = scratch()
  const boot = join(root, "boot")
  await writeFile(boot, `${fixtureSecret("boot")}\n`, { mode: 0o600 })
  let ready = false
  const goal = {
    goal_id: "new-architect-goal",
    issue,
    holder: { kind: "architect_role", session_id: session },
    ended_at: null,
    objective: {
      title: "Goal created after registration",
      spec: { link: "/spec", version: 1 },
      plan_link: "/plan",
    },
  }
  const requests: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const path = new URL(request.url).pathname
      requests.push(path)
      if (path === `/api/v2/sessions/${session}/goals`) return Response.json({ goals: [] })
      if (path === `/api/v2/issues/${issue}/goal`)
        return Response.json({ goal: ready ? goal : null })
      if (path === `/api/v2/issues/${issue}/items`)
        return Response.json({ goal, items: [], closed: { done: 0, dropped: 0 } })
      return new Response(null, { status: 404 })
    },
  })
  const base = server.url.origin
  const env = {
    LEGION_CLAUDE_INBOX: join(root, "inbox"),
    LEGION_BOOT_TOKEN_FILE: boot,
    LEGION_DAEMON_URL: base,
    LEGION_ISSUE: issue,
    LEGION_ROLE: "architect",
    LEGION_CLAUDE_SESSION_ID: session,
  }
  const prompt = (text: string) =>
    hook(
      root,
      base,
      [],
      "UserPromptSubmit",
      env,
      { prompt: text },
      join(import.meta.dir, "../hooks/session-title-hook.ts"),
    )
  try {
    expect(await hook(root, base, ["goal-context"], "SessionStart", env)).toBe("")
    expect(requests).toContain(`/api/v2/issues/${issue}/goal`)
    const beforeSeed = requests.length
    expect(await prompt(`/rename Legion architect · ${issue}`)).toBe("")
    expect(requests).toHaveLength(beforeSeed)
    expect(await prompt("Work starts before the goal is available.")).toBe("")
    expect(requests.length).toBeGreaterThan(beforeSeed)
    ready = true
    const first = await prompt("Work on the registered claim.")
    expect(first).toContain("Goal created after registration")
    expect(JSON.parse(first).hookSpecificOutput.hookEventName).toBe("UserPromptSubmit")
    const after = requests.length
    expect(await prompt("Resume the same work.")).toBe("")
    expect(requests).toHaveLength(after)
  } finally {
    await server.stop(true)
  }
})

test("Stop does not continue an architect launch, but continues other Claude sessions", async () => {
  const ask = "The old ask reaches the model"
  const reads: string[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const { pathname, search } = new URL(request.url)
      if (pathname !== "/api/v1/asks/open") return new Response(null, { status: 404 })
      reads.push(search)
      return Response.json({
        session_id: session,
        as_of: new Date().toISOString(),
        opened_since: false,
        count: 1,
        waiting_on_human: 1,
        waiting_on_agent: 0,
        asks: [
          {
            id: "stale-ask-control",
            ref: "/issues/GOAL-42#ask-stale-ask-control",
            question: ask,
            kind: "decision",
            urgency: "med",
            created_at: new Date(Date.now() - 90_000_000).toISOString(),
            age_seconds: 90_000,
            priority: 1,
            priority_from: null,
            resolved_priority: 1,
            owner: { issue: { key: issue, title: "Goal", assignee: null } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
            waiting_on_person: "owner@example.test",
          },
        ],
      })
    },
  })
  const root = scratch()
  const file = join(root, "boot")
  await writeFile(file, `${fixtureSecret("boot")}\n`, { mode: 0o600 })
  const flags = {
    LEGION_CLAUDE_INBOX: join(root, "inbox"),
    LEGION_BOOT_TOKEN_FILE: file,
    LEGION_DAEMON_URL: server.url.origin,
    LEGION_ISSUE: issue,
  }
  try {
    const stop = (state: string, env: Record<string, string>) =>
      hook(root, server.url.origin, ["stop-open-asks"], "Stop", {
        ENVOY_STALE_ASK_HOURS: "24",
        DISPATCH_STATE_DIR: join(root, state),
        ...env,
      })
    for (const [state, env] of [
      ["ordinary", { LEGION_ROLE: "architect" }],
      ["implementer", { ...flags, LEGION_ROLE: "implementer" }],
      [
        "different-session",
        { ...flags, LEGION_ROLE: "architect", LEGION_CLAUDE_SESSION_ID: "other-session" },
      ],
    ] as const) {
      expect(JSON.parse(await stop(state, env))).toEqual({
        decision: "block",
        reason: expect.stringContaining(ask),
      })
    }
    expect(await stop("architect", { ...flags, LEGION_ROLE: "architect" })).toBe("")
    expect(
      await stop("cleared-architect", {
        ...flags,
        LEGION_ROLE: "architect",
        LEGION_CLAUDE_SESSION_ID: "before-clear",
        CLAUDE_CODE_SESSION_ID: session,
      }),
    ).toBe("")
    expect(reads).toEqual(Array(3).fill(`?author_session=${session}`))
  } finally {
    await server.stop(true)
  }
})
