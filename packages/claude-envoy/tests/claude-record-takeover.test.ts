import { describe, expect, spyOn, test } from "bun:test"
import { createHash } from "node:crypto"
import { existsSync } from "node:fs"
import * as fs from "node:fs/promises"
import { mkdir, readFile, realpath, rm, utimes, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import type { SessionAnswer } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity"
import { decideCommand } from "@legion/envoy-client/host/legacy-takeover"
import { type HostRecord, hostRecord, type RowReference } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import {
  renderSessionAnswers,
  sessionAnswersAfterTakes,
} from "@legion/envoy-client/session-answers"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { unreadRowPrompt } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import type { ClaudeKeeper, ClaudeKeeperCapability } from "../src/claude-keeper"
import {
  personIdentity,
  type TakeoverRecords,
  takeOverClaudeRecords,
} from "../src/claude-record-takeover"
import { readRecordedTakesFile } from "../src/recorded-takes"
import { replayStateFile } from "../src/replay-state"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import { blockedPaths } from "./blocked-paths"
import { STORED_VERSIONS, storedRow } from "./claude-stored-rows"
import { personPostFrame, personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("claude-takeover-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const message = "44444444-4444-4444-8444-444444444444"
const SHOWN = { row: "shown-row", message_id: message }
const SHOWN_AT = Date.parse("2026-12-24T00:00:00Z")
const inputLine = (uuid: string, at: number, fields: object = {}): string => {
  const message = { role: "user", content: "Look at the tests." }
  const timestamp = new Date(at).toISOString()
  return `${JSON.stringify({ type: "user", sessionId, uuid, timestamp, message, ...fields })}\n`
}
async function setup() {
  const configDir = temp()
  const stateDirectory = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  await mkdir(join(stateDirectory, "turns"), { recursive: true })
  const open = () => createClaudeHostRecords({ binding, configDir, transcriptPath })
  const recordsFile = join(configDir, `envoy-host-records-${sessionId}.ndjson`)
  return { recordsFile, transcriptPath, stateDirectory, records: open(), open, binding }
}

test("accepted attempt imports without completion or a second acceptance", async () => {
  const f = await setup()
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [`${message}#1`], commands: [], rows: [] }),
  )
  const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(result.value.attempts.size).toBeGreaterThan(0)
  expect(result.value.completions).toEqual([])
})

test("a Retry of a message that an earlier release showed is a repeat for 72 hours from then, and not from the upgrade", async () => {
  const f = await setup()
  const hour = 3_600_000
  const shownAt = Date.parse("2026-12-24T00:00:00Z")
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [`${message}#1`], commands: [], rows: [SHOWN] }),
  )
  await recordTakenMessage(f.stateDirectory, { sessionId, messageId: message })
  await writeFile(f.transcriptPath, inputLine(SHOWN.row, SHOWN_AT))
  const marker = join(takenMessagesDirectory(f.stateDirectory, sessionId), takenMarkerName(message))
  await utimes(marker, new Date(shownAt), new Date(shownAt))
  const result = await takeOverClaudeRecords({ ...f, now: () => shownAt + 48 * hour })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  const { value } = result
  const at = (attempt: number, hours: number) =>
    decideDelivery(
      value,
      personIdentity(binding, message, attempt, "steer"),
      undefined,
      shownAt + hours * hour,
    ).kind
  expect({ retry71h: at(2, 71), retry73h: at(2, 73), same73h: at(1, 73) }).toEqual({
    retry71h: "handled",
    retry73h: "unseen",
    same73h: "handled",
  })
})

test("an older list's id is handled whether its repeat comes as a message or as a comment, and its command does not run", async () => {
  const f = await setup()
  const command = "55555555-5555-4555-8555-555555555555"
  const shownAt = Date.parse("2026-12-24T00:00:00Z")
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({
      handled: [`${message}#1`],
      commands: [[`${command}#1`, "started"]],
      rows: [SHOWN],
    }),
  )
  await recordTakenMessage(f.stateDirectory, { sessionId, messageId: message })
  await writeFile(f.transcriptPath, inputLine(SHOWN.row, SHOWN_AT))
  const marker = join(takenMessagesDirectory(f.stateDirectory, sessionId), takenMarkerName(message))
  await utimes(marker, new Date(shownAt), new Date(shownAt))
  const result = await takeOverClaudeRecords({ ...f, now: () => shownAt })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  const { value } = result
  const repeat = (id: string, resource: "message" | "comment"): HandledIdentity => ({
    sessionId,
    source: "dispatch",
    eventId: `evt-${resource}`,
    dedupeKey: `agent.${sessionId}.${id}:steer`,
    person: { resource, id, attempt: 1, mode: "steer", target: `session:${sessionId}` },
  })
  for (const resource of ["message", "comment"] as const) {
    for (const now of [shownAt + 1, shownAt + 73 * 3_600_000]) {
      expect(decideDelivery(value, repeat(message, resource), undefined, now).kind).toBe("handled")
    }
    expect(decideCommand(value, repeat(command, resource), shownAt + 1).kind).toBe(
      "result-not-known",
    )
  }
  const another = repeat("66666666-6666-4666-8666-666666666666", "comment")
  expect(decideDelivery(value, another, undefined, shownAt + 1).kind).toBe("unseen")
  expect(decideCommand(value, another, shownAt + 1).kind).toBe("launch")
})

test("a command an earlier release left queued imports as result not known", async () => {
  const f = await setup()
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [], commands: [[`${message}#1`, "queued"]], rows: [] }),
  )
  const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  const states = [...result.value.commands.values()].map(({ state }) => state)
  expect(new Set(states)).toEqual(new Set(["result-not-known"]))
  expect(result.value.completions).toEqual([])
})

const HOUR = 3_600_000
const WAITING = "Not that file."

test.each([
  ["still waited for the running turn", "unseen", { attempt: 1, waits: true }],
  [
    "still waited, a Retry of one shown three days before",
    "unseen",
    { attempt: 2, waits: true, takenHoursAgo: 73 },
  ],
  [
    "had entered the turn just before the kill",
    "handled",
    { attempt: 1, waits: true, isStored: true },
  ],
  [
    "still waited, and whose line stands on a branch that was left",
    "unseen",
    { attempt: 1, waits: true, isStored: true, isLeft: true },
  ],
  [
    "was handed over, in the form without `waiting`",
    "handled",
    { attempt: 1, isStored: true, isNoted: true, takenHoursAgo: 1 },
  ],
] as const)(
  "at the upgrade, a message that %s is %s",
  async (_, kind, at: {
    readonly attempt: number
    readonly waits?: boolean
    readonly isStored?: boolean
    readonly isLeft?: boolean
    readonly isNoted?: boolean
    readonly takenHoursAgo?: number
  }) => {
    const f = await setup()
    const now = Date.parse("2026-12-28T00:00:00Z")
    const attempt = `${message}#${at.attempt}`
    await writeFile(
      userTurnStateFile(f.stateDirectory, sessionId),
      JSON.stringify({
        handled: [attempt],
        commands: [],
        rows: at.isNoted === true ? [{ row: "entered", message_id: message }] : [],
        ...(at.waits === true && {
          waiting: [{ attempt, message_id: message, body: WAITING, mode: "steer" }],
        }),
      }),
    )
    if (at.takenHoursAgo !== undefined) {
      await recordTakenMessage(f.stateDirectory, { sessionId, messageId: message })
      const shown = new Date(now - at.takenHoursAgo * HOUR)
      const takes = takenMessagesDirectory(f.stateDirectory, sessionId)
      await utimes(join(takes, takenMarkerName(message)), shown, shown)
    }
    if (at.isStored === true) {
      const row = storedRow("2.1.358", "post", { sessionId, uuid: "entered", text: WAITING })
      const later = at.isLeft === true ? inputLine("later", now) : ""
      await writeFile(f.transcriptPath, `${JSON.stringify(row)}\n${later}`)
    }
    const result = await takeOverClaudeRecords({ ...f, now: () => now })
    if (result.kind !== "found") throw new Error(JSON.stringify(result))
    const identity = personIdentity(binding, message, at.attempt, "steer")
    expect(decideDelivery(result.value, identity, undefined, now + 1).kind).toBe(kind)
    expect(result.value.attempts.size > 0).toBe(kind === "unseen")
  },
)

const quotingLine = (messageId: string): string => {
  const quoted = { kind: "person", text: "Look at the tests.", messageId, attempt: 1 } as const
  const row = { sessionId, uuid: "prompt", text: unreadRowPrompt([quoted]), at: SHOWN_AT + 1 }
  return `${JSON.stringify(storedRow("2.1.358", "prompt", row))}
`
}
const COPIES = [
  [1, "steer"],
  [2, "steer"],
  [2, "aside"],
] as const
const BEFORE = inputLine("before", SHOWN_AT - HOUR)
const NOTED = { row: "noted", message_id: message }
const ANOTHER = "55555555-5555-4555-8555-555555555555"

test.each([
  ["no line came", "unseen", "", []],
  ["its line is noted and never came", "unseen", BEFORE, [NOTED]],
  ["its line is noted", "handled", inputLine("noted", SHOWN_AT + 1), [NOTED]],
  ["a prompt of the plugin quotes it", "handled", quotingLine(message), []],
  ["a prompt of the plugin quotes another one", "unseen", quotingLine(ANOTHER), []],
  ["a line came that nobody noted", "unseen", inputLine("open", SHOWN_AT + 1), []],
] as const)(
  "where an earlier release marked a message as taken and %s, its copies and Retries are %s right after the upgrade",
  async (_, kind, transcript, rows) => {
    const f = await setup()
    await writeFile(f.transcriptPath, transcript)
    await writeFile(
      userTurnStateFile(f.stateDirectory, sessionId),
      JSON.stringify({ handled: [`${message}#1`], commands: [], rows }),
    )
    await recordTakenMessage(f.stateDirectory, { sessionId, messageId: message })
    const takes = takenMessagesDirectory(f.stateDirectory, sessionId)
    await utimes(join(takes, takenMarkerName(message)), new Date(SHOWN_AT), new Date(SHOWN_AT))
    const result = await takeOverClaudeRecords({ ...f, now: () => SHOWN_AT + HOUR })
    if (result.kind !== "found") throw new Error(JSON.stringify(result))
    const { value } = result
    const kinds = COPIES.map(([attempt, mode]) => {
      const identity = personIdentity(binding, message, attempt, mode)
      return decideDelivery(value, identity, undefined, SHOWN_AT + 2 * HOUR).kind
    })
    expect(kinds).toEqual([kind, kind, kind])
  },
)

test("a takeover waits while the transcript that has to show a taken message cannot be read", async () => {
  const f = await setup()
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [`${message}#1`], commands: [], rows: [] }),
  )
  await recordTakenMessage(f.stateDirectory, { sessionId, messageId: message })
  await rm(f.transcriptPath)
  await mkdir(f.transcriptPath)
  expect((await takeOverClaudeRecords(f)).kind).toBe("unavailable")
})

const PLUGIN = { kind: "plugin", name: "claude-envoy" }
const GITHUB_CARD = "envoy:\n  from: github\n  id: evt-github\n  summary: the build is green"
const renderedCard = (fields: object = {}): string =>
  renderInbound(
    JSON.stringify({
      event_id: "evt-github",
      source: "github",
      source_event_id: "source-1",
      topic: `notifications.agent.${sessionId}`,
      dedupe_key: "publish.0123456789abcdef0123456789abcdef",
      issued_at: 100,
      payload_summary: "hello",
      trace_id: "trace-1",
      ...fields,
    }),
    sessionId,
    `notifications.agent.${sessionId}`,
  ).content
const SESSION_CARD = renderedCard({ source: "agent", source_session: "github" })

test.each([
  ["a card that the mod wrote", "handled", GITHUB_CARD, { origin: PLUGIN, entrypoint: "cli" }],
  [
    "a card that the channel wrote",
    "handled",
    GITHUB_CARD,
    { origin: { kind: "channel", server: "envoy" }, entrypoint: "cli" },
  ],
  [
    "a card behind the pod's bridge, which typed words are not told from",
    "handled",
    GITHUB_CARD,
    { promptSource: "sdk", entrypoint: "sdk-cli" },
  ],
  [
    "words that a person typed in a terminal",
    "unseen",
    GITHUB_CARD,
    { origin: { kind: "human" }, promptSource: "typed", entrypoint: "cli" },
  ],
  [
    "a person's post that an idle terminal took",
    "unseen",
    GITHUB_CARD,
    { origin: { ...PLUGIN, asUser: true }, promptSource: "system", entrypoint: "cli" },
  ],
  [
    "a card of a session that calls itself github",
    "unseen",
    SESSION_CARD,
    { origin: PLUGIN, entrypoint: "cli" },
  ],
] as const)(
  "at the upgrade, a GitHub event with the id of %s is %s",
  async (_, kind, text, stamps) => {
    const f = await setup()
    await writeFile(f.transcriptPath, eventRow("row", text, stamps))
    const result = await takeOverClaudeRecords({ ...f, now: () => 101 })
    if (result.kind !== "found") throw new Error(JSON.stringify(result))
    expect(decideDelivery(result.value, GITHUB_EVENT, undefined, 102).kind).toBe(kind)
  },
)

const eventRow = (uuid: string, content: string, stamps: object): string =>
  `${JSON.stringify({
    type: "user",
    sessionId,
    uuid,
    timestamp: new Date(100).toISOString(),
    message: { role: "user", content },
    ...stamps,
  })}\n`
const GITHUB_EVENT = { sessionId, source: "github", eventId: "evt-github" }

test("each start takes in the cards that a release without records wrote, keeps what a Stop said, and writes nothing where there is none", async () => {
  const f = await setup()
  const start = async () => {
    const opened = await takeOverClaudeRecords({ ...f, records: f.open(), now: () => 101 })
    if (opened.kind !== "found") throw new Error(JSON.stringify(opened))
    return opened.value
  }
  await start()
  const post = { resource: "comment", id: ANOTHER, attempt: 1, confirmedAt: 100 } as const
  const answer = { kind: "dispatch-answer", ...post } as const
  const ends = [
    [message, { kind: "withdrawn", shown: false, reason: "a Stop took it back" }],
    [ANOTHER, { kind: "stop-not-known", shown: false, answer }],
  ] as const
  const cards: string[] = []
  for (const [postId, outcome] of ends) {
    const { kind } = outcome
    const raw = personPostFrame({ session: sessionId, eventId: kind, postId, body: kind })
    const rendered = renderInbound(raw, sessionId, `notifications.agent.${sessionId}`)
    const identity = frameIdentity(sessionId, rendered, "mail:1")
    const payload = { identity, confirmation: "confirmed", outcome } as const
    await f.records.append(binding, [hostRecord(binding, "completion", payload, 100)])
    cards.push(rendered.content)
  }
  let parentUuid: string | null = null
  let transcript = ""
  for (const [index, card] of [...cards, GITHUB_CARD].entries()) {
    transcript += eventRow(`card-${index}`, card, { origin: PLUGIN, parentUuid })
    parentUuid = `card-${index}`
  }
  await writeFile(f.transcriptPath, transcript)

  const taken = await start()
  expect(decideDelivery(taken, GITHUB_EVENT, undefined, 102).kind).toBe("handled")
  expect(taken.completions.map(({ outcome }) => outcome.kind)).toEqual([
    "withdrawn",
    "stop-not-known",
    "conversation",
  ])
  const written = await readFile(f.recordsFile, "utf8")
  await start()
  expect(await readFile(f.recordsFile, "utf8")).toBe(written)
})

const MENTION: SessionAnswer = {
  kind: "comment",
  relation: "mentioned_you",
  id: ANOTHER,
  at: "2026-12-24T00:00:00Z",
  author: { kind: "user", id: "alice" },
  text: "Which flag gates it?",
  owner: null,
  ref: null,
  href: `/issues/CORE-1#comment-${ANOTHER}`,
  targeted: true,
}

test.each([
  { by: "this release", isOlder: false },
  { by: "an earlier release, which named no post", isOlder: true },
])(
  "a mention whose card a start found in the transcript with no saved end is in the next start's list, where the end was saved by $by",
  async ({ isOlder }) => {
    const f = await setup()
    const now = Date.parse(MENTION.at) + 1
    const start = async () => {
      const opened = await takeOverClaudeRecords({ ...f, records: f.open(), now: () => now })
      if (opened.kind !== "found") throw new Error(JSON.stringify(opened))
      return opened.value
    }
    await start()
    const owner = { direct_session_id: null, issue_key: "CORE-1", artifact_id: null }
    const post = { session: sessionId, eventId: "evt-mention", postId: ANOTHER }
    const raw = personPostFrame({ ...post, body: MENTION.text, owner })
    const card = renderInbound(raw, sessionId, `notifications.agent.${sessionId}`)
    await writeFile(f.transcriptPath, eventRow("card", card.content, { origin: PLUGIN }))
    await start()
    if (isOlder) {
      const saved = await readFile(f.recordsFile, "utf8")
      const named = `,"postId":"${ANOTHER}"`
      expect(saved).toContain(named)
      await writeFile(f.recordsFile, saved.replace(named, ""))
    }

    const view = await start()
    const copy = frameIdentity(sessionId, card)
    expect(decideDelivery(view, copy, undefined, now).kind).toBe("handled")
    const items = [MENTION]
    const { text, shown } = renderSessionAnswers(items, { now })
    const read = { text, snapshot: { items, options: { now }, shown } }
    const taken = await readRecordedTakesFile(f.recordsFile, sessionId)
    expect(sessionAnswersAfterTakes(read, taken).text).toBe(text)
    const written = await readFile(f.recordsFile, "utf8")
    await start()
    expect(await readFile(f.recordsFile, "utf8")).toBe(written)
  },
)

const LINE_AT = Date.parse("2026-12-24T00:00:00Z")
const COMES_AGAIN_MS = (72 * 60 + 5) * 60_000
test.each([
  { where: "whose record file is gone", lostAt: LINE_AT + 1 },
  { where: "whose record file is gone with its lock", isLockGone: true, lostAt: LINE_AT + 1 },
  { where: "whose record is there", isKept: true },
  { where: "of a fork", stamps: { forkedFrom: { sessionId: message } } },
  { where: "older than any message that can come again", later: COMES_AGAIN_MS },
])(
  "a line of a host with records $where says whether the record is lost",
  async ({ lostAt, isLockGone = false, isKept = false, stamps = {}, later = 1 }) => {
    const f = await setup()
    const start = async (now: number) => {
      const opened = await takeOverClaudeRecords({ ...f, records: f.open(), now: () => now })
      if (opened.kind !== "found") throw new Error(JSON.stringify(opened))
      return opened.value
    }
    await start(LINE_AT - 1)
    const card = await f.records.prepareCard(GITHUB_EVENT, GITHUB_CARD)
    if (card.kind !== "found") throw new Error(JSON.stringify(card))
    const timestamp = new Date(LINE_AT).toISOString()
    const row = eventRow("card-1", card.value, { origin: PLUGIN, timestamp, ...stamps })
    await writeFile(f.transcriptPath, row)
    if (!isKept) await rm(f.recordsFile)
    if (isLockGone) await rm(`${f.recordsFile}.lock`)

    const { completions, native } = await start(LINE_AT + later)
    expect(native.recordLostAt).toBe(lostAt)
    expect(completions).toHaveLength(1)
    expect((await start(LINE_AT + later + 1)).native.recordLostAt).toBe(lostAt)
  },
)

const ROUTES = {
  "into a running turn of a terminal": { origin: PLUGIN, isMeta: true, entrypoint: "cli" },
  "through the pod's bridge": { promptSource: "sdk", entrypoint: "sdk-cli" },
} as const

test.each(STORED_VERSIONS)(
  "at the upgrade, a card that the mod wrote into a turn of Claude Code %s hides its event, and another plugin's note that quotes it does not",
  async (version) => {
    const written = JSON.stringify(
      storedRow(version, "card", { sessionId, uuid: "row", text: renderedCard(), at: 100 }),
    )
    for (const [line, kind] of [
      [written, "handled"],
      [written.replaceAll('"claude-envoy"', '"another-plugin"'), "unseen"],
    ] as const) {
      const f = await setup()
      await writeFile(f.transcriptPath, `${line}\n`)
      const result = await takeOverClaudeRecords({ ...f, now: () => 101 })
      if (result.kind !== "found") throw new Error(JSON.stringify(result))
      expect(decideDelivery(result.value, GITHUB_EVENT, undefined, 102).kind).toBe(kind)
    }
  },
)

describe.each(Object.entries(ROUTES))("a row that came %s", (_, stamps) => {
  test.each([
    [
      "a person's post that is only a card does not hide",
      "shows",
      "row",
      renderedCard(),
      GITHUB_EVENT,
    ],
    ["the plugin's own card hides", "hidden", "other-row", renderedCard(), GITHUB_EVENT],
    [
      "the plugin's own card of a Dispatch message, which today's file names too, hides",
      "hidden",
      "row",
      renderInbound(
        personSendFrame({
          session: sessionId,
          eventId: "evt-post",
          messageId: message,
          body: "Go.",
        }),
        sessionId,
        `notifications.agent.${sessionId}`,
      ).content,
      { sessionId, source: "dispatch", eventId: "evt-post" },
    ],
  ] as const)(
    "%s the card's event after the upgrade, and after a later start without today's file",
    async (_, expected, named, content, event) => {
      const f = await setup()
      const turns = userTurnStateFile(f.stateDirectory, sessionId)
      await writeFile(f.transcriptPath, eventRow("row", content, stamps))
      await writeFile(
        turns,
        JSON.stringify({
          handled: [],
          commands: [],
          rows: [named, "a-later-row"].map((row) => ({ row, message_id: message })),
        }),
      )
      const seen: string[] = []
      for (const now of [101, 201]) {
        const records = f.open()
        const taken = await takeOverClaudeRecords({ ...f, records, now: () => now })
        if (taken.kind !== "found") throw new Error(JSON.stringify(taken))
        const isNew = decideDelivery(taken.value, event, undefined, now + 1).kind === "unseen"
        const line = await records.findRepeat(binding, event, now + 1)
        seen.push(isNew && line.kind === "absent" ? "shows" : "hidden")
        await rm(turns, { force: true })
      }
      expect(seen).toEqual([expected, expected])
    },
  )
})

test("a kill in the first write of the journal file leaves records that a restart reads", async () => {
  for (const cut of ["", '{"incarnation":"cut","si']) {
    const f = await setup()
    await writeFile(`${f.recordsFile}.journal`, cut)
    const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
    if (result.kind !== "found") throw new Error(JSON.stringify(result))
    expect((await f.records.read(binding)).kind).toBe("found")
  }
})

test("a journal file that is empty at a later start costs no saved record", async () => {
  const f = await setup()
  await writeFile(
    userTurnStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ handled: [`${message}#1`], commands: [], rows: [SHOWN] }),
  )
  await recordTakenMessage(f.stateDirectory, { sessionId, messageId: message })
  await writeFile(f.transcriptPath, inputLine(SHOWN.row, SHOWN_AT))
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("found")
  const saved = await readFile(f.recordsFile, "utf8")

  await writeFile(`${f.recordsFile}.journal`, "")
  const { transcriptPath } = f
  const records = createClaudeHostRecords({
    binding,
    configDir: dirname(transcriptPath),
    transcriptPath,
  })
  const result = await takeOverClaudeRecords({ ...f, records, now: () => 101 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  const identity = personIdentity(binding, message, 1, "steer")
  expect(decideDelivery(result.value, identity, undefined, 102).kind).toBe("handled")
  expect(await readFile(f.recordsFile, "utf8")).toStartWith(saved)
})

test("unreadable initialized legacy state never becomes an empty takeover", async () => {
  const f = await setup()
  blockedPaths().block(replayStateFile(f.stateDirectory, sessionId))
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("unavailable")
  expect((await f.records.read(binding)).kind).toBe("absent")
})

test("a damaged record file stops the takeover, and only a lost one is rebuilt", async () => {
  const f = await setup()
  const topics = ["notifications.team.deploys"]
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics } }),
  )
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("found")

  await writeFile(f.recordsFile, "damaged\n")
  expect((await takeOverClaudeRecords({ ...f, now: () => 101 })).kind).toBe("unavailable")
  expect(await readFile(f.recordsFile, "utf8")).toBe("damaged\n")

  for (const lost of [undefined, "", "\n"]) {
    await rm(f.recordsFile)
    if (lost !== undefined) await writeFile(f.recordsFile, lost)
    const rebuilt = await takeOverClaudeRecords({ ...f, now: () => 102 })
    if (rebuilt.kind !== "found") throw new Error(JSON.stringify(rebuilt))
    expect(savedFollows(rebuilt.value).state?.topics).toEqual(topics)
  }
})

function afterAnotherLauncher(records: TakeoverRecords, written: number) {
  const capability: ClaudeKeeperCapability = {
    kind: "ready",
    sessionId,
    generation: "2",
    owner: "pod",
    incarnation: "incarnation",
    recordsFile: "/records.jsonl",
    unfencedWrite: { id: "rollback", previousByteLen: 8, currentByteLen: 8 + written },
  }
  const keeper: ClaudeKeeper = {
    capability: async () => capability,
    save: async () => ({ kind: "unavailable", reason: "nothing is saved through this keeper" }),
    acknowledgeTakeover: async () => ({ kind: "committed" }),
  }
  return { keeper, records: { ...records, keeperCapability: async () => capability } }
}

test.each([
  ["its replay file", ["notifications.team.file"], "notifications.team.file"],
  ["the listener's row where it has no replay file", undefined, "notifications.team.listener"],
] as const)(
  "the first start with records after a launcher that kept none follows %s",
  async (_, topics, followed) => {
    const f = await setup()
    if (topics !== undefined) {
      const replay = JSON.stringify({ ledger: [], state: { topics } })
      await writeFile(replayStateFile(f.stateDirectory, sessionId), replay)
    }
    const result = await takeOverClaudeRecords({
      ...f,
      ...afterAnotherLauncher(f.records, 0),
      listenerTopics: async () => ["notifications.team.listener"],
      now: () => 100,
    })
    if (result.kind !== "found") throw new Error(JSON.stringify(result))
    expect(savedFollows(result.value).state?.topics).toEqual([followed])
  },
)

test("after an older image ran in the pod, the listener's row says what the session follows, and no row keeps the records' follows", async () => {
  const kept = "notifications.team.kept"
  const left = "notifications.team.left"
  const added = "notifications.team.added"
  for (const [written, row, follows] of [
    [1, [kept], [kept]],
    [1, undefined, [kept, left]],
    [0, [kept, added], [kept, added]],
  ] as const) {
    const f = await setup()
    await writeFile(
      replayStateFile(f.stateDirectory, sessionId),
      JSON.stringify({ ledger: [], state: { topics: [kept, left] } }),
    )
    expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("found")
    const result = await takeOverClaudeRecords({
      ...f,
      ...afterAnotherLauncher(f.records, written),
      listenerTopics: async () => row,
      now: () => 101,
    })
    if (result.kind !== "found") throw new Error(JSON.stringify(result))
    expect(savedFollows(result.value).state?.topics).toEqual([...follows])
  }
})

test("a rollback's replay file replaces the follows of the records", async () => {
  const f = await setup()
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics: ["notifications.team.old"] } }),
  )
  let result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  await f.records.append(binding, [
    {
      format: 1,
      required: true,
      ...binding,
      id: "current",
      recordedAt: 101,
      kind: "follow-change",
      payload: { operation: "replace", topics: ["notifications.team.current"] },
    },
  ])
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics: ["notifications.team.rollback"] } }),
  )
  result = await takeOverClaudeRecords({ ...f, now: () => 102 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(savedFollows(result.value).state?.topics).toEqual(["notifications.team.rollback"])
  expect(result.value.initialization?.firstUpgradedAt).toBe(102)
})

const markedStarted = (attempt: string, handled: readonly string[] = []): string =>
  JSON.stringify({
    handled,
    commands: [[attempt, "started"]],
    rows: [],
    host_records: [attempt],
  })

test("the mark of a command that a release with records started is no change of an older release, and once that older release writes the file, the record of a finished command still holds", async () => {
  const f = await setup()
  const turns = userTurnStateFile(f.stateDirectory, sessionId)
  const command = "55555555-5555-4555-8555-555555555555"
  const identity = personIdentity(binding, command, 1, "steer")
  const record = { format: 1, required: true, ...binding, recordedAt: 101 } as const
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics: ["notifications.team.old"] } }),
  )
  const handled = [`${message}#1`]
  await writeFile(turns, JSON.stringify({ handled, commands: [], rows: [] }))
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("found")
  const topics = ["notifications.team.current"]
  await f.records.append(binding, [
    {
      ...record,
      id: "current",
      kind: "follow-change",
      payload: { operation: "replace", topics },
    },
    {
      ...record,
      id: "started",
      kind: "command-state",
      payload: { identity, command: "/version", state: "started" },
    },
  ])
  await writeFile(turns, markedStarted(`${command}#1`, handled))

  const own = await takeOverClaudeRecords({ ...f, now: () => 200 })
  if (own.kind !== "found") throw new Error(JSON.stringify(own))
  expect(own.value.initialization?.firstUpgradedAt).toBe(100)
  expect(savedFollows(own.value).state?.topics).toEqual(topics)

  const answer = {
    kind: "dispatch-answer",
    resource: "message",
    id: command,
    attempt: 1,
    mode: "steer",
    target: `session:${sessionId}`,
    confirmedAt: 201,
    commandOutcome: "completed",
  } as const
  await f.records.append(binding, [
    {
      ...record,
      id: "finished",
      kind: "completion",
      payload: {
        identity,
        confirmation: "confirmed",
        outcome: { kind: "answered-command", shown: false, answer },
      },
    },
  ])
  await writeFile(
    turns,
    JSON.stringify({ handled, commands: [[`${command}#1`, "started"]], rows: [] }),
  )
  const back = await takeOverClaudeRecords({ ...f, now: () => 300 })
  if (back.kind !== "found") throw new Error(JSON.stringify(back))
  expect(back.value.initialization?.firstUpgradedAt).toBe(300)
  const retry = personIdentity(binding, command, 2, "steer")
  expect(decideCommand(back.value, retry, 301)).toMatchObject({
    kind: "answered",
    command: { answer: { commandOutcome: "completed" } },
  })
})

test("a file that holds only marks of a release with records is no source of a takeover", async () => {
  const f = await setup()
  expect((await takeOverClaudeRecords({ ...f, now: () => 100 })).kind).toBe("found")
  await writeFile(userTurnStateFile(f.stateDirectory, sessionId), markedStarted(`${message}#1`))
  const result = await takeOverClaudeRecords({ ...f, now: () => 200 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(result.value.initialization?.firstUpgradedAt).toBe(100)
})

test("a position saved in the replay file keeps its follow times, ends and owed frames", async () => {
  const f = await setup()
  const topic = "notifications.legion.ACME.controller"
  const owed = [{ seq: 8, subject: topic, stored_at: "2026-12-27T00:00:00Z" }]
  const consumer = {
    resume: { stream_id: "stream-1", seq: 7 },
    follows: { [topic]: 10 },
    ended: { [topic]: 30 },
    drain: { owed },
  }
  const older = { ...consumer, drain: { passed: 9, owed } }
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state: { topics: [topic] }, consumer: older }),
  )
  const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (result.kind !== "found") throw new Error(JSON.stringify(result))
  expect(savedFollows(result.value).position).toEqual(consumer)
})

test("an empty topic in the replay file of an earlier release is left out, and is said once", async () => {
  const f = await setup()
  const topic = "notifications.team.alpha"
  const state = { topics: ["", topic], unfollowed: [""], unreleasedShortKeys: [""] }
  const consumer = { follows: { "": 5, [topic]: 10 }, ended: { "": 6 } }
  await writeFile(
    replayStateFile(f.stateDirectory, sessionId),
    JSON.stringify({ ledger: [], state, consumer }),
  )
  const said = spyOn(process.stderr, "write").mockReturnValue(true)
  try {
    const result = await takeOverClaudeRecords({ ...f, now: () => 100 })
    if (result.kind !== "found") throw new Error(JSON.stringify(result))
    const { state: left, position } = savedFollows(result.value)
    expect({ topics: left?.topics, follows: position?.follows }).toEqual({
      topics: [topic],
      follows: { [topic]: 10 },
    })
    expect(said.mock.calls).toEqual([[expect.stringContaining("follows an empty topic")]])
  } finally {
    said.mockRestore()
  }
})

const oldCards = (count: number): string =>
  Array.from({ length: count }, (_, index) => {
    const content = `envoy:\n  id: mail-${index}\n  from: sender\n  message: words number ${index}`
    const row = {
      type: "user",
      sessionId,
      uuid: `row-${index}`,
      parentUuid: index === 0 ? null : `row-${index - 1}`,
      message: { role: "user", content },
    }
    return `${JSON.stringify(row)}\n`
  }).join("")

async function lostRecords(cards: string) {
  const f = await setup()
  await writeFile(f.transcriptPath, cards)
  expect((await f.records.append(binding, [])).kind).toBe("committed")
  await rm(f.recordsFile)
  return { ...f, records: f.open() }
}

async function firstStart(cards: string) {
  const f = await setup()
  await writeFile(f.transcriptPath, cards)
  return f
}

interface Spied {
  readonly mock: { readonly calls: readonly unknown[] }
}

const made = (spies: readonly Spied[]): number =>
  spies.reduce((sum, { mock }) => sum + mock.calls.length, 0)

test.each([
  ["first start", firstStart, 1],
  ["start that finds its records lost", lostRecords, 2],
] as const)(
  "a %s reads and syncs the transcript no more often for 300 old cards than for 100",
  async (_, begin, expected) => {
    const calls = async (count: number) => {
      const f = await begin(oldCards(count))
      const path = await realpath(f.transcriptPath)
      const reads: Spied[] = []
      const syncs: Spied[] = []
      const { open } = fs
      const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
        const file = await open(...args)
        if (args[0] === path) {
          reads.push(spyOn(file, "read"))
          syncs.push(spyOn(file, "sync"))
        }
        return file
      })
      try {
        const taken = await takeOverClaudeRecords({ ...f, now: () => 100 })
        if (taken.kind !== "found") throw new Error(JSON.stringify(taken))
        expect(taken.value.completions).toHaveLength(count)
      } finally {
        opens.mockRestore()
      }
      return { reads: made(reads), syncs: made(syncs) }
    }
    const few = await calls(100)
    expect(few.syncs).toBe(expected)
    expect(await calls(300)).toEqual(few)
  },
)

const CHANGED = 40
const CHANGED_ROW = "Legacy conversation row changed before confirmation"
const NOTE = `${JSON.stringify({ type: "assistant", sessionId, uuid: "answer", parentUuid: `row-${2 * CHANGED - 1}`, message: { role: "assistant", content: "Done." } })}\n`

const bytesOf = (row: RowReference) => {
  if (row.location.kind !== "bytes") throw new Error("a Claude row is a byte range")
  return row.location
}

async function rowAt(
  row: RowReference,
  transcript: string,
  startByte: number,
  endByteExclusive: number,
): Promise<RowReference> {
  const bytes = (await readFile(transcript)).subarray(startByte, endByteExclusive)
  const digest = createHash("sha256").update(bytes).digest("hex")
  return { ...row, location: { ...bytesOf(row), startByte, endByteExclusive, digest } }
}

const otherWords = (row: RowReference): RowReference => ({
  ...row,
  person: {
    resource: "message",
    id: message,
    attempt: 1,
    mode: "steer",
    target: `session:${sessionId}`,
    recipient: sessionId,
    uuid: `row-${CHANGED}`,
    contentDigest: "0".repeat(64),
  },
})

const otherDigest = (row: RowReference): RowReference => ({
  ...row,
  location: { ...bytesOf(row), digest: "0".repeat(64) },
})

const BAD_ROWS: Readonly<
  Record<
    string,
    {
      readonly reason: string
      readonly change: (
        row: RowReference,
        transcript: string,
      ) => RowReference | Promise<RowReference>
    }
  >
> = {
  "names bytes that the transcript does not hold": {
    reason: CHANGED_ROW,
    change: otherDigest,
  },
  "is no input of the conversation": {
    reason: CHANGED_ROW,
    change: async (row, transcript) => {
      const { size } = await fs.stat(transcript)
      return rowAt(row, transcript, size - Buffer.byteLength(NOTE), size)
    },
  },
  "does not hold its person's words": {
    reason: CHANGED_ROW,
    change: otherWords,
  },
  "is written over after it was listed": {
    reason: CHANGED_ROW,
    change: async (row, transcript) => {
      const before = await readFile(transcript, "utf8")
      const words = `words number ${CHANGED}"`
      expect(before).toContain(words)
      await writeFile(transcript, before.replace(words, words.toUpperCase()))
      return row
    },
  },
  "belongs to another session": {
    reason: "Row confirmation belongs to another binding",
    change: (row) => ({ ...row, binding: { ...row.binding, sessionId: message } }),
  },
}

test.each(Object.keys(BAD_ROWS))(
  "a takeover imports nothing where one of many old cards %s",
  async (fault) => {
    const bad = BAD_ROWS[fault]
    if (bad === undefined) throw new Error(`no row for ${fault}`)
    const f = await firstStart(oldCards(2 * CHANGED) + NOTE)
    const records = {
      ...f.records,
      async listLegacyRows(olderPosts: ReadonlyMap<string, string>) {
        const listed = await f.records.listLegacyRows(olderPosts)
        const card = listed.kind === "found" ? listed.value[CHANGED] : undefined
        if (listed.kind !== "found" || card === undefined) throw new Error(JSON.stringify(listed))
        const row = await bad.change(card.row, f.transcriptPath)
        return { ...listed, value: listed.value.with(CHANGED, { ...card, row }) }
      },
    }
    expect(await takeOverClaudeRecords({ ...f, records, now: () => 100 })).toEqual({
      kind: "unavailable",
      reason: bad.reason,
    })
    expect(await f.open().read(binding)).toEqual({ kind: "absent" })
  },
)

test.each([
  ["does not hold its person's words", otherWords, "Legacy recovery row is not confirmed"],
  [
    "is not in the transcript",
    otherDigest,
    "Legacy recovery row is not in the complete current transcript",
  ],
] as const)("a recovery saves nothing where one of many rows %s", async (_, change, reason) => {
  const f = await lostRecords(oldCards(2 * CHANGED))
  const changed = (record: HostRecord | undefined): HostRecord => {
    if (record?.kind !== "completion" || record.payload.confirmation !== "confirmed")
      throw new Error(JSON.stringify(record))
    const { outcome } = record.payload
    if (outcome.kind !== "conversation") throw new Error(JSON.stringify(record))
    const effect = { ...outcome.effect, row: change(outcome.effect.row) }
    return { ...record, payload: { ...record.payload, outcome: { ...outcome, effect } } }
  }
  const records = {
    ...f.records,
    recoverLegacyRecords: (imports: readonly HostRecord[]) =>
      f.records.recoverLegacyRecords(imports.with(CHANGED, changed(imports[CHANGED]))),
  }
  expect(await takeOverClaudeRecords({ ...f, records, now: () => 100 })).toEqual({
    kind: "unavailable",
    reason,
  })
  expect(existsSync(f.recordsFile)).toBe(false)
})

test("a recovery whose old state holds no card confirms no row", async () => {
  const f = await lostRecords("")
  const taken = await takeOverClaudeRecords({ ...f, now: () => 100 })
  if (taken.kind !== "found") throw new Error(JSON.stringify(taken))
  expect(taken.value.completions).toEqual([])
})
