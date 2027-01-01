import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import type { AgentStreamPlanEntry, AgentStreamSubagent } from "@legion/contracts"
import { transcriptReader } from "../src/codex/codex-transcript"
import { CodexWork } from "../src/codex/codex-work"

const FIXTURES = join(import.meta.dir, "fixtures", "codex")

function lines(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

const collaboration = lines("work-0.174.0-collaboration.jsonl")
const multiAgent = lines("work-0.174.0-multi-agent-v1.jsonl")
const codeMode = lines("work-0.174.0-code-mode.jsonl")
const failedChild = lines("work-0.174.0-failed-child.jsonl")
const followup = lines("work-0.174.0-followup.jsonl")
const followupCodeMode = lines("work-0.174.0-followup-code-mode.jsonl")
const multiAgentResume = lines("work-0.174.0-multi-agent-v1-resume.jsonl")

const at = (time: string): number => Date.parse(`2026-12-28T${time}Z`)
const BEFORE_LINES = at("21:00:00.000")
const AFTER_LINES = at("22:00:00.000")

const CHILD = "01a2be8c-3403-70a3-985b-6200990553ea"
const RUSSELL = "01a2be8d-dfab-7392-9596-572e0c72c03b"
const CHECKER = "01a2befc-4974-7a41-bbf3-7a2b0c74e4f5"
const FAILING = "01a2befc-5624-7361-8b04-fcd052a1b7b6"
const PEIRCE = "01a2bf21-d1b6-7a42-9ab2-8f0567157811"
const CARSON = "01a2bf4b-b8e0-7cf3-aea8-78fa5789b0b1"

interface Shown {
  readonly plan: readonly AgentStreamPlanEntry[]
  readonly subagents: readonly AgentStreamSubagent[]
}

function watching(startedAt: number) {
  const shown: Shown[] = []
  const work = new CodexWork({
    publish: (plan, subagents) => void shown.push({ plan, subagents }),
    startedAt,
  })
  const read = transcriptReader()
  const line = (raw: string): void => {
    for (const event of read(raw)) work.event(event)
  }
  return {
    shown,
    work,
    line,
    feed(fed: readonly string[]): void {
      for (const raw of fed) line(raw)
    },
    last(): Shown {
      const latest = shown.at(-1)
      if (latest === undefined) throw new Error("nothing was published")
      return latest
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
  entry.timestamp = `2026-12-28T${time}Z`
  change(entry)
  return JSON.stringify(entry)
}

function collabItem(entry: Entry): Record<string, unknown> {
  return entry.payload["item"] as Record<string, unknown>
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

test("a collaboration subagent runs from its start record to its completion record", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(collaboration, '"kind":"started"'))
  expect(view.last().subagents).toEqual([
    {
      id: CHILD,
      startedAt: 1_798_493_189_132,
      state: "running",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
  view.feed(collaboration)
  expect(view.last().subagents).toEqual([
    {
      endedAt: 1_798_493_189_484,
      id: CHILD,
      startedAt: 1_798_493_189_132,
      state: "completed",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
})

test("an interrupted collaboration subagent is incomplete", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(collaboration, '"kind":"started"'))
  view.line(
    edited(only(collaboration, '"kind":"completed"'), "21:26:29.484", (entry) => {
      collabItem(entry)["kind"] = "interrupted"
    }),
  )
  expect(view.last().subagents).toEqual([
    {
      endedAt: 1_798_493_189_484,
      id: CHILD,
      startedAt: 1_798_493_189_132,
      state: "incomplete",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
})

test("a multi-agent subagent takes its nickname and the states its tool calls report", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(multiAgent, '"tool":"spawn_agent"'))
  expect(view.last().subagents).toEqual([
    {
      id: RUSSELL,
      startedAt: 1_798_493_298_602,
      state: "running",
      title: "Russell",
      toolCallId: "spawn_1",
    },
  ])
  view.feed(multiAgent)
  expect(view.last().subagents).toEqual([
    {
      endedAt: 1_798_493_298_919,
      id: RUSSELL,
      startedAt: 1_798_493_298_602,
      state: "completed",
      title: "Russell",
      toolCallId: "spawn_1",
    },
  ])
})

test("a subagent notification ends a multi-agent subagent", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(multiAgent, '"tool":"spawn_agent"'))
  view.line(only(multiAgent, "<subagent_notification>"))
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("21:28:18.929"),
      id: RUSSELL,
      startedAt: 1_798_493_298_602,
      state: "completed",
      title: "Russell",
      toolCallId: "spawn_1",
    },
  ])
})

test("an errored subagent fails, a shut-down running one is incomplete, and a resumed one runs", () => {
  const close = only(multiAgent, '"tool":"close_agent"')
  const failed = watching(BEFORE_LINES)
  failed.feed(through(multiAgent, '"tool":"spawn_agent"'))
  failed.line(
    edited(only(multiAgent, '"tool":"wait"'), "21:28:18.919", (entry) => {
      collabItem(entry)["agents_states"] = { [RUSSELL]: { errored: "the child stopped" } }
    }),
  )
  expect(failed.last().subagents[0]).toMatchObject({ endedAt: 1_798_493_298_919, state: "failed" })

  const shut = watching(BEFORE_LINES)
  shut.feed(through(multiAgent, '"tool":"spawn_agent"'))
  const shutdown = edited(close, "21:28:18.964", (entry) => {
    collabItem(entry)["agents_states"] = { [RUSSELL]: "shutdown" }
  })
  shut.line(shutdown)
  expect(shut.last().subagents[0]).toMatchObject({
    endedAt: 1_798_493_298_964,
    state: "incomplete",
  })

  const finished = watching(BEFORE_LINES)
  finished.feed(multiAgent)
  finished.line(shutdown)
  expect(finished.last().subagents[0]).toMatchObject({ state: "completed" })
  finished.line(
    edited(only(multiAgent, '"tool":"wait"'), "21:29:00.000", (entry) => {
      const item = collabItem(entry)
      item["tool"] = "resume_agent"
      item["agents_states"] = { [RUSSELL]: "running" }
    }),
  )
  expect(finished.last().subagents).toEqual([
    {
      id: RUSSELL,
      startedAt: 1_798_493_298_602,
      state: "running",
      title: "Russell",
      toolCallId: "spawn_1",
    },
  ])
})

test("a host that starts after a subagent started shows it incomplete until its end is recorded", () => {
  const view = watching(AFTER_LINES)
  view.feed(through(collaboration, '"kind":"started"'))
  expect(view.last().subagents).toEqual([
    {
      id: CHILD,
      startedAt: 1_798_493_189_132,
      state: "incomplete",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
  view.feed(collaboration)
  expect(view.last().subagents[0]).toMatchObject({ endedAt: 1_798_493_189_484, state: "completed" })
  expect(view.last().plan).toEqual(FINISHED_PLAN)

  const stale = watching(AFTER_LINES)
  stale.feed(through(multiAgent, '"tool":"spawn_agent"'))
  stale.line(
    edited(only(multiAgent, '"tool":"wait"'), "21:28:30.000", (entry) => {
      collabItem(entry)["agents_states"] = { [RUSSELL]: "running" }
    }),
  )
  expect(stale.last().subagents).toEqual([
    {
      id: RUSSELL,
      startedAt: 1_798_493_298_602,
      state: "incomplete",
      title: "Russell",
      toolCallId: "spawn_1",
    },
  ])
})

test("Code Mode records its subagents but no plan, since update_plan runs inside its script", () => {
  const view = watching(BEFORE_LINES)
  view.feed(codeMode)
  expect(view.last()).toEqual({
    plan: [],
    subagents: [
      {
        id: "01a2be8e-d4f9-78c3-b3e0-0cbf095a7ef2",
        startedAt: 1_798_493_361_435,
        state: "running",
        title: "code_child",
        toolCallId: "exec-25f44c0e-9c64-4a36-8943-e4cd02c99e3a",
      },
    ],
  })
})

test("each recorded subagent names the call that started it: the spawn call, or in Code Mode the script's spawn record", () => {
  const named = (fed: readonly string[]) => {
    const view = watching(BEFORE_LINES)
    view.feed(fed)
    return view.shown.flatMap(({ subagents }) =>
      subagents.map(({ id, toolCallId }) => [id, toolCallId]),
    )
  }
  expect(new Set(named(collaboration).map(String))).toEqual(new Set([`${CHILD},spawn_1`]))
  expect(new Set(named(multiAgent).map(String))).toEqual(new Set([`${RUSSELL},spawn_1`]))
  expect(new Set(named(codeMode).map(String))).toEqual(
    new Set(["01a2be8e-d4f9-78c3-b3e0-0cbf095a7ef2,exec-25f44c0e-9c64-4a36-8943-e4cd02c99e3a"]),
  )
})

test("malformed lines change nothing and throw nothing", () => {
  const clean = watching(BEFORE_LINES)
  clean.feed(multiAgent)
  const noisy = watching(BEFORE_LINES)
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
    '{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<subagent_notification>\\n{\\"agent_path\\":\\"unknown\\",\\"status\\":\\"running\\"}\\n</subagent_notification>"}]}}',
  ]
  const half = Math.floor(multiAgent.length / 2)
  expect(() => {
    noisy.feed(multiAgent.slice(0, half))
    noisy.feed(junk)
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
  view.feed(through(collaboration, '"plan_1"'))
  expect(view.last()).toEqual({ plan: OPENING_PLAN, subagents: [] })
})

test("a subagent that ended in an earlier turn leaves when a turn starts, and one that ended while idle stays through the next", () => {
  const started = only(multiAgent, '"task_started"')
  const completed = only(multiAgent, '"task_complete"')
  const view = watching(BEFORE_LINES)
  view.feed(multiAgent)
  view.line(edited(started, "21:29:00.000", () => {}))
  expect(view.last().subagents).toEqual([])

  const idle = watching(BEFORE_LINES)
  idle.feed(through(collaboration, '"kind":"started"'))
  idle.line(edited(completed, "21:26:29.200", () => {}))
  idle.line(only(collaboration, '"kind":"completed"'))
  idle.line(edited(started, "21:26:30.000", () => {}))
  expect(idle.last().subagents).toMatchObject([{ id: CHILD, state: "completed" }])
  idle.line(edited(completed, "21:26:31.000", () => {}))
  idle.line(edited(started, "21:26:32.000", () => {}))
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
      toolCallId: "spawn_1",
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

test("resume_agent alone changes nothing, and send_input runs the child again and brings its row back", () => {
  const upTo = (word: string): number => {
    const found = multiAgentResume.findIndex((line) => line.includes(word))
    if (found === -1) throw new Error(`no line holds ${word}`)
    return found + 1
  }
  const view = watching(BEFORE_LINES)
  view.feed(multiAgentResume.slice(0, upTo('"id":"close_1"')))
  const ended = view.last().subagents
  expect(ended).toMatchObject([{ id: PEIRCE, state: "completed", title: "Peirce" }])
  const resumed = multiAgentResume.slice(upTo('"id":"close_1"'), upTo('"id":"resume_1"'))

  const same = watching(BEFORE_LINES)
  same.feed(multiAgentResume.slice(0, upTo('"id":"close_1"')))
  same.feed(resumed.filter((line) => !line.includes('"task_started"')))
  expect(same.last().subagents).toEqual(ended)

  view.feed(resumed)
  expect(view.last().subagents).toEqual([])
  view.feed(multiAgentResume.slice(upTo('"id":"resume_1"'), upTo('"id":"send_1"')))
  expect(view.last().subagents).toEqual([
    {
      id: PEIRCE,
      startedAt: 1_798_502_997_382,
      state: "running",
      title: "Peirce",
      toolCallId: "spawn_1",
    },
  ])
  view.feed(multiAgentResume.slice(upTo('"id":"send_1"')))
  expect(view.last().subagents).toMatchObject([
    { id: PEIRCE, startedAt: 1_798_502_997_382, state: "completed", title: "Peirce" },
  ])
})

test("send_input to a finished v1 child that was not closed runs it again, in the same turn and in a later one, unless the child is gone", () => {
  const fed = lines("work-0.174.0-multi-agent-v1-send-input.jsonl")
  const upTo = (word: string): number => fed.indexOf(only(fed, word)) + 1
  const states = (): string[][] =>
    view.last().subagents.map(({ id, state, title }) => [id, state, title])
  const view = watching(BEFORE_LINES)
  const carson = (state: string): string[][] => [[CARSON, state, "Carson"]]
  view.feed(fed.slice(0, upTo('"id":"wait_1"')))
  expect(states()).toEqual(carson("completed"))
  view.feed(fed.slice(upTo('"id":"wait_1"'), upTo('"id":"send_1"')))
  expect(only(fed, '"id":"send_1"')).toContain(
    '"agents_states":{"01a2bf4b-b8e0-7cf3-aea8-78fa5789b0b1":{"completed"',
  )
  expect(states()).toEqual(carson("running"))
  view.feed(fed.slice(upTo('"id":"send_1"'), upTo('"id":"wait_2"')))
  expect(states()).toEqual(carson("completed"))
  view.feed(fed.slice(upTo('"id":"wait_2"'), upTo('"id":"send_2"')))
  expect(states()).toEqual(carson("running"))
  view.feed(fed.slice(upTo('"id":"send_2"')))
  expect(states()).toEqual(carson("completed"))
  for (const status of ["not_found", "shutdown"]) {
    const gone = watching(BEFORE_LINES)
    gone.feed(fed.slice(0, upTo('"id":"wait_1"')))
    gone.line(
      edited(only(fed, '"id":"send_1"'), "23:59:59.000", (entry) => {
        collabItem(entry)["agents_states"] = { [CARSON]: status }
      }),
    )
    expect(gone.last().subagents.map(({ state }) => state)).toEqual(["completed"])
  }
})

const ERRORED =
  '"text":"Message Type: FINAL_ANSWER\\nTask name: /root\\nSender: /root/notes_checker\\nPayload:\\nAgent errored: '

test("a child whose turn errors fails at its FINAL_ANSWER message (session_prefix.rs:30), and leaves at the next turn", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(failedChild, '"kind":"started"'))
  expect(view.last().subagents).toMatchObject([{ id: FAILING, state: "running" }])
  view.feed(through(failedChild, ERRORED))
  expect(view.last().subagents).toEqual([
    {
      endedAt: at("23:28:58.017"),
      id: FAILING,
      startedAt: 1_798_500_537_906,
      state: "failed",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
  view.feed(through(failedChild, "CODEX-SECOND"))
  expect(view.last().subagents).toEqual([])
})

test("a child that Guardian stops (session_prefix.rs:50) or that shuts down is incomplete; other senders and ended children change nothing", () => {
  const ended = (payload: string, change: (entry: Entry) => void = () => {}): Shown => {
    const view = watching(BEFORE_LINES)
    view.feed(through(failedChild, '"kind":"started"'))
    view.line(
      edited(only(failedChild, ERRORED), "23:28:58.100", (entry) => {
        const [part] = entry.payload["content"] as { text: string }[]
        if (part !== undefined)
          part.text = part.text.replace(/Payload:\n[\s\S]*$/, `Payload:\n${payload}`)
        change(entry)
      }),
    )
    return view.last()
  }
  expect(ended("Agent interrupted by Guardian: too many denials").subagents).toMatchObject([
    { endedAt: at("23:28:58.100"), state: "incomplete" },
  ])
  expect(ended("Agent shut down.").subagents).toMatchObject([
    { endedAt: at("23:28:58.100"), state: "incomplete" },
  ])
  for (const [payload, change] of [
    [
      "Agent errored: x",
      (entry: Entry) => {
        entry.payload["author"] = "/root/other"
      },
    ],
    [
      "Agent errored: x",
      (entry: Entry) => {
        entry.payload["recipient"] = "/root/other"
      },
    ],
    ["Agent was not found.", () => {}],
    ["Child says: Agent errored: x", () => {}],
    ["Agent shut down. Later work follows.", () => {}],
  ] as const) {
    expect(ended(payload, change).subagents).toMatchObject([{ id: FAILING, state: "running" }])
  }
  const completed = watching(BEFORE_LINES)
  completed.feed(through(followup, '"kind":"completed"'))
  completed.line(
    edited(only(followup, "Child check 1 finished."), "23:28:54.740", (entry) => {
      const [part] = entry.payload["content"] as { text: string }[]
      if (part !== undefined)
        part.text = part.text.replace("Child check 1 finished.", "Agent errored: x")
    }),
  )
  expect(completed.last().subagents).toMatchObject([{ id: CHECKER, state: "completed" }])
})

test("followup_task runs an ended child again and brings its row back in a later turn; send_message does not", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(followup, '"kind":"completed"'))
  expect(view.last().subagents).toMatchObject([{ id: CHECKER, state: "completed" }])
  view.feed(through(followup, '"id":"follow_1"'))
  expect(view.last().subagents).toEqual([
    {
      id: CHECKER,
      startedAt: 1_798_500_534_651,
      state: "running",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
  view.feed(through(followup, '"id":"wait_2"'))
  const second: AgentStreamSubagent = {
    endedAt: 1_798_500_534_835,
    id: CHECKER,
    startedAt: 1_798_500_534_651,
    state: "completed",
    title: "notes_checker",
    toolCallId: "spawn_1",
  }
  expect(view.last().subagents).toEqual([second])
  view.feed(through(followup, '"id":"send_1"'))
  expect(view.last().subagents).toEqual([second])
  view.feed(through(followup, "CODEX-SECOND"))
  expect(view.last().subagents).toEqual([])
  view.feed(through(followup, '"id":"follow_2"'))
  expect(view.last().subagents).toEqual([
    {
      id: CHECKER,
      startedAt: 1_798_500_536_316,
      state: "running",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
  view.feed(followup)
  expect(view.last().subagents).toEqual([
    {
      endedAt: 1_798_500_536_383,
      id: CHECKER,
      startedAt: 1_798_500_536_316,
      state: "completed",
      title: "notes_checker",
      toolCallId: "spawn_1",
    },
  ])
})

test("in Code Mode a follow-up and a message write the same record, so neither changes an ended child", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(followupCodeMode, "Child check 1 finished."))
  const first = view.last().subagents
  expect(first).toMatchObject([{ state: "completed", title: "notes_checker" }])
  view.feed(through(followupCodeMode, '"kind":"interacted"'))
  expect(view.last().subagents).toEqual(first)
  view.feed(through(followupCodeMode, "CODEX-SECOND"))
  expect(view.last().subagents).toEqual([])
  view.feed(followupCodeMode)
  expect(view.last().subagents).toEqual([])
})

function said(words: string, kind: string, time = "23:28:58.200"): string {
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
  delivered.line(said(NOTICE, "multi_agent.subagent_notification"))
  expect(delivered.last().subagents).toMatchObject([{ state: "completed" }])
  for (const [words, kind] of [
    [`Example payload: ${NOTICE}`, "multi_agent.inter_agent_message"],
    [NOTICE, "multi_agent.inter_agent_message"],
    [`Example payload: ${NOTICE}`, "multi_agent.subagent_notification"],
    [NOTICE, "user.text"],
  ] as const) {
    const view = running()
    const before = view.last().subagents
    view.line(said(words, kind))
    expect(view.last().subagents).toEqual(before)
  }
})

test("a notice without its closing words is read once, however many times it opens", () => {
  const view = watching(BEFORE_LINES)
  view.feed(through(failedChild, '"kind":"started"'))
  const before = view.last().subagents
  const line = said(
    `<subagent_notification>{"agent_path":"/root/notes_checker"`.repeat(10_000),
    "multi_agent.subagent_notification",
  )
  expect(line.length).toBeGreaterThan(200_000)
  const started = performance.now()
  view.line(line)
  expect(performance.now() - started).toBeLessThan(500)
  expect(view.last().subagents).toEqual(before)
})
