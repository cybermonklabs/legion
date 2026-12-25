import { describe, expect, test } from "bun:test"
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { codexInboxDirectory, inboxDeliveries } from "../src/codex/codex-inbox"
import { acceptingCodexOwner, registerServer } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import { dispatchCommandEnv, runDispatchCommand } from "../src/codex/codex-server"
import { readSharedCodexState } from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { callSharedCodexTool } from "../src/codex/codex-tool-link"
import { transcriptReader } from "../src/codex/codex-transcript"
import { waitFor } from "./channel-session-harness"
import { A, B, sharedCodexFixture, until } from "./codex-shared-fixture"
import { recordedTakes } from "./recorded-takes"
import { PROCESS_WAIT_MS } from "./reopen-server"

const { makeDirectory, startSharedAppServer } = sharedCodexFixture()
const POD_SESSION = "019c0000-1234-7000-8000-000000000001"

function observeTwoLoadedThreads() {
  const directory = makeDirectory()
  const scanned = join(directory, "scanned")
  mkdirSync(scanned)
  const preload = join(directory, "observe-scan.ts")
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

function threadWhoami(serversDirectory: string, thread: string) {
  return callSharedCodexTool(
    serversDirectory,
    { args: {}, name: "envoy_whoami", thread },
    AbortSignal.timeout(PROCESS_WAIT_MS),
  )
}

test("the plugin cannot register or subscribe under a pod session Cipher has not registered", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, requestedSession: A })
  await run.record(B, "beta")
  await until(
    run,
    () => run.stderr().includes("pod_session_not_registered") || run.registrations.length > 0,
    "the plugin to report the refused trade",
  )
  expect(run.stderr()).toContain("pod_session_not_registered")
  expect([...new Set(run.refusedSessions)]).toEqual([A])
  expect(run.registrations).toEqual([])
  expect(run.relaySubscribed(A)).toBe(false)
  expect(run.relaySubscribed(POD_SESSION)).toBe(false)
})

test("a Pod's Cipher token admits its NATS connection and Envoy registration, and delivery uses the Codex thread", async () => {
  const { preload, scannedBy } = observeTwoLoadedThreads()
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, preload })

  await run.record(A, "alpha")
  await until(
    run,
    () => run.live(POD_SESSION) || run.refusedSessions.length > 0,
    "the pod's registration or a refused exchange",
  )
  expect(run.refusedSessions).toEqual([])
  expect([...new Set(run.registrations.map(({ session }) => session))]).toEqual([POD_SESSION])
  const signedIn = run.hub.connects.flatMap((frame, i) =>
    frame["auth_token"] === run.accessToken ? [run.hub.signatures[i]] : [],
  )
  expect(signedIn.length).toBeGreaterThan(0)
  // The hub checks each proof: signed by the key it carries, over the nonce the hub sent, and
  // bound to the token of the same CONNECT. A proof that signs none of those fails here.
  expect(await Promise.all(signedIn)).toEqual(signedIn.map(() => true))

  await run.record(B, "beta")
  await until(run, () => scannedBy().length > 0, "the owner to scan both loaded threads")
  await expect(threadWhoami(run.serversDirectory, B)).rejects.toThrow("has no active session")
  expect(new Set(run.registrations.map(({ dir }) => dir))).toEqual(
    new Set([join(run.root, "alpha")]),
  )
  const alpha = run.registrations[0]?.instance
  if (alpha === undefined) throw new Error("thread A's registration has no instance")
  run.send(POD_SESSION, 1, "for alpha", "_INBOX.pod_alpha")
  await until(
    run,
    () => run.queued().some((args) => args[2] === A),
    "the pod message queued to thread A",
  )
  expect(run.queued().map((args) => args[2])).toEqual([A])
  await run.end(A)
  await until(
    run,
    () => run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
    "thread B takes over the pod registration",
  )
  expect(run.deregistrations[0]).toEqual({ session: POD_SESSION, instance: alpha })
  run.send(POD_SESSION, 2, "for beta", "_INBOX.pod_beta")
  await until(
    run,
    () => run.queued().some((args) => args[2] === B),
    "the pod message queued to thread B",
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
  await until(
    run,
    () => run.serversInOrder().length === 2,
    "both plugin servers' entries, ahead of the standby a recorded thread starts",
  )
  const [, successor] = run.serversInOrder()
  await run.record(B, "beta")
  await until(run, () => run.live(POD_SESSION), "thread B to register first")
  const first = run.registrations[0]?.instance
  const owner = await acceptingCodexOwner(run.serversDirectory)
  if (first === undefined || owner === undefined || successor === undefined)
    throw new Error("no initial owner registration")
  await run.record(A, "alpha")
  await until(
    run,
    () => scannedBy().includes(owner.pid),
    "the original owner to scan both loaded threads",
  )
  process.kill(owner.pid, "SIGTERM")
  await until(
    run,
    () => run.registrations.some(({ instance }) => instance !== first),
    "the replacement owner to register",
  )
  expect({
    owner: (await acceptingCodexOwner(run.serversDirectory))?.pid,
    scannedAlphaFirst: scannedBy().includes(successor),
    directories: [...new Set(run.registrations.map(({ dir }) => dir))],
  }).toEqual({ owner: successor, scannedAlphaFirst: true, directories: [join(run.root, "beta")] })
  await expect(threadWhoami(run.serversDirectory, A)).rejects.toThrow("has no active session")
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
  await until(run, () => run.live(POD_SESSION), "the pod session to register")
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
  await until(run, () => existsSync(fork), "the child Codex to receive thread/fork")
  expect(JSON.parse(readFileSync(fork, "utf8"))).toMatchObject({ threadId: A })
})

test("the launched Codex can serve the pod through its embedded app server", async () => {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION, legacy: true })
  await run.record(A, "alpha")
  await until(run, () => run.live(POD_SESSION), "the main embedded app server to register")
  run.send(POD_SESSION, 1, "for the embedded app server", "_INBOX.embedded")
  await until(
    run,
    () => run.queued().some((args) => args[2] === A),
    "the embedded thread's message",
  )
})

test.each([true, false])(
  "a second Codex (own process: %s) cannot take, receive from, or delete the pod registration, and its Envoy tools say why",
  async (legacy) => {
    const main = await startSharedAppServer(1, { podSession: POD_SESSION })
    await main.record(A, "alpha")
    await until(main, () => main.live(POD_SESSION), "the main process registered")
    const second = await main.startSecondCodex({ legacy })
    await second.record(B, "beta")
    const registeredSecond = () =>
      main.registrations.some(({ dir }) => dir === join(second.root, "beta"))
    const refusal = await second.callTool("envoy_whoami", B)
    const named = (toolCallError(refusal).match(/\d+/g) ?? []).map(Number)
    // The registrant the marker names comes first, this Codex second, so a refusal that swaps them
    // and tells the reader the wrong process to look at fails here.
    expect(named).toEqual([main.app.pid, second.app.pid])
    main.send(POD_SESSION, 1, "for the main process", "_INBOX.main")
    await until(
      main,
      () => main.queued().some((args) => args[2] === A),
      "the main thread's message",
    )
    if (registeredSecond()) {
      await until(
        second,
        () => second.queued().some((args) => args[2] === B),
        "the duplicate delivery",
      )
    }
    second.app.stdin.end()
    await until(second, () => second.app.exitCode !== null, "the second process to exit")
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
    await until(main, () => main.queued().length === 2, "the main thread still receives messages")
  },
)

test("a standby for a second Codex registers nothing and deletes nothing", async () => {
  const main = await startSharedAppServer(1, { podSession: POD_SESSION })
  await main.record(A, "alpha")
  await until(main, () => main.live(POD_SESSION), "the main process registered")
  const second = await main.startSecondCodex()
  await second.record(B, "beta")
  const standby = second.spawnStandby()
  const registeredSecond = () =>
    main.registrations.some(({ dir }) => dir === join(second.root, "beta"))
  await until(
    second,
    () => standby.exitCode !== null || registeredSecond(),
    "the second process's standby to exit or register",
  )
  second.app.stdin.end()
  await until(
    second,
    () => second.app.exitCode !== null && standby.exitCode !== null,
    "the second process and its standby to exit",
  )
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
  const result = await runDispatchCommand(entry, ["api", "--path", "/api/v1/whoami"], "", {
    cwd: run.root,
    env,
  })
  expect(run.refusedSessions).toEqual([])
  expect(result.code).toBe(0)
  expect(JSON.parse(result.output)).toMatchObject({ session: POD_SESSION })
})

test("the Codex hooks read answers and authored asks as the recorded pod session", async () => {
  const run = await startSharedAppServer(0, { podSession: POD_SESSION })
  const input = JSON.stringify({ session_id: A, cwd: run.root, hook_event_name: "SessionStart" })
  const env = dispatchCommandEnv(run.env, { home: run.root, configFilePath: null, sessionId: A })
  const entry = resolve(import.meta.dir, "../hooks/session-hook.ts")
  for (const mode of ["answers", "stop-open-asks"]) {
    const result = await runDispatchCommand(entry, [mode, "--host", "codex"], input, {
      cwd: run.root,
      env,
    })
    expect(result.code).toBe(0)
  }
  expect(run.refusedSessions).toEqual([])
  expect(run.lookups).toEqual([`/api/v1/agents/${POD_SESSION}/answers`, "/api/v1/asks/open"])
})

function isSeparateStandby(pid: number): boolean {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").includes("--codex-standby")
  } catch {
    return false
  }
}

describe("under Codex's shared app server", () => {
  // If this test fails because it is brittle, delete it.
  test("the owner registers each recorded thread as its own session, titled by its directory and short id, before any tool call", async () => {
    const run = await startSharedAppServer(1)
    await until(run, () => run.serversInOrder().length === 1, "the server's entry")
    await run.record(A, "alpha")
    await run.record(B, "beta")
    const registered = (thread: string) => run.registrations.find((each) => each.session === thread)
    await until(
      run,
      () => registered(A) !== undefined && registered(B) !== undefined,
      "a registration of each thread",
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
    await until(
      run,
      () => run.live(A) && run.live(B),
      "each thread registered, with its relay subject",
    )
  })

  // If this test fails because it is brittle, delete it.
  test("a message to each thread goes into that thread alone, through codex queue for its id", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await until(
      run,
      () => run.live(A) && run.live(B),
      "each thread registered, with its relay subject",
    )
    run.send(A, 1, "nonce-for-alpha", "_INBOX.alpha")
    run.send(B, 1, "nonce-for-beta", "_INBOX.beta")
    const holding = (nonce: string): string[] =>
      run
        .queued()
        .filter((call) => call.some((arg) => arg.includes(nonce)))
        .map((call) => call[2] ?? "")
    await until(
      run,
      () => holding("nonce-for-alpha").length > 0 && holding("nonce-for-beta").length > 0,
      "each nonce queued",
    )
    expect(holding("nonce-for-alpha")).toEqual([A])
    expect(holding("nonce-for-beta")).toEqual([B])
    for (const call of run.queued()) expect(call.slice(0, 2)).toEqual(["queue", "--thread"])
    const answers = (reply: string): string[] =>
      run.hub.published.filter((frame) => frame.subject === reply).map((frame) => frame.payload)
    await until(
      run,
      () => answers("_INBOX.alpha").includes("done") && answers("_INBOX.beta").includes("done"),
      "both frames answered done",
    )
  })

  test("a card codex queue hands an idle thread is taken at its own row, tagged with its Send, and never at a typed row of the same words", async () => {
    const run = await startSharedAppServer(1)
    const state = join(run.root, "state")
    const transcript = join(run.root, "idle-transcript.jsonl")
    writeFileSync(transcript, "")
    await run.record(A, "alpha", "startup", transcript)
    await until(run, () => run.live(A), "thread A registered, with its relay subject")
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
      await until(run, () => argument() !== undefined, `the card of ${body} queued`)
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
      waitFor(async () => (await recordedTakes(state, A)).has(messageId), what, run.describeState)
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
    const run = await startSharedAppServer(1)
    const transcript = join(run.root, "late-transcript.jsonl")
    await run.record(A, "alpha", "startup", transcript)
    await until(run, () => run.live(A), "thread A registered, with its relay subject")
    for (const seq of [1, 2]) {
      const reply = `_INBOX.unreadable${seq}`
      run.send(A, seq, `unreadable-${seq}`, reply)
      await until(
        run,
        () => run.hub.published.some((frame) => frame.subject === reply && frame.payload === "nak"),
        "the unreadable transcript's delivery refused",
      )
    }
    expect(run.queued()).toEqual([])

    writeFileSync(
      transcript,
      '{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}\n',
    )
    run.send(A, 3, "after-late-replay", "_INBOX.late")
    const waiting = join(codexInboxDirectory(join(run.root, "state"), A), "waiting")
    await until(
      run,
      () => {
        try {
          return readdirSync(waiting).length === 1
        } catch {
          return false
        }
      },
      "the delivery waiting for the transcript's active turn",
    )
    expect(run.queued()).toEqual([])
    appendFileSync(
      transcript,
      '{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1"}}\n',
    )
    await until(
      run,
      () =>
        run.hub.published.some(
          (frame) => frame.subject === "_INBOX.late" && frame.payload === "done",
        ),
      "the late transcript's delivery completed",
    )
    const queued = run.queued()
    expect(queued).toHaveLength(1)
    expect(queued[0]?.slice(0, 3)).toEqual(["queue", "--thread", A])
    expect(queued[0]?.join(" ")).toContain("after-late-replay")
  })

  test("a thread ending while its transcript is unreadable cancels its delivery before a late file appears", async () => {
    const run = await startSharedAppServer(1)
    const transcript = join(run.root, "ended-transcript.jsonl")
    await run.record(A, "alpha", "startup", transcript)
    await run.record(B, "beta")
    await until(run, () => run.live(A) && run.live(B), "both threads registered")
    run.send(A, 1, "not-for-ended-thread", "_INBOX.ended")
    await until(
      run,
      () =>
        run.hub.published.some(
          (frame) => frame.subject === "_INBOX.ended" && frame.payload === "received",
        ),
      "thread A's delivery received",
    )
    await run.end(A)
    await until(
      run,
      () => run.deregistrations.some((each) => each.session === A),
      "thread A deregistered",
    )
    writeFileSync(transcript, "{}\n")
    run.send(B, 1, "only-live-thread", "_INBOX.live")
    await until(
      run,
      () =>
        run.hub.published.some(
          (frame) => frame.subject === "_INBOX.live" && frame.payload === "done",
        ),
      "thread B's delivery completed",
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
    await until(
      run,
      () => run.live(A) && run.live(B),
      "each thread registered, with its relay subject",
    )
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    await run.end(A)
    await until(
      run,
      () => run.deregistrations.some((each) => each.session === A),
      "thread A's deregistration",
    )
    expect(run.deregistrations).toEqual([{ instance: instanceOfA ?? null, session: A }])
    const before = run.registrations.length

    await run.load(A, "alpha")
    await until(
      run,
      () => run.registrations.slice(before).some((each) => each.session === A),
      "thread A registered again",
    )
    const again = run.registrations.slice(before).find((each) => each.session === A)
    expect(again).toMatchObject({ title: "alpha 019a0f3c" })
    expect(again?.instance).not.toBe(instanceOfA)
    expect(run.deregistrations.filter((each) => each.session === B)).toEqual([])
  })

  // If this test fails because it is brittle, delete it.
  test("an Envoy tool call another server sends to the owner acts as the thread it names", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await until(
      run,
      () => run.live(A) && run.live(B),
      "each thread registered, with its relay subject",
    )
    await waitFor(
      () =>
        threadWhoami(run.serversDirectory, B).then(
          () => true,
          () => false,
        ),
      "thread B's runtime to answer",
      run.describeState,
    )
    await waitFor(
      () =>
        threadWhoami(run.serversDirectory, A).then(
          () => true,
          () => false,
        ),
      "thread A's runtime to answer",
      run.describeState,
    )
    expect(await threadWhoami(run.serversDirectory, B)).toMatchObject({
      session_id: B,
      dir: join(run.root, "beta"),
    })
    expect(await threadWhoami(run.serversDirectory, A)).toMatchObject({
      session_id: A,
      dir: join(run.root, "alpha"),
    })
    await expect(
      threadWhoami(run.serversDirectory, "019c0000-0000-7000-8000-000000000000"),
    ).rejects.toThrow("has no active session")
    await run.end(A)
    await until(
      run,
      () => run.deregistrations.some((each) => each.session === A),
      "thread A's deregistration",
    )
    await expect(threadWhoami(run.serversDirectory, A)).rejects.toThrow("has no active session")
  })

  test("when Codex stops the owner's server, the next server registers every live thread again, and an ended one stays ended", async () => {
    const run = await startSharedAppServer(2)
    await until(run, () => run.serversInOrder().length === 2, "both servers' entries")
    const [owner, next] = run.serversInOrder()
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await until(
      run,
      () => run.live(A) && run.live(B),
      "each thread registered, with its relay subject",
    )
    const first = run.registrations.find((each) => each.session === B)?.instance
    await run.end(A)
    await until(
      run,
      () => run.deregistrations.some((each) => each.session === A),
      "thread A's deregistration",
    )
    const before = run.registrations.length
    process.kill(owner ?? 0, "SIGTERM")
    const takenOver = () =>
      run.registrations.slice(before).find((each) => each.session === B && each.instance !== first)
    await until(
      run,
      () => takenOver() !== undefined,
      "thread B registered again by the next server",
    )
    expect(takenOver()?.title).toBe("beta 019b7e21")
    expect(run.deregistrations.filter((each) => each.session === B)).toEqual([])
    expect(new Set(run.deregistrations.map((each) => each.session))).toEqual(new Set([A]))
    expect(run.registrations.slice(before).filter((each) => each.session === A)).toEqual([])
    await until(
      run,
      () => !run.serversInOrder().includes(owner ?? 0),
      "the stopped owner's entry removed",
    )
    const [successor, ...behind] = run.serversInOrder()
    expect(successor).toBe(next ?? 0)
    for (const pid of behind) expect(isSeparateStandby(pid)).toBe(true)
    await until(
      run,
      () =>
        run.relaySubscribed(B) &&
        run.hub.subscribed.filter((each) => each === deliverSubject(B)).length === 2,
      "thread B's relay subject on the next server",
    )
    await waitFor(
      () =>
        threadWhoami(run.serversDirectory, B).then(
          () => true,
          () => false,
        ),
      "thread B's runtime on the next server to answer",
      run.describeState,
    )
    expect(await threadWhoami(run.serversDirectory, B)).toMatchObject({ session_id: B })
  })

  test.each([undefined, POD_SESSION])(
    "the standby registers an inherited thread and answers its Envoy tools after the successor is killed (pod session: %s)",
    async (podSession) => {
      const run = await startSharedAppServer(2, {
        keepAppRunning: true,
        ...(podSession === undefined ? {} : { podSession }),
      })
      await until(run, () => run.serversInOrder().length === 2, "both plugin servers' entries")
      const [owner, successor] = run.serversInOrder()
      if (owner === undefined || successor === undefined) throw new Error("missing plugin server")
      const session = podSession ?? B
      await run.record(B, "beta")
      await until(run, () => run.live(session), "thread B's first registration")
      const first = run.registrations.find((entry) => entry.session === session)?.instance
      if (first === undefined) throw new Error("thread B's registration has no instance")
      await until(run, () => run.serversInOrder().some(isSeparateStandby), "the standby's entry")
      const standby = run.serversInOrder().find(isSeparateStandby)
      if (standby === undefined) throw new Error("missing standby")

      process.kill(successor, "SIGKILL")
      await until(
        run,
        () => !existsSync(`/proc/${successor}`),
        "Codex to reap the killed successor",
      )
      expect(run.serversInOrder()).toContain(successor)
      process.kill(owner, "SIGTERM")
      let inherited: (typeof run.registrations)[number] | undefined
      await waitFor(
        async () => {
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
        },
        "the standby to own the session and register thread B",
        run.describeState,
      )
      expect(inherited).toMatchObject({ dir: join(run.root, "beta"), instance: expect.any(String) })
      expect(run.deregistrations).toEqual([])
      await waitFor(
        () =>
          threadWhoami(run.serversDirectory, B).then(
            () => true,
            () => false,
          ),
        "thread B's runtime on the standby to answer",
        run.describeState,
      )
      expect(await threadWhoami(run.serversDirectory, B)).toMatchObject({
        dir: join(run.root, "beta"),
        session_id: session,
      })
    },
  )

  test("beside a live sibling server, the owner still starts a separate standby once a thread is recorded", async () => {
    const run = await startSharedAppServer(2)
    await until(run, () => run.serversInOrder().length === 2, "both servers' entries")
    const servers = run.serversInOrder()
    await run.record(A, "alpha")
    await until(
      run,
      () => run.serversInOrder().some(isSeparateStandby),
      "a separate standby's live entry",
    )
    expect(run.serversInOrder().slice(0, 2)).toEqual(servers)
    for (const pid of servers) expect(process.kill(pid, 0)).toBe(true)
  })

  test("beside a live sibling server, the owner deregisters a recorded thread when no separate standby can start at its stop", async () => {
    const directory = makeDirectory()
    const starts = join(directory, "standby-starts.jsonl")
    const preload = join(directory, "standby-starts.ts")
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
    await until(run, () => run.serversInOrder().length === 2, "both servers' entries")
    const [owner] = run.serversInOrder()
    if (owner === undefined) throw new Error("the owner has no entry")
    await registerServer(run.serversDirectory, run.app.pid, processStarted(run.app.pid) ?? null)
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await until(run, () => run.live(A), "thread A registered, with its relay subject")
    await until(
      run,
      () => run.stderr().includes("could not start the Codex Envoy standby"),
      "the owner's failed standby start",
    )
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    run.app.stdin.end()
    await until(run, () => run.app.exitCode !== null, "the app server's exit")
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
      await until(run, () => run.serversInOrder().length === 1, "the server's entry")
      const [owner] = run.serversInOrder()
      if (owner === undefined) throw new Error("the owner has no entry")
      mkdirSync(codexStandbyLogFile(run.serversDirectory))
      await run.record(A, "alpha")
      await until(run, () => run.live(session), "thread A registered, with its relay subject")
      const instanceOfA = run.registrations.find((each) => each.session === session)?.instance
      if (instanceOfA === undefined) throw new Error("the registration has no instance")
      process.kill(owner, "SIGKILL")
      await until(run, () => run.app.exitCode !== null, "the app server's exit")
      expect(run.deregistrations).toEqual([])
      const standby = run.spawnStandby()
      await until(run, () => standby.exitCode !== null, "the standby's exit")
      expect(standby.exitCode).toBe(0)
      expect(run.deregistrations).toEqual([{ instance: instanceOfA, session }])
    },
  )

  test("a standby that cannot read at its start whether its app server exited sends no DELETE, keeps the registrations and warns", async () => {
    const run = await startSharedAppServer(1)
    await until(run, () => run.serversInOrder().length === 1, "the server's entry")
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await until(run, () => run.live(A), "thread A registered, with its relay subject")
    const instanceOfA = run.registrations.find((each) => each.session === A)?.instance
    if (instanceOfA === undefined) throw new Error("thread A's registration names no instance")
    const started = processStarted(run.app.pid)
    if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
    const preload = join(run.root, "unreadable-start.ts")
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
    await until(run, () => standby.exitCode !== null, "the standby's exit")
    expect(standby.exitCode).toBe(0)
    const warning = `could not read whether Codex app server ${run.app.pid} exited; its threads' registrations stay`
    await until(
      run,
      () => run.stderr().includes(warning),
      "the standby's warning that the registrations stay",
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
      await clearing.promise
      await run.record(B, "beta")
      const departing = await acceptingCodexOwner(run.serversDirectory)
      expect(departing).toBeDefined()
      release.resolve()
      await waitFor(
        async () => run.live(B),
        "the late first prompt registered by a successor",
        run.describeState,
      )
      await until(
        run,
        () => !run.serversInOrder().includes(departing?.pid ?? 0),
        "the idle standby's entry removed",
      )
      const whoami = () =>
        callSharedCodexTool(
          run.serversDirectory,
          { args: {}, name: "envoy_whoami", thread: B },
          AbortSignal.timeout(10_000),
        )
      await waitFor(
        () =>
          whoami().then(
            () => true,
            () => false,
          ),
        "the late first prompt's runtime to answer",
        run.describeState,
      )
      expect(await whoami()).toMatchObject({ session_id: B })
      expect(run.deregistrations).toEqual([{ instance: previousInstance, session: A }])
    } finally {
      release.resolve()
    }
  })
})
