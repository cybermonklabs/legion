import { beforeAll, describe, expect, test } from "bun:test"
import {
  appendFile,
  mkdir,
  open,
  readFile,
  rename,
  stat,
  truncate,
  writeFile,
} from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
} from "@legion/contracts"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { followRollout } from "../src/codex/codex-history"
import { codexInboxDirectory, inboxDeliveries, recordQueued } from "../src/codex/codex-inbox"
import { type CodexTranscriptEvent, transcriptReader } from "../src/codex/codex-transcript"
import { queuedTakesDirectory } from "../src/taken-messages"
import { historyRequest, replayRequest, settle } from "./agent-stream-harness"
import {
  AFTER_KINDS,
  CUT_COMMAND,
  CUT_POLL,
  callStatusIn,
  ENDED_POLL,
  FIXTURES,
  INTERRUPT,
  interruptWith,
  keepDeliveries,
  keyOf,
  kinds,
  NEAR_STOPPED_OUTPUTS,
  NOW,
  OTHER_STOPPED_OUTPUTS,
  older,
  padding,
  type RowFrame,
  RUNNING_OUTPUT,
  reply,
  resultStatusIn,
  rollout,
  rows,
  SESSION,
  shown,
  viewer,
} from "./codex-history-harness"

// "Load earlier turns" for a Codex session: the host follows a rollout of every kind of the
// committed fixture, then more rows than a replay holds, and a viewer that opens after them asks
// for the older rows through the control subject, page by page, as the Agents page does.

const MOVED = "codex-history-moved"
const UNRECORDED_SENDER = "sender not recorded: a realtime delegation or an app-server input"

/** Characters in another agent's long message: an event's words have no part cap of their own,
 *  so two such rows fit in a replay's byte budget and a third does not. */
const LARGE_CHARS = 190_000
const LARGE = ["large-1", "large-2", "large-3"] as const

/** Another agent's long message, `name`, the `index`th dated line after the committed rollout. */
function large(name: string, index: number): string {
  return JSON.stringify({
    timestamp: new Date(AFTER_KINDS + index).toISOString(),
    type: "inter_agent_communication",
    payload: { id: name, author: "peer", content: `${name} `.padEnd(LARGE_CHARS, "w") },
  })
}

/** A compaction an older Codex wrote with no timestamp, no ordinal and no id of its own: its row
 *  takes its identity from its words and its place from the row before it, in every process. */
const UNDATED = JSON.stringify({
  type: "compacted",
  payload: { message: "An undated compaction." },
})

/** `value` with each cursor a host minted for a picture's bytes as one word: each host signs its
 *  cursors with a key of its own. */
function minted(value: unknown): unknown {
  return JSON.parse(
    JSON.stringify(value, (key, field) =>
      key === "cursor" && typeof field === "string" ? "minted" : field,
    ),
  )
}

/** What the last frame of each row shows, by the row, in the order the rows were first shown. */
function shownByKey(frames: readonly AgentStreamFrame[]): Map<string, unknown> {
  return new Map(rows(frames).map((frame): [string, unknown] => [keyOf(frame), shown(frame)]))
}

function heading(frame: RowFrame | undefined): unknown {
  return frame?.kind === "message" ? frame.message.parts[0] : undefined
}

function jsonBytes(value: unknown): number {
  return new TextEncoder().encode(JSON.stringify(value)).length
}

const directories = temporaryDirectories("codex-history-")

describe("a Codex rollout whose older rows are past the replay", () => {
  const directory = temporaryDirectory("codex-history-long")
  /** The committed rollout, a row with no date or number, three rows too long to share one page,
   *  then more replies than a replay holds. */
  const lines = [
    ...kinds,
    UNDATED,
    ...LARGE.map((name, index) => large(name, index)),
    ...padding(450, LARGE.length),
  ]
  /** What the live view showed of each row while a viewer watched from the rollout's start. */
  let live: Map<string, unknown>
  let replay: AgentStreamReplay
  let pages: AgentStreamHistoryPage[]
  /** The same pages asked again once the rollout had left its path. */
  let movedPages: AgentStreamHistoryPage[]
  let restartedReplay: AgentStreamReplay
  let restartedPages: AgentStreamHistoryPage[]
  let oldCursorAnswers: string[]
  let warnings: string[]

  beforeAll(async () => {
    const path = join(directory, "rollout.jsonl")
    const inbox = codexInboxDirectory(directory, SESSION)
    await writeFile(path, rollout(lines))
    await keepDeliveries(inbox)
    const watching = viewer()
    try {
      await watching.watch()
      await watching.follow(path, directory)
      live = shownByKey(watching.frames())
      replay = await watching.ask<AgentStreamReplay>(replayRequest)
      pages = await watching.pages(replay.earlier)
      await rename(path, `${path}.moved`)
      movedPages = await watching.pages(replay.earlier)
      await rename(`${path}.moved`, path)
      warnings = [...watching.warnings]
    } finally {
      await watching.stop()
    }
    // A host started again reads the same rollout and the same inbox, and a viewer opens after.
    const restarted = viewer()
    try {
      await restarted.follow(path, directory)
      await restarted.watch()
      restartedReplay = await restarted.ask<AgentStreamReplay>(replayRequest)
      // The cursor the host before signed: its refusal settles within microtasks, long before
      // the next page, which reads the rollout.
      restarted.send(historyRequest(replay.earlier ?? ""), "_INBOX.old-cursor")
      restartedPages = await restarted.pages(restartedReplay.earlier)
      await settle()
      oldCursorAnswers = restarted.nats.repliesOn("_INBOX.old-cursor")
      warnings.push(...restarted.warnings)
    } finally {
      await restarted.stop()
    }
  })

  test("keeps every older row out of the replay and names a cursor for them", () => {
    const replayed = rows(replay.frames)
    expect(replayed).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    expect(replayed.filter((frame) => !keyOf(frame).startsWith("padding-"))).toEqual([])
    expect([...live.keys()].length).toBeGreaterThan(AGENT_STREAM_LIMITS.historyMessages)
    if (typeof replay.earlier !== "string") throw new Error("the replay named no cursor")
    expect(Buffer.byteLength(replay.earlier)).toBeLessThanOrEqual(AGENT_STREAM_HISTORY_CURSOR_BYTES)
  })

  test("pages every older row once, in rollout order, each as the live view drew it", () => {
    const all = [...older(pages), ...rows(replay.frames)]
    expect(all.map(keyOf)).toEqual([...live.keys()])
    expect(all.map(shown)).toEqual([...live.values()])
    expect(warnings).toEqual([])
  })

  test("pages the same older rows from the file the follower holds once the rollout left its path", () => {
    expect(older(movedPages).map(keyOf)).toEqual(older(pages).map(keyOf))
    expect(older(movedPages).map(shown)).toEqual(older(pages).map(shown))
  })

  test("brings each kind of the committed rollout only in a page", () => {
    const paged = new Set(older(pages).map(keyOf))
    const committed = [...live.keys()].filter(
      (key) => !key.startsWith("padding-") && !key.startsWith("e:large-"),
    )
    expect(committed.filter((key) => !paged.has(key))).toEqual([])
    for (const key of [
      // Bundled context, each item its own row.
      "e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:0",
      "e:user-bundle:1",
      // What the hook and `codex queue` delivered, named from the session's inbox.
      "inbox-wrapper:0",
      "e:inbox-wrapper:1",
      "idle-dispatch",
      "e:idle-envoy",
      // A tool call and its result, and a code-mode script's nested call and its result.
      "fc_20",
      "t:call_20",
      "exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034",
      "t:exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034",
      // The thread goal's objective, an output Codex writes with no call.
      "e:fco_01a28853-b463-7010-8651-6be8fe1bbeea",
      // Codex's notes for a local file, held until the UserMessage that tells them apart.
      "e:local-image-unread-input:1",
      "e:local-audio-format-input:1",
      // A whole delegation-shaped message with no client id has no recorded sender.
      "e:realtime-delegation",
    ]) {
      expect(paged.has(key)).toBe(true)
    }
  })

  test("cuts a page at its byte budget and goes on from the row it stopped at", () => {
    expect(pages.map((page) => typeof page.earlier)).toEqual(["string", "string", "undefined"])
    for (const page of pages) {
      expect(rows(page.frames).length).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyMessages)
      expect(jsonBytes(page.frames)).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes)
      expect(Buffer.byteLength(page.earlier ?? "")).toBeLessThanOrEqual(
        AGENT_STREAM_HISTORY_CURSOR_BYTES,
      )
    }
    const [newest, cut, oldest] = pages.map((page) => rows(page.frames).map(keyOf))
    expect(newest).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    expect(cut?.slice(0, 2)).toEqual(["e:large-2", "e:large-3"])
    expect(cut).not.toContain("e:large-1")
    expect(oldest?.at(-1)).toBe("e:large-1")
  })

  test("a restarted host reads the same rollout into the same replay and pages, and refuses the cursor of the host before it", () => {
    expect(minted(rows(restartedReplay.frames).map(shown))).toEqual(
      minted(rows(replay.frames).map(shown)),
    )
    expect(minted(restartedPages.map((page) => rows(page.frames).map(shown)))).toEqual(
      minted(pages.map((page) => rows(page.frames).map(shown))),
    )
    expect(oldCursorAnswers).toEqual([])
  })

  test("keeps each delivered row's sender and Dispatch message on its page, after a restart too", () => {
    for (const read of [pages, restartedPages]) {
      const paged = new Map(older(read).map((frame): [string, RowFrame] => [keyOf(frame), frame]))
      expect(paged.get("idle-dispatch")).toMatchObject({
        message: { dispatchMessageId: "dispatch-idle", role: "user" },
      })
      expect(paged.get("inbox-wrapper:0")).toMatchObject({
        message: { dispatchMessageId: "dispatch-hook", role: "user" },
      })
      for (const [key, origin] of [
        ["e:idle-envoy", "Envoy message from peer-session"],
        ["e:inbox-wrapper:1", "Envoy message from dispatch"],
        ["e:realtime-delegation", UNRECORDED_SENDER],
      ] as const) {
        expect(heading(paged.get(key))).toEqual({
          text: `${origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
          type: "text",
        })
      }
    }
  })
})

test("brings in one page the rows a replay's byte budget leaves out, from the rows its ring holds", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const inbox = codexInboxDirectory(directory, SESSION)
  await writeFile(path, rollout([...kinds, ...LARGE.map((name, index) => large(name, index))]))
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const live = shownByKey(host.frames())
    expect(live.size).toBeLessThan(AGENT_STREAM_LIMITS.historyMessages)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    expect(rows(replay.frames).map(keyOf)).toEqual(["e:large-2", "e:large-3"])
    const pages = await host.pages(replay.earlier)
    expect(pages).toHaveLength(1)
    const all = [...older(pages), ...rows(replay.frames)]
    expect(all.map(keyOf)).toEqual([...live.keys()])
    expect(all.map(shown)).toEqual([...live.values()])
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

/** A line of the session's rollout of the type `type`, dated `seconds` past 23:59 of the committed
 *  rollout's day, before the rows after it start (`AFTER_KINDS`). */
function turnLine(seconds: number, type: string, payload: object): string {
  return JSON.stringify({
    timestamp: new Date(AFTER_KINDS - 30_000 + seconds * 1_000).toISOString(),
    type,
    payload,
  })
}

/** A turn whose `exec_command` `sleep 600` has no output, and that Codex ended with its record of
 *  the turn's abort where `aborted`. */
function unansweredTurn(aborted: boolean): string[] {
  return [
    turnLine(26, "event_msg", { type: "task_started", turn_id: "turn-cut" }),
    turnLine(27, "response_item", {
      arguments: JSON.stringify({ cmd: "sleep 600" }),
      call_id: "call_unanswered",
      id: "fc_unanswered",
      name: "exec_command",
      type: "function_call",
    }),
    ...(aborted
      ? [
          turnLine(28, "event_msg", {
            reason: "interrupted",
            turn_id: "turn-cut",
            type: "turn_aborted",
          }),
        ]
      : []),
  ]
}

/** When the Codex process of a host taken up after the turns of these rollouts started, and when
 *  the host itself began to follow the session. */
const RESUMED_CODEX = 1_800_000_000_000
const RESUMED_HOST = RESUMED_CODEX + 1_000

// A call with no result ends `incomplete` at the turn boundary its owner recorded: the rollout's
// record of the turn's end, or the end of the earlier Codex process that wrote the turn and no
// end of it. A page past the ring reads it so, as the session's rows do.
const unansweredForms = [
  ["after its turn's end record", true, NOW, undefined],
  ["after the earlier process that wrote its turn ended", false, RESUMED_HOST, RESUMED_CODEX],
] as const
test.each(unansweredForms)(
  "reads a call left with no result as incomplete on a page of earlier turns, %s",
  async (_label, aborted, now, codexStarted) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(
      path,
      rollout([...unansweredTurn(aborted), ...padding(AGENT_STREAM_LIMITS.historyMessages + 1)]),
    )
    const host = viewer(now, codexStarted)
    try {
      await host.watch()
      await host.follow(path, directory)
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      expect(rows(replay.frames).map(keyOf)).not.toContain("fc_unanswered")
      const paged = older(await host.pages(replay.earlier))
      expect(callStatusIn(paged, "call_unanswered")).toBe("incomplete")
    } finally {
      await host.stop()
    }
  },
)

test("reads a call an earlier process left with no result as incomplete on the session's rows once its rollout is read", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(unansweredTurn(false)))
  const host = viewer(RESUMED_HOST, RESUMED_CODEX)
  try {
    await host.watch()
    await host.follow(path, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    expect({
      live: callStatusIn(rows(host.frames()), "call_unanswered"),
      replay: callStatusIn(rows(replay.frames), "call_unanswered"),
    }).toEqual({ live: "incomplete", replay: "incomplete" })
  } finally {
    await host.stop()
  }
})

// The earlier process is Codex's, never this plugin's: a plugin started again, or handed the
// session, while one Codex process runs a turn follows that turn, its call with no result and its
// command that runs on alike.
test("keeps a turn the Codex process began before the plugin started again running", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(
    path,
    rollout([
      turnLine(25, "session_meta", { cwd: "/work/new-project", history_mode: "paginated" }),
      ...unansweredTurn(false),
      turnLine(28, "response_item", {
        arguments: JSON.stringify({ cmd: "make test" }),
        call_id: "call_yielded",
        id: "fc_yielded",
        name: "exec_command",
        type: "function_call",
      }),
      turnLine(29, "response_item", {
        call_id: "call_yielded",
        id: "fco_yielded",
        output: RUNNING_OUTPUT,
        type: "function_call_output",
      }),
    ]),
  )
  const host = viewer(RESUMED_HOST, AFTER_KINDS - 60_000)
  try {
    await host.watch()
    await host.follow(path, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const command = rows(replay.frames).findLast(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_yielded",
    )
    expect({
      call: callStatusIn(rows(replay.frames), "call_unanswered"),
      command: command?.kind === "tool-result" ? command.result.status : undefined,
    }).toEqual({ call: "in_progress", command: "in_progress" })
  } finally {
    await host.stop()
  }
})

// The same whole block keeps its words and place in the live view and on a page, after a host
// restart too. The first and later no-id blocks name no sender; a terminal's client id keeps the
// person's row, and queued delivery records keep the Dispatch tag or Envoy sender.
test.each([
  ["an interactive session", "cli"],
  ["a session codex exec started", "exec"],
  ["a rollout with no session_meta", undefined],
] as const)(
  "in %s, live, history and restarted history keep each delegation-shaped message's words, order and recorded sender",
  async (_label, source) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    const inbox = codexInboxDirectory(directory, SESSION)
    const block =
      " \n<realtime_delegation>\n  <input>Answer it.</input>\n  <transcript_delta>user: What changed — ✓?</transcript_delta>\n</realtime_delegation>\n "
    const queuedAt = 1_794_614_400_000
    const queueClientId = (ms: number): string => {
      const time = ms.toString(16).padStart(12, "0")
      return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    }
    recordQueued(inbox, queueClientId(queuedAt + 40), block, {
      content: block,
      dispatchMessageId: "delegation-send",
      eventId: "event-send",
    })
    recordQueued(inbox, queueClientId(queuedAt + 1_040), block, {
      content: block,
      eventId: "event-envoy",
    })
    const line = (index: number, type: string, payload: object): string =>
      JSON.stringify({ timestamp: new Date(AFTER_KINDS - 10 + index).toISOString(), type, payload })
    const userMessage = (index: number, id: string, clientId?: string): string =>
      line(index, "event_msg", {
        type: "item_completed",
        item: {
          type: "UserMessage",
          id,
          ...(clientId === undefined ? {} : { client_id: clientId }),
          content: [{ type: "text", text: block, text_elements: [] }],
        },
      })
    await writeFile(
      path,
      rollout([
        ...(source === undefined ? [] : [line(0, "session_meta", { cwd: "/w", source })]),
        line(1, "event_msg", {
          type: "thread_settings_applied",
          thread_settings: { approval_policy: "never", cwd: "/w" },
        }),
        line(2, "event_msg", { type: "task_started", turn_id: "settings-turn" }),
        userMessage(3, "first-delegation"),
        userMessage(4, "typed", "8b73ada1-99dd-4315-9f41-a8da79cae2a5"),
        userMessage(5, "dispatch", queueClientId(queuedAt + 40)),
        userMessage(6, "envoy", queueClientId(queuedAt + 1_040)),
        userMessage(7, "later-delegation"),
        line(8, "event_msg", { type: "task_complete", turn_id: "settings-turn" }),
        // Enough newer rows that these reach a viewer only on a history page, not in its replay.
        ...padding(210),
      ]),
    )
    /** What a host draws: live, where a viewer watches from the rollout's start, and on the
     *  pages before its replay. */
    const drawn = async (watchFirst: boolean) => {
      const host = viewer()
      try {
        if (watchFirst) await host.watch()
        await host.follow(path, directory)
        if (!watchFirst) await host.watch()
        const replay = await host.ask<AgentStreamReplay>(replayRequest)
        const paged = older(await host.pages(replay.earlier))
        return {
          live: rows(host.frames()).filter((frame) => !keyOf(frame).startsWith("padding-")),
          paged,
          warnings: [...host.warnings],
        }
      } finally {
        await host.stop()
      }
    }
    const first = await drawn(true)
    // A host started again reads the same rollout and inbox, and a viewer opens after it has.
    const restarted = await drawn(false)
    const keys = ["e:first-delegation", "typed", "dispatch", "e:envoy", "e:later-delegation"]
    expect(first.live.map(keyOf)).toEqual(keys)
    const unrecordedHeading = {
      text: `${UNRECORDED_SENDER}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
      type: "text",
    }
    expect(first.live.map(shown)).toEqual([
      expect.objectContaining({
        id: "e:first-delegation",
        parts: [unrecordedHeading, { text: block, type: "text" }],
      }),
      expect.objectContaining({ id: "typed", parts: [{ text: block, type: "text" }] }),
      expect.objectContaining({
        id: "dispatch",
        dispatchMessageId: "delegation-send",
        parts: [{ text: block, type: "text" }],
      }),
      expect.objectContaining({
        id: "e:envoy",
        parts: [
          { text: `Envoy message${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
          { text: block, type: "text" },
        ],
      }),
      expect.objectContaining({
        id: "e:later-delegation",
        parts: [unrecordedHeading, { text: block, type: "text" }],
      }),
    ])
    for (const paged of [first.paged, restarted.paged]) {
      expect(paged.map(keyOf).slice(0, keys.length)).toEqual(keys)
      expect(paged.slice(0, keys.length).map(shown)).toEqual(first.live.map(shown))
    }
    expect([...first.warnings, ...restarted.warnings]).toEqual([])
  },
)

test("a moved session pages only its own rollout, and a page asked of the session before never reaches it", async () => {
  const directory = directories()
  const before = join(directory, "before.jsonl")
  const after = join(directory, "after.jsonl")
  const inbox = codexInboxDirectory(directory, SESSION)
  await writeFile(before, rollout([...kinds, ...padding(210)]))
  await writeFile(
    after,
    rollout(Array.from({ length: 205 }, (_, index) => reply(`moved-${index}`, index))),
  )
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.follow(before, directory)
    await host.watch()
    const old = await host.ask<AgentStreamReplay>(replayRequest)
    if (typeof old.earlier !== "string") throw new Error("the replay named no cursor")
    // A page of the old session asked as the session moves, which the move overtakes.
    host.send(historyRequest(old.earlier), "_INBOX.late")
    host.stream.rebind(MOVED)
    await host.follow(after, directory, MOVED)
    await host.watch(MOVED)
    const replay = await host.ask<AgentStreamReplay>(replayRequest, MOVED)
    // The old session's cursor, signed for a rollout the moved session no longer reads: its
    // refusal settles within microtasks, long before the next page, which reads the rollout.
    host.send(historyRequest(old.earlier), "_INBOX.old-cursor", MOVED)
    const pages = await host.pages(replay.earlier, MOVED)
    await settle()
    expect(host.nats.repliesOn("_INBOX.late")).toEqual([])
    expect(host.nats.repliesOn("_INBOX.old-cursor")).toEqual([])
    expect(older(pages).map(keyOf)).toEqual(["moved-0", "moved-1", "moved-2", "moved-3", "moved-4"])
    const drawn = [...older(pages), ...rows(replay.frames), ...rows(host.frames(MOVED))]
    expect(drawn.filter((frame) => !keyOf(frame).startsWith("moved-"))).toEqual([])
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

/** Changes the rollout at `path` under the live view that read it. */
const changes: readonly (readonly [
  string,
  (path: string, followerRead: () => Promise<void>) => Promise<void>,
  string,
])[] = [
  [
    "written over",
    async (path) => {
      // The same number of bytes, so only the words of one row the page reads change.
      const words = Buffer.from("Reply PADDING-5:")
      const at = (await readFile(path)).indexOf("Reply padding-5:")
      const file = await open(path, "r+")
      try {
        await file.write(words, 0, words.length, at)
      } finally {
        await file.close()
      }
    },
    "a line of the rollout is no longer the one the live view read",
  ],
  [
    "replaced",
    // A byte-identical copy renamed onto the path: the follower moves to it and finds nothing new
    // in it, so the page's own check of the file it reads is what refuses.
    async (path, followerRead) => {
      await writeFile(`${path}.next`, await readFile(path))
      await rename(`${path}.next`, path)
      await followerRead()
    },
    "the rollout was replaced",
  ],
  [
    "cut short",
    async (path) => truncate(path, Math.floor((await stat(path)).size / 2)),
    "the rollout was cut short",
  ],
]

test.each(changes)(
  "refuses a page of a rollout %s since the live view read it, with the reason, and draws no row from it",
  async (_label, change, reason) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    const inbox = codexInboxDirectory(directory, SESSION)
    await writeFile(path, rollout([...kinds, ...padding(210)]))
    await keepDeliveries(inbox)
    const host = viewer()
    try {
      await host.follow(path, directory)
      await host.watch()
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      if (typeof replay.earlier !== "string") throw new Error("the replay named no cursor")
      await change(path, host.read)
      host.send(historyRequest(replay.earlier), "_INBOX.changed")
      const refusal = await until("the page's refusal", () =>
        host.warnings.find((warning) => warning.includes("was refused")),
      )
      expect(refusal).toContain(reason)
      // The refusal is the page's last step that waits on anything: the answer it would have
      // sent comes within the microtasks a settle drains.
      await settle()
      expect(host.nats.repliesOn("_INBOX.changed")).toEqual([])
    } finally {
      await host.stop()
    }
  },
)

/** How the cut `write_stdin`, the command it polled and the `write_stdin` that waited for its own
 *  command's end read in `frames`. */
function interruptStatuses(frames: readonly RowFrame[]) {
  return {
    command: resultStatusIn(frames, CUT_COMMAND),
    cut: resultStatusIn(frames, CUT_POLL),
    ended: resultStatusIn(frames, ENDED_POLL),
  }
}

// A person's stop cuts the call that runs and writes its output as Codex's own fixed words, which
// are all that says so: the call it cut reads incomplete, while the command it polled runs on
// until its record ends it, and a call its command answered reads completed.
test("reads a write_stdin a person's stop cut as incomplete, live and in a replay, while the command it polled runs and once that command ended", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(INTERRUPT.slice(0, -1)))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    expect(interruptStatuses(rows(host.frames()))).toEqual({
      command: "in_progress",
      cut: "incomplete",
      ended: "completed",
    })
    await appendFile(path, rollout(INTERRUPT.slice(-1)))
    await until("the polled command's end", () =>
      resultStatusIn(rows(host.frames()), CUT_COMMAND) === "completed" ? true : undefined,
    )
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const ended = { command: "completed", cut: "incomplete", ended: "completed" }
    expect({
      live: interruptStatuses(rows(host.frames())),
      replay: interruptStatuses(rows(replay.frames)),
    }).toEqual({ live: ended, replay: ended })
  } finally {
    await host.stop()
  }
})

test("reads a write_stdin a person's stop cut as incomplete on a page of earlier turns", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(
    path,
    rollout([...INTERRUPT, ...padding(AGENT_STREAM_LIMITS.historyMessages + 1)]),
  )
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const paged = (await host.pages(replay.earlier)).flatMap((page) => rows(page.frames))
    expect(interruptStatuses(paged)).toEqual({
      command: "completed",
      cut: "incomplete",
      ended: "completed",
    })
  } finally {
    await host.stop()
  }
})

// Only the whole output is Codex's mark of a stopped call: the same words a command printed
// after its own header say nothing of the call.
test("reads a write_stdin whose command printed Codex's words for a stopped call as completed", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const printed = INTERRUPT.slice(0, 21).map((raw) => {
    const line = JSON.parse(raw)
    if (line.payload.call_id !== ENDED_POLL || line.payload.type !== "function_call_output") {
      return raw
    }
    const output = line.payload.output.replace(
      "Output:\n",
      "Output:\naborted by user after 45.0s\n",
    )
    return JSON.stringify({ ...line, payload: { ...line.payload, output } })
  })
  expect(printed).not.toEqual(INTERRUPT.slice(0, 21))
  await writeFile(path, rollout(printed))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    expect(resultStatusIn(rows(host.frames()), ENDED_POLL)).toBe("completed")
  } finally {
    await host.stop()
  }
})

// Codex writes those words in one exact form: an output close to them, in the turn the stop
// ended, is the call's own and says nothing of a stop.
test.each(NEAR_STOPPED_OUTPUTS)(
  "reads %s's whole output %p, close to but not Codex's words for a stopped call, as completed",
  async (toolName, output) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(path, rollout(interruptWith(output, toolName)))
    const host = viewer()
    try {
      await host.watch()
      await host.follow(path, directory)
      expect(resultStatusIn(rows(host.frames()), CUT_POLL)).toBe("completed")
    } finally {
      await host.stop()
    }
  },
)

test.each(OTHER_STOPPED_OUTPUTS)(
  "reads a stopped %s whose whole output is %p as incomplete in the session's rows",
  async (toolName, output) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(path, rollout(interruptWith(output, toolName)))
    const host = viewer()
    try {
      await host.watch()
      await host.follow(path, directory)
      expect(resultStatusIn(rows(host.frames()), CUT_POLL)).toBe("incomplete")
    } finally {
      await host.stop()
    }
  },
)

/** The words of a turn's error, as Codex's own test of a turn that failed on a model at capacity
 *  writes them (app-server-protocol/src/protocol/thread_history.rs:5461-5463 at rust-v0.171.0). */
const MODEL_ERROR = "Selected model is at capacity. Please try a different model."

/** `INTERRUPT`'s line at `index`, from 0, with the fields of `payload` over its own. */
function interruptLine(index: number, payload: object): string {
  const line = JSON.parse(INTERRUPT[index] ?? "{}")
  return JSON.stringify({ ...line, payload: { ...line.payload, ...payload } })
}

/** The first turn's end (line 21) as Codex writes it for a turn that failed on a model error: the
 *  error in the record of its end and no last message (protocol/src/protocol.rs:2474-2501,
 *  core/src/tasks/mod.rs:1062-1080 at rust-v0.171.0). */
const FAILED_END = interruptLine(20, {
  error: { codex_error_info: "server_overloaded", message: MODEL_ERROR },
  last_agent_message: null,
})

/** `INTERRUPT` with its second turn stopped for `reason`: Codex writes the marker of an
 *  interrupted turn (line 37) only for a person's interrupt (core/src/tasks/mod.rs:1265-1272 at
 *  rust-v0.171.0). */
function stoppedAs(reason: string): string[] {
  return [...INTERRUPT.slice(0, 36), interruptLine(37, { reason }), ...INTERRUPT.slice(38)]
}

/** The rows of `INTERRUPT`'s first turn up to its final answer: the person's message, the
 *  `exec_command` call and its result, Codex's words, the `write_stdin` call and its result. */
const FIRST_TURN = [
  "01a2907b-8977-7473-ac58-6a65af383934",
  "fc_07c8bc1dd84b9607016b27091a940487d19e77facdd345dc05",
  "t:call_vCGvArBTRMe34oRM15TC0Anu",
  "msg_07c8bc1dd84b9607016b27093b059887d1ab29ad5e5e59fac7",
  "fc_07c8bc1dd84b9607016b27093b404c87d1a9f0b3d9d8738f10",
  "t:call_75cCV4VK0CstipqJkZHBPZI8",
]
const FIRST_ANSWER = "msg_07c8bc1dd84b9607016b270a48cd4087d195a746ab95c9c007"
/** The rows of `INTERRUPT`'s second turn up to its end, of the same kinds. */
const SECOND_TURN = [
  "01a29082-d12b-7e40-b243-31e2541afb85",
  "fc_07c8bc1dd84b9607016b270af7ce3c87d1ac8fa51c6bb5d3e9",
  "t:call_OXGynW24ASmD6xNOVaR70dCj",
  "msg_07c8bc1dd84b9607016b270b1827f887d1a27b8e8dddff714d",
  "fc_07c8bc1dd84b9607016b270b185d8087d1b34d245831720af5",
  "t:call_VSy2cRmVByMg2wHf7fk1GtQo",
]
const INTERRUPTED_MARKER = "e:msg_01a29084-0896-77c3-9379-21cc8e990a78"
const SUBAGENT_NOTICE = "e:msg_01a29085-c8d1-7840-9e12-b09eda012d3a"

/** The rows of `frames` that are not padding, each as its last frame shows it. */
function turnRows(frames: readonly AgentStreamFrame[]): Map<string, unknown> {
  return shownByKey(rows(frames).filter((frame) => !keyOf(frame).startsWith("padding-")))
}

// A turn that failed or that Codex stopped shows Codex's error in the place of the turn's end,
// after the words and calls it wrote, under Codex; a person's interrupt is no error.
const turnEnds: readonly (readonly [
  string,
  readonly string[],
  readonly string[],
  readonly [string, string] | undefined,
])[] = [
  [
    "ended on a model error after its words and calls",
    [...INTERRUPT.slice(0, 16), FAILED_END],
    [...FIRST_TURN, "e:codex-line-573"],
    ["e:codex-line-573", MODEL_ERROR],
  ],
  [
    "ended on a model error before it wrote anything",
    [...INTERRUPT.slice(0, 5), FAILED_END],
    ["01a2907b-8977-7473-ac58-6a65af383934", "e:codex-line-573"],
    ["e:codex-line-573", MODEL_ERROR],
  ],
  [
    "Codex stopped as replaced",
    stoppedAs("replaced"),
    [...FIRST_TURN, FIRST_ANSWER, ...SECOND_TURN, "e:codex-line-590", SUBAGENT_NOTICE],
    ["e:codex-line-590", "replaced"],
  ],
  [
    "a person interrupted",
    INTERRUPT,
    [...FIRST_TURN, FIRST_ANSWER, ...SECOND_TURN, INTERRUPTED_MARKER, SUBAGENT_NOTICE],
    undefined,
  ],
  [
    "Codex stopped at its budget",
    stoppedAs("budget_limited"),
    [...FIRST_TURN, FIRST_ANSWER, ...SECOND_TURN, "e:codex-line-590", SUBAGENT_NOTICE],
    ["e:codex-line-590", "Goal budget reached - the turn was stopped."],
  ],
]
test.each(turnEnds)(
  "draws a turn that %s, live, on a page and after a restart, in one place",
  async (_label, turn, keys, error) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(path, rollout([...turn, ...padding(AGENT_STREAM_LIMITS.historyMessages + 1)]))
    /** What a host draws: live, where a viewer watches from the rollout's start, and on the pages
     *  before its replay. */
    const drawn = async (watchFirst: boolean) => {
      const host = viewer()
      try {
        if (watchFirst) await host.watch()
        await host.follow(path, directory)
        if (!watchFirst) await host.watch()
        const replay = await host.ask<AgentStreamReplay>(replayRequest)
        return {
          live: turnRows(host.frames()),
          paged: turnRows(older(await host.pages(replay.earlier))),
          warnings: [...host.warnings],
        }
      } finally {
        await host.stop()
      }
    }
    const first = await drawn(true)
    // A host started again reads the same rollout, and a viewer opens after it has.
    const restarted = await drawn(false)
    expect([...first.live.keys()]).toEqual([...keys])
    if (error !== undefined) {
      expect(first.live.get(error[0])).toMatchObject({
        id: error[0],
        parts: [
          { text: `Codex${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
          { text: error[1], type: "text" },
        ],
      })
    }
    for (const paged of [first.paged, restarted.paged]) {
      expect([...paged.keys()]).toEqual([...keys])
      expect([...paged.values()]).toEqual([...first.live.values()])
    }
    expect([...first.warnings, ...restarted.warnings]).toEqual([])
  },
)

/** The frames a watched host publishes for `INTERRUPT` with its first turn ended on a model error
 *  after its words and calls, and its second turn interrupted by a person: the agent view's render
 *  test draws them. */
const FAILED_TURN_FRAMES = join(FIXTURES, "failed-turn.frames.json")

test("publishes the committed frames of a turn that failed after its words and calls, then of a turn a person interrupted", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout([...INTERRUPT.slice(0, 16), FAILED_END, ...INTERRUPT.slice(21)]))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    expect(minted(host.frames())).toEqual(JSON.parse(await readFile(FAILED_TURN_FRAMES, "utf8")))
  } finally {
    await host.stop()
  }
})

/** A person's message of `words` whose item is `id`, under the client id `clientId`, `seconds`
 *  into the rows before those after the committed rollout (`turnLine`). */
function userLine(seconds: number, id: string, words: string, clientId: string): string {
  return turnLine(seconds, "event_msg", {
    type: "item_completed",
    item: {
      client_id: clientId,
      content: [{ text: words, text_elements: [], type: "text" }],
      id,
      type: "UserMessage",
    },
  })
}

// Codex's recorder reopens the rollout's path after a write fails (rollout/src/recorder.rs:
// 1843-1904 at rust-v0.171.0), which makes a file of new lines alone there, and the follower reads it from its first line (`followTranscript`). A
// row of that file is named as a process started on it would name it, and never by an answer
// given for the same byte of the file read before.
test("names a row of a new file that took the rollout's path as a restart names it, not by the answer given at its byte before", async () => {
  const state = directories()
  const path = join(state, "rollout.jsonl")
  // The record main's plugin kept of a line it queued with a take (`readQueuedTakes`).
  const queued = queuedTakesDirectory(state, SESSION)
  await mkdir(queued, { recursive: true })
  await writeFile(
    join(queued, "record.json"),
    JSON.stringify({
      afterByte: 0,
      argument: "Words W",
      order: 0,
      take: { messageId: "send-w", sessionId: SESSION },
    }),
  )
  const typed = "8b73ada1-99dd-4315-9f41-a8da79cae2a5"
  await writeFile(
    path,
    rollout([1, 2, 3].map((index) => userLine(index, `typed-${index}`, `Typed ${index}`, typed))),
  )
  const fresh = [userLine(4, "queued", "Words W", "01a1d759-f248-7b21-8c3d-4e5f60718293")]
  const events: CodexTranscriptEvent[] = []
  const follower = followRollout({
    onEvent: (event) => events.push(event),
    path,
    pollMs: 20,
    sessionId: SESSION,
    stateDirectory: state,
    stream: undefined,
    warn: () => undefined,
  })
  try {
    await follower.read()
    await writeFile(`${path}.next`, rollout(fresh))
    await rename(`${path}.next`, path)
    await follower.read()
    const restart = transcriptReader(inboxDeliveries(state, SESSION))(fresh[0] ?? "", 0)
    expect(restart).toEqual([
      expect.objectContaining({ dispatchMessageId: "send-w", kind: "user" }),
    ])
    expect(events.slice(3)).toEqual(restart)
  } finally {
    follower.stop()
  }
})

/** An `update_plan` call `id` whose list is `plan`, each `[step, status]`, `seconds` into the rows
 *  before those after the committed rollout (`turnLine`), and its output a second later, the words
 *  Codex 0.171.0 answers it with (core/src/tools/handlers/plan.rs:22). */
function planUpdate(
  seconds: number,
  id: string,
  plan: readonly (readonly [string, string])[],
): string[] {
  return [
    turnLine(seconds, "response_item", {
      arguments: JSON.stringify({ plan: plan.map(([step, status]) => ({ status, step })) }),
      call_id: `call_${id}`,
      id: `fc_${id}`,
      name: "update_plan",
      type: "function_call",
    }),
    turnLine(seconds + 1, "response_item", {
      call_id: `call_${id}`,
      output: "Plan updated",
      type: "function_call_output",
    }),
  ]
}

/** The view of each `update_plan` result among `frames`, as its last frame shows it, by its call. */
function planViews(frames: readonly AgentStreamFrame[]): Map<string, unknown> {
  return new Map(
    rows(frames).flatMap((frame): [string, unknown][] =>
      frame.kind === "tool-result" && frame.result.toolName === "update_plan"
        ? [[frame.result.toolCallId, frame.result.view]]
        : [],
    ),
  )
}

// A to-do update's result says what it changed in the session's list before it, so a page that
// holds no earlier update says it too, and a list whose every entry is done leaves the `plan`
// frame when the session's next turn starts, live and as a restart reads the rollout again.
// `update_plan` as Codex 0.171.0 declares it (protocol/src/plan_tool.rs:6-29), built from its
// source: no recorded session turned the tool on.
test("draws each to-do update's result with what it changed in the list before it, live, on a page and after a restart, and lets a done list go when the next turn starts", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(
    path,
    rollout([
      turnLine(0, "event_msg", { turn_id: "turn-plan", type: "task_started" }),
      ...planUpdate(1, "plan_1", [
        ["Read the notes", "in_progress"],
        ["Count the files", "pending"],
      ]),
      ...planUpdate(3, "plan_2", [
        ["Read the notes", "completed"],
        ["Count the files", "completed"],
      ]),
      turnLine(5, "event_msg", { turn_id: "turn-plan", type: "task_complete" }),
      turnLine(6, "event_msg", { turn_id: "turn-later", type: "task_started" }),
      ...padding(AGENT_STREAM_LIMITS.historyMessages + 1),
    ]),
  )
  const drawn = async (watchFirst: boolean) => {
    const host = viewer()
    try {
      if (watchFirst) await host.watch()
      await host.follow(path, directory)
      if (!watchFirst) await host.watch()
      const replay = await host.ask<AgentStreamReplay>({ ...replayRequest, frames: ["plan"] })
      return {
        live: host.frames(),
        paged: older(await host.pages(replay.earlier)),
        pinned: replay.frames.filter((frame) => frame.kind === "plan"),
        warnings: [...host.warnings],
      }
    } finally {
      await host.stop()
    }
  }
  const first = await drawn(true)
  const restarted = await drawn(false)
  const entries = (statuses: readonly [string, string]) => ({
    entries: [
      { content: "Read the notes", status: statuses[0] },
      { content: "Count the files", status: statuses[1] },
    ],
  })
  const views = new Map([
    [
      "call_plan_1",
      {
        changes: [
          { content: "Read the notes", to: "in_progress" },
          { content: "Count the files", to: "pending" },
        ],
        kind: "plan",
        plan: entries(["in_progress", "pending"]),
      },
    ],
    [
      "call_plan_2",
      {
        changes: [
          { content: "Read the notes", from: "in_progress", to: "completed" },
          { content: "Count the files", from: "pending", to: "completed" },
        ],
        kind: "plan",
        plan: entries(["completed", "completed"]),
      },
    ],
  ])
  expect(planViews(first.live)).toEqual(views)
  expect(planViews(first.paged)).toEqual(views)
  expect(planViews(restarted.paged)).toEqual(views)
  const plans = first.live.flatMap((frame): unknown[] =>
    frame.kind === "plan" ? [[frame.toolCallId, frame.plan]] : [],
  )
  expect(plans).toEqual([
    ["call_plan_1", entries(["in_progress", "pending"])],
    ["call_plan_2", entries(["completed", "completed"])],
    [undefined, { entries: [] }],
  ])
  for (const { pinned } of [first, restarted]) {
    expect(pinned).toEqual([expect.objectContaining({ kind: "plan", plan: { entries: [] } })])
    expect(pinned[0]).not.toHaveProperty("toolCallId")
  }
  expect([...first.warnings, ...restarted.warnings]).toEqual([])
})

/** The subagent the recorded notice of `INTERRUPT` names (line 39, `SUBAGENT_NOTICE`), which
 *  Codex writes once the subagent ended, starting no turn of the session's
 *  (core/src/agent/control.rs:583-585, core/src/codex_thread.rs:1097-1103 at rust-v0.171.0). */
const NOTIFIED = "01a29061-1b0b-7261-9ec5-bbe9416a28b4"

/** `INTERRUPT` with its first turn starting `NOTIFIED` with `spawn_agent` and its second turn's
 *  `wait_agent` reading it completed, before the notice of its end: the spawn is the recorded one
 *  of `rollout-0.171.0-nested-task.jsonl` (lines 8, 10, 11) for this thread, and the wait the
 *  recorded one of `rollout-kinds.jsonl` (lines 133 and 135), each at a time of its turn. */
async function notifiedSession(): Promise<string[]> {
  const nested = (await readFile(join(FIXTURES, "rollout-0.171.0-nested-task.jsonl"), "utf8"))
    .trimEnd()
    .split("\n")
  const spawned = [7, 9, 10].map((index, place) => {
    const line = JSON.parse(
      (nested[index] ?? "").replaceAll("01a29075-7916-7763-879b-f00609a35a79", NOTIFIED),
    )
    return JSON.stringify({ ...line, timestamp: `2026-12-19T22:45:45.0${place}0Z` })
  })
  const waited = [
    {
      timestamp: "2026-12-19T22:53:43.000Z",
      type: "response_item",
      payload: {
        arguments: JSON.stringify({ targets: [NOTIFIED], timeout_ms: 120_000 }),
        call_id: "call_wait_notified",
        id: "fc_wait_notified",
        name: "wait_agent",
        namespace: "multi_agent_v1",
        type: "function_call",
      },
    },
    {
      timestamp: "2026-12-19T22:53:43.500Z",
      type: "response_item",
      payload: {
        call_id: "call_wait_notified",
        id: "fco_wait_notified",
        output: JSON.stringify({
          status: { [NOTIFIED]: { completed: "slept" } },
          timed_out: false,
        }),
        type: "function_call_output",
      },
    },
  ].map((line) => JSON.stringify(line))
  return [
    ...INTERRUPT.slice(0, 5),
    ...spawned,
    ...INTERRUPT.slice(5, 25),
    ...waited,
    ...INTERRUPT.slice(25),
  ]
}

/** The session's next turn, after the notice. */
const AFTER_NOTICE = JSON.stringify({
  timestamp: "2026-12-19T22:58:00.000Z",
  type: "event_msg",
  payload: { turn_id: "turn-after-notice", type: "task_started" },
})

/** What the last `subagents` frame among `frames` lists, each child's id and state. */
function pinnedStates(frames: readonly AgentStreamFrame[]): unknown {
  const listed = frames.findLast((frame) => frame.kind === "subagents")
  return listed?.kind === "subagents" ? listed.subagents.map(({ id, state }) => [id, state]) : []
}

// A subagent's notice names the subagent it is about by the id the `subagents` frame names it by,
// from the notice's JSON body, live, on a page and after a restart. Codex writes the notice with
// no turn of the session's, so the ended subagent stays pinned until the session's next turn
// starts, and then leaves; its spawn call's row keeps it.
test("names the subagent a recorded notice is about, live, on a page and after a restart, and keeps it pinned until the next turn starts", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const session = await notifiedSession()
  await writeFile(path, rollout(session))
  const host = viewer()
  let live: Map<string, unknown>
  let paged: Map<string, unknown>
  try {
    await host.watch()
    await host.follow(path, directory)
    expect(turnRows(host.frames()).get(SUBAGENT_NOTICE)).toMatchObject({
      subagentIds: [NOTIFIED],
    })
    expect(pinnedStates(host.frames())).toEqual([[NOTIFIED, "completed"]])
    await appendFile(
      path,
      rollout([AFTER_NOTICE, ...padding(AGENT_STREAM_LIMITS.historyMessages + 1)]),
    )
    await host.read()
    expect(pinnedStates(host.frames())).toEqual([])
    const spawn = turnRows(host.frames()).get("t:call_dCY7UvnzTWwDrNsUdofwXm2X")
    expect(spawn).toMatchObject({ view: { started: [{ id: NOTIFIED, state: "completed" }] } })
    live = turnRows(host.frames())
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    paged = turnRows(older(await host.pages(replay.earlier)))
  } finally {
    await host.stop()
  }
  expect(paged.get(SUBAGENT_NOTICE)).toEqual(live.get(SUBAGENT_NOTICE))
  const restarted = viewer()
  try {
    await restarted.follow(path, directory)
    await restarted.watch()
    const replay = await restarted.ask<AgentStreamReplay>({
      ...replayRequest,
      frames: ["subagents"],
    })
    expect(pinnedStates(replay.frames)).toEqual([])
    const again = turnRows(older(await restarted.pages(replay.earlier)))
    expect(again.get(SUBAGENT_NOTICE)).toEqual(live.get(SUBAGENT_NOTICE))
    expect(restarted.warnings).toEqual([])
  } finally {
    await restarted.stop()
  }
})

// A multi-agent V2 subagent's final answer to its parent is an `agent_message` that holds no
// notice's tags: its author, the subagent's place in the tree of agents, names the subagent it is
// from, as the V2 activity that started the subagent gave that place.
test("names the V2 subagent a recorded final answer to its parent is from, by its author", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, await readFile(join(FIXTURES, "rollout-0.171.0-v2.jsonl")))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    expect(
      turnRows(host.frames()).get("e:amsg_01a28bb0-e895-7261-84e5-f40625fd36cb"),
    ).toMatchObject({
      subagentIds: ["01a28bb0-c55a-7052-ba14-ee169ee51f1f"],
    })
  } finally {
    await host.stop()
  }
})
