import { cpSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs"
import { readdir, readFile, stat } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { marksOf, readCardMarks } from "@legion/envoy-client/host/card-correlation"
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity"
import { runningBunFirst } from "@legion/test-fixtures/bun-child-environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { until } from "@legion/test-fixtures/wait"
import type { Server } from "bun"
import { writtenRow } from "../src/claude-rows"
import { processStartedLater } from "../src/codex/codex-process-reads"
import {
  type CodexSessionRecord,
  codexSessionRecordFile,
  readCodexSessionRecord,
  recordOfProcess,
  sharedCodexRecordFile,
} from "../src/codex/codex-session-record"
import { buildPlugin } from "./plugin-build"
import { recordReferenceEvidence } from "./real-answers-harness"
import { codexDisplayedCardTexts } from "./retention-turn-check"

export const WAIT_MS = 60_000
const MCP_STARTUP_SEC = WAIT_MS / 2000

export const endOf = (child: Pick<Bun.Subprocess, "exitCode" | "signalCode">) =>
  child.exitCode ?? child.signalCode

const MARKETPLACE_NAME = "legion-test"
const ENVOY_PLUGIN_ID = `codex-envoy@${MARKETPLACE_NAME}`
const EXPECTED_HOOK_COMMANDS: Record<string, number> = {
  sessionStart: 3,
  sessionEnd: 1,
  userPromptSubmit: 1,
  preToolUse: 1,
  postToolUse: 1,
  stop: 1,
}
const EXPECTED_HOOK_TOTAL = Object.values(EXPECTED_HOOK_COMMANDS).reduce((a, b) => a + b, 0)

export interface ModelRequest extends Record<string, unknown> {
  readonly input: readonly Record<string, unknown>[]
  readonly tools?: readonly Record<string, unknown>[]
}

export function codexResponse(id: string, items: Record<string, unknown>[]): Response {
  const events: Record<string, unknown>[] = [{ response: { id }, type: "response.created" }]
  for (const item of items) events.push({ item, type: "response.output_item.done" })
  events.push({
    response: {
      id,
      usage: {
        input_tokens: 100,
        input_tokens_details: { cached_tokens: 0 },
        output_tokens: 10,
        output_tokens_details: { reasoning_tokens: 0 },
        total_tokens: 110,
      },
    },
    type: "response.completed",
  })
  return new Response(
    events.map((e) => `event: ${e["type"]}\ndata: ${JSON.stringify(e)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } },
  )
}

export function toolCallItems(command: string, id: string): Record<string, unknown>[] {
  return [
    {
      arguments: JSON.stringify({ cmd: command }),
      call_id: `call_${id}`,
      id: `fc_${id}`,
      name: "exec_command",
      type: "function_call",
    },
  ]
}

export function finalMessageItems(index: number): Record<string, unknown>[] {
  return [
    {
      content: [{ annotations: [], text: `ECHO ${index}`, type: "output_text" }],
      id: `msg_${index}`,
      role: "assistant",
      status: "completed",
      type: "message",
    },
  ]
}

export interface ObservableSetup {
  routes: {
    respond: (request: Request) => Response | Promise<Response>
  }
  session: string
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

interface AttemptRecord {
  readonly id: string
  readonly round: number
  readonly sessionId: string
  readonly confirmGap: { readonly stream_id: string; readonly sequence: number } | undefined
  readonly confirmsGap: boolean
  readonly resumeSeq: number
  readonly denied: boolean
}

export function observeConsumer(setup: ObservableSetup) {
  const original = setup.routes.respond
  let round = 1
  const successes: SuccessRecord[] = []
  const attempts: AttemptRecord[] = []
  let acked = false
  let denied = 0

  setup.routes.respond = async (request: Request) => {
    if (new URL(request.url).pathname !== "/v1/interests/subscribe") return original(request)
    const payload = (await request.clone().json()) as Record<string, unknown>
    const deliveryField = (payload["delivery"] ?? {}) as Record<string, unknown>
    const confirmedGapField = (deliveryField["confirmed_gap"] ?? {}) as Record<string, unknown>
    const resume = (deliveryField["resume"] ?? {}) as Record<string, unknown>
    const resumeSeq = typeof resume["seq"] === "number" ? resume["seq"] : -1
    const hasConfirmedGap =
      typeof confirmedGapField["stream_id"] === "string" &&
      typeof confirmedGapField["sequence"] === "number"
    const confirmsGapFlag = deliveryField["confirms_gap"] === true
    const sessionId = payload["session_id"] as string

    const isDenied =
      round === 2 &&
      sessionId === setup.session &&
      confirmedGapField["stream_id"] === "standin-stream" &&
      confirmedGapField["sequence"] === 1

    attempts.push({
      id: `attempt-${attempts.length}`,
      round,
      sessionId,
      confirmGap: hasConfirmedGap
        ? {
            stream_id: confirmedGapField["stream_id"] as string,
            sequence: confirmedGapField["sequence"] as number,
          }
        : undefined,
      confirmsGap: confirmsGapFlag,
      resumeSeq,
      denied: isDenied,
    })

    if (isDenied) {
      denied++
      return Response.json(
        {
          code: "temporarily_unavailable",
          error: "temporary registration failure",
        },
        { status: 503 },
      )
    }
    const reply = await original(request)
    const body = (await reply.json()) as Record<string, unknown>
    const key = { stream_id: "standin-stream", sequence: 1 }
    const responseDelivery = (body["delivery"] ?? {}) as Record<string, unknown>
    const same =
      body["session_id"] === payload["session_id"] &&
      responseDelivery["stream_id"] === key.stream_id
    const confirm =
      confirmedGapField["stream_id"] === key.stream_id && confirmedGapField["sequence"] === 1
    if (confirm && same && reply.ok) acked = true
    const injected =
      same && round >= 2 && !acked && (round === 2 || deliveryField["confirms_gap"] === true)
    if (same) (body["delivery"] as Record<string, unknown>)["consumer_start"] = round === 1 ? 1 : 2
    if (injected) {
      ;(body["delivery"] as Record<string, unknown>)["gap"] = true
      if (deliveryField["confirms_gap"] === true)
        (body["delivery"] as Record<string, unknown>)["gap_key"] = key
    }
    successes.push({
      id: sessionId,
      round,
      same,
      entry: deliveryField,
      confirm,
      injected,
      resumeSeq,
    })
    const h = new Headers(reply.headers)
    h.delete("content-length")
    return Response.json(body, {
      status: reply.status,
      headers: h,
    })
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
    firstAttemptSessionId(): string | undefined {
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

export function countDisplayedGapNotices(transcriptText: string): number {
  let count = 0
  for (const line of transcriptText.split("\n")) {
    if (line.length === 0 || !line.includes("messages may be missing")) continue
    try {
      const parsed = JSON.parse(line)
      if (typeof parsed === "object" && parsed !== null)
        count += displayedCardTexts(parsed as Record<string, unknown>).length
    } catch {}
  }
  return count
}

export async function gapNoticeCount(transcript: string): Promise<number> {
  const text = await readFile(transcript, "utf8")
  return countDisplayedGapNotices(text)
}

function isGenuineTaskComplete(parsed: unknown): boolean {
  if (typeof parsed !== "object" || parsed === null) return false
  const line = parsed as Record<string, unknown>
  if (line["type"] !== "event_msg") return false
  const payload = line["payload"]
  if (typeof payload !== "object" || payload === null) return false
  const p = payload as Record<string, unknown>
  return (
    p["type"] === "task_complete" &&
    typeof p["turn_id"] === "string" &&
    p["turn_id"] !== "" &&
    (p["error"] === undefined || p["error"] === null)
  )
}

export async function hasGenuineTaskComplete(
  transcript: string,
  startOffset = 0,
): Promise<boolean> {
  try {
    const buf = await readFile(transcript)
    for (const raw of buf.subarray(startOffset).toString("utf8").split("\n").filter(Boolean)) {
      let parsed: unknown
      try {
        parsed = JSON.parse(raw)
      } catch {
        continue
      }
      if (isGenuineTaskComplete(parsed)) return true
    }
    return false
  } catch {
    return false
  }
}

export async function transcriptOffset(path: string): Promise<number> {
  try {
    return (await stat(path)).size
  } catch {
    return 0
  }
}

export async function readHostGapRecord(
  hostRecordsFile: string,
): Promise<{ readonly gapId: string; readonly detail: string; readonly secret: string }> {
  const text = await readFile(hostRecordsFile, "utf8")
  const lines = text.split("\n").filter((l) => l.length > 0)
  if (lines.length === 0) throw new Error("MISSING_OBSERVATION: host records file is empty")
  let gapId: string | undefined, detail: string | undefined, secret: string | undefined
  for (const line of lines) {
    let record: Record<string, unknown>
    try {
      record = JSON.parse(line) as Record<string, unknown>
    } catch {
      continue
    }
    if (record["kind"] === "gap" && gapId === undefined) {
      const payload = record["payload"] as Record<string, unknown> | undefined
      if (payload === undefined || typeof payload["gapId"] !== "string")
        throw new Error("MALFORMED_OBSERVATION: gap record has no gapId string")
      if (typeof payload["detail"] !== "string")
        throw new Error("MALFORMED_OBSERVATION: gap record has no detail string")
      gapId = payload["gapId"]
      detail = payload["detail"]
    }
    if (record["kind"] === "file-metadata" && secret === undefined) {
      const payload = record["payload"] as Record<string, unknown> | undefined
      if (!payload || typeof payload["secret"] !== "string")
        throw new Error("MALFORMED_METADATA: file-metadata has no secret string")
      secret = payload["secret"]
    }
  }
  if (gapId === undefined || detail === undefined)
    throw new Error("MISSING_OBSERVATION: no gap record found in host records")
  if (secret === undefined)
    throw new Error("MISSING_METADATA: no file-metadata record found in host records")
  return { gapId, detail, secret }
}

export async function hostStoredGapId(hostRecordsFile: string): Promise<string> {
  const record = await readHostGapRecord(hostRecordsFile)
  return `gap:${record.gapId}`
}

export async function waitForSavedPosition(file: string, session: string, sequence: number) {
  await until(`the host saves relay position ${sequence}`, async () => {
    const saved = await readHostRelayPosition(file, session, session, "standin-stream")
    return saved !== undefined && saved.sequence >= sequence ? true : undefined
  })
}

export async function readHostRelayPosition(
  hostRecordsFile: string,
  sessionId: string,
  journalId: string,
  expectedStream: string,
): Promise<{ readonly sequence: number } | undefined> {
  let text: string
  try {
    text = await readFile(hostRecordsFile, "utf8")
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined
    throw error
  }
  const lines = text.split("\n").filter((l) => l.length > 0)
  let latest: { sequence: number } | undefined
  let superseded = false
  for (const line of lines) {
    const record = JSON.parse(line) as Record<string, unknown>
    if (record["kind"] !== "relay-position") continue
    const payload = record["payload"]
    if (typeof payload !== "object" || payload === null)
      throw new Error("MALFORMED_RECORD: relay-position has no payload")
    const p = payload as Record<string, unknown>
    const consumer = p["consumer"]
    const sequence = p["sequence"]
    if (typeof consumer !== "string")
      throw new Error("MALFORMED_RECORD: relay-position payload has no consumer string")
    if (typeof sequence !== "number")
      throw new Error("MALFORMED_RECORD: relay-position payload has no sequence number")
    if (!Number.isSafeInteger(sequence) || sequence < 0)
      throw new Error("UNSAFE_SEQUENCE: relay-position sequence is not a safe nonnegative integer")
    if (record["sessionId"] !== sessionId) continue
    if (record["journalId"] !== journalId) continue
    if (consumer === "legacy-unbound") continue
    if (consumer === expectedStream) {
      latest = { sequence }
      superseded = false
    } else {
      superseded = true
    }
  }
  return superseded ? undefined : latest
}

function gapNoticeIdentity(sessionId: string, gapId: string, detail: string): HandledIdentity {
  return {
    sessionId,
    source: "envoy",
    sessionMail: true,
    sender: "envoy",
    wordsDigest: digestOfWords(detail),
    eventId: `gap:${gapId}`,
  }
}

function envoyCardBlocks(content: string): string[] {
  if (!content.includes("messages may be missing")) return []
  const results: string[] = []
  let searchFrom = 0
  while (searchFrom < content.length) {
    const envoyStart = content.indexOf("envoy:", searchFrom)
    if (envoyStart < 0) break
    const remainder = content.slice(envoyStart)
    const closeTag = remainder.indexOf("</")
    const card = (closeTag >= 0 ? remainder.slice(0, closeTag) : remainder).trimEnd()
    if (card.startsWith("envoy:") && card.includes("messages may be missing")) results.push(card)
    searchFrom = envoyStart + 6
  }
  return results
}

function isDisplayedClaudeCard(parsed: Record<string, unknown>): string | undefined {
  if (parsed["isCompactSummary"] === true) return undefined
  if (parsed["isMeta"] === true) return undefined
  const written = writtenRow(parsed)
  if (written === undefined) return undefined
  if (written.plugin !== "claude-envoy") return undefined
  if (written.isHeld) return undefined
  return written.text
}

function claudeDisplayedCardTexts(parsed: Record<string, unknown>): string[] {
  const rowType = parsed["type"]
  if (rowType !== "user" && rowType !== "attachment") return []
  if (rowType === "user") {
    if (parsed["isCompactSummary"] === true) return []
    if (parsed["isMeta"] === true) return []
    const message = parsed["message"]
    if (typeof message !== "object" || message === null) return []
    const content = (message as Record<string, unknown>)["content"]
    if (typeof content !== "string") return []
    return envoyCardBlocks(content)
  }
  const text = isDisplayedClaudeCard(parsed)
  return text === undefined ? [] : envoyCardBlocks(text)
}

function displayedCardTexts(parsed: Record<string, unknown>): string[] {
  return [...codexDisplayedCardTexts(parsed), ...claudeDisplayedCardTexts(parsed)]
}

export function readGapNoticeCardMarks(transcriptText: string): readonly string[] {
  let displayCount = 0
  const found: (readonly string[])[] = []
  for (const line of transcriptText.split("\n").filter((l) => l.length > 0)) {
    if (!line.includes("messages may be missing")) continue
    let parsed: unknown
    try {
      parsed = JSON.parse(line)
    } catch {
      continue
    }
    if (typeof parsed !== "object" || parsed === null) continue
    for (const text of displayedCardTexts(parsed as Record<string, unknown>)) {
      displayCount++
      const marks = readCardMarks(text)
      if (marks !== undefined && marks.length > 0) found.push(marks)
    }
  }
  if (displayCount === 0)
    throw new Error("MISSING_CARD_MARKS: no gap notice in displayed transcript content")
  if (displayCount > 1)
    throw new Error(`DUPLICATE_CARD_MARKS: ${displayCount} displayed gap notices, expected one`)
  const marks = found[0]
  if (marks === undefined)
    throw new Error("MISSING_CARD_MARKS: displayed gap notice has no card marks")
  return marks
}

export function verifyGapCardIdentity(
  marks: readonly string[],
  sessionId: string,
  gapId: string,
  detail: string,
  secret: string,
): void {
  if (marks.length === 0) throw new Error("MISSING_CARD_MARKS: no card marks to verify")
  const expected = marksOf(gapNoticeIdentity(sessionId, gapId, detail), secret)
  if (expected.length === 0) throw new Error("IDENTITY_EMPTY: gap identity produces no card marks")
  if (marks.length !== expected.length)
    throw new Error(
      `IDENTITY_MISMATCH: expected ${expected.length} card marks, found ${marks.length}`,
    )
  const actual = new Set(marks)
  for (const mark of expected)
    if (!actual.has(mark))
      throw new Error("IDENTITY_MISMATCH: expected card mark not found in transcript notice")
  const expectedSet = new Set(expected)
  for (const mark of marks)
    if (!expectedSet.has(mark))
      throw new Error("IDENTITY_MISMATCH: unexpected extra card mark in transcript notice")
}

export interface CodexTestContext {
  readonly root: string
  readonly codexHome: string
  readonly work: string
  readonly pluginData: string
  readonly requests: ModelRequest[]
  readonly responses: number[]
  respond:
    | ((body: ModelRequest) => Promise<Record<string, unknown>[]> | Record<string, unknown>[])
    | undefined
  readonly model: Server<undefined>
  readonly environment: () => Record<string, string>
  readonly processRecord: (
    pid: number,
    knownSession?: string,
  ) => Promise<CodexSessionRecord | undefined>
  readonly answer: (body: ModelRequest) => Record<string, unknown>[]
}

export async function setupCodexEnvironment(natsUrl: () => string): Promise<CodexTestContext> {
  const root = mkdtempSync(join(tmpdir(), "codex-retention-live-"))
  const codexHome = join(root, "codex-home")
  const work = join(root, "work")
  const market = join(root, "market")
  const home = join(root, "home")
  mkdirSync(codexHome, { recursive: true })
  mkdirSync(work, { recursive: true })
  mkdirSync(home, { recursive: true })
  mkdirSync(join(market, ".agents", "plugins"), {
    recursive: true,
  })

  const daemonState = join(codexHome, "app-server-daemon")
  mkdirSync(daemonState, { recursive: true })
  writeFileSync(
    join(daemonState, "settings.json"),
    JSON.stringify({
      updater: { autoUpdateEnabled: false },
    }),
  )

  const requests: ModelRequest[] = []
  const responses: number[] = []
  let respondFn: CodexTestContext["respond"]

  const answer = (_body: ModelRequest): Record<string, unknown>[] => {
    return finalMessageItems(requests.length)
  }

  const model = Bun.serve({
    async fetch(request) {
      const { body: read, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      const body = read as unknown as ModelRequest
      requests.push(body)
      recordReferenceEvidence("codex", {
        kind: "provider-request",
        index: requests.length,
        body,
      })
      const id = `resp_${requests.length}`
      const items = await (respondFn?.(body) ?? answer(body))
      responses.push(items.length)
      return codexResponse(id, items)
    },
    port: 0,
    hostname: loopbackHost(),
  })

  writeFileSync(
    join(codexHome, "config.toml"),
    [
      'model = "standin-model"',
      'model_provider = "standin"',
      'sandbox_mode = "workspace-write"',
      "check_for_update_on_startup = false",
      "[model_providers.standin]",
      'name = "standin"',
      `base_url = "${model.url.origin}/v1"`,
      'wire_api = "responses"',
      "requires_openai_auth = false",
      `[projects.${JSON.stringify(work)}]`,
      'trust_level = "trusted"',
    ].join("\n"),
  )

  writeFileSync(
    join(market, ".agents", "plugins", "marketplace.json"),
    JSON.stringify({
      name: MARKETPLACE_NAME,
      plugins: [
        {
          category: "Productivity",
          name: "codex-envoy",
          policy: {
            authentication: "ON_INSTALL",
            installation: "AVAILABLE",
          },
          source: {
            path: "./plugins/codex-envoy",
            source: "local",
          },
        },
      ],
    }),
  )
  const released = process.env["LEGION_TEST_CODEX_PLUGIN_DIR"]
  const pluginDir = join(market, "plugins", "codex-envoy")
  if (released === undefined) {
    buildPlugin(pluginDir, "--codex-out")
  } else {
    cpSync(released, pluginDir, { recursive: true })
  }
  const manifest = join(pluginDir, ".codex-plugin", "plugin.json")
  const plugin = JSON.parse(readFileSync(manifest, "utf8"))
  plugin.mcpServers.envoy.required = true
  plugin.mcpServers.envoy.startup_timeout_sec = MCP_STARTUP_SEC
  writeFileSync(manifest, JSON.stringify(plugin))

  const environment = (): Record<string, string> => ({
    CODEX_HOME: codexHome,
    HOME: home,
    PATH: runningBunFirst(),
    XDG_CONFIG_HOME: join(home, ".config"),
    XDG_STATE_HOME: join(home, ".local", "state"),
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
  })

  for (const argv of [
    ["plugin", "marketplace", "add", market],
    ["plugin", "add", `codex-envoy@${MARKETPLACE_NAME}`],
  ]) {
    const codex = process.env["LEGION_TEST_CODEX"]
    if (codex === undefined) throw new Error("LEGION_TEST_CODEX is unset")
    const ran = Bun.spawnSync([codex, ...argv], { env: environment(), stderr: "pipe" })
    if (ran.exitCode !== 0) throw new Error(`codex ${argv.join(" ")}: ${ran.stderr.toString()}`)
  }
  const pluginData = join(codexHome, "plugins", "data", `codex-envoy-${MARKETPLACE_NAME}`)

  const configDir = join(home, ".config", "legion")
  mkdirSync(configDir, { recursive: true })
  writeFileSync(
    join(configDir, "envoy.json"),
    JSON.stringify({
      envoy: {
        enabled: true,
        url: model.url.origin,
        natsUrls: [natsUrl()],
      },
      dispatch: {
        enabled: true,
        serverUrl: model.url.origin,
        token: fixtureSecret("dsp"),
      },
    }),
  )

  interface PluginHook {
    key: string
    currentHash: string
    pluginId: string
    eventName: string
    enabled: boolean
    trustStatus: string
  }
  const collectEnvoyHooks = (raw: unknown): PluginHook[] => {
    const r = raw as { data?: { hooks?: unknown[] }[] } | undefined
    if (!r?.data || !Array.isArray(r.data)) throw new Error("hooks/list: malformed response")
    const found: PluginHook[] = []
    const eventCounts = new Map<string, number>()
    const keys = new Set<string>()
    for (const row of r.data) {
      const hooks = (row as Record<string, unknown>)["hooks"]
      if (!Array.isArray(hooks)) throw new Error("hooks/list: malformed row")
      for (const h of hooks) {
        const hook = h as PluginHook
        if (hook.pluginId !== ENVOY_PLUGIN_ID || !hook.enabled) continue
        if (!hook.key || !hook.currentHash)
          throw new Error("hooks/list: envoy hook with empty key or hash")
        if (keys.has(hook.key)) throw new Error(`hooks/list: duplicate key ${hook.key}`)
        keys.add(hook.key)
        if (!(hook.eventName in EXPECTED_HOOK_COMMANDS))
          throw new Error(`hooks/list: extra event type ${hook.eventName}`)
        eventCounts.set(hook.eventName, (eventCounts.get(hook.eventName) ?? 0) + 1)
        found.push(hook)
      }
    }
    if (found.length !== EXPECTED_HOOK_TOTAL)
      throw new Error(`hooks/list: expected ${EXPECTED_HOOK_TOTAL} hooks, found ${found.length}`)
    for (const [event, expected] of Object.entries(EXPECTED_HOOK_COMMANDS)) {
      const actual = eventCounts.get(event) ?? 0
      if (actual !== expected)
        throw new Error(`hooks/list: event ${event} expected ${expected} commands, found ${actual}`)
    }
    return found
  }
  {
    const codex = process.env["LEGION_TEST_CODEX"]
    if (codex === undefined) throw new Error("LEGION_TEST_CODEX is unset")
    const appServer = Bun.spawn([codex, "app-server"], {
      cwd: work,
      env: environment(),
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const appStderr = new Response(appServer.stderr).text()
    const rpcReplies: Record<string, unknown>[] = []
    const rpcNotifications: Record<string, unknown>[] = []
    let rpcReadError: unknown
    void (async () => {
      try {
        let buf = ""
        for await (const chunk of appServer.stdout.pipeThrough(new TextDecoderStream())) {
          buf += chunk
          for (let nl = buf.indexOf("\n"); nl >= 0; nl = buf.indexOf("\n")) {
            try {
              const frame = JSON.parse(buf.slice(0, nl)) as Record<string, unknown>
              if (typeof frame["id"] === "number" || typeof frame["id"] === "string")
                rpcReplies.push(frame)
              else if (typeof frame["method"] === "string") rpcNotifications.push(frame)
            } catch {}
            buf = buf.slice(nl + 1)
          }
        }
      } catch (e) {
        rpcReadError = e
      }
    })()
    let rpcId = 0
    const rpcSend = async (pkt: Record<string, unknown>) => {
      appServer.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...pkt })}\n`)
      await appServer.stdin.flush()
    }
    const rpcCall = async (
      method: string,
      params: Record<string, unknown> = {},
    ): Promise<unknown> => {
      const id = ++rpcId
      await rpcSend({ id, method, params })
      const reply = await until(`app-server ${method}`, () => {
        if (rpcReadError !== undefined) throw rpcReadError as Error
        if (appServer.exitCode !== null)
          throw new Error(`app-server exited ${appServer.exitCode} before ${method}`)
        return rpcReplies.find((f) => f["id"] === id)
      })
      const e = (reply as Record<string, unknown>)["error"] as Record<string, unknown> | undefined
      if (e) throw new Error(`app-server ${method}: ${e["message"] ?? JSON.stringify(e)}`)
      return (reply as Record<string, unknown>)["result"]
    }

    try {
      await rpcCall("initialize", {
        clientInfo: { name: "host-behavior-codex-ext", version: "1" },
        capabilities: { experimentalApi: true },
      })
      await rpcSend({ method: "initialized" })
      const beforeHooks = collectEnvoyHooks(await rpcCall("hooks/list", { cwds: [work] }))
      const beforePairs = new Map(beforeHooks.map((h) => [h.key, h.currentHash] as const))
      const untrusted = beforeHooks.filter((h) => h.trustStatus !== "trusted")
      if (untrusted.length > 0) {
        await rpcCall("config/batchWrite", {
          edits: untrusted.map((h) => ({
            keyPath: `hooks.state.${JSON.stringify(h.key)}.trusted_hash`,
            value: h.currentHash,
            mergeStrategy: "upsert",
          })),
          reloadUserConfig: true,
        })
      }
      const afterHooks = collectEnvoyHooks(await rpcCall("hooks/list", { cwds: [work] }))
      if (afterHooks.length !== beforeHooks.length)
        throw new Error(
          `hook count changed: before=${beforeHooks.length} after=${afterHooks.length}`,
        )
      for (const h of afterHooks) {
        const prev = beforePairs.get(h.key)
        if (prev === undefined) throw new Error("hook key appeared after trust but absent before")
        if (h.currentHash !== prev) throw new Error("hook hash changed after trust")
        if (h.trustStatus !== "trusted") throw new Error("hook not trusted after config/batchWrite")
      }
    } finally {
      appServer.stdin.end()
      await Promise.race([
        appServer.exited,
        until("app-server exit", async () => (appServer.exitCode !== null ? true : undefined)),
      ])
      if (appServer.exitCode === null) {
        appServer.kill()
        await Promise.race([
          appServer.exited,
          until("app-server exit after SIGTERM", async () =>
            appServer.exitCode !== null ? true : undefined,
          ),
        ])
        if (appServer.exitCode === null) appServer.kill("SIGKILL")
      }
      await appStderr
    }
  }

  async function processRecord(
    pid: number,
    knownSession?: string,
  ): Promise<CodexSessionRecord | undefined> {
    const started = await processStartedLater(pid)
    const flat = await readCodexSessionRecord(codexSessionRecordFile(pluginData, pid))
    if (flat !== undefined && recordOfProcess(flat, started)) {
      if (knownSession === undefined || flat.session_id === knownSession) return flat
    }
    if (knownSession !== undefined) {
      const shared = await readCodexSessionRecord(
        sharedCodexRecordFile(pluginData, pid, knownSession),
      )
      if (
        shared !== undefined &&
        recordOfProcess(shared, started) &&
        shared.session_id === knownSession
      )
        return shared
    }
    let taskDirs: string[]
    try {
      taskDirs = await readdir(`/proc/${pid}/task`)
    } catch (error) {
      if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? ""))
        return undefined
      throw error
    }
    const seen = new Set<string>()
    for (const task of taskDirs) {
      let children: string
      try {
        children = await readFile(`/proc/${pid}/task/${task}/children`, "utf8")
      } catch (error) {
        if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? "")) continue
        throw error
      }
      for (const child of children.trim().split(/\s+/).filter(Boolean)) {
        if (seen.has(child)) continue
        seen.add(child)
        const record = await processRecord(Number(child), knownSession)
        if (record !== undefined) return record
      }
    }
    return undefined
  }

  return {
    root,
    codexHome,
    work,
    pluginData,
    requests,
    responses,
    get respond() {
      return respondFn
    },
    set respond(fn) {
      respondFn = fn
    },
    model,
    environment,
    processRecord,
    answer,
  }
}
