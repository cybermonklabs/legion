import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { mkdirSync, writeFileSync } from "node:fs"
import { readFile, rm } from "node:fs/promises"
import { join } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { type Cleanup, personMessage, referenceNats, referenceRoutes } from "./real-answers-harness"
import {
  type CodexTestContext,
  countDisplayedGapNotices,
  endOf,
  gapNoticeCount,
  hasGenuineTaskComplete,
  hostStoredGapId,
  type ObservableSetup,
  observeConsumer,
  readGapNoticeCardMarks,
  readHostGapRecord,
  readHostRelayPosition,
  setupCodexEnvironment,
  toolCallItems,
  transcriptOffset,
  verifyGapCardIdentity,
  waitForSavedPosition,
  WAIT_MS,
} from "./retention-codex-setup"
import { tracePositions } from "./retention-positions"
import { flooredRelay } from "./retention-relay-harness"
import { parseTurnCompletion } from "./retention-turn-check"
import { afterClose, writer } from "./retention-writer"

const codex = process.env["LEGION_TEST_CODEX"]
const onActions = process.env["GITHUB_ACTIONS"] === "true"
const skipped = codex === undefined && !onActions
const binary = (): string => {
  if (codex === undefined) throw new Error("LEGION_TEST_CODEX is unset on GitHub Actions")
  return codex
}

function codexHostRecordsPath(pluginData: string, session: string): string {
  return join(pluginData, "codex-host-records", `${session}.jsonl`)
}

describe.skipIf(skipped)("the Codex plugin on the real Codex binary", () => {
  let ctx: CodexTestContext
  const cleanup: Cleanup = []
  afterEach(async () => {
    ctx.respond = undefined
    for (const step of cleanup.splice(0).reverse()) await step()
  }, 150_000)

  const natsUrl = referenceNats(false)

  beforeAll(async () => {
    ctx = await setupCodexEnvironment(natsUrl)
  }, 300_000)

  afterAll(async () => {
    ctx?.model?.stop(true)
    if (ctx?.root !== undefined) {
      await rm(ctx.root, { recursive: true, force: true }).catch(() => undefined)
    }
  }, 150_000)

  describe("over NATS", () => {
    async function realSetUp() {
      const directory = join(ctx.root, `reference-${randomUUID()}`)
      mkdirSync(directory, { recursive: true })
      let session = ""
      const routes = referenceRoutes(() => session, ctx.work, cleanup)
      const listener = Bun.serve({
        port: 0,
        hostname: loopbackHost(),
        fetch: (request: Request) => routes.respond(request),
      })
      cleanup.push(async () => {
        await listener.stop(true)
      })
      const config = join(directory, "config")
      mkdirSync(join(config, "legion"), {
        recursive: true,
      })
      writeFileSync(
        join(config, "legion", "envoy.json"),
        JSON.stringify({
          envoy: {
            enabled: true,
            url: listener.url.origin,
            natsUrls: [natsUrl()],
          },
          dispatch: {
            enabled: true,
            serverUrl: listener.url.origin,
            token: fixtureSecret("dsp"),
          },
        }),
      )
      const env = {
        ...ctx.environment(),
        XDG_CONFIG_HOME: config,
        DISPATCH_STATE_DIR: join(directory, "dispatch-state"),
      }
      return {
        directory,
        routes,
        env,
        get session() {
          return session
        },
        bindSession(id: string) {
          session = id
        },
        start(prompt: string, resume = false) {
          const from = ctx.requests.length
          const admitted = Promise.withResolvers<void>()
          const response = ctx.respond
          ctx.respond = async (body) => {
            await admitted.promise
            return response?.(body) ?? ctx.answer(body)
          }
          cleanup.push(async () => {
            admitted.resolve()
          })
          const child = Bun.spawn(
            [
              binary(),
              "exec",
              ...(resume ? ["resume", session] : []),
              "--skip-git-repo-check",
              prompt,
            ],
            {
              cwd: ctx.work,
              env,
              stderr: "pipe",
              stdout: "pipe",
              timeout: WAIT_MS,
            },
          )
          const stdout = new Response(child.stdout).text()
          const stderr = new Response(child.stderr).text()
          cleanup.push(async () => {
            child.kill()
            await child.exited
          })
          return {
            from,
            child,
            async record() {
              const record = await until(`SessionStart record for real Codex exec`, async () => {
                const ended = endOf(child)
                if (ended !== null)
                  throw new Error(
                    `Codex exited before SessionStart record (${ended})\n${await stdout}\n${await stderr}`,
                  )
                return ctx.processRecord(child.pid)
              })
              if (session !== "" && session !== record.session_id)
                throw new Error("Codex resumed another session id")
              session = record.session_id
              admitted.resolve()
              return record
            },
            async end() {
              const code = await child.exited
              const [out, err] = await Promise.all([stdout, stderr])
              if (code !== 0) throw new Error(`real Codex exited ${code}\n${out}\n${err}`)
              return code
            },
          }
        },
        startTerminal(prompt: string, resume = false) {
          const from = ctx.requests.length
          let screen = "",
            queryCursor = false,
            queryDevice = false,
            alternate = false
          const terminal = new Bun.Terminal({
            cols: 110,
            rows: 32,
            data(_pty, data) {
              const text = new TextDecoder().decode(data)
              screen += text
              queryCursor ||= text.includes("\u001b[6n")
              queryDevice ||= text.includes("\u001b[c")
              alternate ||= text.includes("\u001b[?1049h")
              if (text.includes("\u001b[6n")) _pty.write("\u001b[1;1R")
              if (text.includes("\u001b[c")) _pty.write("\u001b[?1;2c")
            },
          })
          const args = resume
            ? [binary(), "resume", session, "--no-alt-screen", prompt]
            : [binary(), "--no-alt-screen", prompt]
          const child = Bun.spawn(args, {
            cwd: ctx.work,
            env: { ...env, TERM: "xterm-256color" },
            terminal,
          })
          cleanup.push(async () => {
            child.kill()
            await child.exited
            terminal.close()
          })
          const running = (): void => {
            const ended = endOf(child)
            if (ended !== null) throw new Error(`Codex TUI exited ${ended}`)
          }
          return {
            from,
            child,
            running,
            screen: () => Bun.stripANSI(screen),
            stats: () => ({ queryCursor, queryDevice, alternate }),
            terminal,
            async record() {
              const record = await until(`SessionStart record for real Codex TUI`, async () => {
                running()
                return ctx.processRecord(child.pid, resume ? session : undefined)
              })
              if (session !== "" && session !== record.session_id)
                throw new Error("Codex resumed another session id")
              session = record.session_id
              return record
            },
            async stop() {
              running()
              const start = screen.length
              terminal.write("\u0004")
              let confirmed = false
              await until("Codex to close the resumed thread", () => {
                if (endOf(child) !== null) return true
                if (!confirmed && /again to quit/i.test(Bun.stripANSI(screen.slice(start)))) {
                  confirmed = true
                  terminal.write("\u0004")
                }
                return undefined
              })
              const exitCode = await child.exited
              terminal.close()
              return exitCode
            },
          }
        },
      }
    }

    async function waitingItem(
      session: string,
      send: { readonly id: string; readonly body: string },
    ) {
      const { codexInboxDirectory, waitingItems } = await import("../src/codex/codex-inbox")
      const inbox = codexInboxDirectory(ctx.pluginData, session)
      const expectedEventId = `dispatch-${send.id}`
      return until(`the real MCP inbox to hold dispatch event ${expectedEventId}`, async () => {
        const items = await waitingItems(inbox)
        return items.find(
          (i) => i.item.eventId === expectedEventId && i.item.content.includes(send.body),
        )
      })
    }

    test(
      "private retention Codex live session",
      async () => {
        useRowGuard(WAIT_MS * 3)
        const setup = await realSetUp()
        const obs = observeConsumer(setup as unknown as ObservableSetup)

        let round2StoredId = ""
        let round2CardMarks: readonly string[] = []
        let round2GapRecord:
          | { readonly gapId: string; readonly detail: string; readonly secret: string }
          | undefined

        let round1Transcript = ""
        for (const round of [1, 2, 3]) {
          obs.arm(round)

          if (round === 2) {
            const send = personMessage("POST-GAP-CAUSAL-CODEX")
            setup.routes.register(send)
            const relay = await flooredRelay(setup.session, cleanup, natsUrl(), 99)

            const roundPrompt = `Private check ${round}`
            const firstReplyGate = Promise.withResolvers<void>()
            let modelCalls = 0
            let noticeSeen = false
            let issuedReply = ""
            const MAX_PROBE = 10
            ctx.respond = async (body) => {
              const current = body.input?.some((item) => {
                if (item["role"] !== "user") return false
                const parts = item["content"]
                return (
                  parts === roundPrompt ||
                  (Array.isArray(parts) && parts.some((part) => part?.text === roundPrompt))
                )
              })
              if (!current) return ctx.answer(body)
              modelCalls++
              if (modelCalls === 1) {
                await firstReplyGate.promise
                return toolCallItems("echo retention-probe", `check-${round}`)
              }
              const input = Array.isArray(body["input"]) ? (body["input"] as unknown[]) : []
              const hasNotice = input.some((item: unknown) => {
                if (typeof item !== "object" || item === null) return false
                const msg = item as Record<string, unknown>
                const content = msg["content"]
                if (typeof content === "string") return content.includes("messages may be missing")
                if (!Array.isArray(content)) return false
                return content.some(
                  (part: unknown) =>
                    typeof part === "object" &&
                    part !== null &&
                    typeof (part as Record<string, unknown>)["text"] === "string" &&
                    ((part as Record<string, unknown>)["text"] as string).includes(
                      "messages may be missing",
                    ),
                )
              })
              if (hasNotice) {
                noticeSeen = true
                const answer = ctx.answer(body)
                const replyContent = answer[0]?.["content"] as { text?: string }[] | undefined
                issuedReply = replyContent?.[0]?.text ?? ""
                ctx.respond = undefined
                return answer
              }
              if (modelCalls - 1 <= MAX_PROBE)
                return toolCallItems("echo gap-wait", `wait-${modelCalls}`)
              ctx.respond = undefined
              const boundItems = ctx.answer(body)
              const boundContent = boundItems[0]?.["content"] as { text?: string }[] | undefined
              issuedReply = boundContent?.[0]?.text ?? ""
              return boundItems
            }

            let turnStartOffset = await transcriptOffset(round1Transcript)
            try {
              const responsesBeforeTurn = ctx.responses.length
              const tui = setup.startTerminal(roundPrompt, true)

              const startedAt = performance.now()
              let record: Awaited<ReturnType<typeof tui.record>>
              try {
                record = await tui.record()
              } catch (startupError) {
                const elapsed = Math.round(performance.now() - startedAt)
                const alive = endOf(tui.child) === null
                const exitCode = tui.child.exitCode
                const hasRequests = ctx.requests.length > tui.from
                const ownRecord = await ctx.processRecord(tui.child.pid, setup.session)
                const hasRecord = ownRecord !== undefined
                const sessionMatch = ownRecord?.session_id === setup.session
                const stripped = tui.screen()
                const drew = stripped.length > 0
                const { queryCursor, queryDevice, alternate } = tui.stats()
                const hasUpdate = /updat/i.test(stripped)
                const hasTrust = /trust|allow|deny|hook/i.test(stripped)
                const hasOnboarding = /welcome|setup|getting started/i.test(stripped)
                const hasLogin = /log.?in|sign.?in|api.?key|auth/i.test(stripped)
                const hasResumeFail = /no session|not found|cannot resume/i.test(stripped)
                const hasResumeSelect = /select|choose|which session/i.test(stripped)
                const hasPrompt = /[>$#%]\s*$|\?\s*$/m.test(stripped)
                console.log(
                  "RETENTION_STARTUP_DIAG",
                  "codex",
                  round,
                  "alive",
                  alive,
                  "exitCode",
                  exitCode,
                  "elapsed",
                  elapsed,
                  "drew",
                  drew,
                  "hasRequests",
                  hasRequests,
                  "hasRecord",
                  hasRecord,
                  "sessionMatch",
                  sessionMatch,
                  "cursor",
                  queryCursor,
                  "device",
                  queryDevice,
                  "alternate",
                  alternate,
                  "update",
                  hasUpdate,
                  "trust",
                  hasTrust,
                  "onboarding",
                  hasOnboarding,
                  "login",
                  hasLogin,
                  "resumeFail",
                  hasResumeFail,
                  "resumeSelect",
                  hasResumeSelect,
                  "prompt",
                  hasPrompt,
                )
                throw startupError
              }
              const transcript = record.transcript_path as string
              if (transcript !== round1Transcript) turnStartOffset = 0
              console.log(
                "RETENTION_MILESTONE",
                "codex",
                round,
                "pre_subscribe",
                "exitCode",
                tui.child.exitCode,
                "modelCalls",
                modelCalls,
                "requests",
                ctx.requests.length,
                "from",
                tui.from,
              )
              try {
                await until("positive subscription", () => (obs.seen() ? true : undefined))
              } catch (subscribeErr) {
                console.log(
                  "RETENTION_BOUNDARY",
                  "codex",
                  round,
                  "subscribe_timeout",
                  "attempted",
                  obs.attemptedRegistrations(),
                  "successful",
                  obs.registrations(),
                  "denied",
                  obs.denied(),
                  "exitCode",
                  tui.child.exitCode,
                  "modelCalls",
                  modelCalls,
                  "requests",
                  ctx.requests.length,
                  "from",
                  tui.from,
                  "confirmsGap",
                  obs.confirmsGapInAttempt(),
                  "attemptedConfirm",
                  obs.attemptedConfirmation(),
                )
                throw subscribeErr
              }

              const firstAttemptSession = obs.firstAttemptSessionId()
              expect(firstAttemptSession).toBe(setup.session)

              await until("first provider request for the current prompt", () =>
                modelCalls > 0 ? true : undefined,
              )

              const relayReason = (err: unknown): "timeout" | "no_responder" | "other" => {
                const msg = err instanceof Error ? err.message : String(err)
                if (msg.includes("no responders")) return "no_responder"
                if (msg.includes("timeout") || msg.includes("gave up")) return "timeout"
                return "other"
              }

              const hostFile = codexHostRecordsPath(ctx.pluginData, setup.session)
              const snapshot = (label: string) =>
                tracePositions(
                  hostFile,
                  setup.session,
                  label,
                  obs.attemptedRegistrations(),
                  obs.registrations(),
                  obs.denied(),
                )
              snapshot("before")
              const releaseRegs = obs.attemptedRegistrations()
              const releaseAlive = tui.child.exitCode === null
              try {
                await relay.hold(send).release()
                snapshot("released")
                console.log(
                  "RETENTION_RELAY",
                  "codex",
                  round,
                  "release",
                  "ack",
                  "alive",
                  releaseAlive,
                  "regs",
                  releaseRegs,
                )
              } catch (releaseErr) {
                const reason = relayReason(releaseErr)
                console.log(
                  "RETENTION_RELAY",
                  "codex",
                  round,
                  "release",
                  reason,
                  "alive",
                  tui.child.exitCode === null,
                  "exitCode",
                  tui.child.exitCode,
                  "regs",
                  obs.attemptedRegistrations(),
                )
                throw releaseErr
              }
              await waitingItem(setup.session, send)
              snapshot("inbox")
              firstReplyGate.resolve()

              async function turnComplete() {
                tui.running()
                if (issuedReply === "") return undefined
                const buf = await readFile(transcript)
                return parseTurnCompletion(buf, turnStartOffset, roundPrompt, issuedReply)
              }
              await until("current-turn completion", turnComplete)
              snapshot("turn")
              const turn = await turnComplete()
              const turnBuf = await readFile(transcript)
              const turnData = turnBuf.subarray(turnStartOffset).toString("utf8")
              const offsetNotices = countDisplayedGapNotices(turnData)
              const responsesAtCompletion = ctx.responses.length
              const round2Responses = responsesAtCompletion - responsesBeforeTurn
              const additionalAfterBound = round2Responses - modelCalls
              console.log(
                "RETENTION_COMPLETION",
                "codex",
                round,
                "turnOk",
                turn !== undefined,
                "noticeSeen",
                Number(noticeSeen),
                "offsetNotices",
                offsetNotices,
                "modelCalls",
                modelCalls,
                "echo",
                issuedReply.length,
                "from",
                tui.from,
                "responses",
                responsesAtCompletion,
                "round2Responses",
                round2Responses,
                "additionalAfterBound",
                additionalAfterBound,
                "session",
                firstAttemptSession === setup.session,
              )
              expect(turn).toBeDefined()
              expect(noticeSeen).toBe(true)
              expect(offsetNotices).toBe(1)
              const requestsBefore = ctx.requests.length
              const noticesBefore = await gapNoticeCount(transcript)
              const attemptedBefore = obs.attemptedRegistrations()
              const aliveBefore = tui.child.exitCode === null
              expect(aliveBefore).toBe(true)

              for (const label of ["tick1", "tick2"] as const) {
                const preAlive = tui.child.exitCode === null
                const preRegs = obs.attemptedRegistrations()
                try {
                  await relay.tick()
                  snapshot(label)
                  console.log(
                    "RETENTION_RELAY",
                    "codex",
                    round,
                    label,
                    "ack",
                    "alive",
                    preAlive,
                    "regs",
                    preRegs,
                  )
                } catch (tickErr) {
                  const reason = relayReason(tickErr)
                  console.log(
                    "RETENTION_RELAY",
                    "codex",
                    round,
                    label,
                    reason,
                    "alive",
                    tui.child.exitCode === null,
                    "exitCode",
                    tui.child.exitCode,
                    "regs",
                    obs.attemptedRegistrations(),
                  )
                  throw tickErr
                }
              }

              await until("heartbeat subscribe after idle ticks", () =>
                obs.attemptedRegistrations() > attemptedBefore ? true : undefined,
              )
              snapshot("heartbeat")
              await waitForSavedPosition(hostFile, setup.session, 100)

              const aliveAfter = tui.child.exitCode === null
              const requestsAfter = ctx.requests.length
              const noticesAfter = await gapNoticeCount(transcript)

              expect(aliveAfter).toBe(true)
              const idleDelta = requestsAfter - requestsBefore
              const noticeDelta = noticesAfter - noticesBefore
              const responsesAfter = ctx.responses.length
              const idleResponses = responsesAfter - responsesAtCompletion
              if (idleDelta !== 0 || noticeDelta !== 0) {
                const idleRequests = ctx.requests.slice(requestsBefore)
                const kinds: Record<string, number> = {}
                let waitTools = 0
                for (const req of idleRequests) {
                  const inp = Array.isArray(req["input"]) ? (req["input"] as unknown[]) : []
                  for (const it of inp) {
                    const t =
                      typeof it === "object" && it !== null
                        ? (it as Record<string, unknown>)["type"]
                        : "unknown"
                    const k = typeof t === "string" ? t : "unknown"
                    kinds[k] = (kinds[k] ?? 0) + 1
                    if (
                      k === "function_call_output" &&
                      typeof (it as Record<string, unknown>)["output"] === "string" &&
                      ((it as Record<string, unknown>)["output"] as string).includes("gap-wait")
                    )
                      waitTools++
                  }
                }
                console.log(
                  "RETENTION_IDLE_DIAG",
                  "codex",
                  round,
                  "delta",
                  idleDelta,
                  "noticeDelta",
                  noticeDelta,
                  "kinds",
                  JSON.stringify(kinds),
                  "waitTools",
                  waitTools,
                  "idleResponses",
                  idleResponses,
                  "noticeSeen",
                  noticeSeen,
                )
              }
              expect(idleDelta).toBe(0)
              expect(noticeDelta).toBe(0)
              expect(idleResponses).toBe(0)
              console.log(
                "RETENTION_LIVE",
                "codex",
                round,
                aliveBefore,
                aliveAfter,
                idleDelta,
                noticeDelta,
              )

              snapshot("read")
              const relayPos = await readHostRelayPosition(
                hostFile,
                setup.session,
                setup.session,
                "standin-stream",
              )
              const resumeSeq = relayPos?.sequence ?? -1
              console.log(
                "RETENTION_RESUME",
                "codex",
                round,
                resumeSeq,
                "source",
                relayPos !== undefined ? "host_record" : "absent",
              )

              const decoyPos = await readHostRelayPosition(
                hostFile,
                `decoy-${setup.session}`,
                `decoy-${setup.session}`,
                "standin-stream",
              )
              expect(decoyPos).toBeUndefined()
              const badJournal = await readHostRelayPosition(
                hostFile,
                setup.session,
                `wrong-${setup.session}`,
                "standin-stream",
              )
              expect(badJournal).toBeUndefined()

              const badStream = await readHostRelayPosition(
                hostFile,
                setup.session,
                setup.session,
                "other-stream",
              )
              expect(badStream).toBeUndefined()

              const subResume = obs.firstResumeSeq()
              console.log("RETENTION_SUBSCRIPTION_RESUME", "codex", round, subResume)
              round2StoredId = await hostStoredGapId(hostFile)
              const gapRec = await readHostGapRecord(hostFile)
              round2GapRecord = gapRec
              const transcriptText = await readFile(transcript, "utf8")
              round2CardMarks = readGapNoticeCardMarks(transcriptText)
              verifyGapCardIdentity(
                round2CardMarks,
                setup.session,
                gapRec.gapId,
                gapRec.detail,
                gapRec.secret,
              )
              expect(() =>
                verifyGapCardIdentity(
                  round2CardMarks,
                  `decoy-${setup.session}`,
                  gapRec.gapId,
                  gapRec.detail,
                  gapRec.secret,
                ),
              ).toThrow("IDENTITY_MISMATCH")
              expect(noticesAfter).toBe(1)

              console.log(
                "RETENTION_NOTICE",
                "codex",
                round,
                "stored",
                round2StoredId,
                "marks",
                round2CardMarks.length,
                noticesAfter,
              )

              await until("503 denial on confirmed_gap", () =>
                obs.denied() > 0 ? true : undefined,
              )

              expect(obs.denied()).toBeGreaterThan(0)
              expect(obs.attemptedConfirmation()).toBe(true)
              expect(obs.confirmed()).toBe(false)
              expect(obs.acknowledged()).toBe(false)

              console.log(
                "RETENTION_REGISTER",
                "codex",
                round,
                "attempted",
                obs.attemptedRegistrations(),
                "successful",
                obs.registrations(),
                "denied",
                obs.denied(),
              )

              const beforeClose = ctx.requests.length
              snapshot("closing")
              const owner = writer(ctx.codexHome, setup.session)
              const closed = await tui.stop()
              snapshot("closed")
              await afterClose(
                ctx.codexHome,
                setup.session,
                tui.child.pid,
                owner,
                binary(),
                ctx.work,
                setup.env,
              )
              expect(resumeSeq).toBe(100)
              console.log(
                "RETENTION_CLOSE",
                "codex",
                round,
                "code",
                closed,
                "requests",
                ctx.requests.length - beforeClose,
              )
              expect(closed).toBe(0)
              expect(ctx.requests.length).toBe(beforeClose)
              expect(obs.acknowledged()).toBe(false)
            } finally {
              firstReplyGate.resolve()
            }
          } else {
            const subscribed = Promise.withResolvers<void>()
            ctx.respond = async (body) => {
              await subscribed.promise
              if (round > 1) {
                await until("gap acknowledgment on restart", () =>
                  obs.observed() ? true : undefined,
                )
              }
              return ctx.answer(body)
            }

            const child = setup.start(`Private check ${round}`, round > 1)
            let transcript: string
            let turnStartOffset: number
            try {
              const record = await child.record()
              transcript = record.transcript_path as string
              if (round === 1) round1Transcript = transcript
              turnStartOffset = await transcriptOffset(transcript)
              await until("positive subscription", () => {
                const exit = endOf(child.child)
                if (exit !== null) throw new Error(`Codex exited before subscribing (${exit})`)
                return obs.seen() ? true : undefined
              })
            } finally {
              console.log(
                "RETENTION_START",
                "codex",
                round,
                "attempted",
                obs.attemptedRegistrations(),
                "registered",
                obs.registrations(),
                "denied",
                obs.denied(),
                "seen",
                obs.seen(),
                "alive",
                endOf(child.child) === null,
              )
              subscribed.resolve()
            }

            const exitCode = await child.end()
            expect(exitCode).toBe(0)

            const completed = await hasGenuineTaskComplete(transcript, turnStartOffset)
            expect(completed).toBe(true)

            console.log(
              "RETENTION_COMPLETION",
              "codex",
              round,
              exitCode,
              completed ? "task_complete" : "none",
            )

            if (round === 3) {
              const hostFile3 = codexHostRecordsPath(ctx.pluginData, setup.session)
              const relayPos3 = await readHostRelayPosition(
                hostFile3,
                setup.session,
                setup.session,
                "standin-stream",
              )
              const resumeSeq3 = relayPos3?.sequence ?? -1
              console.log(
                "RETENTION_RESUME",
                "codex",
                round,
                resumeSeq3,
                "source",
                relayPos3 !== undefined ? "host_record" : "absent",
              )

              const attemptResume = obs.firstAttemptResumeSeq()
              expect(attemptResume).toBe(100)

              const registrationResume = obs.firstResumeSeq()
              expect(registrationResume).toBe(100)

              const round3Stored = await hostStoredGapId(hostFile3)
              expect(round3Stored).toBe(round2StoredId)
              const transcriptText = await readFile(transcript, "utf8")
              const round3Marks = readGapNoticeCardMarks(transcriptText)
              expect(round3Marks).toEqual(round2CardMarks)
              if (round2GapRecord === undefined) throw new Error("round2GapRecord missing")
              verifyGapCardIdentity(
                round3Marks,
                setup.session,
                round2GapRecord.gapId,
                round2GapRecord.detail,
                round2GapRecord.secret,
              )

              const noticeCount = await gapNoticeCount(transcript)
              expect(noticeCount).toBe(1)

              console.log(
                "RETENTION_NOTICE",
                "codex",
                round,
                "stored",
                round3Stored,
                "marks",
                round3Marks.length,
                noticeCount,
              )

              expect(obs.confirmed()).toBe(true)
              expect(obs.acknowledged()).toBe(true)
              expect(obs.confirmsGapInAttempt()).toBe(true)

              console.log(
                "RETENTION_REGISTER",
                "codex",
                round,
                "attempted",
                obs.attemptedRegistrations(),
                "successful",
                obs.registrations(),
                "denied",
                obs.denied(),
                "confirmed",
                obs.confirmed(),
                "acknowledged",
                obs.acknowledged(),
              )
            }
          }
        }
      },
      WAIT_MS * 3,
    )
  })
})
