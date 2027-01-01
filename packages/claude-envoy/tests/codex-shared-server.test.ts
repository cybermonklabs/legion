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
import { commandLine } from "@legion/test-fixtures/process-end"
import { span } from "@legion/test-fixtures/wait"
import { codexHostRecordsFile } from "../src/codex/codex-host-records"
import { codexInboxDirectory, inboxDeliveries } from "../src/codex/codex-inbox"
import { acceptingCodexOwner, registerServer } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import { readSharedCodexState } from "../src/codex/codex-session-record"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
import { callSharedCodexTool } from "../src/codex/codex-tool-link"
import { transcriptReader } from "../src/codex/codex-transcript"
import { codexWrites, inputRows } from "./codex-record-fixture"
import { recordedTakes } from "./codex-recorded-takes"
import {
  A,
  B,
  POD_SESSION,
  sharedCodexFixture,
  sideCodex,
  threadWhoami,
} from "./codex-shared-fixture"
import { personSendFrame } from "./dispatch-frames"

const { makeDirectory, makePreloadDirectory, startSharedAppServer } = sharedCodexFixture()

function isSeparateStandby(pid: number): boolean {
  return commandLine(pid).includes("--codex-standby")
}

function writeInput(transcript: string, queued: readonly string[] | undefined): void {
  codexWrites(transcript, ...inputRows((queued?.[3] ?? "").slice("--message=".length)))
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
    for (const call of run.queued()) {
      expect(call.slice(0, 2)).toEqual(["queue", "--thread"])
      writeInput(join(run.root, `${call[2]}.jsonl`), call)
    }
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
    await run.until("the late transcript's delivery queued", () => run.queued().length > 0)
    writeInput(transcript, run.queued()[0])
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
    await run.until("the message queued once the transcript is read", () => run.queued().length > 0)
    writeInput(transcript, run.queued()[0])
    await run.until("the message answered once the transcript has its row", () =>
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
    await run.until("thread B's message queued", () => run.queued().length > 0)
    writeInput(join(run.root, `${B}.jsonl`), run.queued()[0])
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

  test("a side question that is answered after its thread ended is posted and recorded while the server serves another thread", async () => {
    const messageId = "e5b5dd2b-14e5-4410-a477-0c3a133a211d"
    const replies: unknown[] = []
    const run = await startSharedAppServer(1, {
      dispatch: async (request) => {
        const { pathname } = new URL(request.url)
        if (pathname !== `/api/v1/messages/${messageId}/reply`) {
          return Response.json({ code: "NOT_FOUND", error: pathname }, { status: 404 })
        }
        replies.push(await request.json())
        const key = request.headers.get("Idempotency-Key") ?? ""
        return Response.json({}, { status: 201, headers: { "Idempotency-Key": key } })
      },
    })
    const mayAnswer = join(run.root, "may-answer")
    const { codex, fork } = sideCodex(run.root, mayAnswer)
    await run.record(A, "alpha", "startup", undefined, codex)
    await run.record(B, "beta")
    await run.until("each thread registered", () => run.live(A) && run.live(B))
    run.hub.deliverRelay(A, {
      subject: legacyAgentSubject(A),
      seq: 1,
      reply: "_INBOX.late_answer",
      payload: personSendFrame({
        session: A,
        eventId: "evt-late-answer",
        messageId,
        body: "what changed?",
        mode: "btw",
      }),
    })
    await run.until("the side question to run", () => existsSync(fork))
    await run.end(A)
    await run.until("thread A's deregistration", () =>
      run.deregistrations.some((each) => each.session === A),
    )
    await span(1_000, "the end of a thread's stop leaves nothing to wait for")

    writeFileSync(mayAnswer, "")
    await run.until("the late answer", () => replies.length > 0)
    const records = codexHostRecordsFile(join(run.root, "state"), A)
    await run.until("its record", () =>
      readFileSync(records, "utf8").includes('"kind":"completion"'),
    )
    expect(replies).toEqual([
      expect.objectContaining({ error: expect.stringContaining("probe stops at fork") }),
    ])
    expect(run.live(B)).toBe(true)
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

  // If this test fails because it is brittle, delete it.
  test("a dispatch turn's shell command runs through the production scope and stops on thread end", async () => {
    const markers = join(makeDirectory(), "shell-markers")
    mkdirSync(markers)
    const run = await startSharedAppServer(1, { dispatchTurns: true })
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until("SHELL_STAGE subscribe_both", () => run.live(A) && run.live(B))
    expect(run.hub.subscribed).toContain(`notifications.envoy.deliver.${A}`)
    expect(run.hub.subscribed).toContain(`notifications.envoy.deliver.${B}`)

    const repliesOf = (reply: string): string[] =>
      run.hub.published.filter((f) => f.subject === reply).map((f) => f.payload)
    const terminalReply = (reply: string): string | undefined =>
      repliesOf(reply).find((p) => p === "done" || p === "nak")
    const acceptanceOf = (id: string): { attempt: number; hasBody: boolean } | undefined =>
      run.acceptances.find((a) => a.messageId === id)

    const msgA = crypto.randomUUID()
    const counterA = join(markers, "a-counter")
    const cmdA = `!printf x >> ${counterA} && sleep 999`
    run.sendDispatchTurn(A, 1, msgA, cmdA, "_INBOX.shell_a")

    await run.until("SHELL_STAGE A_accepted", () => acceptanceOf(msgA) !== undefined)
    expect(acceptanceOf(msgA)?.attempt).toBe(1)
    expect(acceptanceOf(msgA)?.hasBody).toBe(true)
    await run.until("SHELL_STAGE A_marker_written", () => existsSync(counterA))
    expect(readFileSync(counterA, "utf8")).toBe("x")

    expect(terminalReply("_INBOX.shell_a")).toBeUndefined()
    expect(run.dispatchReplies.filter((r) => r.messageId === msgA)).toEqual([])

    const msgB = crypto.randomUUID()
    const counterB = join(markers, "b-counter")
    const cmdB = `!printf '%s' confirmed- && printf '%s\\n' b-thread && printf x >> ${counterB}`
    run.sendDispatchTurn(B, 1, msgB, cmdB, "_INBOX.shell_b")

    await run.until(
      "SHELL_STAGE B_relay_settled",
      () => terminalReply("_INBOX.shell_b") !== undefined,
    )
    expect(terminalReply("_INBOX.shell_b")).toBe("done")
    await run.until("SHELL_STAGE B_accepted", () => acceptanceOf(msgB) !== undefined)
    expect(acceptanceOf(msgB)?.attempt).toBe(1)
    expect(acceptanceOf(msgB)?.hasBody).toBe(true)
    await run.until("SHELL_STAGE B_reply_recorded", () =>
      run.dispatchReplies.some((r) => r.messageId === msgB),
    )
    const replyB = run.dispatchReplies.find((r) => r.messageId === msgB)
    expect(replyB?.body).toMatchObject({ command_outcome: "ran" })
    expect(typeof replyB?.body["body"]).toBe("string")
    expect(String(replyB?.body["body"])).toContain("confirmed-b-thread")
    expect(readFileSync(counterB, "utf8")).toBe("x")
    expect(readFileSync(counterA, "utf8")).toBe("x")
    expect(run.dispatchReplies.filter((r) => r.messageId === msgB).length).toBe(1)

    await run.end(A)
    await run.until("SHELL_STAGE A_reply_after_end", () =>
      run.dispatchReplies.some((r) => r.messageId === msgA),
    )
    await run.until(
      "thread A returns the interrupted delivery",
      () => terminalReply("_INBOX.shell_a") !== undefined,
    )
    expect(terminalReply("_INBOX.shell_a")).toBe("nak")
    const replyA = run.dispatchReplies.find((r) => r.messageId === msgA)
    expect(replyA?.body).toMatchObject({ command_outcome: "ran" })
    expect(String(replyA?.body["body"] ?? "")).not.toContain("confirmed-b-thread")
    expect(run.deregistrations.some(({ session }) => session === A)).toBe(true)
    expect(run.dispatchReplies.filter((r) => r.messageId === msgA).length).toBe(1)

    const before = run.registrations.length
    await run.load(A, "alpha")
    await run.until("thread A registers after reopening", () =>
      run.registrations.slice(before).some((each) => each.session === A),
    )
    run.sendDispatchTurn(A, 1, msgA, cmdA, "_INBOX.again_a", 2)
    await run.until(
      "the interrupted delivery settles",
      () => terminalReply("_INBOX.again_a") !== undefined,
    )
    expect(terminalReply("_INBOX.again_a")).toBe("done")
    expect(readFileSync(counterA, "utf8")).toBe("x")
    expect(run.dispatchReplies.filter((r) => r.messageId === msgA)).toHaveLength(1)

    run.sendDispatchTurn(B, 3, msgB, cmdB, "_INBOX.replay")
    await run.until(
      "SHELL_STAGE replay_settled",
      () => terminalReply("_INBOX.replay") !== undefined,
    )
    expect(terminalReply("_INBOX.replay")).toBe("done")
    expect(readFileSync(counterB, "utf8")).toBe("x")
    expect(run.dispatchReplies.filter((r) => r.messageId === msgB).length).toBe(1)
  })

  // If this test fails because it is brittle, delete it.
  test("under a pod, each thread's shell adapter uses its own session_id, not the pod session", async () => {
    const markers = join(makeDirectory(), "pod-shell-keys")
    mkdirSync(markers)
    const preload = join(makePreloadDirectory(), "pod-shell-key.ts")
    const adapterPath = resolve(import.meta.dir, "../src/codex/codex-shell-adapter.ts")
    const shellHostPath = resolve(import.meta.dir, "../../envoy-client/src/shell-host.ts")
    writeFileSync(
      preload,
      `
      import { spyOn } from "bun:test"
      import { writeFileSync } from "node:fs"
      import { join } from "node:path"
      import * as adapterModule from ${JSON.stringify(adapterPath)}
      import type { ShellHostAdapter } from ${JSON.stringify(shellHostPath)}
      import * as shellHost from ${JSON.stringify(shellHostPath)}

      const markers = ${JSON.stringify(markers)}
      const originalCreate = adapterModule.createCodexShellAdapter
      let adapterCount = 0

      spyOn(adapterModule, "createCodexShellAdapter").mockImplementation((...args: Parameters<typeof originalCreate>) => {
        const adapter = originalCreate(...args)
        const sessionId = adapter.session.sessionId
        adapterCount += 1
        writeFileSync(join(markers, "adapter-" + adapterCount), sessionId)

        const startedFile = join(markers, sessionId + "-shell-started")
        const releaseFile = join(markers, sessionId + "-release")
        const command = "printf started > " + startedFile + " && while [ ! -f " + releaseFile + " ]; do sleep 0.05; done && printf pod-output-" + sessionId

        const tryStart = (): void => {
          if (adapter.session.isSessionOpen(sessionId)) {
            shellHost.executeShellCommand(
              adapter, sessionId,
              command,
              "!" + command,
              { limitMs: 300_000 },
            ).then(
              (outcome) => {
                const output = outcome.result?.output ?? ""
                const status = outcome.result?.status ?? "ok"
                writeFileSync(join(markers, sessionId + "-outcome"), JSON.stringify({ output, status }))
              },
              (err: unknown) => writeFileSync(join(markers, sessionId + "-outcome"), JSON.stringify({ error: String(err) })),
            )
          } else {
            setTimeout(tryStart, 25)
          }
        }
        setTimeout(tryStart, 25)
        return adapter
      })
      `,
    )
    const run = await startSharedAppServer(1, { podSession: POD_SESSION, preload })
    await run.record(A, "alpha")
    await run.until("the pod registered for thread A", () => run.live(POD_SESSION))

    await run.until("the first adapter recorded", () => existsSync(join(markers, "adapter-1")))
    expect(readFileSync(join(markers, "adapter-1"), "utf8")).toBe(A)

    await run.until("thread A's shell child started", () =>
      existsSync(join(markers, `${A}-shell-started`)),
    )
    writeFileSync(join(markers, `${A}-release`), "")
    await run.until("thread A's command outcome", () => existsSync(join(markers, `${A}-outcome`)))
    const outcomeA = JSON.parse(readFileSync(join(markers, `${A}-outcome`), "utf8"))
    expect(outcomeA.output).toContain(`pod-output-${A}`)
    expect(outcomeA.status).toBe("ok")

    await run.end(A)
    await run.until("thread A deregistered", () => run.deregistrations.length > 0)

    await run.record(B, "beta")
    await run.until("the second adapter recorded", () => existsSync(join(markers, "adapter-2")))
    expect(readFileSync(join(markers, "adapter-2"), "utf8")).toBe(B)

    await run.until("thread B's shell child started", () =>
      existsSync(join(markers, `${B}-shell-started`)),
    )
    writeFileSync(join(markers, `${B}-release`), "")
    await run.until("thread B's command outcome", () => existsSync(join(markers, `${B}-outcome`)))
    const outcomeB = JSON.parse(readFileSync(join(markers, `${B}-outcome`), "utf8"))
    expect(outcomeB.output).toContain(`pod-output-${B}`)
    expect(outcomeB.status).toBe("ok")
  })
})
