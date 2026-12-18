import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, readdir, stat, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { SessionAnswer } from "@legion/contracts/dispatch-api"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import {
  renderSessionAnswers,
  sessionAnswersAfterTakes,
} from "@legion/envoy-client/session-answers"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { STATE_FILE_MAX_AGE_MS } from "../src/session-state"
import {
  QUEUED_SUFFIX,
  readTakenMessages,
  recordTakenMessage,
  takenMessagesDirectory,
} from "../src/taken-messages"
import {
  pruneStaleSessionTurns,
  readUserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import { recordedTakes } from "./recorded-takes"

// The cleanup reads each session's Dispatch state directory where the process's environment
// names it, so the rows that run it name one of their own.
restoreEnvironment(["DISPATCH_STATE_DIR"])

const scratch = temporaryDirectories("taken-messages")
const SESSION = "session-1"

/** The environment that names `directory`'s Dispatch state, set for this process too. */
function dispatchStateIn(directory: string): { readonly DISPATCH_STATE_DIR: string } {
  const env = { DISPATCH_STATE_DIR: join(directory, "dispatch") }
  process.env["DISPATCH_STATE_DIR"] = env.DISPATCH_STATE_DIR
  return env
}

function message(id: string, at: string): SessionAnswer {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id,
    at,
    author: { kind: "user", id: "person@example.com" },
    text: "same words",
    owner: null,
    ref: null,
    href: "/agents/session-1/live",
    targeted: true,
  }
}

function read(items: readonly SessionAnswer[], now: number, asOf?: string) {
  const options = { now, ...(asOf === undefined ? {} : { asOf }) }
  const rendered = renderSessionAnswers(items, options)
  return { ...rendered, snapshot: { items, options, shown: rendered.shown } }
}

test("takes use private, immutable files and encode both ids without path traversal", async () => {
  const directory = scratch()
  expect(await readTakenMessages(directory, "missing", new Set(["absent"]))).toEqual(new Set())
  const take = { sessionId: "../a", messageId: "../m" }
  const recorded = recordTakenMessage(directory, take)
  // Published before the call returns, so a delivery settled right after it has its marker.
  expect(existsSync(join(takenMessagesDirectory(directory, take.sessionId), "..%2Fm.taken"))).toBe(
    true,
  )
  await recorded
  await recordTakenMessage(directory, take)
  const markers = takenMessagesDirectory(directory, take.sessionId)
  expect(markers).toBe(join(directory, "turns", "..%2Fa.taken"))
  expect(await readdir(markers)).toEqual(["..%2Fm.taken"])
  expect((await stat(markers)).mode & 0o777).toBe(0o700)
  expect((await stat(join(markers, "..%2Fm.taken"))).mode & 0o777).toBe(0o600)
  expect(await recordedTakes(directory, take.sessionId)).toEqual(new Set([take.messageId]))
  await writeFile(join(markers, "broken.taken"), "not an empty marker")
  // A lookup by candidates reads only the listed markers: the broken one belongs to nobody listed.
  expect(
    await readTakenMessages(directory, take.sessionId, new Set([take.messageId, "absent"])),
  ).toEqual(new Set([take.messageId]))
  await expect(readTakenMessages(directory, take.sessionId, new Set(["broken"]))).rejects.toThrow(
    "invalid take marker",
  )
})

test("two processes writing different ids overlap an old turns JSON rewrite without losing any take", async () => {
  const directory = scratch()
  const stateFile = userTurnStateFile(directory, SESSION)
  const legacy = userTurnState(stateFile, await readUserTurnState(stateFile))
  const gate = join(directory, "go")
  const children = ["one", "two"].map((messageId) =>
    Bun.spawn(
      [
        process.execPath,
        "--eval",
        `import {existsSync} from 'node:fs'; import {recordTakenMessage} from ${JSON.stringify(join(import.meta.dir, "../src/taken-messages.ts"))}; while (!existsSync(${JSON.stringify(gate)})) await Bun.sleep(1); await recordTakenMessage(${JSON.stringify(directory)}, ${JSON.stringify({ sessionId: SESSION, messageId })});`,
      ],
      { stdout: "ignore", stderr: "pipe" },
    ),
  )
  try {
    await writeFile(gate, "")
    await legacy.handle("handled-only#1")
    await legacy.delivered("legacy-row", "legacy")
    expect(await Promise.all(children.map((child) => child.exited))).toEqual([0, 0])
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set(["one", "two"]))
    expect((await readUserTurnState(stateFile)).rows).toEqual([
      { row: "legacy-row", message_id: "legacy" },
    ])
    const taken = await recordedTakes(directory, SESSION)
    const source = ["one", "two"].map((id) => message(id, new Date().toISOString()))
    expect(sessionAnswersAfterTakes(read(source, Date.now()), taken).snapshot.items).toEqual(source)
  } finally {
    for (const child of children) child.kill()
    await Promise.all(children.map((child) => child.exited))
  }
})

test("old takes remain valid for fresh and cached cut lists until the entire session is untouched for 30 days", async () => {
  const directory = scratch()
  const env = dispatchStateIn(directory)
  const dispatchState = sessionDirectory(env, SESSION)
  await mkdir(dispatchState, { recursive: true })
  const stateFile = userTurnStateFile(directory, SESSION)
  await userTurnState(stateFile, await readUserTurnState(stateFile)).handle("handled#1")
  await recordTakenMessage(directory, { sessionId: SESSION, messageId: "taken" })
  const markers = takenMessagesDirectory(directory, SESSION)
  const marker = join(markers, "taken.taken")
  const cut = Date.now() - 80 * 3_600_000
  const at = new Date(cut - 1_000).toISOString()
  const unrelated = { ...message("unrelated", at), targeted: false }
  const items = [message("taken", at), unrelated]
  const old = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
  for (const file of [stateFile, marker, markers]) await utimes(file, old, old)
  await writeFile(
    join(dispatchState, "answers.json"),
    JSON.stringify({ as_of: new Date(cut).toISOString(), items }),
  )
  await writeFile(
    join(dispatchState, "answers-refresh.json"),
    JSON.stringify({ snapshot: { items } }),
  )
  await pruneStaleSessionTurns(directory)
  const taken = await recordedTakes(directory, SESSION)
  const fresh = read(items, cut, new Date(cut).toISOString())
  expect(sessionAnswersAfterTakes(fresh, taken).snapshot.items).toEqual(items)
  const cached = {
    ...fresh,
    snapshot: {
      ...fresh.snapshot,
      options: { ...fresh.snapshot.options, cached: { readAt: at, reason: "offline" } },
    },
  }
  expect(sessionAnswersAfterTakes(cached, taken).snapshot.items).toEqual(items)

  const expired = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
  for (const file of [
    stateFile,
    marker,
    markers,
    join(dispatchState, "answers.json"),
    join(dispatchState, "answers-refresh.json"),
  ]) {
    await utimes(file, expired, expired)
  }
  await pruneStaleSessionTurns(directory)
  expect(await recordedTakes(directory, SESSION)).toEqual(new Set())
  expect((await readdir(dispatchState)).sort()).toEqual(["answers-refresh.json", "answers.json"])
  // A fresh response at an old cut is still possible after cleanup. Only the targeted item goes.
  expect(sessionAnswersAfterTakes(fresh, new Set()).snapshot.items).toEqual([unrelated])
  const pastWindow = read(items, cut + 74 * 3_600_000)
  expect(sessionAnswersAfterTakes(pastWindow, new Set()).text).toBeUndefined()
})

for (const fresh of [
  "turns-json",
  "marker",
  "queue-attribution",
  "answers.json",
  "answers-refresh.json",
  "cached-read",
] as const) {
  test(`30-day cleanup keeps a session whose ${fresh} is current`, async () => {
    const directory = scratch()
    const env = dispatchStateIn(directory)
    const dispatchState = sessionDirectory(env, SESSION)
    const turns = userTurnStateFile(directory, SESSION)
    await userTurnState(turns, await readUserTurnState(turns)).handle("handled#1")
    await recordTakenMessage(directory, { sessionId: SESSION, messageId: "taken" })
    const markers = takenMessagesDirectory(directory, SESSION)
    const marker = join(markers, "taken.taken")
    const queued = join(directory, "turns", `${encodeURIComponent(SESSION)}${QUEUED_SUFFIX}`)
    await mkdir(queued)
    const attribution = join(queued, "pending.json")
    await writeFile(attribution, "{}")
    await mkdir(dispatchState, { recursive: true })
    const cache = join(dispatchState, "answers.json")
    const refresh = join(dispatchState, "answers-refresh.json")
    await writeFile(cache, "{}")
    await writeFile(refresh, "{}")
    const old = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    for (const file of [turns, marker, markers, queued, attribution, cache, refresh]) {
      await utimes(file, old, old)
    }
    const activity =
      fresh === "turns-json"
        ? turns
        : fresh === "marker"
          ? marker
          : fresh === "queue-attribution"
            ? attribution
            : fresh === "answers-refresh.json"
              ? refresh
              : cache
    const now = new Date()
    await utimes(activity, now, fresh === "cached-read" ? old : now)
    await pruneStaleSessionTurns(directory)
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set(["taken"]))
  })
}
