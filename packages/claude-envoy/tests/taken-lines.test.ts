import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { SHOWN_BEFORE_UPDATE_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import { StopUnreadError } from "@legion/pi-shared/stop-told"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { SessionIdentity } from "../src/session-identity"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import { openDelivery } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"

const temp = temporaryDirectories("taken-lines-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const messageId = "44444444-4444-4444-8444-444444444444"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const HOUR = 3_600_000
const TAKEN_AT = Date.parse("2026-12-24T00:00:00Z")
const UPGRADED_AT = TAKEN_AT + HOUR
const WORDS = "Look at the tests."
const CORRECTED = "Look at the new tests."
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
})

function line(content: unknown, at: number, fields: object = {}): string {
  const timestamp = new Date(at).toISOString()
  const message = { role: "user", content }
  const uuid = crypto.randomUUID()
  return `${JSON.stringify({ type: "user", sessionId, uuid, timestamp, message, ...fields })}\n`
}

async function upgraded(transcript: string) {
  const configDir = temp()
  const stateDirectory = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, transcript)
  await mkdir(join(stateDirectory, "turns"), { recursive: true })
  await writeFile(
    userTurnStateFile(stateDirectory, sessionId),
    JSON.stringify({ handled: [`${messageId}#1`], commands: [], rows: [] }),
  )
  await recordTakenMessage(stateDirectory, { sessionId, messageId })
  const mark = join(takenMessagesDirectory(stateDirectory, sessionId), takenMarkerName(messageId))
  await utimes(mark, new Date(TAKEN_AT), new Date(TAKEN_AT))
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const opened = await takeOverClaudeRecords({
    binding,
    records,
    stateDirectory,
    now: () => UPGRADED_AT,
  })
  if (opened.kind !== "found") throw new Error(JSON.stringify(opened))
  return { records, transcriptPath }
}

interface Copy {
  readonly attempt?: number
  readonly mode?: "aside" | "steer"
  readonly body?: string
  readonly at?: number
}

const COPIES: readonly Copy[] = [{}, { attempt: 2 }, { attempt: 2, mode: "aside" }]

async function comesAgain(
  { records, transcriptPath }: Awaited<ReturnType<typeof upgraded>>,
  { attempt = 1, mode = "steer", body = WORDS, at = UPGRADED_AT + HOUR }: Copy,
  refusal?: Error,
) {
  const shown: string[] = []
  const told: (string | undefined)[] = []
  const runtime = createClaudeRecordRuntime({
    binding,
    records,
    now: () => at,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  runtimes.add(runtime)
  const deliveries = [{ attempt, session_id: sessionId, state: "sent" }]
  const thread = { comment: { id: messageId, body: CORRECTED, deliveries }, replies: [] }
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    dispatch: async () =>
      ({
        getComment: async () => {
          if (refusal !== undefined) throw refusal
          return thread
        },
      }) as unknown as DispatchClient,
    notifier: {
      async notification({ content }) {
        shown.push(content)
        await appendFile(transcriptPath, line(content, at))
        runtime.rowsChanged()
      },
    },
    router: () => undefined,
    reply: async (_, { error }) => {
      told.push(error)
    },
    stderr: () => undefined,
  })
  const eventId = `send-${attempt}-${mode}`
  const raw = personPostFrame({
    session: sessionId,
    eventId,
    postId: messageId,
    body,
    attempt,
    mode,
  })
  await delivery.enqueue({ subject, raw }, openDelivery)
  return { shown: shown.length, told }
}

const TOLD = { shown: 0, told: [SHOWN_BEFORE_UPDATE_REFUSAL] }
const SHOWS = { shown: 1, told: [] }
const BEFORE = line("Fix the build.", TAKEN_AT - 8_000)
const AFTER = line("Go on.", TAKEN_AT + 60_000)
const MID_TURN = `<system-reminder>
The user sent a new message while you were working:
${WORDS}

This is how Claude Code surfaces messages the user sends mid-turn.
</system-reminder>`
const WORDLESS = { type: "attachment", message: undefined, attachment: { type: "queued_command" } }

test.each([
  ["no line came", SHOWS, ""],
  ["a prompt had begun the turn 8 seconds before", SHOWS, BEFORE],
  ["a prompt was typed after it", SHOWS, AFTER],
  ["prompts stand on both sides", SHOWS, BEFORE + AFTER],
  ["an input from an hour before holds its words", SHOWS, line(WORDS, TAKEN_AT - HOUR)],
  ["an input after the upgrade holds its words", SHOWS, line(WORDS, UPGRADED_AT + 1)],
  ["an input without words came long before", SHOWS, line("", TAKEN_AT - HOUR, WORDLESS)],
  ["an input holds its words", TOLD, BEFORE + line(WORDS, TAKEN_AT + 1)],
  ["an input just before it holds its words", TOLD, line(WORDS, TAKEN_AT - 1_000)],
  ["a running turn took its words", TOLD, line(MID_TURN, TAKEN_AT + 1)],
  ["an input holds its words among others", SHOWS, line(`Then: ${WORDS} Soon.`, TAKEN_AT + 1)],
  ["an input holds its line", TOLD, line(`First this.\n${WORDS}\nThen that.`, TAKEN_AT + 1)],
  ["an input holds Dispatch's present words", TOLD, line(CORRECTED, TAKEN_AT + 1)],
  ["an input came without its words", TOLD, line("", TAKEN_AT + 1, WORDLESS)],
  ["a line cannot be parsed", TOLD, `{"type":\n${BEFORE}`],
  ["the last line is torn", TOLD, `${BEFORE}{"type":"user"`],
] as const)(
  "where an earlier release marked a message as taken and %s, a copy ends as %j",
  async (_, fate, transcript) => {
    for (const copy of COPIES) {
      expect(await comesAgain(await upgraded(transcript), copy)).toEqual(fate)
    }
  },
)

test("a short prompt with the message's own words keeps its copy hidden and tells the person", async () => {
  const transcript = line("Continue.", TAKEN_AT + 1)
  expect(await comesAgain(await upgraded(transcript), { body: "Continue." })).toEqual(TOLD)
})

test.each([
  ["a longer line holds its one word", "deploy", "Do not deploy yet", SHOWS],
  ["its two lines stand together", "Run it.\nTag it.", "First:\nRun it.\nTag it.\nBye.", TOLD],
  ["its two lines stand apart", "Run it.\nTag it.", "Run it.\nWait.\nTag it.", SHOWS],
] as const)("where %s, a copy of a marked message ends as told", async (_, body, typed, fate) => {
  const transcript = line(typed, TAKEN_AT + 1)
  expect(await comesAgain(await upgraded(transcript), { body })).toEqual(fate)
})

test("a marked message with a picture is known by its words", async () => {
  const body = `${WORDS}\n\n![shot.png](dispatch://CORE-1/artifact/shot@v1)`
  const content = [
    { type: "text", text: body },
    { type: "image", source: { type: "base64", media_type: "image/png", data: "" } },
  ]
  expect(await comesAgain(await upgraded(line(content, TAKEN_AT + 1)), { body })).toEqual(TOLD)
})

test("72 hours after the mark only the marked attempt still asks for its line", async () => {
  const f = await upgraded(line(WORDS, TAKEN_AT + 1))
  const at = TAKEN_AT + 73 * HOUR
  expect(await comesAgain(f, { at })).toEqual(TOLD)
  expect(await comesAgain(f, { at, attempt: 2 })).toEqual(SHOWS)
})

test("a marked message is told of where Dispatch refuses its present words, and waits where it gives no answer", async () => {
  const f = await upgraded(BEFORE)
  const silent = new DispatchServiceError("UNAVAILABLE", 503, "no answer")
  await expect(comesAgain(f, {}, silent)).rejects.toBeInstanceOf(StopUnreadError)
  const refused = new DispatchServiceError("FORBIDDEN", 403, "not this session's")
  expect(await comesAgain(f, {}, refused)).toEqual(TOLD)
  expect(await comesAgain(f, {})).toEqual({ shown: 0, told: [] })
})
