import { expect, test } from "bun:test"
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { acceptingCodexOwner } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import { runDispatchCommand } from "../src/codex/codex-server"
import { codexSessionRecordFile, sharedCodexRecordFile } from "../src/codex/codex-session-record"
import { dispatchCommandEnv } from "../src/codex/dispatch-command-env"
import { writeAtomicStateFile } from "../src/session-state"
import {
  A,
  B,
  POD_SESSION,
  sharedCodexFixture,
  sideCodex,
  threadWhoami,
} from "./codex-shared-fixture"

const { makeDirectory, makePreloadDirectory, startSharedAppServer } = sharedCodexFixture()

function observeTwoLoadedThreads() {
  const directory = makeDirectory()
  const scanned = join(directory, "scanned")
  mkdirSync(scanned)
  const preload = join(makePreloadDirectory(), "observe-scan.ts")
  writeFileSync(
    preload,
    `
    import { spyOn } from "bun:test"
    import { writeFileSync } from "node:fs"
    import * as records from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-session-record.ts"))}
    const read = records.readSharedCodexState
    let observed = false
    spyOn(records, "readSharedCodexState").mockImplementation(async (...args) => {
      const state = await read(...args)
      if (state.live.has(${JSON.stringify(A)}) && state.live.has(${JSON.stringify(B)})) {
        if (!observed) {
          writeFileSync(${JSON.stringify(`${scanned}/`)} + process.pid, "")
          observed = true
        }
        return { ...state, live: new Map([...state.live].sort(([a], [b]) => a.localeCompare(b))) }
      }
      return state
    })
    `,
  )
  return { preload, scannedBy: () => readdirSync(scanned).map(Number) }
}

function toolCallError(answer: unknown): string {
  if (answer !== null && typeof answer === "object" && "error" in answer) {
    const { error } = answer
    if (error !== null && typeof error === "object" && "message" in error) {
      const { message } = error
      if (typeof message === "string") return message
    }
  }
  throw new Error(`the tool call answered no error: ${JSON.stringify(answer)}`)
}

test("the plugin opens nothing under a pod session Cipher has not registered", async () => {
  const run = await startSharedAppServer(1, {
    podSession: POD_SESSION,
    requestedSession: A,
    program: "plugin",
  })
  await run.record(B, "beta")
  await run.until("Cipher to answer the token exchange", () => run.exchangeResponses.size > 0)
  expect(run.exchangeResponses.get(A)).toEqual({
    status: 400,
    reason: "pod_session_not_registered",
  })
  await run.until(
    "the plugin to report the refused trade or to dial",
    () => run.stderr().includes("pod_session_not_registered") || run.hub.connects.length > 0,
  )
  expect(run.stderr()).toContain("pod_session_not_registered")
  expect([...new Set(run.refusedSessions)]).toEqual([A])
  expect(run.hub.connects).toEqual([])
})

const blankToken =
  "the projected service-account token AGENT_SECRETS_MACHINE_TOKEN_FILE names is empty"

test.each([
  ["empty", ""],
  ["whitespace only", " \t\n"],
])("an %s projected token file prevents Codex from signing in", async (_label, contents) => {
  const run = await startSharedAppServer(1, {
    podSession: POD_SESSION,
    projectedTokenContents: contents,
    program: "plugin",
  })
  await run.record(A, "alpha")
  await run.until(
    "the plugin to report the empty projected token or attempt an exchange",
    () => run.stderr().includes(blankToken) || run.exchangeAttempts() > 0,
  )
  expect(run.stderr()).toContain(blankToken)
  expect(run.exchangeAttempts()).toBe(0)
  expect(run.hub.connects).toEqual([])

  const env = dispatchCommandEnv(run.env, { home: run.root, configFilePath: null, sessionId: A })
  const entry = resolve(import.meta.dir, "../../envoy-client/bin/dispatch.ts")
  const result = await run.settled(
    "Dispatch's refusal to use the empty projected token",
    runDispatchCommand(entry, ["api", "--path", "/api/v1/whoami"], "", { cwd: run.root, env }),
  )
  expect(result.code).not.toBe(0)
  expect(result.output).toContain(blankToken)
  expect(run.exchangeAttempts()).toBe(0)
})

test("a Pod's Cipher token admits its NATS connection", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, program: "plugin" })
  await run.record(A, "alpha")
  await run.until(
    "the pod's connection or a refused exchange",
    () => run.hub.connects.length > 0 || run.refusedSessions.length > 0,
  )
  expect(run.refusedSessions).toEqual([])
  const signedIn = run.hub.connects.flatMap((frame, i) =>
    frame["auth_token"] === run.accessToken ? [run.hub.signatures[i]] : [],
  )
  expect(signedIn.length).toBeGreaterThan(0)
  expect(
    await run.settled("proofs of the pod's NATS CONNECT frames", Promise.all(signedIn)),
  ).toEqual(signedIn.map(() => true))
})

test("a pod's mail goes to its Codex thread, and to the next thread once that one has ended", async () => {
  const { preload, scannedBy } = observeTwoLoadedThreads()
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, preload })
  await run.record(A, "alpha")
  await run.until("thread A to take the pod's mail", () => run.live(POD_SESSION))
  await run.record(B, "beta")
  await run.until("the owner to scan both loaded threads", () => scannedBy().length > 0)
  await expect(
    run.settled("thread B's answer before it takes over", threadWhoami(run, B)),
  ).rejects.toThrow("has no active session")
  run.send(POD_SESSION, "for alpha", "pod_alpha")
  await run.until("the pod message queued to thread A", () =>
    run.queued().some((args) => args[2] === A),
  )
  expect(run.queued().map((args) => args[2])).toEqual([A])

  await run.end(A)
  await run.until("thread B to take the pod's mail", () => run.opened().length > 1)
  expect(run.opened()).toMatchObject([
    { dir: join(run.root, "alpha"), isOpen: false, session: POD_SESSION },
    { dir: join(run.root, "beta"), isOpen: true, session: POD_SESSION },
  ])
  run.send(POD_SESSION, "for beta", "pod_beta")
  await run.until("the pod message queued to thread B", () =>
    run.queued().some((args) => args[2] === B),
  )
  expect(
    run
      .queued()
      .map((args) => args[2])
      .sort(),
  ).toEqual([A, B])
})

test("the replacement pod owner keeps the previously registered thread", async () => {
  const { preload, scannedBy } = observeTwoLoadedThreads()
  const run = await startSharedAppServer(2, { podSession: POD_SESSION, preload })
  await run.until(
    "both plugin servers' entries, ahead of the standby a recorded thread starts",
    () => run.serversInOrder().length === 2,
  )
  const [, successor] = run.serversInOrder()
  await run.record(B, "beta")
  await run.until("thread B to take the pod's mail first", () => run.live(POD_SESSION))
  const owner = await run.settled("the accepting owner", acceptingCodexOwner(run.serversDirectory))
  if (owner === undefined || successor === undefined) throw new Error("no initial owner")
  await run.record(A, "alpha")
  await run.until("the original owner to scan both loaded threads", () =>
    scannedBy().includes(owner.pid),
  )
  process.kill(owner.pid, "SIGTERM")
  await run.until("the replacement owner to open the pod's session", () =>
    run.opened().some(({ pid }) => pid !== owner.pid),
  )
  const accepting = await run.settled(
    "the accepting successor",
    acceptingCodexOwner(run.serversDirectory),
  )
  expect({
    owner: accepting?.pid,
    scannedAlphaFirst: scannedBy().includes(successor),
    directories: [...new Set(run.opened().map(({ dir }) => dir))],
  }).toEqual({ owner: successor, scannedAlphaFirst: true, directories: [join(run.root, "beta")] })
  await expect(
    run.settled("thread A's answer after takeover", threadWhoami(run, A)),
  ).rejects.toThrow("has no active session")
})

test("a pod side question forks the Codex thread, not the recorded session", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION })
  const { codex, fork } = sideCodex(run.root)
  await run.record(A, "alpha", "startup", undefined, codex)
  await run.until("the pod session to take mail", () => run.live(POD_SESSION))
  const topic = legacyAgentSubject(POD_SESSION)
  const messageId = "e5b5dd2b-14e5-4410-a477-0c3a133a211d"
  run.give(
    POD_SESSION,
    JSON.stringify({
      event_id: "evt-side-question",
      source: "dispatch",
      source_event_id: "src-side-question",
      topic,
      dedupe_key: `agent.${POD_SESSION}.${messageId}:btw`,
      issued_at: 1_760_000_000_000,
      payload_summary: "what changed?",
      payload: JSON.stringify({
        event: {
          actor: { id: "alice", kind: "user" },
          issue_key: null,
          payload: {
            author: { id: "alice", kind: "user" },
            body: "what changed?",
            created_at: "2026-09-30T00:00:00Z",
            deliveries: [],
            id: messageId,
            in_reply_to: null,
            issue_key: null,
            target: `session:${POD_SESSION}`,
          },
          type: "message.created",
        },
        delivery: { attempt: 1, mode: "btw" },
      }),
      trace_id: "trace-side-question",
    }),
  )
  await run.until("the child Codex to receive thread/fork", () => existsSync(fork))
  expect(JSON.parse(readFileSync(fork, "utf8"))).toMatchObject({ threadId: A })
})

test.each([true, false])(
  "a session file that names no rollout starts no session, and the log names it once (own process: %s)",
  async (legacy) => {
    const run = await startSharedAppServer(1, { legacy })
    const state = join(run.root, "state")
    const { pid } = run.app
    await writeAtomicStateFile(
      legacy ? codexSessionRecordFile(state, pid) : sharedCodexRecordFile(state, pid, A),
      JSON.stringify({
        codex_executable: null,
        codex_home: join(run.root, "codex-home"),
        codex_started: processStarted(pid),
        cwd: run.root,
        generation: "without-rollout",
        session_id: A,
        source: "startup",
        transcript_path: null,
      }),
    )
    const told = () =>
      run.stderr().split(" names no rollout, so its session does not start").length - 1
    await run.until("the log to name the session file", () => told() > 0)
    expect(run.opened()).toEqual([])
    await run.record(A, "alpha")
    await run.until("the session to open from its rollout", () => run.live(A))
    expect(told()).toBe(1)
  },
)

test("the launched Codex can serve the pod through its embedded app server", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, legacy: true })
  await run.record(A, "alpha")
  await run.until("the main embedded app server to take mail", () => run.live(POD_SESSION))
  run.send(POD_SESSION, "for the embedded app server", "embedded")
  await run.until("the embedded thread's message", () => run.queued().some((args) => args[2] === A))
})

test.each([true, false])(
  "a second Codex (own process: %s) cannot open the pod's session or end it, and its Envoy tools say why",
  async (legacy) => {
    const main = await startSharedAppServer(1, { podSession: POD_SESSION })
    await main.record(A, "alpha")
    await main.until("the main process to take mail", () => main.live(POD_SESSION))
    const second = await main.startSecondCodex({ legacy })
    await second.record(B, "beta")
    const refusal = await second.callTool("envoy_whoami", B)
    const named = (toolCallError(refusal).match(/\d+/g) ?? []).map(Number)
    expect(named).toEqual([main.app.pid, second.app.pid])
    main.send(POD_SESSION, "for the main process", "main")
    await main.until("the main thread's message", () => main.queued().some((args) => args[2] === A))
    second.app.stdin.end()
    await second.settled("the second process to exit", second.app.exited)
    expect(main.opened()).toMatchObject([{ dir: join(main.root, "alpha"), isOpen: true }])
    expect({ opened: second.opened(), queued: second.queued() }).toEqual({ opened: [], queued: [] })
    main.send(POD_SESSION, "after the second process exits", "after")
    await main.until("the main thread still receives messages", () => main.queued().length === 2)
  },
)

test("a standby for a second Codex opens nothing and ends nothing", async () => {
  const main = await startSharedAppServer(1, { podSession: POD_SESSION })
  await main.record(A, "alpha")
  await main.until("the main process to take mail", () => main.live(POD_SESSION))
  const second = await main.startSecondCodex()
  await second.record(B, "beta")
  const standby = second.spawnStandby()
  await second.until(
    "the second process's standby to exit or to open a session",
    () => standby.exitCode !== null || second.opened().length > 0,
  )
  second.app.stdin.end()
  await second.settled("the second process to exit", second.app.exited)
  await second.settled("its standby to exit", standby.exited)
  expect({ standbyExit: standby.exitCode, opened: second.opened() }).toEqual({
    standbyExit: 0,
    opened: [],
  })
  expect(main.opened()).toMatchObject([{ dir: join(main.root, "alpha"), isOpen: true }])
})

test("the Codex dispatch command signs in as the recorded pod session, not the calling thread", async () => {
  const run = await startSharedAppServer(0, { podSession: POD_SESSION })
  const env = dispatchCommandEnv(run.env, { home: run.root, configFilePath: null, sessionId: A })
  const entry = resolve(import.meta.dir, "../../envoy-client/bin/dispatch.ts")
  const result = await run.settled(
    "the Dispatch identity response",
    runDispatchCommand(entry, ["api", "--path", "/api/v1/whoami"], "", { cwd: run.root, env }),
  )
  expect(run.refusedSessions).toEqual([])
  expect(result.code).toBe(0)
  expect(JSON.parse(result.output)).toMatchObject({ session: POD_SESSION })
})

test("the Codex hooks read answers and authored asks as the recorded pod session", async () => {
  const run = await startSharedAppServer(0, { podSession: POD_SESSION })
  const input = JSON.stringify({ session_id: A, cwd: run.root, hook_event_name: "SessionStart" })
  const env = dispatchCommandEnv(run.env, { home: run.root, configFilePath: null, sessionId: A })
  const entry = resolve(import.meta.dir, "../hooks/session-hook.ts")
  const runHook = async (mode: string): Promise<void> => {
    const result = await run.settled(
      `the ${mode} hook's exit`,
      runDispatchCommand(entry, [mode, "--host", "codex"], input, { cwd: run.root, env }),
    )
    expect(result.code).toBe(0)
  }
  while (
    run.refusedSessions.length === 0 &&
    !run.lookups.some((path) => path.endsWith("/answers"))
  ) {
    await runHook("answers")
  }
  await runHook("stop-open-asks")
  expect(run.refusedSessions).toEqual([])
  expect([...new Set(run.lookups)]).toEqual([
    `/api/v1/agents/${POD_SESSION}/answers`,
    "/api/v1/asks/open",
  ])
})
