import { expect, test } from "bun:test"
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { acceptingCodexOwner } from "../src/codex/codex-owner"
import { dispatchCommandEnv, runDispatchCommand } from "../src/codex/codex-server"
import { callSharedCodexTool } from "../src/codex/codex-tool-link"
import { A, B, sharedCodexFixture } from "./codex-shared-fixture"

const { makeDirectory, makePreloadDirectory, startSharedAppServer } = sharedCodexFixture()
const POD_SESSION = "019c0000-1234-7000-8000-000000000001"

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

function threadWhoami(
  run: { readonly serversDirectory: string; readonly toolSignal: AbortSignal },
  thread: string,
) {
  return callSharedCodexTool(
    run.serversDirectory,
    { args: {}, name: "envoy_whoami", thread },
    run.toolSignal,
  )
}

test("the plugin cannot register or subscribe under a pod session Cipher has not registered", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, requestedSession: A })
  await run.record(B, "beta")
  await run.until("Cipher to answer the token exchange", () => run.exchangeResponses.size > 0)
  expect(run.exchangeResponses.get(A)).toEqual({
    status: 400,
    reason: "pod_session_not_registered",
  })
  await run.until(
    "the plugin to report the refused trade or register",
    () => run.stderr().includes("pod_session_not_registered") || run.registrations.length > 0,
  )
  expect(run.stderr()).toContain("pod_session_not_registered")
  expect([...new Set(run.refusedSessions)]).toEqual([A])
  expect(run.registrations).toEqual([])
  expect(run.relaySubscribed(A)).toBe(false)
  expect(run.relaySubscribed(POD_SESSION)).toBe(false)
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
  })
  await run.record(A, "alpha")
  await run.until(
    "the plugin to report the empty projected token or attempt an exchange",
    () => run.stderr().includes(blankToken) || run.exchangeAttempts() > 0,
  )
  expect(run.stderr()).toContain(blankToken)
  expect(run.exchangeAttempts()).toBe(0)
  expect(run.registrations).toEqual([])
  expect(run.relaySubscribed(POD_SESSION)).toBe(false)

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

test("a Pod's Cipher token admits its NATS connection and Envoy registration, and delivery uses the Codex thread", async () => {
  const { preload, scannedBy } = observeTwoLoadedThreads()
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, preload })

  await run.record(A, "alpha")
  await run.until(
    "the pod's registration or a refused exchange",
    () => run.live(POD_SESSION) || run.refusedSessions.length > 0,
  )
  expect(run.refusedSessions).toEqual([])
  expect([...new Set(run.registrations.map(({ session }) => session))]).toEqual([POD_SESSION])
  const signedIn = run.hub.connects.flatMap((frame, i) =>
    frame["auth_token"] === run.accessToken ? [run.hub.signatures[i]] : [],
  )
  expect(signedIn.length).toBeGreaterThan(0)
  expect(
    await run.settled("proofs of the pod's NATS CONNECT frames", Promise.all(signedIn)),
  ).toEqual(signedIn.map(() => true))

  await run.record(B, "beta")
  await run.until("the owner to scan both loaded threads", () => scannedBy().length > 0)
  await expect(
    run.settled("thread B's answer before it takes over", threadWhoami(run, B)),
  ).rejects.toThrow("Envoy is not ready")
  const podRegistrations = run.registrations.filter(({ session }) => session === POD_SESSION)
  expect(new Set(podRegistrations.map(({ dir }) => dir))).toEqual(
    new Set([join(run.root, "alpha")]),
  )
  expect(run.hub.openSubscribers(deliverSubject(POD_SESSION))).toHaveLength(1)
  const alpha = podRegistrations[0]?.instance
  if (alpha === undefined) throw new Error("thread A's POD_SESSION registration has no instance")
  run.send(POD_SESSION, 1, "for alpha", "_INBOX.pod_alpha")
  await run.until("the pod message queued to thread A", () =>
    run.queued().some((args) => args[2] === A),
  )
  expect(run.queued().map((args) => args[2])).toEqual([A])
  const relay = deliverSubject(POD_SESSION)
  const [alphaSubscriber] = run.hub.openSubscribers(relay)
  await run.end(A)
  await run.until("thread B takes over the pod registration", () =>
    run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
  )
  await run.until("thread A's pod registration deregistered", () => run.deregistrations.length > 0)
  expect(run.deregistrations[0]).toEqual({ session: POD_SESSION, instance: alpha })
  await run.until("thread B's new subscription to the pod relay", () =>
    run.hub.openSubscribers(relay).some((subscriber) => subscriber !== alphaSubscriber),
  )
  run.send(POD_SESSION, 2, "for beta", "_INBOX.pod_beta")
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

test("a pod session activates one thread at a time: the second starts only after the first ends", async () => {
  const { preload, scannedBy } = observeTwoLoadedThreads()
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, preload })
  await run.record(A, "alpha")
  await run.until("thread A registers", () => run.live(POD_SESSION))
  await run.record(B, "beta")
  await run.until("both threads scanned", () => scannedBy().length > 0)

  const relay = deliverSubject(POD_SESSION)
  expect(run.hub.openSubscribers(relay)).toHaveLength(1)
  expect([...new Set(run.registrations.map(({ dir }) => dir))]).toEqual([join(run.root, "alpha")])

  await expect(run.settled("thread B rejects before A ends", threadWhoami(run, B))).rejects.toThrow(
    "Envoy is not ready",
  )

  run.send(POD_SESSION, 1, "only for A", "_INBOX.single")
  await run.until("message queued to A", () => run.queued().length === 1)
  expect(run.queued().map((args) => args[2])).toEqual([A])
  expect(run.hub.openSubscribers(relay)).toHaveLength(1)

  await run.end(A)
  await run.until("thread B takes over after A ends", () =>
    run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
  )
  expect(run.hub.openSubscribers(relay)).toHaveLength(1)

  run.send(POD_SESSION, 2, "only for B", "_INBOX.transfer")
  await run.until("message queued to B", () => run.queued().some((args) => args[2] === B))
  expect(
    run
      .queued()
      .map((args) => args[2])
      .sort(),
  ).toEqual([A, B])
})

test("a cold pod scan with both records selects one thread and transfers after it ends", async () => {
  const { preload, scannedBy } = observeTwoLoadedThreads()
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, preload })
  await run.record(A, "alpha")
  await run.record(B, "beta")
  await run.until("both threads scanned on the first poll", () => scannedBy().length > 0)

  await run.until("exactly one thread registers", () => run.live(POD_SESSION))
  const relay = deliverSubject(POD_SESSION)
  expect(run.hub.openSubscribers(relay)).toHaveLength(1)
  const dirs = [...new Set(run.registrations.map(({ dir }) => dir))]
  expect(dirs).toHaveLength(1)
  const activatedThread = dirs[0] === join(run.root, "alpha") ? A : B
  const waitingThread = activatedThread === A ? B : A

  await expect(
    run.settled("the waiting thread rejects", threadWhoami(run, waitingThread)),
  ).rejects.toThrow("Envoy is not ready")

  run.send(POD_SESSION, 1, "for the first thread", "_INBOX.cold1")
  await run.until("message queued", () => run.queued().length === 1)
  expect(run.queued().map((args) => args[2])).toEqual([activatedThread])

  await run.end(activatedThread)
  await run.until("the waiting thread takes over", () =>
    run.registrations.some(
      ({ dir }) => dir === join(run.root, waitingThread === A ? "alpha" : "beta"),
    ),
  )
  expect(run.hub.openSubscribers(relay)).toHaveLength(1)

  run.send(POD_SESSION, 2, "for the second thread", "_INBOX.cold2")
  await run.until("second message queued", () =>
    run.queued().some((args) => args[2] === waitingThread),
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
  await run.until("thread B to register first", () => run.live(POD_SESSION))
  const first = run.registrations[0]?.instance
  const owner = await run.settled("the accepting owner", acceptingCodexOwner(run.serversDirectory))
  if (first === undefined || owner === undefined || successor === undefined)
    throw new Error("no initial owner registration")
  await run.record(A, "alpha")
  await run.until("the original owner to scan both loaded threads", () =>
    scannedBy().includes(owner.pid),
  )
  process.kill(owner.pid, "SIGTERM")
  await run.until("the replacement owner to register", () =>
    run.registrations.some(({ instance }) => instance !== first),
  )
  const accepting = await run.settled(
    "the accepting successor",
    acceptingCodexOwner(run.serversDirectory),
  )
  expect({
    owner: accepting?.pid,
    scannedAlphaFirst: scannedBy().includes(successor),
    directories: [...new Set(run.registrations.map(({ dir }) => dir))].sort(),
  }).toEqual({
    owner: successor,
    scannedAlphaFirst: true,
    directories: [join(run.root, "beta")],
  })
  await expect(
    run.settled("thread A's answer after takeover", threadWhoami(run, A)),
  ).rejects.toThrow("Envoy is not ready")
})

test("a pod side question forks the Codex thread, not the recorded session", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION })
  const fork = join(run.root, "fork.json")
  const codex = join(run.root, "side-codex")
  writeFileSync(
    codex,
    `#!${process.execPath}
    import { renameSync, writeFileSync } from "node:fs"
    import { createInterface } from "node:readline"
    for await (const line of createInterface({ input: process.stdin })) {
      const { id, method, params } = JSON.parse(line)
      if (method === "initialize") console.log(JSON.stringify({ jsonrpc: "2.0", id, result: {} }))
      if (method === "thread/fork") {
        writeFileSync(${JSON.stringify(`${fork}.part`)}, JSON.stringify(params))
        renameSync(${JSON.stringify(`${fork}.part`)}, ${JSON.stringify(fork)})
        console.log(JSON.stringify({ jsonrpc: "2.0", id, error: { code: -32603, message: "probe stops at fork" } }))
        break
      }
    }
    `,
    { mode: 0o755 },
  )
  await run.record(A, "alpha", "startup", null, codex)
  await run.until("the pod session to register", () => run.live(POD_SESSION))
  const topic = legacyAgentSubject(POD_SESSION)
  const messageId = "e5b5dd2b-14e5-4410-a477-0c3a133a211d"
  run.hub.deliverRelay(POD_SESSION, {
    subject: topic,
    seq: 1,
    reply: "_INBOX.side_question",
    payload: JSON.stringify({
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
  })
  await run.until("the child Codex to receive thread/fork", () => existsSync(fork))
  expect(JSON.parse(readFileSync(fork, "utf8"))).toMatchObject({ threadId: A })
})

test("the launched Codex can serve the pod through its embedded app server", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, legacy: true })
  await run.record(A, "alpha")
  await run.until("the main embedded app server to register", () => run.live(POD_SESSION))
  run.send(POD_SESSION, 1, "for the embedded app server", "_INBOX.embedded")
  await run.until("the embedded thread's message", () => run.queued().some((args) => args[2] === A))
})

test.each([true, false])(
  "a second Codex (own process: %s) cannot take, receive from, or delete the pod registration, and its Envoy tools say why",
  async (legacy) => {
    const main = await startSharedAppServer(1, { podSession: POD_SESSION })
    await main.record(A, "alpha")
    await main.until("the main process registered", () => main.live(POD_SESSION))
    const second = await main.startSecondCodex({ legacy })
    await second.record(B, "beta")
    const registeredSecond = () =>
      main.registrations.some(({ dir }) => dir === join(second.root, "beta"))
    const refusal = await second.callTool("envoy_whoami", B)
    const named = (toolCallError(refusal).match(/\d+/g) ?? []).map(Number)
    expect(named).toEqual([main.app.pid, second.app.pid])
    main.send(POD_SESSION, 1, "for the main process", "_INBOX.main")
    await main.until("the main thread's message", () => main.queued().some((args) => args[2] === A))
    if (registeredSecond()) {
      await second.until("the duplicate delivery", () =>
        second.queued().some((args) => args[2] === B),
      )
    }
    second.app.stdin.end()
    await second.settled("the second process to exit", second.app.exited)
    expect({
      directories: [...new Set(main.registrations.map(({ dir }) => dir))],
      subscribers: main.hub.subscribed.filter((subject) => subject === deliverSubject(POD_SESSION))
        .length,
      secondQueued: second.queued().map((args) => args[2]),
      deletes: main.deregistrations,
    }).toEqual({
      directories: [join(main.root, "alpha")],
      subscribers: 1,
      secondQueued: [],
      deletes: [],
    })
    main.send(POD_SESSION, 2, "after the second process exits", "_INBOX.after")
    await main.until("the main thread still receives messages", () => main.queued().length === 2)
  },
)

test("a standby for a second Codex registers nothing and deletes nothing", async () => {
  const main = await startSharedAppServer(1, { podSession: POD_SESSION })
  await main.record(A, "alpha")
  await main.until("the main process registered", () => main.live(POD_SESSION))
  const second = await main.startSecondCodex()
  await second.record(B, "beta")
  const standby = second.spawnStandby()
  const registeredSecond = () =>
    main.registrations.some(({ dir }) => dir === join(second.root, "beta"))
  await second.until(
    "the second process's standby to exit or register",
    () => standby.exitCode !== null || registeredSecond(),
  )
  second.app.stdin.end()
  await second.settled("the second process to exit", second.app.exited)
  await second.settled("its standby to exit", standby.exited)
  expect({
    standbyExit: standby.exitCode,
    directories: [...new Set(main.registrations.map(({ dir }) => dir))],
    deletes: main.deregistrations,
  }).toEqual({ standbyExit: 0, directories: [join(main.root, "alpha")], deletes: [] })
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
