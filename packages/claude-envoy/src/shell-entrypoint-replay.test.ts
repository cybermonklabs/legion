import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { mkdtempSync, rmSync } from "node:fs"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import {
  type DeliveryReplyArgs,
  type RenderInboundResult,
  renderInbound,
} from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { Binding, RecordView } from "@legion/envoy-client/host/records"
import type { ShellCommandOutcome } from "@legion/envoy-client/shell-host"
import { personPostFrame } from "../tests/dispatch-frames"
import { NO_TRANSCRIPT } from "../tests/no-transcript"
import { createClaudeHostRecords } from "./claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "./claude-record-delivery"
import { type CodexUserTurnOptions, createCodexUserTurnRouter } from "./codex/codex-user-turns"
import { modSession } from "./mod-session"
import { SessionIdentity } from "./session-identity"
import {
  createUserTurnRouter,
  type PreparedRecordedTurn,
  type RecordedTurnInput,
} from "./user-turn-router"
import { userTurnState } from "./user-turn-state"

describe("Codex replay: command idempotency through recorded path", () => {
  const SESSION = "ses_replay"
  const DIRECT = `notifications.agent.${SESSION}`
  const MESSAGE_ID = "99999999-9999-4999-8999-999999999999"
  const BINDING: Binding = { sessionId: SESSION, journalId: SESSION }
  let directory: string

  beforeEach(() => {
    directory = mkdtempSync(join(tmpdir(), "replay-recorded-"))
  })

  afterEach(() => {
    rmSync(directory, { recursive: true, force: true })
  })

  function rawFrameWithAttempt(body: string, attempt: number, messageId = MESSAGE_ID): string {
    return personPostFrame({
      session: SESSION,
      eventId: `evt-replay-${messageId}-${attempt}`,
      postId: messageId,
      body,
      attempt,
    })
  }

  function delivery(body: string, attempt = 1): RenderInboundResult {
    return renderInbound(rawFrameWithAttempt(body, attempt), SESSION, DIRECT)
  }

  function identityOf(rendered: RenderInboundResult): HandledIdentity {
    return frameIdentity(SESSION, rendered)
  }

  const runtimes = new Set<ClaudeRecordRuntime>()
  afterEach(async () => {
    await Promise.all(Array.from(runtimes, (r) => r.close()))
    runtimes.clear()
  })

  async function replayHarness(reopen = false) {
    const commands: string[] = []
    const replies: Array<{ body?: string; command_outcome?: string }> = []
    const delivered: string[] = []
    const warnings: string[] = []
    let postCount = 0

    const configDir = join(directory, "fixture")
    const project = join(configDir, "projects", "workspace")
    await mkdir(project, { recursive: true })
    const transcriptPath = join(project, `${SESSION}.jsonl`)
    if (!reopen) await writeFile(transcriptPath, "")
    const records = createClaudeHostRecords({
      binding: BINDING,
      configDir,
      transcriptPath,
    })
    const runtime = createClaudeRecordRuntime({
      binding: BINDING,
      records,
      storeRetryMs: 1,
      rowPollMs: 1,
    })
    runtimes.add(runtime)
    if (!reopen) {
      await runtime.append([
        runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
      ])
    }

    const freshView = () => runtime.read()

    const inputWith = (
      rendered: RenderInboundResult,
      view: RecordView,
      overrides?: Partial<RecordedTurnInput>,
    ): RecordedTurnInput => ({
      rendered,
      identity: identityOf(rendered),
      view,
      check: overrides?.check ?? (() => {}),
      start: overrides?.start ?? (() => {}),
      guard: async <T>(write: () => Promise<T>) => write(),
      stopped: new Promise(() => {}),
    })

    const freshInput = async (rendered: RenderInboundResult): Promise<RecordedTurnInput> =>
      inputWith(rendered, await freshView())

    const makeRouter = (
      opts?: { body?: string } & Partial<
        Pick<
          CodexUserTurnOptions,
          "shellCommand" | "sessionId" | "runningSession" | "dispatch" | "managedAcceptance"
        >
      >,
    ) => {
      const dispatchFn =
        opts?.dispatch ??
        (async () =>
          ({
            acceptCommentDelivery: async (
              id: string,
              attempt: number,
              take: { actor: { id: string } },
            ) => ({
              session_id: take.actor.id,
              comment_id: id,
              attempt,
              accepted_at: new Date().toISOString(),
              accepted_as: "user_turn",
              body: opts?.body ?? "!printf synthetic",
              delivery: "steer",
            }),
          }) as never)
      return createCodexUserTurnRouter({
        sessionId: opts?.sessionId ?? (() => SESSION),
        runningSession: opts?.runningSession ?? (() => SESSION),
        records: runtime,
        dispatch: dispatchFn,
        reply: async (_delivery, result, _sid) => {
          postCount++
          replies.push(result as { body?: string; command_outcome?: string })
        },
        deliver: async (item) => {
          if (item.identity === undefined) throw new Error("missing delivery identity")
          const uuid = "33333333-3333-4333-8333-333333333333"
          await runtime.attribute(item.identity, uuid, item.content)
          await appendFile(
            transcriptPath,
            `${JSON.stringify({
              type: "user",
              sessionId: SESSION,
              uuid,
              message: { role: "user", content: item.content },
            })}\n`,
          )
          delivered.push(item.content)
        },
        ask: async () => "",
        warn: (text) => {
          warnings.push(text)
        },
        ...(opts?.shellCommand !== undefined ? { shellCommand: opts.shellCommand } : {}),
        ...(opts?.managedAcceptance !== undefined
          ? { managedAcceptance: opts.managedAcceptance }
          : {}),
      })
    }
    return {
      commands,
      replies,
      delivered,
      warnings,
      runtime,
      postCount: () => postCount,
      makeRouter,
      freshView,
      freshInput,
      inputWith,
    }
  }

  function returningAttempt(
    body: string,
    fields: { reply_id?: string; withdrawn_at?: string } = {},
  ) {
    return async () =>
      ({
        getComment: async (id: string, _read: unknown, _signal: unknown, sessionId: string) => {
          expect({ id, sessionId }).toEqual({ id: MESSAGE_ID, sessionId: SESSION })
          return {
            comment: {
              id,
              body,
              deliveries: [
                {
                  session_id: SESSION,
                  attempt: 1,
                  state: fields.withdrawn_at ? "withdrawn" : "accepted",
                  accepted_at: new Date().toISOString(),
                  ...fields,
                },
              ],
            },
          }
        },
      }) as never
  }

  function startTurn(turn: PreparedRecordedTurn | undefined) {
    if (turn === undefined) throw new Error("expected a prepared turn")
    return turn.work()
  }

  for (const host of ["Claude", "Claude pane"]) {
    test(`a recorded ${host} shell delivery reserves the accepted command before starting it`, async () => {
      const h = await replayHarness()
      const session = modSession({
        link: { connected: () => true, request: async () => ({ text: "" }) as never },
        warn: (line) => h.warnings.push(line),
      })
      const router = createUserTurnRouter({
        ...NO_TRANSCRIPT,
        session,
        sessionId: () => SESSION,
        records: h.runtime,
        ...(host === "Claude pane"
          ? {
              inbox: async () => {
                throw new Error("unexpected pane input")
              },
            }
          : {}),
        state: userTurnState(join(directory, "state"), { handled: [], commands: [], rows: [] }),
        dispatch: async () =>
          ({
            acceptCommentDelivery: async () => ({
              comment_id: MESSAGE_ID,
              body: "!printf accepted",
              delivery: "steer",
            }),
          }) as never,
        taken: async () => {
          throw new Error("unexpected unrecorded take")
        },
        effortPicked: () => undefined,
        refreshSettings: () => undefined,
        warn: (line) => h.warnings.push(line),
        reply: async (_delivery, result) => {
          h.replies.push(result)
        },
        shellCommand: async (cmd, line, id, sid) => {
          expect([cmd, line, id, sid]).toEqual([
            "printf accepted",
            "!printf accepted",
            MESSAGE_ID,
            SESSION,
          ])
          h.commands.push(cmd)
          return { started: true, report: "accepted" }
        },
      })
      const rendered = delivery("!printf preview")
      const turn = await router.prepareRecorded(await h.freshInput(rendered))
      expect(turn?.kind).toBe("command")
      expect(turn?.command).toEqual({
        text: "!printf accepted",
        authoritativeCreatedAt: rendered.envelope?.issued_at,
      })
      expect(h.commands).toEqual([])
      const work = startTurn(turn)
      await work.admitted
      await work.effect
      expect(h.commands).toEqual(["printf accepted"])
      expect(h.replies).toMatchObject([{ body: "accepted", command_outcome: "ran" }])
    })
  }

  test("fresh command: executes once through prepareRecorded", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "ok" }
      },
    })
    const rendered = delivery("!printf synthetic")
    const input = await h.freshInput(rendered)
    const prepared = await router.prepareRecorded(input)
    expect(prepared).toBeDefined()
    expect(prepared?.kind).toBe("command")
    expect(prepared?.command).toEqual({
      text: "!printf synthetic",
      authoritativeCreatedAt: rendered.envelope?.issued_at,
    })
    const work = startTurn(prepared)
    await work.admitted
    await work.effect
    await router.idle()
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(1)
    expect(h.postCount()).toBe(1)
    expect(h.replies[0]?.command_outcome).toBe("ran")
    expect(h.replies[0]?.body).toBe("ok")
  })

  test("replayed command: attempt in view with dispatch reply returns stopped", async () => {
    const h = await replayHarness()
    const rendered = delivery("!printf synthetic")
    const router1 = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "ok" }
      },
    })
    const input1 = await h.freshInput(rendered)
    const p1 = await router1.prepareRecorded(input1)
    expect(p1?.kind).toBe("command")
    const w1 = startTurn(p1)
    await w1.admitted
    await w1.effect
    await router1.idle()
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(1)
    const router2 = h.makeRouter({
      dispatch: returningAttempt("!printf synthetic", { reply_id: "already-replied" }),
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "should not run" }
      },
    })
    const input2 = await h.freshInput(rendered)
    const p2 = await router2.prepareRecorded(input2)
    expect(p2).toBeDefined()
    expect(p2?.kind).toBe("stopped")
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(1)
  })

  test("legacy upgrade: plain without shellCommand stays plain", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({ body: "!printf synthetic" })
    const rendered = delivery("!printf synthetic")
    const input = await h.freshInput(rendered)
    const prepared = await router.prepareRecorded(input)
    expect(prepared).toBeDefined()
    expect(prepared?.kind).toBe("plain")
    expect(h.commands).toHaveLength(0)
  })

  test("interrupted command: no second run or false refusal", async () => {
    const h = await replayHarness()
    const rendered = delivery("!printf synthetic")
    const router1 = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "ok" }
      },
    })
    const input1 = await h.freshInput(rendered)
    const p1 = await router1.prepareRecorded(input1)
    const w1 = startTurn(p1)
    await w1.admitted
    await w1.effect
    await router1.idle()
    expect(h.commands).toHaveLength(1)
    const router2 = h.makeRouter({
      dispatch: returningAttempt("!printf synthetic"),
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "should not run" }
      },
    })
    const input2 = await h.freshInput(rendered)
    const p2 = await router2.prepareRecorded(input2)
    expect(p2).toBeDefined()
    expect(p2?.kind).toBe("command")
    const w2 = startTurn(p2)
    await w2.admitted
    await w2.effect
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(2)
    expect(h.replies[1]).not.toHaveProperty("command_outcome")
    expect(h.replies[1]?.body).not.toContain("synthetic")
    expect(h.replies[1]?.body).toContain("could not confirm whether this command started")
  })

  test("recipient change: checked() throws during work execution", async () => {
    const h = await replayHarness()
    let moved = false
    const router = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "ok" }
      },
      sessionId: () => (moved ? "other-session" : SESSION),
    })
    const rendered = delivery("!printf synthetic")
    const view = await h.freshView()
    const check = () => {
      if (moved) throw new Error("the original Dispatch recipient visit ended")
    }
    const input = h.inputWith(rendered, view, { check })
    const prepared = await router.prepareRecorded(input)
    expect(prepared).toBeDefined()
    expect(prepared?.kind).toBe("command")
    moved = true
    const work = startTurn(prepared)
    const reason = "the original Dispatch recipient visit ended"
    await Promise.all([
      expect(work.admitted).rejects.toThrow(reason),
      expect(work.effect).rejects.toThrow(reason),
    ])
    expect(h.commands).toHaveLength(0)
    expect(h.replies).toHaveLength(0)
  })

  async function enqueueDuringCommand(attempt: number, nextMessage = MESSAGE_ID) {
    const h = await replayHarness()
    const running = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const settled: Promise<unknown>[] = []
    const router = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        running.resolve()
        await release.promise
        return { started: true, report: "ok" }
      },
    })
    const path = createClaudeRecordDelivery({
      identity: new SessionIdentity(SESSION, directory),
      runtime: () => h.runtime,
      notifier: { notification: async () => undefined },
      router: () => router,
      reply: async () => {
        throw new Error("unexpected reply outside the router")
      },
      stderr: (line) => h.warnings.push(line),
      waits: (done) => settled.push(done),
    })
    const lifetime = {
      isOpen: () => true,
      started: () => undefined,
      replyOnClose: () => undefined,
    }
    const enqueue = (n: number, id = MESSAGE_ID) =>
      path.enqueue(
        { subject: DIRECT, raw: rawFrameWithAttempt("!printf synthetic", n, id) },
        lifetime,
      )
    const first = enqueue(1)
    try {
      await Promise.race([
        running.promise,
        first.then(() => {
          throw new Error("delivery settled before the command started")
        }),
      ])
      expect(h.commands).toHaveLength(1)
      const atStart = await h.freshView()
      expect([...atStart.commands.values()].map(({ command, state }) => [command, state])).toEqual([
        ["!printf synthetic", "started"],
      ])
      const second = enqueue(attempt, nextMessage)
      expect(h.replies).toHaveLength(0)
      release.resolve()
      await Promise.all([first, second])
      await Promise.all(settled)
      await router.idle()
      return h
    } finally {
      release.resolve()
    }
  }

  test("concurrent redelivery: active set gives one command and one answer", async () => {
    const h = await enqueueDuringCommand(1)
    expect(h.commands).toHaveLength(1)
    expect(h.replies.map((reply) => reply.command_outcome)).toEqual(["ran"])
  })

  test("a retry while the command runs records both attempts with one execution and answer", async () => {
    const h = await enqueueDuringCommand(2)
    const view = await h.freshView()
    expect(h.commands).toHaveLength(1)
    expect(h.replies.map((reply) => reply.command_outcome)).toEqual(["ran"])
    expect(
      view.completions.map(({ identity, outcome }) => [identity.person?.attempt, outcome.kind]),
    ).toEqual([
      [1, "answered-command"],
      [2, "answered-command"],
    ])
    expect([...view.commands.values()].map(({ state }) => state)).toEqual(["answered"])
    expect(h.warnings).toEqual([])
  })

  test("two messages with identical shell text both execute through the active set", async () => {
    const h = await enqueueDuringCommand(1, "88888888-8888-4888-8888-888888888888")
    expect(h.commands).toHaveLength(2)
    expect(h.replies.map((reply) => reply.command_outcome)).toEqual(["ran", "ran"])
  })

  test("a separate command accepted after the previous one gets its own reply", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "ok" }
      },
    })
    const rendered1 = delivery("!printf synthetic", 1)
    const input1 = await h.freshInput(rendered1)
    const p1 = await router.prepareRecorded(input1)
    expect(p1?.kind).toBe("command")
    const w1 = startTurn(p1)
    await w1.admitted
    await w1.effect
    await router.idle()
    const rendered2 = renderInbound(
      rawFrameWithAttempt("!printf synthetic", 2, "88888888-8888-4888-8888-888888888888"),
      SESSION,
      DIRECT,
    )
    const input2 = await h.freshInput(rendered2)
    const p2 = await router.prepareRecorded(input2)
    expect(p2?.kind).toBe("command")
    const w2 = startTurn(p2)
    await w2.admitted
    await w2.effect
    await router.idle()
    expect(h.commands).toHaveLength(2)
    expect(h.replies).toHaveLength(2)
    expect(h.postCount()).toBe(2)
  })

  test("lost dispatch response: retained record survives, retry classifies as command", async () => {
    const h = await replayHarness()
    let dispatchThrows = true
    let retainedRecord: Record<string, unknown> | undefined
    const managedAcceptance: CodexUserTurnOptions["managedAcceptance"] = () =>
      ({
        request: async (_d: unknown, create?: () => Record<string, unknown>) => {
          if (retainedRecord !== undefined) return retainedRecord
          if (create === undefined) return undefined
          retainedRecord = create()
          return retainedRecord
        },
        forget: async () => {
          retainedRecord = undefined
        },
        handoff: async () => {
          retainedRecord = undefined
        },
      }) as never
    const router1 = h.makeRouter({
      managedAcceptance,
      dispatch: async () =>
        ({
          acceptCommentDelivery: async () => {
            if (dispatchThrows) throw new Error("lost synthetic answer")
            return {
              session_id: SESSION,
              comment_id: MESSAGE_ID,
              attempt: 1,
              accepted_at: new Date().toISOString(),
              accepted_as: "user_turn",
              body: "!printf synthetic",
              delivery: "steer",
            }
          },
        }) as never,
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "recovered" }
      },
    })
    const rendered = delivery("!printf synthetic")
    const input = await h.freshInput(rendered)
    await expect(router1.prepareRecorded(input)).rejects.toMatchObject({
      name: "TakeUnansweredError",
      cause: new Error("lost synthetic answer"),
    })
    expect(retainedRecord).toBeDefined()
    dispatchThrows = false
    const router2 = h.makeRouter({
      managedAcceptance,
      dispatch: async () =>
        ({
          getComment: async (id: string) => ({
            comment: {
              id,
              body: "!printf synthetic",
              deliveries: [{ session_id: SESSION, attempt: 1, state: "sent" }],
            },
          }),
          acceptCommentDelivery: async () => ({
            session_id: SESSION,
            comment_id: MESSAGE_ID,
            attempt: 1,
            accepted_at: new Date().toISOString(),
            accepted_as: "user_turn",
            body: "!printf synthetic",
            delivery: "steer",
          }),
        }) as never,
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "recovered" }
      },
    })
    const input2 = await h.freshInput(rendered)
    const p2 = await router2.prepareRecorded(input2)
    expect(p2?.kind).toBe("command")
    const w2 = startTurn(p2)
    await w2.admitted
    await w2.effect
    await router2.idle()
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(1)
    expect(h.postCount()).toBe(1)
    expect(h.replies[0]?.command_outcome).toBe("ran")
  })

  for (const body of ["!printf private_argument", "/ private_argument"]) {
    const shell = body.startsWith("!")
    const kind = shell ? "shell" : "slash command"
    test(`a started ${kind} with no saved result stays stopped and its arguments stay private`, async () => {
      const h = await replayHarness()
      const identity = identityOf(delivery(body))
      await h.runtime.append([
        h.runtime.record("command-state", { identity, command: body, state: "started" }),
      ])
      await h.runtime.close()
      const resumed = await replayHarness(true)
      const router = resumed.makeRouter({
        body,
        dispatch: returningAttempt(body),
        shellCommand: async (cmd) => {
          resumed.commands.push(cmd)
          return { started: true, report: "ran again" }
        },
      })
      const settled: Promise<unknown>[] = []
      const path = createClaudeRecordDelivery({
        identity: new SessionIdentity(SESSION, directory),
        runtime: () => resumed.runtime,
        notifier: { notification: async () => undefined },
        router: () => router,
        reply: async (_target, result) => {
          resumed.replies.push(result)
        },
        stderr: (line) => resumed.warnings.push(line),
        waits: (done) => settled.push(done),
      })
      for (let n = 0; n < 2; n++) {
        await path.enqueue(
          { subject: DIRECT, raw: rawFrameWithAttempt(body, 1) },
          { isOpen: () => true, started: () => undefined, replyOnClose: () => undefined },
        )
        await Promise.all(settled)
      }
      expect(resumed.commands).toEqual([])
      expect(resumed.delivered).toEqual([])
      expect(resumed.replies).toHaveLength(1)
      expect(resumed.replies[0]?.body).toContain("its result is not known")
      expect(resumed.replies[0]?.body).not.toContain("private_argument")
      expect(resumed.replies[0]?.body?.startsWith(shell ? "Shell command:" : "Command:")).toBe(true)
      expect(resumed.warnings).toEqual([])
    })
  }
  test("lost result: shell throws before answerOnce, error propagates", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        throw new Error("stopped before result")
      },
    })
    const rendered = delivery("!printf synthetic")
    const input = await h.freshInput(rendered)
    const prepared = await router.prepareRecorded(input)
    expect(prepared?.kind).toBe("command")
    const work = startTurn(prepared)
    await expect(work.effect).rejects.toThrow("stopped before result")
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(0)
    expect(h.postCount()).toBe(0)
  })

  test("crash replay: no false shell outcome or second run", async () => {
    const h = await replayHarness()
    const router1 = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        throw new Error("crash before reply")
      },
    })
    const rendered = delivery("!printf synthetic")
    const input1 = await h.freshInput(rendered)
    const p1 = await router1.prepareRecorded(input1)
    const w1 = startTurn(p1)
    await expect(w1.effect).rejects.toThrow("crash before reply")
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(0)
    expect(h.postCount()).toBe(0)
    const router2 = h.makeRouter({
      dispatch: returningAttempt("!printf synthetic"),
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "synthetic output" }
      },
    })
    const input2 = await h.freshInput(rendered)
    const p2 = await router2.prepareRecorded(input2)
    expect(p2?.kind).toBe("command")
    const w2 = startTurn(p2)
    await w2.admitted
    await w2.effect
    await router2.idle()
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(1)
    expect(h.postCount()).toBe(1)
    expect(h.replies[0]).not.toHaveProperty("command_outcome")
    expect(h.replies[0]?.body).toMatch(/could not confirm.*will not run it again/)
  })

  test("busy refusal: refused outcome through answerOnce", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({
      shellCommand: async () => ({
        started: false,
        refusal: "busy" as const,
        report: "busy",
      }),
    })
    const rendered = delivery("!printf synthetic")
    const input = await h.freshInput(rendered)
    const p = await router.prepareRecorded(input)
    expect(p?.kind).toBe("command")
    const work = startTurn(p)
    await work.admitted
    await work.effect
    await router.idle()
    expect(h.replies).toHaveLength(1)
    expect(h.postCount()).toBe(1)
    expect(h.replies[0]?.body).toBe("busy")
    expect(h.replies[0]?.command_outcome).toBe("refused")
  })

  test("stopped refusal: not_sent outcome through answerOnce", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({
      shellCommand: async () => ({
        started: false,
        refusal: "stopped" as const,
        report: "canceled",
      }),
    })
    const rendered = delivery("!printf synthetic")
    const input = await h.freshInput(rendered)
    const p = await router.prepareRecorded(input)
    expect(p?.kind).toBe("command")
    const work = startTurn(p)
    await work.admitted
    await work.effect
    await router.idle()
    expect(h.replies).toHaveLength(1)
    expect(h.postCount()).toBe(1)
    expect(h.replies[0]?.body).toBe("canceled")
    expect(h.replies[0]?.command_outcome).toBe("not_sent")
  })

  test("completed command: attempt in view with reply returns stopped, no additional reply", async () => {
    const h = await replayHarness()
    const rendered = delivery("!printf synthetic")
    const router1 = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "ok" }
      },
    })
    const input1 = await h.freshInput(rendered)
    const p1 = await router1.prepareRecorded(input1)
    const w1 = startTurn(p1)
    await w1.admitted
    await w1.effect
    await router1.idle()
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(1)
    const router2 = h.makeRouter({
      dispatch: returningAttempt("!printf synthetic", { reply_id: "completed-reply" }),
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "should not run" }
      },
    })
    const input2 = await h.freshInput(rendered)
    const p2 = await router2.prepareRecorded(input2)
    expect(p2).toBeDefined()
    expect(p2?.kind).toBe("stopped")
    expect(h.commands).toHaveLength(1)
    expect(h.replies).toHaveLength(1)
    expect(h.postCount()).toBe(1)
  })

  test("slash refusal: /command is refused with appropriate outcome through answerOnce", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({ body: "/usage slash-test" })
    const rendered = delivery("/usage slash-test")
    const input = await h.freshInput(rendered)
    const prepared = await router.prepareRecorded(input)
    expect(prepared).toBeDefined()
    expect(prepared?.kind).toBe("command")
    const work = startTurn(prepared)
    await work.admitted
    await work.effect
    await router.idle()
    expect(h.replies).toHaveLength(1)
    expect(h.postCount()).toBe(1)
    expect(h.replies[0]?.command_outcome).toBe("refused")
    expect(h.replies[0]?.body).toContain("commands typed at its own terminal")
  })

  async function recoverAfterFailedPost(
    body: string,
    expected: "ran" | "refused" | "not_sent",
    shell?: ShellCommandOutcome,
  ) {
    const executed: string[] = []
    const h = await replayHarness()
    const attempted = Promise.withResolvers<DeliveryReplyArgs>()
    const router = createCodexUserTurnRouter({
      sessionId: () => SESSION,
      runningSession: () => SESSION,
      records: h.runtime,
      dispatch: async () =>
        ({
          acceptCommentDelivery: async (
            id: string,
            attempt: number,
            take: { actor: { id: string } },
          ) => ({
            session_id: take.actor.id,
            comment_id: id,
            attempt,
            accepted_at: new Date().toISOString(),
            accepted_as: "user_turn",
            body,
            delivery: "steer",
          }),
        }) as never,
      shellCommand: async (cmd) => {
        if (shell === undefined) throw new Error("slash refusal ran a shell command")
        executed.push(cmd)
        return shell
      },
      reply: async (_d, result) => {
        attempted.resolve({ ...result })
        throw new Error("callback failed")
      },
      deliver: async () => {},
      ask: async () => "",
      warn: () => {},
    })
    const rendered = delivery(body)
    const input1 = await h.freshInput(rendered)
    const p1 = await router.prepareRecorded(input1)
    expect(p1?.kind).toBe("command")
    const w1 = startTurn(p1)
    const ending = Promise.allSettled([w1.effect])
    await w1.admitted
    const first = await attempted.promise
    expect(typeof first.key).toBe("string")
    expect(first.key?.length).toBeGreaterThan(0)
    expect(first.command_outcome).toBe(expected)
    if (shell === undefined) expect(first.body).toContain("/usage")
    else expect(first.body).toBe(shell.report)
    await h.runtime.close()
    expect(await ending).toMatchObject([{ status: "rejected", reason: { name: "AbortError" } }])
    expect(h.replies).toHaveLength(0)

    const restarted = await replayHarness(true)
    const resent: DeliveryReplyArgs[] = []
    const settled: Promise<unknown>[] = []
    const path = createClaudeRecordDelivery({
      identity: new SessionIdentity(SESSION, directory),
      runtime: () => restarted.runtime,
      notifier: { notification: async () => undefined },
      router: () =>
        restarted.makeRouter({
          dispatch: returningAttempt(body),
          shellCommand: async (cmd) => {
            executed.push(cmd)
            throw new Error("recovery re-ran the command")
          },
        }),
      reply: async (_target, result) => {
        resent.push(result)
      },
      stderr: (line) => restarted.warnings.push(line),
      waits: (done) => settled.push(done),
    })
    const sendAgain = () =>
      path.enqueue(
        { subject: DIRECT, raw: rawFrameWithAttempt(body, 1) },
        { isOpen: () => true, started: () => undefined, replyOnClose: () => undefined },
      )
    await sendAgain()
    await Promise.all(settled)
    await sendAgain()
    await Promise.all(settled)
    expect(resent).toHaveLength(1)
    expect(resent[0]?.key).toBe(first.key)
    expect(resent[0]).toEqual(first)
    expect(restarted.replies).toHaveLength(0)
    expect(executed).toHaveLength(shell === undefined ? 0 : 1)
    expect(restarted.warnings).toEqual([])
  }

  test("slash refusal failure: restart posts the original refusal once", async () => {
    await recoverAfterFailedPost("/usage slash-restart", "refused")
  })

  test("saved reply replayed: ran outcome posted through outer wrapper on restart", async () => {
    await recoverAfterFailedPost("!printf real-output-42", "ran", {
      started: true,
      report: "real-output-42",
    })
  })

  test("a refused command keeps its original reply after a restart", async () => {
    await recoverAfterFailedPost("!printf refused", "refused", {
      started: false,
      refusal: "busy",
      report: "discriminating-control",
    })
  })

  test("saved reply replayed: not_sent outcome preserved through outer wrapper", async () => {
    await recoverAfterFailedPost("!printf cancelled", "not_sent", {
      started: false,
      refusal: "stopped",
      report: "cancelled before launch",
    })
  })

  test("plain text delivery: kind is plain, item delivered to inbox", async () => {
    const h = await replayHarness()
    const router = h.makeRouter({ body: "hello world" })
    const rendered = delivery("hello world")
    const input = await h.freshInput(rendered)
    const prepared = await router.prepareRecorded(input)
    expect(prepared).toBeDefined()
    expect(prepared?.kind).toBe("plain")
    const work = startTurn(prepared)
    await work.admitted
    await work.effect
    await router.idle()
    expect(h.delivered).toHaveLength(1)
    expect(h.delivered[0]).toBe("hello world")
  })

  test("withdrawn delivery: kind is stopped", async () => {
    const h = await replayHarness()
    const rendered = delivery("!printf synthetic")
    const router1 = h.makeRouter({
      shellCommand: async (cmd) => {
        h.commands.push(cmd)
        return { started: true, report: "ok" }
      },
    })
    const input1 = await h.freshInput(rendered)
    const p1 = await router1.prepareRecorded(input1)
    const w1 = startTurn(p1)
    await w1.admitted
    await w1.effect
    await router1.idle()
    const router2 = h.makeRouter({
      dispatch: returningAttempt("!printf synthetic", { withdrawn_at: new Date().toISOString() }),
      shellCommand: async () => ({ started: true, report: "should not run" }),
    })
    const input2 = await h.freshInput(rendered)
    const p2 = await router2.prepareRecorded(input2)
    expect(p2).toBeDefined()
    expect(p2?.kind).toBe("stopped")
  })
})
