import { expect, test } from "bun:test"
import { readdirSync, readFileSync } from "node:fs"
import { join } from "node:path"
import type { AgentStreamPlanEntry, AgentStreamSubagent } from "@legion/contracts"
import { transcriptReader } from "../src/codex/codex-transcript"
import { CodexWork } from "../src/codex/codex-work"

const FIXTURES = join(import.meta.dir, "fixtures", "codex")

function lines(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

function children(name: string): ReadonlyMap<string, readonly string[]> {
  return new Map(
    readdirSync(join(FIXTURES, name)).map((file) => [
      file.slice(0, -".jsonl".length),
      lines(join(name, file)),
    ]),
  )
}

const collaboration = lines("work-0.174.0-collaboration.jsonl")
const multiAgent = lines("work-0.174.0-multi-agent-v1.jsonl")
const codeMode = lines("work-0.174.0-code-mode.jsonl")
const failedChild = lines("work-0.174.0-failed-child.jsonl")
const followup = lines("work-0.174.0-followup.jsonl")
const followupCodeMode = lines("work-0.174.0-followup-code-mode.jsonl")
const multiAgentResume = lines("work-0.174.0-multi-agent-v1-resume.jsonl")
const sendInput = lines("work-0.174.0-multi-agent-v1-send-input.jsonl")
const interrupt = lines("work-0.174.0-interrupt.jsonl")
const idleFail = lines("work-0.174.0-idle-fail.jsonl")
const late = lines("work-0.174.0-late.jsonl")
const multiAgentClose = lines("work-0.174.0-multi-agent-v1-close.jsonl")

const at = (time: string): number => Date.parse(`2026-12-28T${time}Z`)
const atNext = (time: string): number => Date.parse(`2026-12-29T${time}Z`)
const BEFORE_LINES = at("21:00:00.000")
const AFTER_LINES = at("22:00:00.000")

const CHILD = "01a2be8c-3403-70a3-985b-6200990553ea"
const RUSSELL = "01a2be8d-dfab-7392-9596-572e0c72c03b"
const CHECKER = "01a2befc-4974-7a41-bbf3-7a2b0c74e4f5"
const FAILING = "01a2befc-5624-7361-8b04-fcd052a1b7b6"
const PEIRCE = "01a2bf21-d1b6-7a42-9ab2-8f0567157811"
const CARSON = "01a2bf4b-b8e0-7cf3-aea8-78fa5789b0b1"
const LATE = "01a2bf24-7cc2-7122-926c-ba2d17c90e7f"
const CODE_CHECKER = "01a2beff-567b-7f21-a933-9d88c9ce75d5"

interface Shown {
  readonly plan: readonly AgentStreamPlanEntry[]
  readonly subagents: readonly AgentStreamSubagent[]
}

function lineTime(raw: string): number | undefined {
  let entry: unknown
  try {
    entry = JSON.parse(raw)
  } catch {
    return undefined
  }
  if (typeof entry !== "object" || entry === null || !("timestamp" in entry)) return undefined
  const time = typeof entry.timestamp === "string" ? Date.parse(entry.timestamp) : Number.NaN
  return Number.isNaN(time) ? undefined : time
}

function watching(
  startedAt: number,
  rollouts: ReadonlyMap<string, readonly string[]> = new Map(),
  script: readonly string[] = [],
) {
  const shown: Shown[] = []
  const work = new CodexWork({
    publish: (plan, subagents) => void shown.push({ plan, subagents }),
    startedAt,
  })
  const read = transcriptReader()
  const readChild = transcriptReader()
  const next = new Map<string, number>()
  const readChildren = (through: number): void => {
    for (const [id, from] of next) {
      const written = rollouts.get(id) ?? []
      let index = from
      for (; index < written.length; index += 1) {
        const raw = written[index] ?? ""
        if ((lineTime(raw) ?? Number.NEGATIVE_INFINITY) > through) break
        for (const event of readChild(raw)) work.child(id, event)
      }
      next.set(id, index)
    }
  }
  const follow = (through: number): void => {
    const followed = new Set(work.followed())
    for (const id of next.keys()) if (!followed.has(id)) next.delete(id)
    for (const id of followed) if (!next.has(id)) next.set(id, 0)
    readChildren(through)
  }
  const line = (raw: string): void => {
    const time = lineTime(raw)
    if (time !== undefined) readChildren(time - 1)
    for (const event of read(raw)) work.event(event)
    if (time !== undefined) follow(time)
  }
  let fedTo = 0
  return {
    shown,
    work,
    line,
    feed(fed: readonly string[]): void {
      for (const raw of fed) line(raw)
    },
    until(through: number): void {
      follow(through)
    },
    to(word: string): void {
      const end = script.findIndex((raw, index) => index >= fedTo && raw.includes(word))
      if (end === -1) throw new Error(`no line after ${fedTo} holds ${word}`)
      for (; fedTo <= end; fedTo += 1) line(script[fedTo] ?? "")
    },
    rest(): void {
      for (; fedTo < script.length; fedTo += 1) line(script[fedTo] ?? "")
    },
    last(): Shown {
      const latest = shown.at(-1)
      if (latest === undefined) throw new Error("nothing was published")
      return latest
    },
    states(): string[] {
      const distinct: string[] = []
      for (const { subagents } of shown) {
        const now = subagents.map(({ state }) => state).join(",")
        if (now !== distinct.at(-1)) distinct.push(now)
      }
      return distinct
    },
  }
}

function plans(shown: readonly Shown[]): (readonly AgentStreamPlanEntry[])[] {
  const distinct: (readonly AgentStreamPlanEntry[])[] = []
  for (const { plan } of shown) {
    if (JSON.stringify(plan) !== JSON.stringify(distinct.at(-1))) distinct.push(plan)
  }
  return distinct
}

function restored(
  startedAt: number,
  parent: readonly string[],
  rollouts: ReadonlyMap<string, readonly string[]>,
): readonly AgentStreamSubagent[] {
  let latest: readonly AgentStreamSubagent[] = []
  const work = new CodexWork({
    publish: (_plan, subagents) => {
      latest = subagents
    },
    startedAt,
  })
  const read = transcriptReader()
  for (const raw of parent) for (const event of read(raw)) work.event(event)
  const readChild = transcriptReader()
  const done = new Set<string>()
  const unread = (): string | undefined => work.followed().find((id) => !done.has(id))
  for (let id = unread(); id !== undefined; id = unread()) {
    done.add(id)
    for (const raw of rollouts.get(id) ?? []) {
      for (const event of readChild(raw)) work.child(id, event)
      if (!work.followed().includes(id)) break
    }
  }
  return latest
}

function through(fed: readonly string[], word: string): string[] {
  const end = fed.findIndex((line) => line.includes(word))
  if (end === -1) throw new Error(`no line holds ${word}`)
  return fed.slice(0, end + 1)
}

function only(fed: readonly string[], word: string): string {
  const line = fed.find((entry) => entry.includes(word))
  if (line === undefined) throw new Error(`no line holds ${word}`)
  return line
}

type Entry = { timestamp: string; type: string; payload: Record<string, unknown> }

function edited(line: string, time: string, change: (entry: Entry) => void): string {
  const entry = JSON.parse(line) as Entry
  entry.timestamp = time.includes("T") ? time : `2026-12-28T${time}Z`
  change(entry)
  return JSON.stringify(entry)
}

function collabItem(entry: Entry): Record<string, unknown> {
  return entry.payload["item"] as Record<string, unknown>
}

function notification(time: string, agentPath: string, status: unknown): string {
  const text = `<subagent_notification>\n${JSON.stringify({ agent_path: agentPath, status })}\n</subagent_notification>`
  return JSON.stringify({
    payload: { content: [{ text, type: "input_text" }], role: "user", type: "message" },
    timestamp: time,
    type: "response_item",
  })
}

const READ = "Read the notes"
const WRITE = "Write the summary"
const OPENING_PLAN = [
  { content: READ, status: "in_progress" },
  { content: WRITE, status: "pending" },
] as const
const FINISHED_PLAN = [
  { content: READ, status: "completed" },
  { content: WRITE, status: "completed" },
] as const

test("each update_plan call sends the whole list it sets", () => {
  for (const fixture of [collaboration, multiAgent]) {
    const view = watching(BEFORE_LINES)
    view.feed(fixture)
    expect(plans(view.shown)).toEqual([OPENING_PLAN, FINISHED_PLAN])
  }
})

test("a turn that starts after a finished plan clears it, and one after an open plan keeps it", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(multiAgent, '"plan_1"'))
  view.line(edited(only(multiAgent, '"task_started"'), "21:28:18.570", () => {}))
  expect(view.last().plan).toEqual(OPENING_PLAN)
  view.feed(multiAgent)
  view.line(edited(only(multiAgent, '"task_started"'), "21:30:00.000", () => {}))
  expect(view.last().plan).toEqual([])
})

test("a collaboration subagent runs from its start record until its own rollout ends its turn; with no rollout of its own read, the parent's completion record ends it, and the child's own end replaces that end once read", () => {
  const view = watching(BEFORE_LINES, children("work-0.174.0-collaboration"), collaboration)
  view.to('"kind":"started"')
  expect(view.last().subagents).toEqual([
    { id: CHILD, startedAt: 1_798_493_189_132, state: "running", title: "notes_checker" },
  ])
  view.rest()
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("21:26:29.481"),
      id: CHILD,
      startedAt: 1_798_493_189_132,
      state: "completed",
      title: "notes_checker",
    },
  ])
  const parentOnly = watching(BEFORE_LINES)
  parentOnly.feed(collaboration)
  expect(parentOnly.last().subagents).toMatchObject([
    { endedAt: at("21:26:29.484"), id: CHILD, state: "completed" },
  ])
  const before = parentOnly.shown.length
  const readChild = transcriptReader()
  for (const raw of children("work-0.174.0-collaboration").get(CHILD) ?? []) {
    for (const event of readChild(raw)) parentOnly.work.child(CHILD, event)
  }
  expect(parentOnly.shown.slice(before).map(({ subagents }) => subagents[0]?.state)).toEqual([
    "completed",
  ])
  expect(parentOnly.last().subagents).toMatchObject([
    { endedAt: at("21:26:29.481"), id: CHILD, state: "completed" },
  ])
})

test("a multi-agent subagent takes its nickname, and its own rollout ends it; with no rollout of its own, the parent's wait result does", () => {
  const view = watching(BEFORE_LINES, children("work-0.174.0-multi-agent-v1"), multiAgent)
  view.to('"tool":"spawn_agent"')
  expect(view.last().subagents).toEqual([
    { id: RUSSELL, startedAt: 1_798_493_298_602, state: "running", title: "Russell" },
  ])
  view.rest()
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("21:28:18.916"),
      id: RUSSELL,
      startedAt: 1_798_493_298_602,
      state: "completed",
      title: "Russell",
    },
  ])
  const parentOnly = watching(BEFORE_LINES)
  parentOnly.feed(multiAgent)
  expect(parentOnly.last().subagents).toMatchObject([{ id: RUSSELL, state: "completed" }])
  view.line(
    edited(only(multiAgent, '"tool":"close_agent"'), "21:28:19.500", (entry) => {
      collabItem(entry)["agents_states"] = { [RUSSELL]: "running" }
      entry.payload["started_at_ms"] = at("21:28:19.500")
      entry.payload["completed_at_ms"] = at("21:28:19.500")
    }),
  )
  expect(view.last().subagents).toMatchObject([{ endedAt: at("21:28:18.916"), state: "completed" }])
})

test("a child whose own turn errors fails when that turn ends, before the parent hears of it, and leaves at the next turn", () => {
  const view = watching(BEFORE_LINES, children("work-0.174.0-failed-child"), failedChild)
  view.to('"kind":"started"')
  expect(view.last().subagents).toMatchObject([{ id: FAILING, state: "running" }])
  view.until(at("23:28:57.990"))
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("23:28:57.983"),
      id: FAILING,
      startedAt: 1_798_500_537_906,
      state: "failed",
      title: "notes_checker",
    },
  ])
  view.to("CODEX-SECOND")
  expect(view.last().subagents).toEqual([])
})

test("a child that fails while the parent is idle shows failed at once, not at the parent's next turn", () => {
  const FAILED = "01a2bf85-075d-7660-bcd5-a256594513b5"
  const view = watching(BEFORE_LINES, children("work-0.174.0-idle-fail"), idleFail)
  view.to('"task_complete"')
  expect(view.last().subagents).toMatchObject([{ id: FAILED, state: "running" }])
  view.until(atNext("01:58:17.900"))
  const failed: AgentStreamSubagent = {
    endedAt: atNext("01:58:17.820"),
    id: FAILED,
    startedAt: atNext("01:58:16.185"),
    state: "failed",
    title: "notes_checker",
  }
  expect(view.last().subagents).toEqual([failed])
  view.rest()
  expect(view.last().subagents).toEqual([failed])
  view.line(edited(only(idleFail, '"task_started"'), "2026-12-29T01:58:30.000Z", () => {}))
  expect(view.last().subagents).toEqual([])

  const parentOnly = watching(BEFORE_LINES)
  parentOnly.feed(through(idleFail, '"task_complete"'))
  parentOnly.until(atNext("01:58:17.900"))
  expect(parentOnly.last().subagents).toMatchObject([{ id: FAILED, state: "running" }])
})

test("a child that a person stops with turn/interrupt, or that close_agent stops, is incomplete when its own turn is aborted", () => {
  const STOPPED = "01a2bf85-075c-7732-97b5-63ebf535d035"
  const view = watching(BEFORE_LINES, children("work-0.174.0-interrupt"), interrupt)
  view.to('"kind":"started"')
  expect(view.last().subagents).toMatchObject([{ id: STOPPED, state: "running" }])
  view.until(atNext("01:58:17.000"))
  const stopped: AgentStreamSubagent = {
    endedAt: atNext("01:58:16.715"),
    id: STOPPED,
    startedAt: atNext("01:58:16.184"),
    state: "incomplete",
    title: "notes_checker",
  }
  expect(view.last().subagents).toEqual([stopped])
  view.to('"task_complete"')
  expect(view.last().subagents).toEqual([stopped])
  view.rest()
  expect(view.last().subagents).toEqual([])
  const parentOnly = watching(BEFORE_LINES)
  parentOnly.feed(interrupt)
  expect(parentOnly.last().subagents).toMatchObject([{ id: STOPPED, state: "running" }])

  const CLOSED = "01a2bf85-0760-7161-9ebb-d16344a30a90"
  const closed = watching(
    BEFORE_LINES,
    children("work-0.174.0-multi-agent-v1-close"),
    multiAgentClose,
  )
  closed.to('"tool":"close_agent"')
  const aborted: AgentStreamSubagent = {
    endedAt: atNext("01:58:16.308"),
    id: CLOSED,
    startedAt: atNext("01:58:16.156"),
    state: "incomplete",
    title: "Franklin",
  }
  expect(closed.last().subagents).toEqual([aborted])
  closed.to("<subagent_notification>")
  expect(closed.last().subagents).toEqual([aborted])
  expect(closed.states()).toEqual(["running", "incomplete"])
})

test("the parent still ends a running child that it shuts down, and a shutdown changes no ended child", () => {
  const CLOSED = "01a2bf85-0760-7161-9ebb-d16344a30a90"
  const parentOnly = watching(BEFORE_LINES)
  parentOnly.feed(through(multiAgentClose, "<subagent_notification>"))
  expect(parentOnly.last().subagents).toMatchObject([
    { endedAt: atNext("01:58:16.327"), id: CLOSED, state: "incomplete" },
  ])

  const shut = watching(BEFORE_LINES)
  shut.feed(through(multiAgent, '"tool":"spawn_agent"'))
  shut.line(
    edited(only(multiAgent, '"tool":"close_agent"'), "21:28:18.964", (entry) => {
      collabItem(entry)["agents_states"] = { [RUSSELL]: "shutdown" }
    }),
  )
  expect(shut.last().subagents[0]).toMatchObject({
    endedAt: 1_798_493_298_964,
    state: "incomplete",
  })

  const finished = watching(BEFORE_LINES, children("work-0.174.0-multi-agent-v1"))
  finished.feed(multiAgent)
  finished.line(notification("2026-12-28T21:28:19.000Z", RUSSELL, "shutdown"))
  expect(finished.last().subagents[0]).toMatchObject({ state: "completed" })
})

test("a record older than the last record that changed a row changes nothing: with the late follow-up's timings, a shutdown stamped 52.300 that arrives after the child's second turn started at 52.377 leaves it running, and one stamped 52.390 that arrives after the child's own end at 52.455 leaves it completed", () => {
  const running = watching(BEFORE_LINES, children("work-0.174.0-late"), late)
  running.to('"id":"follow_1"')
  running.until(atNext("00:12:52.389"))
  expect(running.last().subagents).toMatchObject([{ id: LATE, state: "running" }])
  running.line(notification("2026-12-29T00:12:52.300Z", "/root/notes_checker", "shutdown"))
  expect(running.last().subagents).toMatchObject([{ id: LATE, state: "running" }])

  const view = watching(BEFORE_LINES, children("work-0.174.0-late"))
  view.feed(late)
  const done: AgentStreamSubagent = {
    endedAt: atNext("00:12:52.455"),
    id: LATE,
    startedAt: atNext("00:12:49.227"),
    state: "completed",
    title: "notes_checker",
  }
  expect(view.last().subagents).toEqual([done])
  view.line(notification("2026-12-29T00:12:52.390Z", "/root/notes_checker", "shutdown"))
  expect(view.last().subagents).toEqual([done])
})

test("a child given a second task runs while it works on it, though the parent records the first task's error during it", () => {
  const view = watching(BEFORE_LINES, children("work-0.174.0-late"), late)
  view.to('"task_complete"')
  view.until(atNext("00:12:51.000"))
  expect(view.last().subagents).toMatchObject([
    { endedAt: atNext("00:12:50.792"), id: LATE, state: "failed" },
  ])
  view.to('"id":"follow_1"')
  view.until(atNext("00:12:52.389"))
  expect(view.last().subagents).toEqual([
    {
      id: LATE,
      startedAt: atNext("00:12:49.227"),
      state: "running",
      title: "notes_checker",
    },
  ])
  view.to('"type":"agent_message"')
  expect(only(late, '"type":"agent_message"')).toContain("Agent errored: ")
  expect(view.last().subagents).toMatchObject([{ id: LATE, state: "running" }])
  view.rest()
  expect(view.states()).toEqual(["running", "failed", "running", "completed"])
  expect(view.last().subagents).toMatchObject([
    { endedAt: atNext("00:12:52.455"), state: "completed" },
  ])
})

test("a host that starts after a subagent started shows it incomplete until its end is recorded, and so a turn it started before the host started", () => {
  const view = watching(AFTER_LINES, children("work-0.174.0-collaboration"), collaboration)
  view.to('"kind":"started"')
  expect(view.last().subagents).toEqual([
    { id: CHILD, startedAt: 1_798_493_189_132, state: "incomplete", title: "notes_checker" },
  ])
  view.rest()
  expect(view.last().subagents[0]).toMatchObject({
    endedAt: at("21:26:29.481"),
    state: "completed",
  })
  expect(view.last().plan).toEqual(FINISHED_PLAN)

  const between = watching(
    atNext("00:55:40.700"),
    children("work-0.174.0-multi-agent-v1-send-input"),
  )
  between.feed(through(sendInput, '"id":"send_1"'))
  between.until(atNext("00:55:40.700"))
  expect(between.last().subagents).toEqual([
    { id: CARSON, startedAt: 1_798_505_740_510, state: "incomplete", title: "Carson" },
  ])
  between.until(atNext("00:55:40.800"))
  expect(between.last().subagents).toMatchObject([
    { endedAt: atNext("00:55:40.768"), state: "completed" },
  ])
})

test("Code Mode records its subagents but no plan, since update_plan runs inside its script", () => {
  const view = watching(BEFORE_LINES, children("work-0.174.0-code-mode"))
  view.feed(codeMode)
  expect(view.last().plan).toEqual([])
  view.until(at("21:29:22.000"))
  expect(view.last()).toEqual({
    plan: [],
    subagents: [
      {
        endedAt: at("21:29:21.586"),
        id: "01a2be8e-d4f9-78c3-b3e0-0cbf095a7ef2",
        startedAt: 1_798_493_361_435,
        state: "incomplete",
        title: "code_child",
      },
    ],
  })
})

test("malformed lines change nothing and throw nothing", () => {
  const rollouts = children("work-0.174.0-multi-agent-v1")
  const clean = watching(BEFORE_LINES, rollouts)
  clean.feed(multiAgent)
  const noisy = watching(BEFORE_LINES, rollouts)
  const plan = only(multiAgent, '"plan_1"')
  const junk = [
    "",
    "not json",
    "null",
    "[]",
    '{"type":"response_item","payload":"update_plan"}',
    '{"type":"response_item","payload":{"type":"function_call","name":"update_plan","arguments":"{bad"}}',
    '{"type":"response_item","payload":{"type":"function_call","name":"update_plan","arguments":7}}',
    edited(plan, "21:28:18.600", (entry) => {
      entry.payload["arguments"] = JSON.stringify({
        plan: [
          { status: "in_progress", step: "A good step" },
          { status: "done", step: "A step with an unknown status" },
        ],
      })
    }),
    edited(plan, "21:28:18.600", (entry) => {
      entry.payload["arguments"] = JSON.stringify({ plan: "none" })
    }),
    '{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","receiver_agents":"x","agents_states":null}}}',
    '{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CollabAgentToolCall","tool":"spawn_agent","receiver_agents":[null,{"thread_id":5}],"agents_states":{"x":{"completed":1}}}}}',
    '{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"SubAgentActivity","kind":"started"}}}',
    '{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"SubAgentActivity","kind":"completed","agent_thread_id":"unknown"}}}',
    '{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<subagent_notification>\\n{not json\\n</subagent_notification>"}]}}',
    '{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<subagent_notification>\\n{\\"agent_path\\":\\"unknown\\",\\"status\\":\\"shutdown\\"}\\n</subagent_notification>"}]}}',
  ]
  const half = Math.floor(multiAgent.length / 2)
  expect(() => {
    noisy.feed(multiAgent.slice(0, half))
    noisy.feed(junk)
    for (const raw of junk) {
      for (const event of transcriptReader()(raw)) noisy.work.child(RUSSELL, event)
    }
    noisy.feed(multiAgent.slice(half))
  }).not.toThrow()
  expect(plans(noisy.shown)).toEqual(plans(clean.shown))
  expect(noisy.last()).toEqual(clean.last())
})

test("publish sends the current lists, and reset empties both", () => {
  const view = watching(BEFORE_LINES)
  view.work.publish()
  expect(view.last()).toEqual({ plan: [], subagents: [] })
  view.feed(multiAgent)
  view.work.reset()
  expect(view.last()).toEqual({ plan: [], subagents: [] })
  expect(view.work.followed()).toEqual([])
  view.feed(through(collaboration, '"plan_1"'))
  expect(view.last()).toEqual({ plan: OPENING_PLAN, subagents: [] })
})

test("a subagent that ended in an earlier turn leaves when a turn starts, and is followed until its own rollout passes that turn's start; one that ended while idle stays through the next turn", () => {
  const started = only(multiAgent, '"task_started"')
  const view = watching(BEFORE_LINES, children("work-0.174.0-multi-agent-v1"))
  view.feed(multiAgent)
  expect(view.last().subagents).toMatchObject([{ id: RUSSELL, state: "completed" }])
  expect(view.work.followed()).toEqual([RUSSELL])
  view.line(edited(started, "21:29:00.000", () => {}))
  expect(view.last().subagents).toEqual([])
  expect(view.work.followed()).toEqual([RUSSELL])
  view.work.child(RUSSELL, { at: at("21:29:01.000"), kind: "turn-started", turnId: "later" })
  expect(view.last().subagents).toEqual([])
  expect(view.work.followed()).toEqual([])

  const FAILED = "01a2bf85-075d-7660-bcd5-a256594513b5"
  const idle = watching(BEFORE_LINES, children("work-0.174.0-idle-fail"))
  idle.feed(idleFail)
  expect(idle.last().subagents).toMatchObject([{ id: FAILED, state: "failed" }])
  idle.line(edited(only(idleFail, '"task_started"'), "2026-12-29T01:58:31.000Z", () => {}))
  expect(idle.last().subagents).toEqual([])
})

test("a subagent still running when a turn starts stays, and a stopping host ends it as incomplete", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(collaboration, '"kind":"started"'))
  view.line(edited(only(collaboration, '"task_started"'), "21:26:29.300", () => {}))
  expect(view.last().subagents).toMatchObject([{ id: CHILD, state: "running" }])
  const before = view.shown.length
  view.work.stop(at("21:26:40.000"))
  view.work.stop(at("21:26:41.000"))
  expect(view.shown.length).toBe(before + 1)
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("21:26:40.000"),
      id: CHILD,
      startedAt: 1_798_493_189_132,
      state: "incomplete",
      title: "notes_checker",
    },
  ])
})

test("a failed spawn starts no subagent, and an undated start is incomplete with no start time", () => {
  const failed = watching(BEFORE_LINES)
  const spawn = '"type":"CollabAgentToolCall","id":"spawn_1"'
  failed.feed(through(multiAgent, spawn).slice(0, -1))
  failed.line(
    edited(only(multiAgent, spawn), "21:28:18.612", (entry) => {
      collabItem(entry)["status"] = "failed"
    }),
  )
  expect(failed.last().subagents).toEqual([])
  const undated = watching(BEFORE_LINES)
  undated.line(
    JSON.stringify({
      type: "event_msg",
      payload: {
        type: "item_completed",
        item: {
          type: "SubAgentActivity",
          kind: "started",
          agent_thread_id: "undated-agent",
          agent_path: "/root/undated",
        },
      },
    }),
  )
  expect(undated.last().subagents).toEqual([
    { id: "undated-agent", state: "incomplete", title: "undated" },
  ])
})

test("a v1 child closed, resumed and given input in a later turn comes back when its own rollout starts that task", () => {
  const view = watching(
    BEFORE_LINES,
    children("work-0.174.0-multi-agent-v1-resume"),
    multiAgentResume,
  )
  view.to('"id":"close_1"')
  expect(view.last().subagents).toMatchObject([
    { endedAt: atNext("00:09:54.563"), id: PEIRCE, state: "completed", title: "Peirce" },
  ])
  view.to('"id":"resume_1"')
  expect(view.last().subagents).toEqual([])
  view.to('"id":"send_1"')
  expect(view.last().subagents).toEqual([])
  view.until(atNext("00:09:57.400"))
  expect(view.last().subagents).toEqual([
    { id: PEIRCE, startedAt: atNext("00:09:57.394"), state: "running", title: "Peirce" },
  ])
  view.rest()
  expect(view.last().subagents).toEqual([
    {
      endedAt: atNext("00:09:57.565"),
      id: PEIRCE,
      startedAt: atNext("00:09:57.394"),
      state: "completed",
      title: "Peirce",
    },
  ])
})

test("send_input to a finished v1 child runs it again in the same turn and in a later one, and its own rollout ends that task though the parent does not wait for it", () => {
  const rollouts = children("work-0.174.0-multi-agent-v1-send-input")
  const notWaited = sendInput.filter((line) => !line.includes('"tool":"wait"'))
  const view = watching(BEFORE_LINES, rollouts)
  view.feed(notWaited)
  expect(view.states()).toEqual([
    "running",
    "completed",
    "running",
    "completed",
    "",
    "running",
    "completed",
  ])
  expect(view.last().subagents).toEqual([
    {
      endedAt: atNext("00:55:42.692"),
      id: CARSON,
      startedAt: atNext("00:55:42.533"),
      state: "completed",
      title: "Carson",
    },
  ])
  const parentOnly = watching(BEFORE_LINES)
  parentOnly.feed(notWaited)
  expect(parentOnly.states()).toEqual(["running", "completed", ""])
  for (const status of ["not_found", "shutdown"]) {
    const gone = watching(BEFORE_LINES, rollouts)
    gone.feed(through(sendInput, '"id":"wait_1"'))
    gone.line(
      edited(only(sendInput, '"id":"send_1"'), "2026-12-29T00:55:40.691Z", (entry) => {
        collabItem(entry)["agents_states"] = { [CARSON]: status }
      }),
    )
    expect(gone.last().subagents.map(({ state }) => state)).toEqual(["completed"])
  }
})

test("an unwaited send_input task whose turn starts after the main agent's next turn started still brings the row back while it runs", () => {
  const notWaited = sendInput.filter((line) => !line.includes('"tool":"wait"'))
  const late = new Map(
    [...children("work-0.174.0-multi-agent-v1-send-input")].map(([id, written]) => [
      id,
      written.map((raw) => {
        const time = lineTime(raw)
        if (time === undefined || time < atNext("00:55:42.000")) return raw
        return edited(raw, new Date(time + 500).toISOString(), () => {})
      }),
    ]),
  )
  const view = watching(BEFORE_LINES, late)
  view.feed(notWaited)
  view.line(edited(only(sendInput, '"task_started"'), "2026-12-29T00:55:42.900Z", () => {}))
  view.until(atNext("00:55:43.100"))
  expect(view.last().subagents).toEqual([
    { id: CARSON, startedAt: atNext("00:55:43.033"), state: "running", title: "Carson" },
  ])
  view.until(Number.POSITIVE_INFINITY)
  expect(view.last().subagents).toMatchObject([
    { endedAt: atNext("00:55:43.192"), id: CARSON, state: "completed" },
  ])
})

test("followup_task runs an ended child again and brings its row back in a later turn; send_message does not", () => {
  const rollouts = children("work-0.174.0-followup")
  const view = watching(BEFORE_LINES, rollouts, followup)
  view.to('"kind":"completed"')
  expect(view.last().subagents).toMatchObject([{ id: CHECKER, state: "completed" }])
  view.to('"id":"follow_1"')
  view.until(at("23:28:54.800"))
  expect(view.last().subagents).toEqual([
    { id: CHECKER, startedAt: 1_798_500_534_651, state: "running", title: "notes_checker" },
  ])
  view.to('"id":"wait_2"')
  const second: AgentStreamSubagent = {
    endedAt: at("23:28:54.833"),
    id: CHECKER,
    startedAt: 1_798_500_534_651,
    state: "completed",
    title: "notes_checker",
  }
  expect(view.last().subagents).toEqual([second])
  view.to('"id":"send_1"')
  expect(view.last().subagents).toEqual([second])
  view.to("CODEX-SECOND")
  expect(view.last().subagents).toEqual([])
  view.to('"id":"follow_2"')
  view.until(at("23:28:56.330"))
  expect(view.last().subagents).toEqual([
    { id: CHECKER, startedAt: at("23:28:56.319"), state: "running", title: "notes_checker" },
  ])
  view.rest()
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("23:28:56.381"),
      id: CHECKER,
      startedAt: at("23:28:56.319"),
      state: "completed",
      title: "notes_checker",
    },
  ])

  const firstTurn = (rollouts.get(CHECKER) ?? []).filter(
    (raw) => (lineTime(raw) ?? 0) < at("23:28:56.000"),
  )
  const message = watching(BEFORE_LINES, new Map([[CHECKER, firstTurn]]))
  message.feed(through(followup, "CODEX-SECOND"))
  message.line(
    edited(only(followup, '"id":"send_1"'), "23:28:56.316", (entry) => {
      entry.payload["started_at_ms"] = at("23:28:56.316")
    }),
  )
  message.until(at("23:28:57.000"))
  expect(message.last().subagents).toEqual([])
  expect(message.work.followed()).toEqual([CHECKER])
  message.line(edited(only(followup, '"task_started"'), "23:28:58.000", () => {}))
  message.work.child(CHECKER, { at: at("23:28:59.000"), kind: "turn-started", turnId: "later" })
  expect(message.last().subagents).toEqual([])
  expect(message.work.followed()).toEqual([])
})

test("in Code Mode, where a follow-up and a message write the same record, the child's own rollout runs it again and brings its row back in a later turn", () => {
  const view = watching(BEFORE_LINES, children("work-0.174.0-followup-code-mode"), followupCodeMode)
  view.to("Child check 1 finished.")
  expect(view.last().subagents).toMatchObject([{ state: "completed", title: "notes_checker" }])
  view.to('"kind":"interacted"')
  view.until(at("23:32:14.820"))
  expect(view.last().subagents).toMatchObject([{ state: "running" }])
  view.to("CODEX-SECOND")
  expect(view.last().subagents).toEqual([])
  view.rest()
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("23:32:17.175"),
      id: CODE_CHECKER,
      startedAt: at("23:32:17.095"),
      state: "completed",
      title: "notes_checker",
    },
  ])
})

test("a host that reads the parent's whole rollout before each child's own shows the rows that reading them as they were written shows", () => {
  const recordings = [
    [collaboration, "work-0.174.0-collaboration"],
    [multiAgent, "work-0.174.0-multi-agent-v1"],
    [failedChild, "work-0.174.0-failed-child"],
    [followup, "work-0.174.0-followup"],
    [followupCodeMode, "work-0.174.0-followup-code-mode"],
    [multiAgentResume, "work-0.174.0-multi-agent-v1-resume"],
    [sendInput, "work-0.174.0-multi-agent-v1-send-input"],
    [interrupt, "work-0.174.0-interrupt"],
    [idleFail, "work-0.174.0-idle-fail"],
    [late, "work-0.174.0-late"],
    [multiAgentClose, "work-0.174.0-multi-agent-v1-close"],
    [lines("work-0.174.0-many-turns.jsonl"), "work-0.174.0-many-turns"],
  ] as const
  for (const startedAt of [at("00:00:00.000"), Date.parse("2027-01-01T00:00:00.000Z")]) {
    for (const [parent, dir] of recordings) {
      const rollouts = children(dir)
      const view = watching(startedAt, rollouts)
      view.feed(parent)
      view.until(Number.POSITIVE_INFINITY)
      expect({ dir, rows: restored(startedAt, parent, rollouts) }).toEqual({
        dir,
        rows: view.last().subagents,
      })
    }
  }
})

function saidAs(words: string, kind: string, time = "23:28:58.200"): string {
  return JSON.stringify({
    payload: {
      content: [{ text: words, type: "input_text" }],
      id: "msg_said",
      internal_chat_message_metadata_passthrough: { content_item_kinds: [kind] },
      role: "user",
      type: "message",
    },
    timestamp: `2026-12-28T${time}Z`,
    type: "response_item",
  })
}

const NOTICE = `<subagent_notification>\n{"agent_path":"/root/notes_checker","status":{"completed":"ok"}}\n</subagent_notification>`

test("a notice ends its child only where Codex itself delivers it, not where other text holds the same words", () => {
  const running = (): ReturnType<typeof watching> => {
    const view = watching(BEFORE_LINES)
    view.feed(through(failedChild, '"kind":"started"'))
    expect(view.last().subagents).toMatchObject([{ state: "running" }])
    return view
  }
  const delivered = running()
  delivered.line(
    saidAs(NOTICE.replace('{"completed":"ok"}', '"shutdown"'), "multi_agent.subagent_notification"),
  )
  expect(delivered.last().subagents).toMatchObject([{ state: "incomplete" }])
  for (const [words, kind] of [
    [`Example payload: ${NOTICE}`, "multi_agent.inter_agent_message"],
    [NOTICE, "multi_agent.inter_agent_message"],
    [`Example payload: ${NOTICE}`, "multi_agent.subagent_notification"],
    [NOTICE, "user.text"],
  ] as const) {
    const view = running()
    const before = view.last().subagents
    view.line(saidAs(words, kind))
    expect(view.last().subagents).toEqual(before)
  }
})

test("a notice without its closing words is read once, however many times it opens", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(failedChild, '"kind":"started"'))
  const before = view.last().subagents
  const line = saidAs(
    `<subagent_notification>{"agent_path":"/root/notes_checker"`.repeat(10_000),
    "multi_agent.subagent_notification",
  )
  expect(line.length).toBeGreaterThan(200_000)
  const started = performance.now()
  view.line(line)
  expect(performance.now() - started).toBeLessThan(500)
  expect(view.last().subagents).toEqual(before)
})

const ERRORED =
  '"text":"Message Type: FINAL_ANSWER\\nTask name: /root\\nSender: /root/notes_checker\\nPayload:\\nAgent errored: '

test("a child shut down before its own rollout records a turn ends incomplete at the parent's FINAL_ANSWER shutdown message; the error and Guardian messages leave its run and end to its own rollout", () => {
  const said = (
    payload: string,
    change: (entry: Entry) => void = () => {},
    rollouts: ReadonlyMap<string, readonly string[]> = new Map(),
  ): readonly AgentStreamSubagent[] => {
    const view = watching(BEFORE_LINES, rollouts)
    view.feed(through(failedChild, '"kind":"started"'))
    view.line(
      edited(only(failedChild, ERRORED), "23:28:58.100", (entry) => {
        const [part] = entry.payload["content"] as { text: string }[]
        if (part !== undefined) {
          part.text = part.text.replace(/Payload:\n[\s\S]*$/, `Payload:\n${payload}`)
        }
        change(entry)
      }),
    )
    return view.last().subagents
  }
  expect(said("Agent shut down.")).toEqual([
    {
      endedAt: at("23:28:58.100"),
      id: FAILING,
      startedAt: 1_798_500_537_906,
      state: "incomplete",
      title: "notes_checker",
    },
  ])
  for (const [payload, change] of [
    ["Agent errored: x", () => {}],
    ["Agent interrupted by Guardian: too many denials", () => {}],
    ["Agent shut down. Later work follows.", () => {}],
    [
      "Agent shut down.",
      (entry: Entry) => {
        entry.payload["author"] = "/root/other"
      },
    ],
    [
      "Agent shut down.",
      (entry: Entry) => {
        entry.payload["recipient"] = "/root/other"
      },
    ],
  ] as const) {
    expect(said(payload, change)).toMatchObject([{ id: FAILING, state: "running" }])
  }
  expect(said("Agent shut down.", () => {}, children("work-0.174.0-failed-child"))).toMatchObject([
    { endedAt: at("23:28:57.983"), id: FAILING, state: "failed" },
  ])
})

function subagentItem(time: string, item: Record<string, unknown>): string {
  const ms = atNext(time)
  return JSON.stringify({
    payload: { completed_at_ms: ms, item, started_at_ms: ms, type: "item_completed" },
    timestamp: new Date(ms).toISOString(),
    type: "event_msg",
  })
}

function turnLine(time: string, type: string, turn: string): string {
  return JSON.stringify({
    payload: { turn_id: turn, type },
    timestamp: new Date(atNext(time)).toISOString(),
    type: "event_msg",
  })
}

const activity = (time: string, call: string, kind: string): string =>
  subagentItem(time, {
    agent_path: "/root/notes",
    agent_thread_id: "kid",
    id: call,
    kind,
    type: "SubAgentActivity",
  })

const collab = (time: string, tool: string, state: string): string =>
  subagentItem(time, {
    agents_states: { kid: state },
    id: `call_${tool}`,
    receiver_agents: tool === "spawn_agent" ? [{ agent_nickname: "notes", thread_id: "kid" }] : [],
    status: "completed",
    tool,
    type: "CollabAgentToolCall",
  })

test("a child still at work when the host restarts runs again when the main agent gives it more work, and ends with its own turn", () => {
  const v2 = [
    activity("01:00:01.000", "call_spawn", "started"),
    JSON.stringify({
      payload: {
        arguments: "{}",
        call_id: "call_follow",
        name: "followup_task",
        type: "function_call",
      },
      timestamp: new Date(atNext("01:00:20.900")).toISOString(),
      type: "response_item",
    }),
    activity("01:00:21.000", "call_follow", "interacted"),
  ]
  const v1 = [
    collab("01:00:01.000", "spawn_agent", "pending_init"),
    collab("01:00:21.000", "send_input", "running"),
  ]
  for (const [spawned, ...given] of [v2, v1]) {
    for (const nextTurn of [true, false]) {
      const { shown, work, feed } = watching(atNext("01:00:10.000"))
      feed([turnLine("01:00:00.000", "task_started", "one"), spawned ?? ""])
      const child = transcriptReader()
      for (const event of child(turnLine("01:00:01.010", "task_started", "kid")))
        work.child("kid", event)
      expect(shown.at(-1)?.subagents.map(({ state }) => state)).toEqual(["incomplete"])
      if (nextTurn) {
        feed([
          turnLine("01:00:05.000", "task_complete", "one"),
          turnLine("01:00:20.000", "task_started", "two"),
        ])
        expect(shown.at(-1)?.subagents).toEqual([])
      }
      feed(given)
      expect(shown.at(-1)?.subagents.map(({ state }) => state)).toEqual(["running"])
      for (const event of child(turnLine("01:00:40.000", "task_complete", "kid")))
        work.child("kid", event)
      expect(shown.at(-1)?.subagents.map(({ endedAt, state }) => [state, endedAt])).toEqual([
        ["completed", atNext("01:00:40.000")],
      ])
    }
  }
})
