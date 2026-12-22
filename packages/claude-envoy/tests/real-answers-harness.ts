import { afterAll, beforeAll, expect } from "bun:test"
import { randomUUID } from "node:crypto"
import { appendFileSync, mkdirSync, readFileSync, type Stats, statSync } from "node:fs"
import { lstat, mkdir, readdir, readFile, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { SessionAnswer } from "@legion/contracts"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { renderSessionAnswers, SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "@legion/envoy-client/test/nats-server"
import {
  deleteRelayCapturingStreams,
  deliveryFor,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness"
import { until } from "@legion/test-fixtures/wait"
import { headers } from "@nats-io/nats-core"
import { connect } from "@nats-io/transport-node"
import { replayStateFile } from "../src/replay-state"
import { roleStateFile } from "../src/session-identity"
import { sessionTitleFile } from "../src/session-state"
import { QUEUED_SUFFIX, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"

export type Cleanup = (() => Promise<void>)[]
/** One item of the answers route's response, as the head's route serves it. */
export type ReferenceItem = SessionAnswer
export interface PersonMessage {
  readonly id: string
  readonly body: string
}
export const ISSUE = { key: "REF-1", title: "Preserve the reference list" }
export const HOUR = 3_600_000
/** The role the session holds that a person's Send to a role names (`role:<name>`): the one the
 *  route's database-backed check makes its session the holder of. */
export const HELD_ROLE = "reviewer"

/** The remote runner keeps these complete payloads beside stdout, including on a red control. */
export function recordReferenceEvidence(host: string, event: Readonly<Record<string, unknown>>) {
  const directory = process.env["LEGION_TEST_REAL_REFERENCES_ARTIFACT_DIR"]
  if (directory === undefined) return
  mkdirSync(directory, { recursive: true })
  appendFileSync(
    join(directory, `real-references-${host}-${process.pid}.jsonl`),
    `${JSON.stringify({ at: new Date().toISOString(), ...event })}\n`,
  )
}

export interface RecordedReferenceScenario {
  readonly items: readonly ReferenceItem[]
  readonly mainItems: readonly ReferenceItem[]
  readonly since: string
  readonly total: number
  readonly send: PersonMessage
  readonly card: PersonMessage
  readonly cardIssue: string
  /** The person's Send to a role the session holds, on an issue, and that issue's key. */
  readonly roleSend: PersonMessage
  readonly roleIssue: string
  readonly pending: ReadonlySet<string>
}

/** Inputs are the database-backed route's unedited JSON and its case-name/id map. Only the
 * session's identity is remapped; no item, targeted flag, word, timestamp, or order is removed. */
export function recordedReferenceScenario(session: string): RecordedReferenceScenario | undefined {
  const responseFile = process.env["LEGION_TEST_REFERENCE_RESPONSE"]
  const casesFile = process.env["LEGION_TEST_REFERENCE_CASES"]
  if (responseFile === undefined && casesFile === undefined) return undefined
  if (responseFile === undefined || casesFile === undefined) {
    throw new Error(
      "LEGION_TEST_REFERENCE_RESPONSE and LEGION_TEST_REFERENCE_CASES must be supplied together",
    )
  }
  interface RecordedResponse {
    readonly session_id: string
    readonly since: string
    readonly total: number
    readonly items: readonly ReferenceItem[]
  }
  interface RecordedCase {
    readonly id: string
    readonly targeted: boolean
    readonly command_outcome?: SessionAnswer["command_outcome"]
  }
  const response = JSON.parse(readFileSync(responseFile, "utf8")) as RecordedResponse
  const cases = JSON.parse(readFileSync(casesFile, "utf8")) as Record<string, RecordedCase>
  const remap = (items: readonly ReferenceItem[]) =>
    items.map((item) =>
      typeof item.href === "string"
        ? {
            ...item,
            href: item.href.replace(
              `/agents/${response.session_id}/`,
              `/agents/${encodeURIComponent(session)}/`,
            ),
          }
        : item,
    )
  const items = remap(response.items)
  const named = (name: string) => {
    const id = cases[name]?.id
    const item = items.find((candidate) => candidate.id === id)
    if (item === undefined || item.kind !== "message" || item.targeted !== true) {
      throw new Error(`recorded route fixture has no targeted message for ${JSON.stringify(name)}`)
    }
    return item
  }
  // The case names are those `TestSessionAnswersMarksTheMessagesTargetedAtTheSession` writes.
  const direct = named("a direct Send")
  const issue = named("a message on the routed issue sent to the session")
  const cardIssue = issue.owner?.issue?.key
  if (cardIssue === undefined) throw new Error("recorded issue-message fixture has no issue owner")
  const role = named("a Send to the session's role on the issue")
  const roleIssue = role.owner?.issue?.key
  if (roleIssue === undefined) throw new Error("recorded role-Send fixture has no issue owner")
  const mainFile = process.env["LEGION_TEST_REFERENCE_MAIN_RESPONSE"]
  const mainItems =
    mainFile === undefined
      ? items.map(({ targeted: _targeted, ...item }) => item)
      : remap((JSON.parse(readFileSync(mainFile, "utf8")) as RecordedResponse).items)
  const pending = new Set(
    Object.values(cases)
      .filter(
        (entry) =>
          entry.targeted &&
          (entry.command_outcome === undefined || entry.command_outcome === "not_known"),
      )
      .map((entry) => entry.id),
  )
  recordReferenceEvidence("fixtures", {
    kind: "recorded-route",
    responseFile,
    casesFile,
    mainFile,
    response,
    cases,
  })
  return {
    items,
    mainItems,
    since: response.since,
    total: response.total,
    send: { id: direct.id, body: direct.text },
    card: { id: issue.id, body: issue.text },
    cardIssue,
    roleSend: { id: role.id, body: role.text },
    roleIssue,
    pending,
  }
}

export function personMessage(label: string, body?: string): PersonMessage {
  const id = randomUUID()
  return { id, body: body ?? `${label}-${id.slice(0, 8)}` }
}

export function messageItem(
  session: string,
  message: PersonMessage,
  options: {
    readonly issue?: boolean
    readonly targeted?: true
    readonly at?: number
    readonly command?: SessionAnswer["command_outcome"]
  } = {},
): ReferenceItem {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id: message.id,
    at: new Date(options.at ?? Date.now() - 60_000).toISOString(),
    author: { kind: "user", id: "alice" },
    text: message.body,
    ...(options.targeted ? { targeted: true } : {}),
    ...(options.command ? { command_outcome: options.command } : {}),
    ...(options.issue
      ? {
          owner: { issue: ISSUE },
          ref: `dispatch://${ISSUE.key}/message/${message.id}`,
          href: `/issues/${ISSUE.key}/messages/${message.id}`,
        }
      : { owner: null, ref: null, href: `/agents/${encodeURIComponent(session)}/live` }),
  }
}

/** Different kinds, identical words in two entries, and stable ordering detect over-filtering. */
export function preservedItems(session: string, now = Date.now()): ReferenceItem[] {
  const item = (kind: SessionAnswer["kind"], relation: SessionAnswer["relation"], n: number) => ({
    kind,
    relation,
    id: randomUUID(),
    at: new Date(now - n * 60_000).toISOString(),
    author: { kind: "user" as const, id: "reader" },
    text: `PRESERVED-${kind}-${n}: keep these exact words and this order.`,
    owner: { issue: ISSUE },
    ref: `dispatch://${ISSUE.key}/comment/preserved-${n}`,
    href: `/issues/${ISSUE.key}/comments/preserved-${n}`,
  })
  return [
    item("comment", "commented_on_an_issue", 4),
    {
      ...item("answer", "answered_your_ask", 5),
      selected: ["Keep the order"],
      ask: { id: "preserved-ask", question: "Which order?" },
    },
    item("comment", "replied_in_a_comment_thread", 6),
    messageItem(session, personMessage("UNTARGETED-ISSUE"), { issue: true, at: now - 7 * 60_000 }),
    messageItem(session, personMessage("FINAL-RAN", "/usage"), {
      targeted: true,
      command: "ran",
      at: now - 8 * 60_000,
    }),
    // Safely on either side of 72h during a <150s row, rather than a millisecond race.
    {
      ...item("comment", "commented_on_an_issue", 9),
      at: new Date(now - 72 * HOUR + 180_000).toISOString(),
    },
    {
      ...item("comment", "commented_on_an_issue", 10),
      at: new Date(now - 72 * HOUR - 180_000).toISOString(),
    },
  ]
}

/** Read only text carried to a provider, not tool schemas, local markers, or the stand-in list. */
export function providerTexts(body: Record<string, unknown>): string[] {
  const messages = body["messages"] ?? body["input"]
  if (!Array.isArray(messages)) return []
  return messages.flatMap((message: unknown) => {
    if (typeof message !== "object" || message === null || !("content" in message)) return []
    const content = message.content
    if (typeof content === "string") return [content]
    return (Array.isArray(content) ? content : []).flatMap((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "text" in block &&
      typeof block.text === "string"
        ? [block.text]
        : [],
    )
  })
}

export function newestReference(body: Record<string, unknown>): string {
  const candidates = providerTexts(body).filter((text) => text.includes(SESSION_ANSWERS_MARKER))
  const last = candidates.at(-1)
  if (last === undefined)
    throw new Error(`provider payload carries no reference list: ${JSON.stringify(body)}`)
  // Claude merges additionalContext with host context in one block. Stop only at the observed
  // host-owned boundaries, never at an expected item's words (which could hide an extra item).
  return (
    last
      .slice(last.lastIndexOf(SESSION_ANSWERS_MARKER))
      .split(
        /<\/system-reminder>|\n<dispatch-first-skill>|\nDispatch authored-ask summary:|\n\n# Environment\n|\n\nThe following deferred tools are now available|\n\n<total_tokens>|\n\nToday's date is /,
      )[0]
      ?.trim() ?? ""
  )
}

/** Compare the whole ordered list, including its cap line, plus every excluded id's words. A
 *  cached list (`cached`) is main's rendering of the same items under its "As read at" line. */
export function expectReference(
  body: Record<string, unknown>,
  items: readonly ReferenceItem[],
  excluded: ReadonlySet<string>,
  label: string,
  options: {
    readonly now?: number
    readonly total?: number
    readonly asOf?: string
    readonly cached?: { readonly readAt: string; readonly reason: string }
  } = {},
): void {
  const list = newestReference(body)
  const renderOptions = {
    now: options.now ?? Date.now(),
    total: options.total ?? items.length,
    asOf: options.asOf,
    cached: options.cached,
  }
  const baseline = renderSessionAnswers(items, renderOptions)
  let expected = baseline.text
  if (expected === undefined) throw new Error(`${label}: main's expected list is empty`)
  // Subtract only blocks main printed. Re-rendering the remaining source could promote an older
  // item across main's cap and change its left-out line, neither of which the take rule permits.
  for (const identity of baseline.shown) {
    if (identity.kind !== "message" || !excluded.has(identity.id)) continue
    const item = items.find((item) => item.kind === identity.kind && item.id === identity.id)
    if (item === undefined) throw new Error(`no source for shown ${identity.id}`)
    const block = renderSessionAnswers([item], {
      ...renderOptions,
      cached: undefined,
      total: 1,
    }).text
    if (block === undefined) throw new Error(`no rendered block for shown ${identity.id}`)
    const paragraph = block.slice(SESSION_ANSWERS_MARKER.length)
    if (!expected.includes(paragraph))
      throw new Error(`main's list has no complete block for ${identity.id}`)
    expected = expected.replace(paragraph, "")
  }
  recordReferenceEvidence("lists", {
    kind: "list-comparison",
    label,
    excludedIds: [...excluded],
    expected,
    actual: list,
    options,
  })
  expect(
    list,
    `${label}: newest provider-visible list differs from main minus the excluded ids`,
  ).toBe(expected)
  for (const item of items) {
    if (item.kind === "message" && excluded.has(item.id)) {
      expect(list, `${label}: pre-take leak of message ${item.id}\n${list}`).not.toContain(
        item.text,
      )
    }
  }
}

export interface RouteRead {
  readonly index: number
  readonly path: string
  readonly query: string
  readonly body: Record<string, unknown>
}

export interface ReferenceRoutes {
  items: readonly ReferenceItem[]
  total: number | undefined
  since: string | undefined
  asOf: string | undefined
  unavailable: boolean
  readonly requests: RouteRead[]
  holdAccept(id: string): () => void
  register(message: PersonMessage, mode?: "steer" | "aside"): void
  respond(request: Request): Promise<Response>
}

/** Dispatch returns the case's raw items unchanged. Holding a relay never changes this answer. */
export function referenceRoutes(
  session: () => string,
  work: string,
  cleanup: Cleanup,
): ReferenceRoutes {
  const requests: RouteRead[] = []
  const accepts = new Map<string, { readonly body: string; readonly mode: "steer" | "aside" }>()
  const heldAccepts = new Map<
    string,
    { readonly promise: Promise<void>; readonly resolve: () => void }
  >()
  const state: ReferenceRoutes = {
    items: [],
    total: undefined,
    since: undefined,
    asOf: undefined,
    unavailable: false,
    requests,
    holdAccept(id: string): () => void {
      const held = Promise.withResolvers<void>()
      heldAccepts.set(id, held)
      return held.resolve
    },
    register(message: PersonMessage, mode: "steer" | "aside" = "steer") {
      accepts.set(message.id, { body: message.body, mode })
    },
    // As in Dispatch, every successful keyed write must echo its Idempotency-Key; otherwise
    // the client refuses an accept's response and delivers a card instead of the person's turn.
    respond: keyedLayer(async (request: Request): Promise<Response> => {
      const url = new URL(request.url)
      const raw =
        request.method === "GET" || request.method === "DELETE" ? "" : await request.text()
      const body = raw === "" ? {} : (JSON.parse(raw) as Record<string, unknown>)
      requests.push({ index: requests.length + 1, path: url.pathname, query: url.search, body })
      recordReferenceEvidence("dispatch", { kind: "request", ...requests.at(-1) })
      if (/\/api\/v1\/agents\/[^/]+\/answers$/.test(url.pathname)) {
        if (state.unavailable) return new Response("read unavailable", { status: 503 })
        const answer = {
          session_id: session(),
          since:
            state.since ??
            new Date(
              (state.asOf === undefined ? Date.now() : Date.parse(state.asOf)) - 72 * HOUR,
            ).toISOString(),
          total: state.total ?? state.items.length,
          items: state.items,
        }
        recordReferenceEvidence("dispatch", { kind: "raw-answer", asOf: state.asOf, body: answer })
        return Response.json(answer, {
          headers: state.asOf === undefined ? {} : { "Dispatch-As-Of": state.asOf },
        })
      }
      if (url.pathname === "/api/v1/asks/open")
        return Response.json({
          session_id: session(),
          as_of: new Date().toISOString(),
          opened_since: false,
          count: 0,
          waiting_on_human: 0,
          waiting_on_agent: 0,
          asks: [],
        })
      const accept = /^\/api\/v1\/messages\/([^/]+)\/deliveries\/(\d+)\/accept$/.exec(url.pathname)
      if (accept !== null) {
        const id = accept[1] ?? ""
        await heldAccepts.get(id)?.promise
        const stored = accepts.get(id)
        if (stored === undefined) throw new Error(`no stored body for accepted message ${id}`)
        return Response.json({
          message_id: id,
          body: stored.body,
          delivery: stored.mode,
          accepted_as: "user_turn",
          attempt: Number(accept[2]),
        })
      }
      if (url.pathname.endsWith("/reply")) {
        console.log(`real Dispatch reply ${url.pathname}${url.search}: ${JSON.stringify(body)}`)
        return Response.json({}, { status: 201 })
      }
      const id = typeof body["session_id"] === "string" ? body["session_id"] : session()
      return Response.json({
        session_id: id,
        machine_id: "real-reference-host",
        dir: work,
        topics: [],
        ...deliveryFor(url.pathname, body, id),
      })
    }),
  }
  cleanup.push(async () => {
    for (const held of heldAccepts.values()) held.resolve()
  })
  return state
}

/** A person's message delivered to `session`, as Dispatch's delivery frame carries it: targeted at
 *  the session, unless `target` names another party, such as a role it holds (`role:<name>`). */
export function dispatchEnvelope(
  session: string,
  message: PersonMessage,
  mode: "steer" | "aside" | "btw" = "steer",
  issue: boolean | string = false,
  target = `session:${session}`,
): string {
  const actor = { id: "alice", kind: "user" }
  const issueKey = typeof issue === "string" ? issue : issue ? ISSUE.key : null
  return JSON.stringify({
    dedupe_key: `message-${message.id}`,
    event_id: `dispatch-${message.id}`,
    issued_at: Date.now(),
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: issueKey,
        type: "message.created",
        payload: {
          author: actor,
          body: message.body,
          created_at: new Date().toISOString(),
          deliveries: [],
          id: message.id,
          in_reply_to: null,
          issue_key: issueKey,
          target,
        },
      },
      delivery: { attempt: 1, mode },
    }),
    payload_summary: message.body,
    source: "dispatch",
    source_event_id: message.id,
    topic: `notifications.agent.${session}`,
    trace_id: message.id,
  })
}

/**
 * The NATS server the real-host reference rows of one scope relay their frames over, and the
 * one the plugin under test connects to: hand the same URL to both. A URL the caller names in
 * LEGION_TEST_NATS_URL wins (a builds Job's, or a pod's own nats-server). Without one, it is a
 * container of this file's own (`natsServer`, `@legion/envoy-client/test/nats-server`), started
 * in the scope's `beforeAll` and removed in its `afterAll` with the bounds the reply-grant rows
 * give them, so a run without the variable needs Docker. Call it once where the rows' hooks
 * run: at module scope, or in the `describe` body of the rows. Register the stop before the
 * directory's removal hook, and the start after its creation hook. `skip` is the scope's own
 * skip, so a scope whose rows all skip starts and removes no server.
 */
export function referenceNats(skip: boolean): () => string {
  const named = process.env["LEGION_TEST_NATS_URL"]
  if (named !== undefined && named !== "") return () => named
  let started = false
  afterAll(async () => {
    if (started) await server.stop(natsHookDeadline(NATS_STOP_HOOK_MS))
  }, NATS_STOP_HOOK_MS)
  const server = natsServer(useNatsServerDirectory())
  beforeAll(async () => {
    if (skip) return
    started = true
    await server.start(natsHookDeadline(NATS_START_HOOK_MS))
  }, NATS_START_HOOK_MS)
  return () => server.url
}

/** Relays frames to the session's subject on `url`, the server the session's plugin connects to
 *  (`referenceNats`): a held frame reaches NATS only at its `release()`, a `send` at once. */
export async function heldRelay(session: string, cleanup: Cleanup, url: string) {
  const connection = await connect({ servers: url })
  cleanup.push(() => connection.close())
  await deleteRelayCapturingStreams(connection)
  let seq = 0
  const released: string[] = []
  return {
    released,
    hold(
      message: PersonMessage,
      mode: "steer" | "aside" | "btw" = "steer",
      issue: boolean | string = false,
      target?: string,
    ) {
      const payload = new TextEncoder().encode(
        dispatchEnvelope(session, message, mode, issue, target),
      )
      return {
        async release() {
          released.push(message.id)
          await sendRelayFrame({
            connection,
            newHeaders: headers,
            sessionID: session,
            subject: `notifications.agent.${session}`,
            payload,
            seq: ++seq,
          })
        },
      }
    },
    /** An Envoy message another session sent this one (`envoy_send`), relayed at once. */
    async send(body: string) {
      const id = randomUUID()
      released.push(id)
      await sendRelayFrame({
        connection,
        newHeaders: headers,
        sessionID: session,
        subject: `notifications.agent.${session}`,
        payload: new TextEncoder().encode(
          JSON.stringify({
            dedupe_key: `agent-${id}`,
            event_id: `agent-${id}`,
            issued_at: Date.now(),
            payload_summary: body,
            source: "agent",
            source_session: "real-reference-peer",
            topic: `notifications.agent.${session}`,
          }),
        ),
        seq: ++seq,
      })
    },
  }
}

export async function fileContaining(file: string, text: string): Promise<string> {
  return until(`${file} to contain ${JSON.stringify(text)}`, async () => {
    try {
      const content = await readFile(file, "utf8")
      return content.includes(text) ? content : undefined
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) return undefined
      throw error
    }
  })
}

/** The same items `ms` earlier: a list served in a frame where the whole case happened `ms`
 *  before the wall clock, which is how a row moves the clock without a clock of its own. */
export function shiftedItems(items: readonly ReferenceItem[], ms: number): ReferenceItem[] {
  return items.map((item) => ({ ...item, at: new Date(Date.parse(item.at) - ms).toISOString() }))
}

/**
 * Every path the stale-session sweep (`pruneStaleSessionTurns`) reads a session's last activity
 * from, built with the production helpers it calls: `turns/<session>.json`, `.taken/` and
 * `.queued/` (codex-takes' attribution records), the replay, role and title records, and the
 * session's Dispatch state directory (`answers.json` among it), each directory with all it holds.
 * Only paths that exist are returned.
 */
export async function sessionStatePaths(
  stateDirectory: string,
  env: Readonly<Record<string, string | undefined>>,
  sessionId: string,
): Promise<string[]> {
  const pending = [
    userTurnStateFile(stateDirectory, sessionId),
    takenMessagesDirectory(stateDirectory, sessionId),
    join(stateDirectory, "turns", `${encodeURIComponent(sessionId)}${QUEUED_SUFFIX}`),
    replayStateFile(stateDirectory, sessionId),
    roleStateFile(stateDirectory, sessionId),
    sessionTitleFile(stateDirectory, sessionId),
    sessionDirectory(env, sessionId),
  ]
  const found: string[] = []
  for (let path = pending.shift(); path !== undefined; path = pending.shift()) {
    let info: Stats
    try {
      info = await lstat(path)
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      throw error
    }
    found.push(path)
    const directory = path
    if (info.isDirectory())
      pending.push(...(await readdir(directory)).map((name) => join(directory, name)))
  }
  return found
}

/**
 * Sets the access and modification times of everything the sweep reads for `sessionId`
 * (`sessionStatePaths`) to `ageMs` before now, as if no process had touched the session's state
 * for that long. It writes no file and no take: it only ages the files the real processes wrote.
 */
export async function ageSessionState(
  stateDirectory: string,
  env: Readonly<Record<string, string | undefined>>,
  sessionId: string,
  ageMs: number,
): Promise<string[]> {
  const paths = await sessionStatePaths(stateDirectory, env, sessionId)
  const at = new Date(Date.now() - ageMs)
  // Deepest first, so aging a file never refreshes its directory's times after the directory.
  for (const path of [...paths].reverse()) await utimes(path, at, at)
  return paths
}

/** A file's times in nanoseconds, as the evidence of a write's order records them. */
export interface FileTimes {
  readonly path: string
  readonly mtimeNs: bigint
  readonly ctimeNs: bigint
}

export function fileTimes(path: string): FileTimes {
  const info = statSync(path, { bigint: true })
  return { path, mtimeNs: info.mtimeNs, ctimeNs: info.ctimeNs }
}

/** The "As read at" line of a cached list, checked against the session's `answers.json`: the
 *  read time must be that file's, and the reason the failed read's. */
export async function cachedListHeader(
  list: string,
  env: Readonly<Record<string, string | undefined>>,
  sessionId: string,
  reason: RegExp,
): Promise<{ readonly readAt: string; readonly reason: string }> {
  const line = list.split("\n")[1] ?? ""
  const parsed = /^As read at (\S+); this read failed: (.+)$/.exec(line)
  if (parsed === null) throw new Error(`the list is no cached list:\n${list}`)
  const cache = JSON.parse(
    await readFile(join(sessionDirectory(env, sessionId), "answers.json"), "utf8"),
  ) as { readonly read_at: string }
  expect(parsed[1], "the cached list's read time is answers.json's").toBe(cache.read_at)
  expect(parsed[2], "the cached list names why the read failed").toMatch(reason)
  return { readAt: parsed[1] as string, reason: parsed[2] as string }
}

export async function pathPresent(path: string): Promise<boolean> {
  try {
    await lstat(path)
    return true
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
}

/** Both callbacks run real host processes: `read` returns the provider payload following that
 *  process's actual SessionStart hook; `sweep` starts another session on the SAME plugin and
 *  Dispatch state and keeps its MCP server alive until production cleanup removes `gone`.
 *  The caller must first prove the real take and stop its writer. This scenario writes no
 *  take evidence: its only synthetic turns file is an empty, old canary for sweep completion. */
export async function exerciseRealTakeRetention(options: {
  readonly host: string
  readonly session: string
  readonly pluginData: string
  readonly env: Readonly<Record<string, string | undefined>>
  readonly routes: ReferenceRoutes
  readonly items: readonly ReferenceItem[]
  readonly takenId: string
  readonly read: (label: string) => Promise<Record<string, unknown>>
  readonly sweep: (label: string, gone: string) => Promise<void>
}): Promise<void> {
  const { host, session, pluginData, env, routes, items, takenId, read, sweep } = options
  const turns = userTurnStateFile(pluginData, session)
  const markers = takenMessagesDirectory(pluginData, session)
  const marker = join(markers, takenMarkerName(takenId))
  expect(await pathPresent(marker), "the actual writer left the take marker").toBe(true)
  expect(await readFile(marker, "utf8"), "take markers are empty").toBe("")
  const cut = Date.now()
  // Translate the entire scenario's wall-clock frame 74h into the past, including the
  // message timestamps and fixed cut. This is equivalent to moving now 74h forward; no
  // take is manufactured and the marker's original identity/content is never changed.
  const elapsed = 74 * HOUR
  const at74 = new Date(cut - elapsed).toISOString()
  routes.items = shiftedItems(items, elapsed)
  routes.asOf = at74
  const aged74 = await ageSessionState(pluginData, env, session, elapsed)
  expect(Date.now() - statSync(marker).mtimeMs).toBeGreaterThan(73 * HOUR)
  const canary = userTurnStateFile(pluginData, `sweep-canary-${randomUUID()}`)
  await mkdir(join(pluginData, "turns"), { recursive: true })
  await writeFile(canary, JSON.stringify({ handled: [], commands: [], rows: [] }))
  const old = new Date(Date.now() - 32 * 24 * HOUR)
  await utimes(canary, old, old)
  await sweep("real cleanup at 74 hours", canary)
  expect(await pathPresent(canary), "the production sweep ran").toBe(false)
  expect(await pathPresent(turns), "74h is not session expiry").toBe(true)
  expect(await pathPresent(marker), "no independent 73h marker expiry").toBe(true)
  const fresh = await read("Fresh old-cut list after more than 73 hours.")
  expectReference(fresh, routes.items, new Set(), `${host} fresh 74h old-cut list`, {
    now: Date.parse(at74),
    asOf: at74,
  })
  const cacheFile = join(sessionDirectory(env, session), "answers.json")
  const cache = JSON.parse(await readFile(cacheFile, "utf8"))
  expect(cache.as_of).toBe(at74)
  expect(cache.items.map((item: ReferenceItem) => item.id)).toContain(takenId)
  routes.unavailable = true
  const failed = await read("Cached old-cut list after more than 73 hours.")
  const cached = await cachedListHeader(newestReference(failed), env, session, /503/)
  expectReference(failed, routes.items, new Set(), `${host} cached 74h old-cut list`, {
    now: Date.parse(at74),
    asOf: at74,
    cached,
  })
  routes.unavailable = false
  // The fresh/cache readers touched the session. Translate their last activity too, then
  // leave all of that session's state untouched while another real MCP server sweeps it.
  const beyond30 = 32 * 24 * HOUR
  const aged32 = await ageSessionState(pluginData, env, session, beyond30)
  // The route's fixed cut and all its item bytes stay the same after cleanup too.
  expect(Date.now() - statSync(marker).mtimeMs).toBeGreaterThan(30 * 24 * HOUR)
  await sweep("real cleanup after 32 untouched days", turns)
  expect(await pathPresent(turns), "production cleanup removes the turns snapshot").toBe(false)
  expect(await pathPresent(markers), "production cleanup removes the take directory").toBe(false)
  expect(
    await pathPresent(join(pluginData, "turns", `${encodeURIComponent(session)}${QUEUED_SUFFIX}`)),
  ).toBe(false)
  // Dispatch caches are intentionally not cleanup's: a new response at the old cut must be
  // filtered by the now-absent take, not inferred from a cached rendering or a native row.
  const after = await read("Fresh old-cut list after untouched-session cleanup.")
  expectReference(after, routes.items, new Set([takenId]), `${host} old cut after cleanup`, {
    now: Date.parse(at74),
    asOf: at74,
  })
  const evidence = {
    kind: "real-take-retention",
    host,
    session,
    takenId,
    elapsedHours: 74,
    untouchedDays: 32,
    asOf: at74,
    aged74,
    aged32,
    marker,
    turns,
    fresh: newestReference(fresh),
    cached: newestReference(failed),
    after: newestReference(after),
  }
  recordReferenceEvidence(host, evidence)
  console.log(
    `${host} retention ${session}: actual take ${takenId}; 74h -> production sweep witnessed by ${canary} removed, take retained; fresh and cached provider lists at ${at74} hold it; 32 untouched days -> production cleanup removes turns and markers; fresh old-cut list excludes only ${takenId}`,
  )
}
