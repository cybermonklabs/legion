import { describe, expect, test } from "bun:test"
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { commandLine } from "@legion/test-fixtures/process-end"
import { span } from "@legion/test-fixtures/wait"
import { codexHostRecordsFile } from "../src/codex/codex-host-records"
import { codexInboxDirectory, inboxDeliveries } from "../src/codex/codex-inbox"
import { acceptingCodexOwner, registerServer } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import { codexStandbyLogFile } from "../src/codex/codex-standby"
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

const answeredBy =
  (dispatch: RecordedDispatch) =>
  async (request: Request): Promise<Response> =>
    (await dispatch.answer(new URL(request.url), {
      method: request.method,
      headers: request.headers,
      body: await request.text(),
    })) ?? Response.json({ error: "not found" }, { status: 404 })

const registrationFiles = (run: {
  readonly root: string
  readonly app: { readonly pid: number }
}): readonly string[] =>
  readdirSync(join(run.root, "state", "codex-sessions", String(run.app.pid))).filter((name) =>
    name.endsWith(".registration"),
  )

describe("under Codex's shared app server", () => {
  // If this test fails because it is brittle, delete it.
  test("the owner opens each recorded thread as its own session, titled by its directory and short id, before any tool call", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until("each thread to take mail", () => run.live(A) && run.live(B))
    const sessionOf = (thread: string) => run.opened().find(({ session }) => session === thread)
    expect(sessionOf(A)).toMatchObject({
      dir: join(run.root, "alpha"),
      plugin: "@sjawhar/codex-envoy",
      title: "alpha 019a0f3c",
    })
    expect(sessionOf(B)).toMatchObject({
      dir: join(run.root, "beta"),
      plugin: "@sjawhar/codex-envoy",
      title: "beta 019b7e21",
    })
    expect(sessionOf(A)?.process).not.toBe(sessionOf(B)?.process)
    expect(run.opened()).toHaveLength(2)
  })

  // If this test fails because it is brittle, delete it.
  test("a message to each thread goes into that thread alone, through codex queue for its id", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until("each thread to take mail", () => run.live(A) && run.live(B))
    const sent = [run.send(A, "nonce-for-alpha", "alpha"), run.send(B, "nonce-for-beta", "beta")]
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
    await run.until("both messages to be handled", () => sent.every((one) => one.isHandled()))
  })

  test("a card codex queue hands an idle thread is taken at its own row, tagged with its Send, and never at a typed row of the same words", async () => {
    const run = await startSharedAppServer(1)
    const state = join(run.root, "state")
    const transcript = join(run.root, "idle-transcript.jsonl")
    writeFileSync(transcript, "")
    await run.record(A, "alpha", "startup", transcript)
    await run.until("thread A to take mail", () => run.live(A))
    const sendAsCard = (seq: number, messageId: string, body: string): void => {
      run.give(
        A,
        JSON.stringify({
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
      )
    }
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
    await run.until("thread A to take mail", () => run.live(A))
    for (const name of ["unreadable-1", "unreadable-2"]) {
      const refused = run.send(A, name, name)
      await run.until("the unreadable transcript's delivery refused", () => refused.isGivenBack())
    }
    expect(run.queued()).toEqual([])

    writeFileSync(
      transcript,
      '{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}\n',
    )
    const late = run.send(A, "after-late-replay", "late")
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
    await run.until("the late transcript's delivery completed", () => late.isHandled())
    expect(readdirSync(run.root)).toContain("held-catch-up")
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
    await run.until("both threads to take mail", () => run.live(A) && run.live(B))
    run.send(A, "not-for-ended-thread", "ended")
    await run.native.look()
    await run.end(A)
    await run.until("the end of thread A's mail", () => !run.live(A))
    writeFileSync(transcript, "{}\n")
    const live = run.send(B, "only-live-thread", "live")
    await run.until("thread B's message queued", () => run.queued().length > 0)
    writeInput(join(run.root, `${B}.jsonl`), run.queued()[0])
    await run.until("thread B's delivery completed", () => live.isHandled())
    const queued = run.queued()
    expect(queued).toHaveLength(1)
    expect(queued[0]?.slice(0, 3)).toEqual(["queue", "--thread", B])
    expect(queued[0]?.join(" ")).toContain("only-live-thread")
  })

  test("a thread's end closes its session alone, and loading it again opens it under the same id", async () => {
    const run = await startSharedAppServer(1)
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until("each thread to take mail", () => run.live(A) && run.live(B))
    await run.end(A)
    await run.until("the end of thread A's mail", () => !run.live(A))

    await run.load(A, "alpha")
    await run.until("thread A to take mail again", () => run.live(A))
    const ofA = run.opened().filter(({ session }) => session === A)
    expect(ofA).toMatchObject([{ isOpen: false }, { isOpen: true, title: "alpha 019a0f3c" }])
    expect(ofA[1]?.process).not.toBe(ofA[0]?.process)
    expect(run.opened().filter(({ session }) => session === B)).toMatchObject([{ isOpen: true }])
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
    await run.until("each thread to take mail", () => run.live(A) && run.live(B))
    run.give(
      A,
      personSendFrame({
        session: A,
        eventId: "evt-late-answer",
        messageId,
        body: "what changed?",
        mode: "btw",
      }),
    )
    await run.until("the side question to run", () => existsSync(fork))
    await run.end(A)
    await run.until("the end of thread A's mail", () => !run.live(A))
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
    await run.until("each thread to take mail", () => run.live(A) && run.live(B))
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
    await run.until("the end of thread A's mail", () => !run.live(A))
    await expect(run.settled("the ended thread A's answer", whoami(A))).rejects.toThrow(
      "has no active session",
    )
  })

  test("when Codex stops the owner's server, the next server opens every live thread again, and an ended one stays ended", async () => {
    const run = await startSharedAppServer(2)
    await run.until("both servers' entries", () => run.serversInOrder().length === 2)
    const [owner, next] = run.serversInOrder()
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until("each thread to take mail", () => run.live(A) && run.live(B))
    await run.end(A)
    await run.until("the end of thread A's mail", () => !run.live(A))
    process.kill(owner ?? 0, "SIGTERM")
    const ofB = () => run.opened().filter(({ session }) => session === B)
    await run.until("the next server to open thread B again", () => ofB().length > 1)
    expect(ofB()).toMatchObject([
      { pid: owner, isOpen: false },
      { pid: next, isOpen: true, title: "beta 019b7e21" },
    ])
    expect(run.opened().filter(({ session }) => session === A)).toHaveLength(1)
    await run.until(
      "the stopped owner's entry removed",
      () => !run.serversInOrder().includes(owner ?? 0),
    )
    const [successor, ...behind] = run.serversInOrder()
    expect(successor).toBe(next ?? 0)
    for (const pid of behind) expect(isSeparateStandby(pid)).toBe(true)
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
  })

  test.each([undefined, POD_SESSION])(
    "the standby opens an inherited thread and answers its Envoy tools after the successor is killed (pod session: %s)",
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
      await run.until("thread B to take mail", () => run.live(session))
      await run.until("the standby's entry", () => run.serversInOrder().some(isSeparateStandby))
      const standby = run.serversInOrder().find(isSeparateStandby)
      if (standby === undefined) throw new Error("missing standby")

      process.kill(successor, "SIGKILL")
      await run.until("Codex to reap the killed successor", () => !existsSync(`/proc/${successor}`))
      expect(run.serversInOrder()).toContain(successor)
      process.kill(owner, "SIGTERM")
      const inherited = () => run.opened().find(({ pid }) => pid === standby)
      await run.until("the standby to own the session and to open thread B", async () => {
        const accepting = await acceptingCodexOwner(run.serversDirectory)
        if (run.app.exitCode !== null) {
          throw new Error(
            `the app server exited ${run.app.exitCode} during takeover; accepting owner: ${accepting?.pid}; standby: ${standby}; entries: ${run.serversInOrder()}`,
          )
        }
        return accepting?.pid === standby && inherited() !== undefined
      })
      expect(inherited()).toMatchObject({ dir: join(run.root, "beta"), session })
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

  test("beside a live sibling server, the owner closes a recorded thread when no separate standby can start at its stop", async () => {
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
    await run.until("thread A to take mail", () => run.live(A))
    await run.until("the owner's failed standby start", () =>
      run.stderr().includes("could not start the Codex Envoy standby"),
    )
    run.app.stdin.end()
    await run.until("the app server's exit", () => run.app.exitCode !== null)
    expect(run.opened()).toMatchObject([{ session: A, pid: owner, isOpen: false }])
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
      await run.until("thread A to take mail", () => run.live(session))
      const files = registrationFiles(run)
      expect(files).toHaveLength(1)
      process.kill(owner, "SIGKILL")
      await run.settled("the app server's exit", run.app.exited)
      expect(registrationFiles(run)).toEqual(files)
      const standby = run.spawnStandby()
      await run.settled("the standby's exit", standby.exited)
      expect(standby.exitCode).toBe(0)
      expect(registrationFiles(run)).toEqual([])
    },
  )

  test("a standby that cannot read at its start whether its app server exited keeps the registrations and warns", async () => {
    const run = await startSharedAppServer(1)
    await run.until("the server's entry", () => run.serversInOrder().length === 1)
    mkdirSync(codexStandbyLogFile(run.serversDirectory))
    await run.record(A, "alpha")
    await run.until("thread A to take mail", () => run.live(A))
    const files = registrationFiles(run)
    expect(files).toEqual([expect.stringContaining(A)])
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
    expect(registrationFiles(run)).toEqual(files)
  })

  // If this test fails because it is brittle, delete it.
  test("a dispatch turn's shell command runs through the production scope, stops on thread end, and runs once", async () => {
    const dispatch = new RecordedDispatch()
    const run = await startSharedAppServer(1, { dispatch: answeredBy(dispatch) })
    await run.record(A, "alpha")
    await run.record(B, "beta")
    await run.until("both threads to take mail", () => run.live(A) && run.live(B))
    const repliesTo = (id: string) => dispatch.replies.filter(({ path }) => path.includes(id))
    const typed = (session: string, body: string) => {
      const messageId = crypto.randomUUID()
      const payload = personSendFrame({
        session,
        eventId: `evt-${messageId}`,
        messageId,
        body,
        issuedAt: Date.now(),
      })
      dispatch.stores(payload)
      return { messageId, give: () => run.give(session, payload) }
    }

    const counterA = join(run.root, "a-counter")
    const long = typed(A, `!printf x >> ${counterA} && sleep 999`)
    const held = long.give()
    await run.until("thread A's command to run", () => existsSync(counterA))
    expect(held.word()).toBeUndefined()
    expect(repliesTo(long.messageId)).toEqual([])

    const counterB = join(run.root, "b-counter")
    const short = typed(B, `!printf '%s' confirmed- && echo b-thread && printf x >> ${counterB}`)
    const ran = short.give()
    await run.until("thread B's command to be handled", () => ran.isHandled())
    await run.until("the answer to thread B's command", () => repliesTo(short.messageId).length > 0)
    expect(repliesTo(short.messageId)).toMatchObject([
      { body: { command_outcome: "ran", body: expect.stringContaining("confirmed-b-thread") } },
    ])
    expect(held.word()).toBeUndefined()

    await run.end(A)
    await run.until("the answer to thread A's command", () => repliesTo(long.messageId).length > 0)
    await run.until("the end of thread A's mail", () => !run.live(A))
    await run.load(A, "alpha")
    await run.until("thread A to take mail again", () => run.live(A))
    const again = [long.give(), short.give()]
    await run.until("each repeat to be handled", () => again.every((copy) => copy.isHandled()))
    expect(repliesTo(long.messageId)).toMatchObject([{ body: { command_outcome: "ran" } }])
    expect(repliesTo(short.messageId)).toHaveLength(1)
    expect([counterA, counterB].map((file) => readFileSync(file, "utf8"))).toEqual(["x", "x"])
  })

  for (const standby of [false, true]) {
    const server = standby ? "an independent standby" : "the original server"
    test(`a shell line addressed to the registered pod runs in each thread directory on ${server}`, async () => {
      const dispatch = new RecordedDispatch()
      const run = await startSharedAppServer(standby ? 0 : 1, {
        dispatch: answeredBy(dispatch),
        podSession: POD_SESSION,
        keepAppRunning: standby,
      })
      if (standby) run.spawnStandby()
      for (const [thread, directory] of [
        [A, "alpha"],
        [B, "beta"],
      ] as const) {
        await run.record(thread, directory)
        await run.until("the pod's session to take mail", () => run.live(POD_SESSION))
        const messageId = crypto.randomUUID()
        const payload = personSendFrame({
          session: POD_SESSION,
          eventId: `evt-${messageId}`,
          messageId,
          body: '!printf x >> marker && pwd && echo "$SHELL_APP_SOURCE"',
          issuedAt: Date.now(),
        })
        dispatch.stores(payload)
        run.give(POD_SESSION, payload)
        const reply = () => dispatch.replies.find(({ path }) => path.includes(messageId))?.body
        await run.until("the shell reply", () => reply() !== undefined)
        expect(reply()?.["command_outcome"]).toBe("ran")
        const lines = String(reply()?.["body"]).split("\n")
        expect(lines).toContain(join(realpathSync(run.root), directory))
        expect(lines).toContain("active-codex")
        expect(readFileSync(join(run.root, directory, "marker"), "utf8")).toBe("x")
        await run.end(thread)
        await run.until("the end of the thread's mail", () => !run.live(POD_SESSION))
      }
    })
  }
})
