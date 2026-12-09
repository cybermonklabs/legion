import { expect } from "bun:test"
import { randomUUID } from "node:crypto"
import { appendFileSync, mkdirSync, readFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { join } from "node:path"
import type { SessionAnswer } from "@legion/contracts"
import { renderSessionAnswers, SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import {
  deleteRelayCapturingStreams,
  deliveryFor,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness"
import { until } from "@legion/test-fixtures/wait"
import { connect, headers, StringCodec } from "nats"

export type Cleanup = (() => Promise<void>)[]
/** One item of the answers route's response, as the head's route serves it. */
export type ReferenceItem = SessionAnswer
export interface PersonMessage {
  readonly id: string
  readonly body: string
}
export const ISSUE = { key: "REF-1", title: "Preserve the reference list" }
export const HOUR = 3_600_000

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

/** Compare the whole ordered list, including its cap line, plus every excluded id's words. */
export function expectReference(
  body: Record<string, unknown>,
  items: readonly ReferenceItem[],
  excluded: ReadonlySet<string>,
  label: string,
  options: { readonly now?: number; readonly total?: number; readonly asOf?: string } = {},
): void {
  const list = newestReference(body)
  const renderOptions = {
    now: options.now ?? Date.now(),
    total: options.total ?? items.length,
    asOf: options.asOf,
  }
  const baseline = renderSessionAnswers(items, renderOptions)
  let expected = baseline.text
  if (expected === undefined) throw new Error(`${label}: main's expected list is empty`)
  // Subtract only blocks main printed. Re-rendering the remaining source could promote an
  // older item across main's cap and change its left-out line, neither of which R1 permits.
  for (const identity of baseline.shown) {
    if (identity.kind !== "message" || !excluded.has(identity.id)) continue
    const item = items.find((item) => item.kind === identity.kind && item.id === identity.id)
    if (item === undefined) throw new Error(`no source for shown ${identity.id}`)
    const block = renderSessionAnswers([item], { ...renderOptions, total: 1 }).text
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

export function dispatchEnvelope(
  session: string,
  message: PersonMessage,
  mode: "steer" | "aside" | "btw" = "steer",
  issue: boolean | string = false,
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
          target: `session:${session}`,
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

/** Frames exist before resume but none reaches real NATS until release(). */
export async function heldRelay(session: string, cleanup: Cleanup) {
  const url = process.env["LEGION_TEST_NATS_URL"]
  if (url === undefined)
    throw new Error("LEGION_TEST_NATS_URL is required for real-host reference cases")
  const connection = await connect({ servers: url })
  cleanup.push(() => connection.close())
  await deleteRelayCapturingStreams(connection)
  const codec = StringCodec()
  let seq = 0
  const released: string[] = []
  return {
    released,
    hold(
      message: PersonMessage,
      mode: "steer" | "aside" | "btw" = "steer",
      issue: boolean | string = false,
    ) {
      const payload = codec.encode(dispatchEnvelope(session, message, mode, issue))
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
  }
}

export async function fileContaining(file: string, text: string): Promise<string> {
  return until(`${file} to contain ${JSON.stringify(text)}`, async () => {
    try {
      const content = await readFile(file, "utf8")
      return content.includes(text) ? content : undefined
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined
      throw error
    }
  })
}
