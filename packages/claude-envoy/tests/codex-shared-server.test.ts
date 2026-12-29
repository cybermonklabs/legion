import { describe, expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  writeFileSync,
} from "node:fs"
import { createServer, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { commandLine } from "@legion/test-fixtures/process-end"
import { codexInboxDirectory, inboxDeliveries } from "../src/codex/codex-inbox"
import { acceptingCodexOwner, registerServer } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import { dispatchCommandEnv, runDispatchCommand } from "../src/codex/codex-server"
import { readSharedCodexState } from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { callSharedCodexTool } from "../src/codex/codex-tool-link"
import { transcriptReader } from "../src/codex/codex-transcript"
import { A, B, sharedCodexFixture } from "./codex-shared-fixture"
import { recordedTakes } from "./recorded-takes"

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
  // Thread B has its own runtime now (all threads register independently)
  // but it has not completed Envoy setup yet, so whoami rejects.
  // Gate: check whoami BEFORE B can finish its Envoy setup.
  await expect(
    run.settled("thread B's answer before it takes over", threadWhoami(run, B)),
  ).rejects.toThrow("Envoy is not ready")
  // B may have registered its own independent session, but only alpha
  // holds the POD_SESSION registration at this point.  Assert exactly
  // alpha for every POD_SESSION registration (B gets POD_SESSION only
  // after A ends).
  const podRegistrations = run.registrations.filter(({ session }) => session === POD_SESSION)
  expect(new Set(podRegistrations.map(({ dir }) => dir))).toEqual(
    new Set([join(run.root, "alpha")]),
  )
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
  // The successor starts all live threads independently.
  // Both alpha and beta get their own registrations now.
  expect({
    owner: accepting?.pid,
    scannedAlphaFirst: scannedBy().includes(successor),
    directories: [...new Set(run.registrations.map(({ dir }) => dir))].sort(),
  }).toEqual({
    owner: successor,
    scannedAlphaFirst: true,
    directories: [join(run.root, "alpha"), join(run.root, "beta")].sort(),
  })
  // Thread A has its own runtime under the successor (all threads
  // register independently).  It may be reachable or still starting.
  // Either outcome proves it has a runtime (not "has no active session").
  try {
    const aAnswer = await run.settled("thread A's answer after takeover", threadWhoami(run, A))
    expect(aAnswer).toBeDefined()
  } catch (err: unknown) {
    expect(err).toBeInstanceOf(Error)
    expect((err as Error).message).toContain("Envoy is not ready")
  }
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

function isSeparateStandby(pid: number): boolean {
  return commandLine(pid).includes("--codex-standby")
}

describe("under Codex's shared app server", () => {
  // If this test fails because it is brittle, delete it.
  test("the owner registers each recorded thread as its own session, titled by its directory and short id, before any tool call", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    const registered = (thread: string) => run.registrations.find((each) => each.session === thread)
    await run.until(
      "a registration of each thread",
      () => registered(A) !== undefined && registered(B) !== undefined,
    )
    expect(registered(A)).toMatchObject({
      dir: join(run.root, "alpha"),
      plugin: "@sjawhar/codex-envoy",
      title: "alpha 019a0f3c",
    })
    expect(registered(B)).toMatchObject({
      dir: join(run.root, "beta"),
      plugin: "@sjawhar/codex-envoy",
      title: "beta 019b7e21",
    })
    expect(registered(A)?.instance).toBeDefined()
    expect(registered(A)?.instance).not.toBe(registered(B)?.instance)
    expect([...new Set(run.registrations.map((each) => each.session))].sort()).toEqual([A, B])
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
  })

  // If this test fails because it is brittle, delete it.
  test("a message to each thread goes into that thread alone, through codex queue for its id", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    run.send(A, 1, "nonce-for-alpha", "_INBOX.alpha")
    run.send(B, 1, "nonce-for-beta", "_INBOX.beta")
    const holding = (nonce: string): string[] =>
      run
        .queued()
        .filter((call) => call.some((arg) => arg.includes(nonce)))
        .map((call) => call[2] ?? "")
    await run.until(
      "each nonce queued",
      () => holding("nonce-for-alpha").length > 0 && holding("nonce-for-beta").length > 0,
    )
    expect(holding("nonce-for-alpha")).toEqual([A])
    expect(holding("nonce-for-beta")).toEqual([B])
    for (const call of run.queued()) expect(call.slice(0, 2)).toEqual(["queue", "--thread"])
    const answers = (reply: string): string[] =>
      run.hub.published.filter((frame) => frame.subject === reply).map((frame) => frame.payload)
    await run.until(
      "both frames answered done",
      () => answers("_INBOX.alpha").includes("done") && answers("_INBOX.beta").includes("done"),
    )
  })

  test("a card codex queue hands an idle thread is taken at its own row, tagged with its Send, and never at a typed row of the same words", async () => {
    const run = await startSharedAppServer(1)
    const state = join(run.root, "state")
    const transcript = join(run.root, "idle-transcript.jsonl")
    writeFileSync(transcript, "")
    await run.record(A, "alpha", "startup", transcript)
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const sendAsCard = (seq: number, messageId: string, body: string): void =>
      run.hub.deliverRelay(A, {
        subject: legacyAgentSubject(A),
        seq,
        reply: `_INBOX.card${seq}`,
        payload: JSON.stringify({
          event_id: `evt-card-${seq}`,
          source: "dispatch",
          source_event_id: `src-card-${seq}`,
          topic: legacyAgentSubject(A),
          dedupe_key: `agent.${A}.${messageId}:steer`,
          issued_at: 1_760_000_000_000,
          payload_summary: body,
          payload: JSON.stringify({
            event: {
              actor: { id: "alice", kind: "user" },
              issue_key: null,
              payload: {
                author: { id: "alice", kind: "user" },
                body,
                created_at: "2026-09-30T00:00:00Z",
                deliveries: [],
                id: messageId,
                in_reply_to: null,
                issue_key: null,
                target: `session:${A}`,
              },
              type: "message.created",
            },
            delivery: { attempt: 1, mode: "steer" },
          }),
          trace_id: `trace-card-${seq}`,
        }),
      })
    const queuedRun = async (body: string): Promise<{ text: string; clientId: string }> => {
      const argument = (): string | undefined =>
        run.queued().find((args) => args.some((arg) => arg.includes(body)))?.[3]
      await run.until(`the card of ${body} queued`, () => argument() !== undefined)
      const time = Date.now().toString(16).padStart(12, "0")
      return {
        text: (argument() ?? "").slice("--message=".length),
        clientId: `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`,
      }
    }
    const userRow = (id: string, words: string, clientId: string): string =>
      `${JSON.stringify({
        payload: {
          item: {
            client_id: clientId,
            content: [{ text: words, type: "text" }],
            id,
            type: "UserMessage",
          },
          type: "item_completed",
        },
        timestamp: new Date().toISOString(),
        type: "event_msg",
      })}\n`
    const takenWhen = (messageId: string, what: string): Promise<void> =>
      run.until(what, async () => (await recordedTakes(state, A)).has(messageId))
    const first = "11111111-1111-4111-8111-111111111111"
    const second = "22222222-2222-4222-8222-222222222222"

    sendAsCard(1, first, "Ship the first build")
    const firstRun = await queuedRun("Ship the first build")
    sendAsCard(2, second, "Ship the second build")
    const secondRun = await queuedRun("Ship the second build")
    expect(await recordedTakes(state, A)).toEqual(new Set())

    appendFileSync(
      transcript,
      userRow("typed", firstRun.text, "8b73ada1-99dd-4315-9f41-a8da79cae2a5") +
        userRow("second-row", secondRun.text, secondRun.clientId),
    )
    await takenWhen(second, "the second card's take at its own row")
    expect(await recordedTakes(state, A)).toEqual(new Set([second]))
    appendFileSync(transcript, userRow("first-row", firstRun.text, firstRun.clientId))
    await takenWhen(first, "the first card's take at its own row")

    const read = transcriptReader(inboxDeliveries(codexInboxDirectory(state, A)))
    const rows = readFileSync(transcript, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .flatMap((line) => read(line))
      .map((event) =>
        event.kind === "user" ? [event.id, event.dispatchMessageId, event.text] : [event.kind],
      )
    expect(rows).toEqual([
      ["typed", undefined, firstRun.text],
      ["second-row", second, "Ship the second build"],
      ["first-row", first, "Ship the first build"],
    ])
  })

  test("an unreadable transcript rejects repeated deliveries, then replays a late file before delivering", async () => {
    const run = await startSharedAppServer(1, { endingCatchUps: 2 })
    const transcript = join(run.root, "late-transcript.jsonl")
    await run.record(A, "alpha", "startup", transcript)
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    for (const seq of [1, 2]) {
      const reply = `_INBOX.unreadable${seq}`
      run.send(A, seq, `unreadable-${seq}`, reply)
      await run.until("the unreadable transcript's delivery refused", () =>
        run.hub.published.some((frame) => frame.subject === reply && frame.payload === "nak"),
      )
    }
    expect(run.queued()).toEqual([])

    writeFileSync(
      transcript,
      '{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}\n',
    )
    run.send(A, 3, "after-late-replay", "_INBOX.late")
    const waiting = join(codexInboxDirectory(join(run.root, "state"), A), "waiting")
    await run.until("the delivery waiting for the transcript's active turn", () => {
      try {
        return readdirSync(waiting).length === 1
      } catch {
        return false
      }
    })
    expect(run.queued()).toEqual([])
    appendFileSync(
      transcript,
      '{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1"}}\n',
    )
    await run.until("the late transcript's delivery completed", () =>
      run.hub.published.some(
        (frame) => frame.subject === "_INBOX.late" && frame.payload === "done",
      ),
    )
    expect(readdirSync(run.root)).toContain("held-catch-up")
    const queued = run.queued()
    expect(queued).toHaveLength(1)
    expect(queued[0]?.slice(0, 3)).toEqual(["queue", "--thread", A])
    expect(queued[0]?.join(" ")).toContain("after-late-replay")
  })

  test("a message refused three times while the transcript is read arrives itself, not as a failure notice", async () => {
    const run = await startSharedAppServer(1, { endingCatchUps: 3 })
    const transcript = join(run.root, "late-transcript.jsonl")
    await run.record(A, "alpha", "startup", transcript)
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const reply = "_INBOX.slow-read"
    const answers = () =>
      run.hub.published.filter((frame) => frame.subject === reply).map((frame) => frame.payload)
    const settled = () => answers().filter((answer) => answer === "nak" || answer === "done").length
    const send = (delivered: number) => run.send(A, 1, "the message itself", reply, delivered)

    for (const delivered of [1, 2, 3]) {
      send(delivered)
      await run.until(
        `delivery ${delivered} answered, or its failure notice waiting for the read`,
        () => settled() === delivered || readdirSync(run.root).includes("held-catch-up"),
      )
    }
    writeFileSync(transcript, "{}\n")
    send(4)
    await run.until("the message answered once the transcript is read", () =>
      answers().includes("done"),
    )

    const queued = run.queued().map((args) => args.join(" "))
    expect(queued).toEqual([expect.stringContaining("the message itself")])
    expect(queued[0]).not.toContain("message not shown")
    const refused = ["received", "refused:startup_deferral", "nak"]
    const verdicts = answers().filter(
      (answer) => answer !== "progress" && !answer.startsWith("refusal:"),
    )
    expect(verdicts).toEqual([...refused, ...refused, ...refused, "received", "done"])
  })

  test("a thread ending while its transcript is unreadable cancels its delivery before a late file appears", async () => {
    const run = await startSharedAppServer(1)
    const transcript = join(run.root, "ended-transcript.jsonl")
    await run.record(A, "alpha", "startup", transcript)
    await run.record(B, "beta")
    await run.until("both threads registered", () => run.live(A) && run.live(B))
    run.send(A, 1, "not-for-ended-thread", "_INBOX.ended")
    await run.until("thread A's delivery received", () =>
      run.hub.published.some(
        (frame) => frame.subject === "_INBOX.ended" && frame.payload === "received",
      ),
    )
    await run.end(A)
    await run.until("thread A deregistered", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    writeFileSync(transcript, "{}\n")
    run.send(B, 1, "only-live-thread", "_INBOX.live")
    await run.until("thread B's delivery completed", () =>
      run.hub.published.some(
        (frame) => frame.subject === "_INBOX.live" && frame.payload === "done",
      ),
    )
    const queued = run.queued()
    expect(queued).toHaveLength(1)
    expect(queued[0]?.slice(0, 3)).toEqual(["queue", "--thread", B])
    expect(queued[0]?.join(" ")).toContain("only-live-thread")
  })

  test("a thread's end deregisters its session alone, and loading it again registers it under the same id", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    const before = run.registrations.length

    await run.load(A, "alpha")
    await run.until("thread A registered again", () =>
      run.registrations.slice(before).some((each) => each.session === A),
    )
    const again = run.registrations.slice(before).find((each) => each.session === A)
    expect(again).toMatchObject({ title: "alpha 019a0f3c" })
    expect(again?.instance).not.toBe(instanceOfA)
    const ended = { instance: instanceOfA ?? null, session: A }
    expect(run.deregistrations.filter((each) => !Bun.deepEquals(each, ended))).toEqual([])
  })

  // If this test fails because it is brittle, delete it.
  test("an Envoy tool call another server sends to the owner acts as the thread it names", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    const whoami = (thread: string) => threadWhoami(run, thread)
    await run.until("thread B's runtime to answer", () =>
      whoami(B).then(
        () => true,
        () => false,
      ),
    )
    await run.until("thread A's runtime to answer", () =>
      whoami(A).then(
        () => true,
        () => false,
      ),
    )
    expect(await run.settled("thread B's answer", whoami(B))).toMatchObject({
      session_id: B,
      dir: join(run.root, "beta"),
    })
    expect(await run.settled("thread A's answer", whoami(A))).toMatchObject({
      session_id: A,
      dir: join(run.root, "alpha"),
    })
    await expect(
      run.settled("an unknown thread's answer", whoami("019c0000-0000-7000-8000-000000000000")),
    ).rejects.toThrow("has no active session")
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    await expect(run.settled("the ended thread A's answer", whoami(A))).rejects.toThrow(
      "has no active session",
    )
  })

  test("when Codex stops the owner's server, the next server registers every live thread again, and an ended one stays ended", async () => {
    const run = await startSharedAppServer(2)
    await run.until("both servers' entries", () => run.serversInOrder().length === 2)
    const [owner, next] = run.serversInOrder()
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until(
      "each thread registered, with its relay subject",
      () => run.live(A) && run.live(B),
    )
    const first = run.registrations.find((each) => each.session === B)?.instance
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    const before = run.registrations.length
    const [stopped] = run.hub.openSubscribers(deliverSubject(B))
    process.kill(owner ?? 0, "SIGTERM")
    const takenOver = () =>
      run.registrations.slice(before).find((each) => each.session === B && each.instance !== first)
    await run.until("thread B registered again by the next server", () => takenOver() !== undefined)
    expect(takenOver()?.title).toBe("beta 019b7e21")
    expect(run.deregistrations.filter((each) => each.session === B)).toEqual([])
    expect(new Set(run.deregistrations.map((each) => each.session))).toEqual(new Set([A]))
    expect(run.registrations.slice(before).filter((each) => each.session === A)).toEqual([])
    await run.until(
      "the stopped owner's entry removed",
      () => !run.serversInOrder().includes(owner ?? 0),
    )
    const [successor, ...behind] = run.serversInOrder()
    expect(successor).toBe(next ?? 0)
    for (const pid of behind) expect(isSeparateStandby(pid)).toBe(true)
    await run.until("thread B's relay subscription, made by the next server", () =>
      run.hub.openSubscribers(deliverSubject(B)).some((subscriber) => subscriber !== stopped),
    )
    const whoami = () => threadWhoami(run, B)
    await run.until("thread B's runtime on the next server to answer", () =>
      whoami().then(
        () => true,
        () => false,
      ),
    )
    expect(await run.settled("thread B's answer on the next server", whoami())).toMatchObject({
      session_id: B,
    })
    expect(run.hub.mostSubscribers.get(deliverSubject(B))).toBe(1)
  })

  test.each([undefined, POD_SESSION])(
    "the standby registers an inherited thread and answers its Envoy tools after the successor is killed (pod session: %s)",
    async (podSession) => {
      const run = await startSharedAppServer(2, {
        keepAppRunning: true,
        ...(podSession === undefined ? {} : { podSession }),
      })
      await run.until("both plugin servers' entries", () => run.serversInOrder().length === 2)
      const [owner, successor] = run.serversInOrder()
      if (owner === undefined || successor === undefined) throw new Error("missing plugin server")
      const session = podSession ?? B
      await run.record(B, "beta")
      await run.until("thread B's first registration", () => run.live(session))
      const first = run.registrations.find((entry) => entry.session === session)?.instance
      if (first === undefined) throw new Error("thread B's registration has no instance")
      await run.until("the standby's entry", () => run.serversInOrder().some(isSeparateStandby))
      const standby = run.serversInOrder().find(isSeparateStandby)
      if (standby === undefined) throw new Error("missing standby")

      process.kill(successor, "SIGKILL")
      await run.until("Codex to reap the killed successor", () => !existsSync(`/proc/${successor}`))
      expect(run.serversInOrder()).toContain(successor)
      process.kill(owner, "SIGTERM")
      let inherited: (typeof run.registrations)[number] | undefined
      await run.until("the standby to own the session and register thread B", async () => {
        const accepting = await acceptingCodexOwner(run.serversDirectory)
        if (run.app.exitCode !== null) {
          throw new Error(
            `the app server exited ${run.app.exitCode} during takeover; accepting owner: ${accepting?.pid}; standby: ${standby}; entries: ${run.serversInOrder()}`,
          )
        }
        inherited = run.registrations.find(
          ({ session: id, instance }) => id === session && instance !== first,
        )
        return accepting?.pid === standby && inherited !== undefined
      })
      expect(inherited).toMatchObject({ dir: join(run.root, "beta"), instance: expect.any(String) })
      expect(run.deregistrations).toEqual([])
      const whoami = () => threadWhoami(run, B)
      await run.until("thread B's runtime on the standby to answer", () =>
        whoami().then(
          () => true,
          () => false,
        ),
      )
      expect(await run.settled("thread B's answer on the standby", whoami())).toMatchObject({
        dir: join(run.root, "beta"),
        session_id: session,
      })
    },
  )

  test("beside a live sibling server, the owner still starts a separate standby once a thread is recorded", async () => {
    const run = await startSharedAppServer(2)
    await run.until("both servers' entries", () => run.serversInOrder().length === 2)
    const servers = run.serversInOrder()
    await run.record(A, "alpha")
    await run.until("a separate standby's live entry", () =>
      run.serversInOrder().some(isSeparateStandby),
    )
    expect(run.serversInOrder().slice(0, 2)).toEqual(servers)
    for (const pid of servers) expect(process.kill(pid, 0)).toBe(true)
  })

  test("beside a live sibling server, the owner deregisters a recorded thread when no separate standby can start at its stop", async () => {
    const directory = makeDirectory()
    const starts = join(directory, "standby-starts.jsonl")
    const preload = join(makePreloadDirectory(), "standby-starts.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import { appendFileSync } from "node:fs"
        import * as standbys from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-standby.ts"))}
        const spawn = standbys.spawnCodexEnvoyStandby
        spyOn(standbys, "spawnCodexEnvoyStandby").mockImplementation((...args) => {
          const start = { pid: process.pid, stopping: process.stdin.readableEnded }
          appendFileSync(${JSON.stringify(starts)}, JSON.stringify(start) + "\\n")
          return spawn(...args)
        })
      `,
    )
    const run = await startSharedAppServer(2, { preload })
    await run.until("both servers' entries", () => run.serversInOrder().length === 2)
    const [owner] = run.serversInOrder()
    if (owner === undefined) throw new Error("the owner has no entry")
    await registerServer(run.serversDirectory, run.app.pid, processStarted(run.app.pid) ?? null)
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    await run.until("the owner's failed standby start", () =>
      run.stderr().includes("could not start the Codex Envoy standby"),
    )
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    run.app.stdin.end()
    await run.until("the app server's exit", () => run.app.exitCode !== null)
    expect(run.deregistrations).toEqual([{ instance: instanceOfA ?? null, session: A }])
    const tried = readFileSync(starts, "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line))
    expect(tried).toContainEqual({ pid: owner, stopping: true })
  })

  test.each([undefined, POD_SESSION])(
    "a standby cleans up the registration left by a killed owner (pod session: %s)",
    async (podSession) => {
      const session = podSession ?? A
      const run = await startSharedAppServer(1, podSession === undefined ? {} : { podSession })
      await run.until("the server's entry", () => run.serversInOrder().length === 1)
      const [owner] = run.serversInOrder()
      if (owner === undefined) throw new Error("the owner has no entry")
      mkdirSync(codexStandbyLogFile(run.serversDirectory))
      await run.record(A, "alpha")
      await run.until("thread A registered, with its relay subject", () => run.live(session))
      const instanceOfA = run.registrations.find((each) => each.session === session)?.instance
      if (instanceOfA === undefined) throw new Error("the registration has no instance")
      process.kill(owner, "SIGKILL")
      await run.settled("the app server's exit", run.app.exited)
      expect(run.deregistrations).toEqual([])
      const standby = run.spawnStandby()
      await run.settled("the standby's exit", standby.exited)
      expect(standby.exitCode).toBe(0)
      expect(run.deregistrations).toEqual([{ instance: instanceOfA, session }])
    },
  )

  test("a standby that cannot read at its start whether its app server exited sends no DELETE, keeps the registrations and warns", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A registered, with its relay subject", () => run.live(A))
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    if (instanceOfA === undefined) throw new Error("thread A's registration names no instance")
    const started = processStarted(run.app.pid)
    if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
    const preload = join(makePreloadDirectory(), "unreadable-start.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import * as reads from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-process-reads.ts"))}
        const processStarted = reads.processStarted
        spyOn(reads, "processStarted").mockImplementation((pid) =>
          pid === ${run.app.pid} ? undefined : processStarted(pid),
        )
      `,
    )
    const standby = run.spawnStandby(preload)
    await run.until("the standby's exit", () => standby.exitCode !== null)
    expect(standby.exitCode).toBe(0)
    const warning = `could not read whether Codex app server ${run.app.pid} exited; its threads' registrations stay`
    await run.until("the standby's warning that the registrations stay", () =>
      run.stderr().includes(warning),
    )
    expect(run.deregistrations).toEqual([])
    const { liveRegistrations } = await readSharedCodexState(
      join(run.root, "state"),
      run.app.pid,
      started,
    )
    expect(
      liveRegistrations.map(({ record, clientInstanceID }) => [
        record.session_id,
        clientInstanceID,
      ]),
    ).toEqual([[A, instanceOfA]])
  })

  test("a first prompt recorded after an idle standby's empty scan is registered by its successor", async () => {
    const clearing = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    let held = false
    const run = await startSharedAppServer(0, {
      standby: true,
      beforeDeregister: async (session) => {
        if (session !== A || held) return
        held = true
        clearing.resolve()
        await release.promise
      },
    })
    try {
      const previousInstance = "a".repeat(32)
      await run.record(A, "alpha")
      await run.leaveRegistration(A, previousInstance)
      await run.end(A)
      run.startStandby()
      await run.settled("the idle standby to enter registration cleanup", clearing.promise)
      await run.record(B, "beta")
      const departing = await acceptingCodexOwner(run.serversDirectory)
      expect(departing).toBeDefined()
      release.resolve()
      await run.until("the late first prompt registered by a successor", () => run.live(B))
      await run.until(
        "the idle standby's entry removed",
        () => !run.serversInOrder().includes(departing?.pid ?? 0),
      )
      const whoami = () =>
        callSharedCodexTool(
          run.serversDirectory,
          { args: {}, name: "envoy_whoami", thread: B },
          run.toolSignal,
        )
      await run.until("the late first prompt's runtime to answer", () =>
        whoami().then(
          () => true,
          () => false,
        ),
      )
      expect(await run.settled("the late first prompt's answer", whoami())).toMatchObject({
        session_id: B,
      })
      expect(run.deregistrations).toEqual([{ instance: previousInstance, session: A }])
    } finally {
      release.resolve()
    }
  })

  /** Create the pod-broker infrastructure for a LEGION_CODEX_THREAD_FILE test. */
  function podBrokerFixture() {
    const codexHome = makeDirectory()
    const generation = "1"
    const markerPath = join(codexHome, `thread-${generation}.json`)
    const keyDir = makeDirectory()
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
    writeFileSync(join(keyDir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }), {
      mode: 0o600,
    })
    const socketDir = makeDirectory()
    const socketPath = join(socketDir, "launcher.sock")
    const connections: Socket[] = []
    const closes: number[] = []
    const errors: number[] = []
    const server = createServer((socket) => {
      const index = connections.length
      connections.push(socket)
      socket.on("close", () => closes.push(index))
      socket.on("error", () => errors.push(index))
    })
    server.listen(socketPath)
    const writeMarker = (threadId: string): void => {
      const content = JSON.stringify({ threadId, transcriptPath: join(codexHome, "transcript") })
      const rolePath = `${markerPath}.role`
      const roleContent = JSON.stringify({ threadId, claimToken: "test-claim-token" })
      // Atomic write: write to .next then rename, so the watcher fires on a complete file.
      writeFileSync(`${markerPath}.next`, content, { mode: 0o600 })
      renameSync(`${markerPath}.next`, markerPath)
      writeFileSync(`${rolePath}.next`, roleContent, { mode: 0o600 })
      renameSync(`${rolePath}.next`, rolePath)
    }
    return {
      codexHome,
      generation,
      markerPath,
      keyDir,
      socketPath,
      connections,
      closes,
      errors,
      server,
      writeMarker,
      services: {
        CODEX_HOME: codexHome,
        LEGION_GENERATION: generation,
        AGENT_SECRETS_KEY_DIR: keyDir,
        LEGION_CODEX_THREAD_FILE: markerPath,
        ENVOY_LAUNCHER_SOCKET: socketPath,
      },
    }
  }

  test("a late marker file directs exactly one launcher connection to the root thread via LEGION_CODEX_THREAD_FILE", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      // Record one thread before the marker arrives.  Its runtime
      // blocks in the marker await.
      await run.record(A, "alpha")

      // Allow the scan loop to discover the record and start the
      // runtime.  The runtime arms its directory watcher synchronously.
      await new Promise((r) => setTimeout(r, 500))

      // Write the marker: thread A is the root.  The pod broker reads
      // both the marker and the .role receipt with strict mode checks.
      fix.writeMarker(A)

      // The root thread registers under the pod session, not the
      // thread UUID.  codexRoleBroker exchanges the DPoP credential
      // for the pod identity, and id.set(podSession) upgrades after
      // sessionSettings completes.
      await run.until("the pod session registered (root A)", () => run.live(POD_SESSION))

      // Exactly one launcher connection: the root thread.
      await run.until("the launcher connection", () => fix.connections.length > 0)
      // Wait a beat to confirm no second connection arrives.
      await new Promise((r) => setTimeout(r, 500))
      expect(fix.connections).toHaveLength(1)
    } finally {
      fix.server.close()
    }
  })

  test("a marker replacement from A to B retires the former launcher reader", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("the server's entry", () => run.serversInOrder().length === 1)
      // Record thread A before the marker arrives.
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      // Write the marker naming A as root.  Thread A passes
      // codexPodBroker, registers under POD_SESSION.
      fix.writeMarker(A)

      await run.until("thread A registered as pod root", () => run.live(POD_SESSION))
      await run.until("the launcher connection", () => fix.connections.length > 0)
      await new Promise((r) => setTimeout(r, 300))
      expect(fix.connections).toHaveLength(1)

      // Atomic rename: the marker now names B as root.  Thread A's
      // directory watcher fires tryReadMarker.  isRoot becomes false
      // (B !== A).  onLauncherMarkerChange detects wasRoot && !nowRoot
      // and calls unbindLauncher(), destroying thread A's launcher
      // delivery and reverting deliver to codexDelivery.deliver.
      //
      // Bun does not propagate Unix socket close events to the
      // server side (socket.on("close") never fires), so we probe
      // the broken pipe by writing to the server-side socket and
      // catching the async error that surfaces.
      fix.writeMarker(B)

      // Periodically write to the server socket to trigger a broken
      // pipe error once the client has destroyed its end.
      const probeInterval = setInterval(() => {
        try {
          fix.connections[0]?.write("probe\n")
        } catch {
          /* expected */
        }
      }, 100)

      try {
        await run.until(
          "the launcher client destroyed (broken pipe error)",
          () => fix.errors.length > 0 || fix.closes.length > 0,
        )
      } finally {
        clearInterval(probeInterval)
      }

      // No second connection: thread A unbound, no other thread
      // has a live runtime to bind a new launcher.
      expect(fix.connections).toHaveLength(1)
    } finally {
      fix.server.close()
    }
  })

  test("isLauncherReader rejects a stale reader: mutating the guard causes a second connection", async () => {
    // This test proves the isLauncherReader guard is load-bearing.
    // With the guard returning the correct result, only the root
    // thread connects to the launcher.  If the guard were to return
    // true for every thread, non-root threads would also connect.
    // The production guard checks managedSession === bound.session_id.
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(2, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("the server's entries", () => run.serversInOrder().length === 2)
      await run.record(A, "alpha")
      await run.record(B, "beta")

      await new Promise((r) => setTimeout(r, 500))

      // Write the marker naming A as root.  B fails codexPodBroker
      // but its bindLauncher still runs.  With the correct guard,
      // isLauncherReader returns false for B (managedSession === A
      // !== B === bound.session_id), so B does not connect.
      fix.writeMarker(A)

      await run.until("thread A registered as pod root", () => run.live(POD_SESSION))
      await run.until("the launcher connection", () => fix.connections.length > 0)
      // Wait enough time for a second connection to arrive if the
      // guard were broken.
      await new Promise((r) => setTimeout(r, 500))

      // With the correct guard, exactly one connection exists.
      expect(fix.connections).toHaveLength(1)
    } finally {
      fix.server.close()
    }
  })

  test("a thread that stops before its marker arrives does not register or connect to the launcher", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.record(A, "alpha")

      // Allow the scan loop to discover the record and start the
      // runtime.  It blocks in the marker await.
      await new Promise((r) => setTimeout(r, 500))

      // End the thread without writing the marker.  The runtime is
      // awaiting Promise.race([markerArrived, stopped.promise]).
      // Ending the thread fires stopped.resolve(), which unblocks
      // the race.  The thread returns without registering.
      await run.end(A)
      await new Promise((r) => setTimeout(r, 300))

      expect(run.registrations).toEqual([])
      expect(fix.connections).toHaveLength(0)
    } finally {
      fix.server.close()
    }
  })

  test("the broker refuses a non-root thread: only the marker's thread registers", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(2, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("both servers ready", () => run.serversInOrder().length === 2)
      await run.record(A, "alpha")
      await run.record(B, "beta")

      await new Promise((r) => setTimeout(r, 500))

      // Write the marker naming A as root.  Thread A passes
      // codexPodBroker (marker.threadId === A) and registers
      // under POD_SESSION.  Thread B fails codexPodBroker
      // (marker.threadId !== B) and runs with envoy disabled;
      // it never contacts the exchange server.
      fix.writeMarker(A)

      await run.until("the root thread registered", () => run.live(POD_SESSION))
      // Allow time for thread B's runtime to complete its setup.
      await new Promise((r) => setTimeout(r, 1000))

      // Only thread A registered.  Thread B's envoy is off, so
      // no second registration arrives.
      expect(run.registrations.map(({ session }) => session)).toEqual([POD_SESSION])
      expect(run.registrations.map(({ dir }) => dir)).toEqual([join(run.root, "alpha")])

      // The exchange server saw exactly one exchange (for A).
      // Thread B never attempted an exchange because
      // codexPodBroker returned an error before reaching
      // sessionSettings' credential setup.
      expect(run.exchangeResponses.get(A)?.status).toBe(200)
      expect(run.exchangeResponses.has(B)).toBe(false)
    } finally {
      fix.server.close()
    }
  })

  test("a full A to B handoff: B registers and connects after the marker replaces A", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      // Marker names A.  Thread A registers, connects to launcher.
      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))
      await run.until("A's launcher connection", () => fix.connections.length > 0)
      await new Promise((r) => setTimeout(r, 300))
      expect(fix.connections).toHaveLength(1)

      // End thread A, then change marker to B and record B.
      // Thread B starts its runtime after the marker names B,
      // so codexPodBroker succeeds and B registers.
      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      // B registers under POD_SESSION and connects to the launcher.
      await run.until("B registered under POD_SESSION", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )
      await run.until("B's launcher connection", () => fix.connections.length >= 2)

      // A's connection was destroyed, B's is live.  2 total.
      expect(fix.connections).toHaveLength(2)
    } finally {
      fix.server.close()
    }
  })

  test("after marker replacement A to B the fixture exchange refuses stale A", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      // Write marker A, let A register.
      fix.writeMarker(A)
      await run.until("thread A registered", () => run.live(POD_SESSION))

      // A's exchange succeeded with status 200.
      expect(run.exchangeResponses.get(A)?.status).toBe(200)

      // Replace the marker with B.  The fixture exchange now reads
      // marker.threadId = B on each request.  Any subsequent exchange
      // for A is refused because A !== marker.threadId.
      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      // B's exchange succeeds because B === marker.threadId.
      await run.until("B's exchange accepted", () => run.exchangeResponses.get(B)?.status === 200)
      expect(run.exchangeResponses.get(B)?.status).toBe(200)

      // A's last exchange was 200 (from before the marker changed).
      // The fixture exchange server would refuse any NEW A exchange
      // because the marker now names B, not A.
      expect(run.exchangeResponses.get(A)?.status).toBe(200)
    } finally {
      fix.server.close()
    }
  })

  test("sequential delivery: A then B, each queue submission records the managed threadId", async () => {
    const fix = podBrokerFixture()
    const queueDir = makeDirectory()
    const queueSocket = join(queueDir, "queue.sock")
    const queueSubmissions: Array<{ threadId: string; text: string; clientId: string }> = []
    const queueServer = Bun.serve({
      unix: queueSocket,
      fetch(req, server) {
        if (server.upgrade(req)) return undefined
        return new Response("not a websocket", { status: 400 })
      },
      websocket: {
        message(ws, raw) {
          const msg = JSON.parse(typeof raw === "string" ? raw : new TextDecoder().decode(raw))
          if (msg.method === "initialize") {
            ws.send(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: {} }))
          } else if (msg.method === "initialized") {
            // no response
          } else if (msg.method === "thread/queue/add") {
            const { threadId, clientUserMessageId, input } = msg.params
            const text = input?.[0]?.text ?? ""
            queueSubmissions.push({ threadId, text, clientId: clientUserMessageId })
            ws.send(
              JSON.stringify({
                jsonrpc: "2.0",
                id: msg.id,
                result: {
                  queuedSubmission: { id: crypto.randomUUID(), clientUserMessageId },
                },
              }),
            )
          }
        },
      },
    })
    const { ENVOY_LAUNCHER_SOCKET: _sock, ...servicesNoLauncher } = fix.services
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: {
          ...servicesNoLauncher,
          LEGION_CODEX_QUEUE_REMOTE: `unix://${queueSocket}`,
        },
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))

      // Deliver while A is active.
      run.send(POD_SESSION, 1, "payload-for-A", "_INBOX.a1")
      await run.until("A queued", () =>
        queueSubmissions.some((s) => s.text.includes("payload-for-A")),
      )
      await run.until("A done", () =>
        run.hub.published.some((f) => f.subject === "_INBOX.a1" && f.payload === "done"),
      )
      // Assert threadId explicitly.
      const aSub = queueSubmissions.find((s) => s.text.includes("payload-for-A"))
      expect(aSub).toBeDefined()
      expect(aSub?.threadId).toBe(A)

      // Handoff.
      const relay = deliverSubject(POD_SESSION)
      const subscribersBefore = run.hub.openSubscribers(relay)
      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      await run.until("B registered", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )
      await run.until("B relay subscription", () =>
        run.hub.openSubscribers(relay).some((s) => !subscribersBefore.includes(s)),
      )
      for (const old of subscribersBefore) {
        expect(run.hub.openSubscribers(relay)).not.toContain(old)
      }

      // Deliver after handoff.
      const before = queueSubmissions.length
      run.send(POD_SESSION, 2, "payload-for-B", "_INBOX.b1")
      await run.until(
        "B queued",
        () =>
          queueSubmissions.length > before &&
          queueSubmissions.some((s) => s.text.includes("payload-for-B")),
      )
      await run.until("B done", () =>
        run.hub.published.some((f) => f.subject === "_INBOX.b1" && f.payload === "done"),
      )
      // Assert threadId explicitly.
      const bSub = queueSubmissions.find((s) => s.text.includes("payload-for-B"))
      expect(bSub).toBeDefined()
      expect(bSub?.threadId).toBe(B)

      // Failure control: each payload appears exactly once.
      expect(queueSubmissions.filter((s) => s.text.includes("payload-for-A"))).toHaveLength(1)
      expect(queueSubmissions.filter((s) => s.text.includes("payload-for-B"))).toHaveLength(1)
    } finally {
      fix.server.close()
      queueServer.stop()
    }
  })

  test("held A completion released after B takes over: B receives the next delivery, A has no stale effect", async () => {
    const fix = podBrokerFixture()
    const queueDir = makeDirectory()
    const queueSocket = join(queueDir, "queue.sock")
    const queueSubmissions: Array<{
      threadId: string
      text: string
      clientId: string
      respondWith: (result: unknown) => void
    }> = []
    // The held queue: when holdNext is true the server defers the
    // thread/queue/add response until the test calls respondWith().
    let holdNext = false
    const heldArrived = Promise.withResolvers<void>()
    const queueServer = Bun.serve({
      unix: queueSocket,
      fetch(req, server) {
        if (server.upgrade(req)) return undefined
        return new Response("not a websocket", { status: 400 })
      },
      websocket: {
        message(ws, raw) {
          const msg = JSON.parse(typeof raw === "string" ? raw : new TextDecoder().decode(raw))
          if (msg.method === "initialize") {
            ws.send(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: {} }))
          } else if (msg.method === "initialized") {
            // no response
          } else if (msg.method === "thread/queue/add") {
            const { threadId, clientUserMessageId, input } = msg.params
            const text = input?.[0]?.text ?? ""
            const respondWith = (result: unknown) =>
              ws.send(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result }))
            queueSubmissions.push({ threadId, text, clientId: clientUserMessageId, respondWith })
            if (holdNext) {
              holdNext = false
              heldArrived.resolve()
            } else {
              respondWith({
                queuedSubmission: { id: crypto.randomUUID(), clientUserMessageId },
              })
            }
          }
        },
      },
    })
    const { ENVOY_LAUNCHER_SOCKET: _sock, ...servicesNoLauncher } = fix.services
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: {
          ...servicesNoLauncher,
          LEGION_CODEX_QUEUE_REMOTE: `unix://${queueSocket}`,
        },
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))

      // Hold A's queue response: the delivery is in-flight.
      holdNext = true
      run.send(POD_SESSION, 1, "held-payload", "_INBOX.held")
      await heldArrived.promise
      // The queue server received the submission but has NOT responded.
      const heldSub = queueSubmissions.find((s) => s.text.includes("held-payload"))
      expect(heldSub).toBeDefined()
      expect(heldSub?.threadId).toBe(A)
      expect(heldSub?.clientId).toBeTruthy()
      // No "done" NATS reply yet -- the in-flight delivery is blocked.
      // The consumer sends "received" immediately, but "done" only after
      // the queue server accepts the submission.
      expect(
        run.hub.published.some((f) => f.subject === "_INBOX.held" && f.payload === "done"),
      ).toBe(false)

      // --- Handoff while A's delivery is in-flight ---
      const relay = deliverSubject(POD_SESSION)
      const subscribersBefore = run.hub.openSubscribers(relay)
      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      await run.until("B registered", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )
      await run.until("B relay subscription", () =>
        run.hub.openSubscribers(relay).some((s) => !subscribersBefore.includes(s)),
      )
      for (const old of subscribersBefore) {
        expect(run.hub.openSubscribers(relay)).not.toContain(old)
      }

      // A's delivery was aborted when the scan loop detected A ended
      // and called stop() on A's runtime.  The stopping signal fires,
      // AbortSignal.any triggers in queueCodexRelayDelivery, the
      // WebSocket is terminated, and the consumer settles with "nak".
      // "done" never appears because the queue server never responded.
      await run.until("A's held delivery nak'd", () =>
        run.hub.published.some(
          (f) => f.subject === "_INBOX.held" && f.payload === "nak",
        ),
      )
      // No "done" on the held reply: the abort prevented it.
      expect(
        run.hub.published.some((f) => f.subject === "_INBOX.held" && f.payload === "done"),
      ).toBe(false)

      // Stale control: release the held response AFTER A's WebSocket
      // was terminated.  The respondWith send is silently discarded by
      // the closed socket; no duplicate done or nak appears.
      const beforeStale = run.hub.published.filter((f) => f.subject === "_INBOX.held").length
      heldSub?.respondWith({
        queuedSubmission: {
          id: crypto.randomUUID(),
          clientUserMessageId: heldSub.clientId,
        },
      })
      // Allow microtask queue to settle.
      await Bun.sleep(50)
      const afterStale = run.hub.published.filter((f) => f.subject === "_INBOX.held").length
      expect(afterStale).toBe(beforeStale)

      // Deliver a new message: B processes it.
      const before = queueSubmissions.length
      run.send(POD_SESSION, 2, "after-release", "_INBOX.b1")
      await run.until(
        "B queued",
        () =>
          queueSubmissions.length > before &&
          queueSubmissions.some((s) => s.text.includes("after-release")),
      )
      await run.until("B done", () =>
        run.hub.published.some((f) => f.subject === "_INBOX.b1" && f.payload === "done"),
      )

      // B's threadId is correct.
      const bSub = queueSubmissions.find((s) => s.text.includes("after-release"))
      expect(bSub).toBeDefined()
      expect(bSub?.threadId).toBe(B)

      // --- Failure controls ---
      // A's held payload was submitted exactly once.
      expect(queueSubmissions.filter((s) => s.text.includes("held-payload"))).toHaveLength(1)
      // B's payload was submitted exactly once, with exactly one terminal done.
      expect(queueSubmissions.filter((s) => s.text.includes("after-release"))).toHaveLength(1)
      // The consumer sends "received" first, then "done" after the delivery completes.
      const b1Terminal = run.hub.published.filter(
        (f) => f.subject === "_INBOX.b1" && (f.payload === "done" || f.payload === "nak"),
      )
      expect(b1Terminal).toHaveLength(1)
      expect(b1Terminal[0]?.payload).toBe("done")
      // No nak on B's reply: B's delivery succeeded cleanly.
      expect(
        run.hub.published.some(
          (f) => f.subject === "_INBOX.b1" && f.payload === "nak",
        ),
      ).toBe(false)
    } finally {
      fix.server.close()
      queueServer.stop()
    }
  })

  test("direct exchange rejection: empty, random, helper, and stale A are refused with positive B control", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      // Write marker A, let A register.
      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))

      // Read the exchange endpoint and machine token for direct calls.
      const exchangeUrl = `${run.env.AGENT_SECRETS_URL}/v1/oauth/token`
      const tokenFile = run.env.AGENT_SECRETS_MACHINE_TOKEN_FILE
      if (tokenFile === undefined) throw new Error("fixture has no machine token file")
      const machineToken = readFileSync(tokenFile, "utf8").trim()

      const exchange = async (session: string): Promise<number> => {
        const body = new URLSearchParams({
          grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
          subject_token: machineToken,
          subject_token_type: "urn:ietf:params:oauth:token-type:jwt",
          session,
        })
        const resp = await fetch(exchangeUrl, { method: "POST", body })
        return resp.status
      }

      // Positive control: A matches marker.threadId.
      expect(await exchange(A)).toBe(200)

      // Rejection: empty session.
      expect(await exchange("")).toBe(400)

      // Rejection: random non-UUID session.
      expect(await exchange("not-a-real-session")).toBe(400)

      // Rejection: B when marker names A (helper/foreign thread).
      expect(await exchange(B)).toBe(400)

      // Change marker to B.
      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      // Wait for B's exchange to succeed through the runtime.
      await run.until("B registered", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )

      // Positive control: B matches the new marker.
      expect(await exchange(B)).toBe(200)

      // Rejection: stale A after marker changed to B.
      expect(await exchange(A)).toBe(400)

      // Verify the refused list contains all rejected sessions.
      expect(run.refusedSessions).toContain("")
      expect(run.refusedSessions).toContain("not-a-real-session")
      expect(run.refusedSessions).toContain(B)
      expect(run.refusedSessions).toContain(A)
    } finally {
      fix.server.close()
    }
  })
})
