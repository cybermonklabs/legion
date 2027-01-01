import { afterAll, afterEach, describe, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { mkdir, readFile, rm } from "node:fs/promises"
import { join, resolve } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { settled, until } from "@legion/test-fixtures/wait"
import { resolveModSocketPath } from "../hooks/mod-protocol"
import { MOD_POLL_HOLD_VARIABLE } from "../src/mod-link"
import { buildPlugin } from "./plugin-build"
import {
  type Cleanup,
  type ReferenceRoutes,
  personMessage,
  referenceNats,
  referenceRoutes,
  recordReferenceEvidence,
} from "./real-answers-harness"
import { type Block, messageStream } from "./retention-claude-stream"
import { flooredRelay } from "./retention-relay-harness"
import { countText, noticeCopies } from "./retention-request-copies"
import { writtenRow } from "../src/claude-rows"
import {
  countDisplayedGapNotices,
  hostStoredGapId,
  readGapNoticeCardMarks,
  readHostGapRecord,
  readHostRelayPosition,
  verifyGapCardIdentity,
  waitForSavedPosition,
} from "./retention-codex-setup"

const claude = process.env["LEGION_TEST_CLAUDE"]
const onActions = process.env["GITHUB_ACTIONS"] === "true"
const skipped = claude === undefined && !onActions
const binary = (): string => {
  if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
  return claude
}

const releasedPlugin = process.env["LEGION_TEST_CLAUDE_PLUGIN_DIR"]
const WAIT_MS = 60_000

function claudeHostRecordsPath(configDir: string, sessionId: string): string {
  return resolve(configDir, `envoy-host-records-${sessionId}.ndjson`)
}

interface Seen {
  readonly index: number
  readonly path: string
  readonly body: Record<string, unknown>
}

function carries(request: Seen, text: string): boolean {
  return countText(request, text) > 0
}

interface ObservableSetup {
  routes: { respond: (request: Request) => Response | Promise<Response> }
  session: string
}

interface AttemptRecord {
  readonly round: number
  readonly sessionId: string
  readonly confirmGap: { stream_id: string; sequence: number } | undefined
  readonly confirmsGap: boolean
  readonly resumeSeq: number
  readonly denied: boolean
}

interface SuccessRecord {
  readonly id: string
  readonly round: number
  readonly same: boolean
  readonly entry: Record<string, unknown>
  readonly confirm: boolean
  readonly injected: boolean
  readonly resumeSeq: number
}

function observeConsumer(setup: ObservableSetup) {
  const original = setup.routes.respond
  let round = 1
  const attempts: AttemptRecord[] = []
  const successes: SuccessRecord[] = []
  let acked = false
  let denied = 0

  setup.routes.respond = async (request: Request) => {
    if (new URL(request.url).pathname !== "/v1/interests/subscribe") return original(request)
    const payload = (await request.clone().json()) as Record<string, unknown>
    const delivery = (payload["delivery"] ?? {}) as Record<string, unknown>
    const confirmedGap = (delivery["confirmed_gap"] ?? {}) as Record<string, unknown>
    const resume = (delivery["resume"] ?? {}) as Record<string, unknown>
    const resumeSeq = typeof resume["seq"] === "number" ? resume["seq"] : -1
    const hasConfirmedGap =
      typeof confirmedGap["stream_id"] === "string" && typeof confirmedGap["sequence"] === "number"
    const confirmsGapFlag = delivery["confirms_gap"] === true
    const sessionId = payload["session_id"] as string
    const isDenied =
      round === 2 &&
      sessionId === setup.session &&
      confirmedGap["stream_id"] === "standin-stream" &&
      confirmedGap["sequence"] === 1
    attempts.push({
      round,
      sessionId,
      confirmGap: hasConfirmedGap
        ? {
            stream_id: confirmedGap["stream_id"] as string,
            sequence: confirmedGap["sequence"] as number,
          }
        : undefined,
      confirmsGap: confirmsGapFlag,
      resumeSeq,
      denied: isDenied,
    })
    if (isDenied) {
      denied++
      return Response.json(
        { code: "temporarily_unavailable", error: "temporary registration failure" },
        { status: 503 },
      )
    }
    const reply = await original(request)
    const body = (await reply.json()) as Record<string, unknown>
    const key = { stream_id: "standin-stream", sequence: 1 }
    const responseDelivery = (body["delivery"] ?? {}) as Record<string, unknown>
    const same =
      payload["session_id"] === setup.session && responseDelivery["stream_id"] === key.stream_id
    const confirm = confirmedGap["stream_id"] === key.stream_id && confirmedGap["sequence"] === 1
    if (confirm && same && reply.ok) acked = true
    const injected =
      same && round >= 2 && !acked && (round === 2 || delivery["confirms_gap"] === true)
    if (same) (body["delivery"] as Record<string, unknown>)["consumer_start"] = round === 1 ? 1 : 2
    if (injected) {
      ;(body["delivery"] as Record<string, unknown>)["gap"] = true
      if (delivery["confirms_gap"] === true)
        (body["delivery"] as Record<string, unknown>)["gap_key"] = key
    }
    if (reply.ok)
      successes.push({ id: sessionId, round, same, entry: delivery, confirm, injected, resumeSeq })
    const h = new Headers(reply.headers)
    h.delete("content-length")
    return Response.json(body, { status: reply.status, headers: h })
  }

  return {
    arm(n: number) {
      round = n
    },
    seen(): boolean {
      return successes.some((i) => i.round === round && i.same)
    },
    denied(): number {
      return denied
    },
    attemptedConfirmation(): boolean {
      return attempts.some(
        (a) =>
          a.round === round &&
          a.sessionId === setup.session &&
          a.confirmGap !== undefined &&
          a.confirmGap.stream_id === "standin-stream" &&
          a.confirmGap.sequence === 1,
      )
    },
    confirmed(): boolean {
      return successes.some((i) => i.round === round && i.same && i.confirm)
    },
    acknowledged(): boolean {
      return acked
    },
    registrations(): number {
      return successes.filter((i) => i.round === round && i.same).length
    },
    attemptedRegistrations(): number {
      return attempts.filter((a) => a.round === round && a.sessionId === setup.session).length
    },
    firstAttemptResumeSeq(): number {
      const first = attempts.find((a) => a.round === round && a.sessionId === setup.session)
      return first?.resumeSeq ?? -1
    },
    firstResumeSeq(): number {
      const first = successes.find((i) => i.round === round && i.same)
      return first?.resumeSeq ?? -1
    },
    firstSessionId(): string | undefined {
      return attempts.find((a) => a.round === round && a.sessionId === setup.session)?.sessionId
    },
    confirmsGapInAttempt(): boolean {
      return attempts.some(
        (a) => a.round === round && a.sessionId === setup.session && a.confirmsGap,
      )
    },
    observed(): boolean {
      return round === 2 ? denied > 0 : acked
    },
  }
}
const cleanup: Cleanup = []
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step()
}, 150_000)

const ROOT_PREFIX = "claude-retention-live"
const pluginDir = join(
  process.env["TMPDIR"] ?? "/tmp",
  `retention-claude-live-plugin-${Date.now()}`,
)

afterAll(async () => {
  if (releasedPlugin === undefined) {
    await rm(pluginDir, { recursive: true, force: true }).catch(() => undefined)
  }
})

function countGapNotices(transcriptText: string): number {
  return countDisplayedGapNotices(transcriptText)
}

function countRequestContent(transcriptText: string): number {
  let count = 0
  for (const line of transcriptText.split("\n")) {
    if (line.length === 0 || !line.includes("messages may be missing")) continue
    try {
      const parsed = JSON.parse(line) as Record<string, unknown>
      if (parsed["type"] === "api-request-blob" || parsed["type"] === "event_msg") count++
    } catch {}
  }
  return count
}

describe.skipIf(skipped)("over NATS", () => {
  const natsUrl = referenceNats(skipped)

  interface RealClaudeSetup {
    readonly session: string
    readonly standin: {
      readonly base: string
      readonly messages: Seen[]
      respond: ((request: Seen) => readonly Block[] | Promise<readonly Block[]>) | undefined
      reference: ReferenceRoutes | undefined
    }
    readonly work: string
    readonly env: Record<string, string>
    readonly root: string
    readonly pluginData: string
    readonly routes: ReferenceRoutes
  }

  async function realSetUp(): Promise<RealClaudeSetup> {
    const tmpRoot = socketRoot(
      "retention-claude-live mod sockets",
      (root) =>
        resolveModSocketPath("scratch", {
          CLAUDE_CONFIG_DIR: join(root, `${ROOT_PREFIX}-${"X".repeat(13)}`, "claude"),
        }).refusal,
    )
    const root = join(tmpRoot, `${ROOT_PREFIX}-${Date.now()}`)
    const [home, config, work, state] = ["home", "claude", "work", "state"].map((name) =>
      join(root, name),
    )
    for (const d of [home, config, work, state]) await mkdir(d as string, { recursive: true })
    const session = randomUUID()

    let served = 0
    const messages: Seen[] = []
    let respondFn: ((r: Seen) => readonly Block[] | Promise<readonly Block[]>) | undefined
    let routesFn: ReferenceRoutes | undefined

    const reply = (request: Seen): readonly Block[] => {
      const msgs = Array.isArray(request.body["messages"]) ? request.body["messages"] : []
      const isCompaction = msgs.some((m: unknown): boolean => {
        if (typeof m !== "object" || m === null || !("content" in m)) return false
        const c = m.content
        return typeof c === "string" && c.includes("Respond with TEXT ONLY")
      })
      if (isCompaction) {
        return [
          {
            type: "text",
            text: "<analysis>Short.</analysis>\n<summary>SUMMARY</summary>",
          },
        ]
      }
      return [{ type: "text", text: "Noted." }]
    }

    const server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      async fetch(request) {
        const index = served++
        const url = new URL(request.url)
        if (url.pathname === "/v1/messages") {
          const { body, refusal } = await readStandinBody(request)
          if (refusal !== undefined) return refusal
          const seen: Seen = { index, path: url.pathname, body }
          messages.push(seen)
          recordReferenceEvidence("claude", {
            kind: "provider-request",
            ...seen,
          })
          const blocks = await (respondFn?.(seen) ?? reply(seen))
          if (seen.body["stream"] !== true) {
            return Response.json({
              id: `msg_${index}`,
              type: "message",
              role: "assistant",
              model: seen.body["model"],
              content: blocks,
              stop_reason: "end_turn",
              stop_sequence: null,
              usage: { input_tokens: 5, output_tokens: 1 },
            })
          }
          return new Response(messageStream(blocks, `msg_${index}`), {
            headers: {
              "content-type": "text/event-stream",
            },
          })
        }
        if (routesFn !== undefined) return routesFn.respond(request)
        if (url.pathname.endsWith("/answers")) {
          return Response.json({
            session_id: session,
            since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
            total: 0,
            items: [],
          })
        }
        if (url.pathname === "/api/v1/asks/open") {
          return Response.json({
            session_id: session,
            as_of: new Date().toISOString(),
            opened_since: false,
            count: 0,
            waiting_on_human: 0,
            waiting_on_agent: 0,
            asks: [],
          })
        }
        return new Response("not found", { status: 404 })
      },
    })
    cleanup.push(async () => {
      await server.stop(true)
    })

    const routes = referenceRoutes(() => session, work as string, cleanup)
    routesFn = routes

    if (releasedPlugin === undefined) {
      buildPlugin(pluginDir)
    }

    const env: Record<string, string> = {
      PATH: process.env["PATH"] ?? "",
      HOME: home as string,
      CLAUDE_CONFIG_DIR: config as string,
      ANTHROPIC_BASE_URL: server.url.origin,
      ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_STATE_DIR: state as string,
      ENVOY_URL: server.url.origin,
      ENVOY_NATS_URL: natsUrl(),
      [MOD_POLL_HOLD_VARIABLE]: "250",
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    }

    return {
      session,
      standin: {
        base: server.url.origin,
        messages,
        get respond() {
          return respondFn
        },
        set respond(fn) {
          respondFn = fn
        },
        get reference() {
          return routesFn
        },
        set reference(fn) {
          routesFn = fn
        },
      },
      work: work as string,
      env,
      root,
      pluginData: join(config as string, "plugins", "data", "claude-envoy-inline"),
      routes,
    }
  }

  async function transcriptOf(setup: RealClaudeSetup): Promise<string> {
    return until("Claude's real transcript", async () => {
      for await (const file of new Bun.Glob("projects/**/*.jsonl").scan(
        setup.env["CLAUDE_CONFIG_DIR"],
      )) {
        if (file.endsWith(`/${setup.session}.jsonl`))
          return join(setup.env["CLAUDE_CONFIG_DIR"] as string, file)
      }
      return undefined
    })
  }

  async function modConnected(setup: RealClaudeSetup, from = 0) {
    await until("the actual mod's delivery-capability registration", () =>
      setup.routes.requests.find(
        (r) =>
          r.index > from &&
          r.path === "/v1/interests/subscribe" &&
          r.body["session_id"] === setup.session &&
          Array.isArray(r.body["capabilities"]) &&
          (r.body["capabilities"] as string[]).includes("btw"),
      ),
    )
  }

  function streamSession(
    setup: {
      readonly work: string
      readonly env: Record<string, string>
    },
    args: readonly string[],
  ): {
    readonly turn: (text: string) => Promise<void>
    readonly end: () => Promise<number>
    readonly alive: () => boolean
  } {
    const pluginPath = releasedPlugin ?? pluginDir
    const run = Bun.spawn(
      [
        binary(),
        "--plugin-dir",
        pluginPath,
        "--permission-mode",
        "plan",
        "--allowed-tools",
        "Bash",
        "-p",
        "--input-format",
        "stream-json",
        "--output-format",
        "stream-json",
        "--verbose",
        "--replay-user-messages",
        ...args,
      ],
      {
        cwd: setup.work,
        env: setup.env,
        stdin: "pipe",
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    cleanup.push(async () => {
      run.kill()
      await run.exited
    })
    const lines: string[] = []
    const results: Record<string, unknown>[] = []
    const waiting = new Set<() => void>()
    const reading = (async () => {
      const decoder = new TextDecoder()
      let buffered = ""
      for await (const chunk of run.stdout) {
        buffered += decoder.decode(chunk, { stream: true })
        for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
          const line = buffered.slice(0, end)
          buffered = buffered.slice(end + 1)
          lines.push(line)
          let parsed: unknown
          try {
            parsed = JSON.parse(line)
          } catch {
            continue
          }
          if (typeof parsed === "object" && parsed !== null && "type" in parsed) {
            if (parsed.type === "result") {
              results.push(parsed as Record<string, unknown>)
              for (const check of waiting) check()
            }
          }
        }
      }
    })()
    let stderrText = ""
    const stderrDecoder = new TextDecoder()
    const stderrReader = run.stderr.getReader()
    const stderrEnded = (async () => {
      for (let chunk = await stderrReader.read(); !chunk.done; chunk = await stderrReader.read()) {
        stderrText += stderrDecoder.decode(chunk.value, { stream: true })
      }
      stderrText += stderrDecoder.decode()
      return stderrText
    })()
    const output = () => `stdout:\n${lines.join("\n")}\nstderr: ${stderrText}`
    return {
      alive: () => run.exitCode === null,
      async turn(text) {
        const id = randomUUID()
        const ownResult = () =>
          results.find(
            (r) =>
              r["user_message_uuid"] === id ||
              (Array.isArray(r["user_message_uuids"]) &&
                (r["user_message_uuids"] as string[]).includes(id)),
          )
        const input = {
          type: "user",
          uuid: id,
          message: {
            role: "user",
            content: [{ type: "text", text }],
          },
        }
        run.stdin.write(`${JSON.stringify(input)}\n`)
        run.stdin.flush()
        const { promise: done, resolve: settleDone } = Promise.withResolvers<void>()
        waiting.add(() => {
          if (ownResult() !== undefined) settleDone()
        })
        let outcome: "done" | "exited"
        try {
          outcome = await settled(
            `Claude's turn for ${JSON.stringify(text)}`,
            Promise.race([
              done.then(() => "done" as const),
              run.exited.then(() => "exited" as const),
            ]),
          )
        } catch (error) {
          throw new Error(
            `${error instanceof Error ? error.message : String(error)}\n${output()}`,
            { cause: error },
          )
        }
        if (outcome !== "done" && ownResult() === undefined) {
          throw new Error(
            `claude ended no turn for ${JSON.stringify(text)} (${outcome})\n${output()}`,
          )
        }
        if (ownResult()?.["is_error"] !== false) {
          throw new Error(`the turn for ${JSON.stringify(text)} failed\n${output()}`)
        }
      },
      async end(): Promise<number> {
        run.stdin.end()
        let exitCode: number
        try {
          exitCode = await settled("claude's exit after its input ended", run.exited)
          await settled("claude stdout and stderr", Promise.all([reading, stderrEnded]))
        } catch (error) {
          throw new Error(
            `${error instanceof Error ? error.message : String(error)}\n${output()}`,
            { cause: error },
          )
        }
        return exitCode
      },
    }
  }

  function workUntilRead(
    barrier: string,
    sent: Promise<void>,
    bodies: readonly string[],
  ): (request: Seen) => Promise<readonly Block[]> {
    return async (request) => {
      if (!carries(request, barrier)) return [{ type: "text", text: "Noted." }]
      await sent
      return bodies.every((body) => carries(request, body))
        ? [{ type: "text", text: "Read." }]
        : [
            {
              type: "tool_use",
              name: "Bash",
              input: {
                command: "true",
                description: "Go on",
              },
            },
          ]
    }
  }

  test(
    "private retention Claude live session",
    async () => {
      useRowGuard(WAIT_MS * 3)
      const setup = await realSetUp()
      const obs = observeConsumer(setup as unknown as ObservableSetup)

      let round2StoredId = ""
      let round2CardMarks: readonly string[] = []
      let round2GapRecord:
        | { readonly gapId: string; readonly detail: string; readonly secret: string }
        | undefined

      for (const round of [1, 2, 3]) {
        obs.arm(round)
        const cut = setup.routes.requests.length
        const n = setup.standin.messages.length
        const child = streamSession(setup, [
          round === 1 ? "--session-id" : "--resume",
          setup.session,
        ])

        if (round === 2) {
          const sent = Promise.withResolvers<void>()
          cleanup.push(async () => sent.resolve())
          const send = personMessage("POST-GAP-CAUSAL-CLAUDE")
          setup.routes.register(send)
          const relay = await flooredRelay(setup.session, cleanup, natsUrl(), 99)
          const prompt = `Private check ${round}`
          setup.standin.respond = workUntilRead(prompt, sent.promise, [
            send.body,
            "messages may be missing",
          ])
          const turn = child.turn(prompt)
          await until("positive subscription", () => (obs.seen() ? true : undefined))
          await modConnected(setup, cut)

          const firstSession = obs.firstSessionId()
          expect(firstSession).toBe(setup.session)

          await until("held model", () =>
            setup.standin.messages.slice(n).find((q) => carries(q, prompt)),
          )
          await relay.hold(send).release()
          sent.resolve()
          await turn
          setup.standin.respond = undefined

          const received = setup.standin.messages.slice(n).some((q) => carries(q, send.body))
          expect(received).toBe(true)

          const transcript = await transcriptOf(setup)
          const transcriptBefore = await readFile(transcript, "utf8")
          const requestsBefore = setup.standin.messages.length
          const noticesBefore = countGapNotices(transcriptBefore)
          const attemptedBefore = obs.attemptedRegistrations()
          const deniedBefore = obs.denied()
          const aliveBefore = child.alive()
          expect(aliveBefore).toBe(true)

          await relay.tick()
          await relay.tick()
          await until("heartbeat subscribe after idle ticks", () =>
            obs.attemptedRegistrations() > attemptedBefore ? true : undefined,
          )
          const configDir = setup.env["CLAUDE_CONFIG_DIR"] as string
          const hostFile = claudeHostRecordsPath(configDir, setup.session)
          await waitForSavedPosition(hostFile, setup.session, 100)
          const aliveAfter = child.alive()
          const requestsAfter = setup.standin.messages.length
          const transcriptAfter = await readFile(transcript, "utf8")
          const noticesAfter = countGapNotices(transcriptAfter)

          expect(aliveAfter).toBe(true)
          expect(requestsAfter - requestsBefore).toBe(0)
          expect(noticesAfter - noticesBefore).toBe(0)

          expect(obs.denied()).toBeGreaterThan(deniedBefore)
          expect(obs.acknowledged()).toBe(false)
          console.log(
            "RETENTION_IDLE_DENIAL",
            "claude",
            round,
            "attemptedBefore",
            attemptedBefore,
            "attemptedAfter",
            obs.attemptedRegistrations(),
            "deniedBefore",
            deniedBefore,
            "deniedAfter",
            obs.denied(),
          )

          console.log(
            "RETENTION_LIVE",
            "claude",
            round,
            aliveBefore,
            aliveAfter,
            requestsAfter - requestsBefore,
            noticesAfter - noticesBefore,
          )

          const tLines = transcriptAfter.split("\n").filter(Boolean)
          const typeCounts: Record<string, number> = {}
          const shapeCounts: Record<string, number> = {}
          let noticeDisplayCount = 0
          for (const tl of tLines) {
            if (!tl.includes("messages may be missing")) continue
            let pr: Record<string, unknown>
            try {
              pr = JSON.parse(tl)
            } catch {
              typeCounts["parse_error"] = (typeCounts["parse_error"] ?? 0) + 1
              continue
            }
            const tk = typeof pr["type"] === "string" ? pr["type"] : "no_type"
            typeCounts[tk] = (typeCounts[tk] ?? 0) + 1
            const msg = pr["message"]
            if (typeof msg === "object" && msg !== null) {
              const c = (msg as Record<string, unknown>)["content"]
              const cs =
                c === undefined
                  ? "undef"
                  : typeof c === "string"
                    ? "str"
                    : Array.isArray(c)
                      ? "arr"
                      : typeof c
              shapeCounts[`${tk}/${cs}`] = (shapeCounts[`${tk}/${cs}`] ?? 0) + 1
            } else {
              shapeCounts[`${tk}/no_msg`] = (shapeCounts[`${tk}/no_msg`] ?? 0) + 1
            }
            if (pr["type"] === "user") {
              const mc =
                typeof msg === "object" && msg !== null
                  ? (msg as Record<string, unknown>)["content"]
                  : undefined
              if (typeof mc === "string" && mc.includes("messages may be missing"))
                noticeDisplayCount++
            } else if (pr["type"] === "attachment") {
              if (pr["isCompactSummary"] !== true && pr["isMeta"] !== true) {
                const written = writtenRow(pr)
                if (written !== undefined && written.plugin === "claude-envoy" && !written.isHeld)
                  noticeDisplayCount++
              }
            } else if (pr["type"] === "response_item") noticeDisplayCount++
          }
          const copies = noticeCopies(setup.standin.messages.slice(n))
          console.log("CLAUDE_NOTICE_COPIES", round, copies.join(","))
          expect(copies).toContain(1)
          expect(copies.every((count) => count <= 1)).toBe(true)
          console.log(
            "RETENTION_BOUNDARY",
            "claude",
            round,
            "display",
            noticeDisplayCount,
            "displayedNotices",
            countGapNotices(transcriptAfter),
            "requestContent",
            countRequestContent(transcriptAfter),
            "types",
            JSON.stringify(typeCounts),
            "shapes",
            JSON.stringify(shapeCounts),
          )

          round2StoredId = await hostStoredGapId(hostFile)
          const gapRec = await readHostGapRecord(hostFile)
          round2GapRecord = gapRec
          round2CardMarks = readGapNoticeCardMarks(transcriptAfter)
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
            "claude",
            round,
            "stored",
            round2StoredId,
            "marks",
            round2CardMarks.length,
            noticesAfter,
          )

          const relayPos = await readHostRelayPosition(
            hostFile,
            setup.session,
            setup.session,
            "standin-stream",
          )
          const resumeSeq = relayPos?.sequence ?? -1
          console.log(
            "RETENTION_RESUME",
            "claude",
            round,
            resumeSeq,
            "source",
            relayPos !== undefined ? "host_record" : "absent",
          )
          expect(resumeSeq).toBe(100)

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

          const subscriptionResume = obs.firstResumeSeq()
          console.log("RETENTION_SUBSCRIPTION_RESUME", "claude", round, subscriptionResume)
          const attemptResume2 = obs.firstAttemptResumeSeq()
          expect(attemptResume2).toBeGreaterThanOrEqual(0)

          expect(obs.denied()).toBeGreaterThan(0)
          expect(obs.attemptedConfirmation()).toBe(true)
          expect(obs.confirmed()).toBe(false)
          expect(obs.acknowledged()).toBe(false)
          console.log(
            "RETENTION_REGISTER",
            "claude",
            round,
            "denied",
            obs.denied(),
            "attemptedConfirm",
            obs.attemptedConfirmation(),
            "confirmed",
            obs.confirmed(),
            "acknowledged",
            obs.acknowledged(),
            "registrations",
            obs.registrations(),
            "attempted",
            obs.attemptedRegistrations(),
          )

          const exitCode = await child.end()
          expect(exitCode).toBe(0)
          console.log("RETENTION_COMPLETION", "claude", round, exitCode)
        } else {
          await child.turn(`Private check ${round}`)
          await modConnected(setup, cut)

          if (round === 3) {
            const transcript = await transcriptOf(setup)
            const transcriptText = await readFile(transcript, "utf8")

            const configDir3 = setup.env["CLAUDE_CONFIG_DIR"] as string
            const hostFile3 = claudeHostRecordsPath(configDir3, setup.session)
            const relayPos3 = await readHostRelayPosition(
              hostFile3,
              setup.session,
              setup.session,
              "standin-stream",
            )
            const resumeSeq3 = relayPos3?.sequence ?? -1
            console.log(
              "RETENTION_RESUME",
              "claude",
              round,
              resumeSeq3,
              "source",
              relayPos3 !== undefined ? "host_record" : "absent",
            )
            expect(resumeSeq3).toBe(100)

            const registrationResume = obs.firstResumeSeq()
            expect(registrationResume).toBe(100)
            const attemptResume = obs.firstAttemptResumeSeq()
            expect(attemptResume).toBe(100)

            const round3Stored = await hostStoredGapId(hostFile3)
            expect(round3Stored).toBe(round2StoredId)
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

            const copies = noticeCopies(setup.standin.messages.slice(n))
            console.log("CLAUDE_NOTICE_COPIES", round, copies.join(","))
            expect(copies.length).toBeGreaterThan(0)
            expect(copies.every((count) => count <= 1)).toBe(true)
            const noticeCount = countGapNotices(transcriptText)
            expect(noticeCount).toBe(1)

            console.log(
              "RETENTION_NOTICE",
              "claude",
              round,
              "stored",
              round3Stored,
              "marks",
              round3Marks.length,
              noticeCount,
            )

            expect(obs.confirmed()).toBe(true)
            expect(obs.acknowledged()).toBe(true)

            console.log(
              "RETENTION_REGISTER",
              "claude",
              round,
              "confirmed",
              obs.confirmed(),
              "acknowledged",
              obs.acknowledged(),
              "registrations",
              obs.registrations(),
            )
          }

          const exitCode = await child.end()
          expect(exitCode).toBe(0)
          console.log("RETENTION_COMPLETION", "claude", round, exitCode)
        }
      }
    },
    WAIT_MS * 3,
  )
})
