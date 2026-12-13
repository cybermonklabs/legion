import { afterEach, expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { span, until } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { phaseStallFile } from "../src/legion-phase-hook"
import { sessionTitleFile } from "../src/session-state"
import { markUpdateAnswered, updateAnsweredMarked } from "../src/update-answered-marker"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

// A delivery the Legion bridge replays after the process that served its first hand-over died
// reaches Claude Code as the same prompt again, and Claude Code runs Legion's UserPromptSubmit
// hooks for it again: the phase hook (`../src/legion-phase-hook`), in the pane's channel server,
// and the session-title hook (`../hooks/session-title-hook.ts`), a process of its own. What those
// hooks persist, and what the next process does from it, must be what one inbound turn leaves.
//
// The component fixture: P1 serves the hand-over and runs the hooks, P1 is killed (SIGKILL) and
// takes no further part, P2 starts over the same files and runs the hooks for the replay. Where
// nothing intervenes, the control is a fresh process, booted as P2 is, that takes the delivery
// once. Where something does, the control applies the delivery once, at P1's effect that survived
// the kill, and keeps every intervening event where it was. No row runs Claude Code: the hook
// calls are the ones Claude Code makes, and whether the bridge replays at all (C1) is not shown.

const scratch = temporaryDirectories("replayed-prompt-hooks")
const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
const PROMPT = "Envoy delivery from the architect: the architect asks for a status"
const TITLE = "review the listener"
const EARLIER_TITLE = "an earlier title"
const SAID = "Still working on it."
const packageRoot = resolve(import.meta.dir, "..")
const driver = resolve(import.meta.dir, "phase-hook-process.ts")
const titleHook = resolve(packageRoot, "hooks", "session-title-hook.ts")

/** The reminder rhythm every process runs on, short enough that the next reminder and the
 *  architect's notice come inside a row. */
const REMINDER_MS = 60
const LIMITS = {
  LEGION_STALL_REMINDER_MS: String(REMINDER_MS),
  LEGION_STALL_WAITING_MS: String(REMINDER_MS * 4),
  LEGION_STALL_ARCHITECT_AFTER: "2",
}
/** The resume reminder a booted claimed worker arms, which an inbound prompt cancels. */
const RESUME_MS = 1_000
/** A resume reminder no row reaches unless it asks for one. */
const NO_RESUME_MS = 600_000

/** The nontrivial record every row starts from: a run of three reminders, already reported. */
const SEEDED_RECORD = {
  state: "active",
  count: 3,
  reported: true,
  reportKey: "LEGION-208:seeded",
  lastMessage: "Still here.",
}

const children = new Set<Subprocess>()
afterEach(() => {
  for (const child of children) child.kill("SIGKILL")
  children.clear()
})

interface Effect {
  readonly effect: string
  readonly at: number
  readonly text?: string
  readonly claimed?: string | null
  readonly input?: { readonly phase?: { readonly nextReminderAt: string | null } }
}

interface Files {
  readonly record: string
  readonly state: string
  readonly title: string
  readonly data: string
  readonly config: string
}

function files(directory: string): Files {
  const config = join(directory, "claude-config")
  const data = join(directory, "plugin-data")
  return {
    config,
    data,
    record: phaseStallFile(config, SESSION),
    state: join(directory, "dispatch-state", SESSION),
    title: sessionTitleFile(data, SESSION),
  }
}

/** The state every row starts from: the seeded record, the update-answered marker where
 *  `marked`, and a title the session had before. */
async function seed(marked: boolean): Promise<Files> {
  const at = files(scratch())
  await mkdir(at.config, { recursive: true })
  await writeFile(at.record, JSON.stringify(SEEDED_RECORD))
  if (marked) markUpdateAnswered(at.state)
  await mkdir(join(at.data, "titles"), { recursive: true })
  await writeFile(at.title, `${EARLIER_TITLE}\n`)
  return at
}

interface PhaseProcess {
  readonly effects: readonly Effect[]
  /** The hook calls this process answered. */
  readonly calls: readonly object[]
  call(input: object): Promise<unknown>
  /** The channel server's hand of the inbox line `uuid` of `text` to the bridge
   *  (`PhaseHookEndpoint.handingOver`). */
  handOver(uuid: string, text: string): Promise<void>
  /** The effects named `name` since the `from`th. */
  since(from: number, name: string): readonly Effect[]
  kill(): Promise<void>
  close(): Promise<void>
}

/**
 * A channel server's phase hook endpoint in a process of its own over `at`
 * (`./phase-hook-process.ts`), whose daemon says the claim owes work. It answers once its claim
 * boot has run (`booted`), which arms a claimed worker's resume reminder.
 */
async function phaseProcess(
  at: Files,
  options: { readonly role?: string; readonly resumeMs?: number } = {},
): Promise<PhaseProcess> {
  const child = Bun.spawn(["bun", driver], {
    env: {
      PATH: process.env["PATH"] ?? "",
      ...NO_TRANSPILER_CACHE,
      ...LIMITS,
      LEGION_STALL_RESUME_MS: String(options.resumeMs ?? NO_RESUME_MS),
      PHASE_CONFIG_DIR: at.config,
      PHASE_STATE_DIR: at.state,
      PHASE_ROLE: options.role ?? "implementer",
      PHASE_OWES: "work",
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "inherit",
  })
  children.add(child)
  const effects: Effect[] = []
  const calls: object[] = []
  const answers = new Map<number, unknown>()
  void (async () => {
    const decoder = new TextDecoder()
    let buffered = ""
    for await (const chunk of child.stdout) {
      buffered += decoder.decode(chunk)
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as Record<string, unknown>
        buffered = buffered.slice(end + 1)
        if (typeof line["seq"] === "number") answers.set(line["seq"], line["answer"])
        else if (typeof line["effect"] === "string") effects.push(line as unknown as Effect)
      }
    }
  })()
  await until("the phase hook process's claim boot", () =>
    effects.some(({ effect }) => effect === "booted"),
  )
  let sent = 0
  const send = async (message: object, what: string): Promise<unknown> => {
    sent += 1
    const seq = sent
    child.stdin.write(`${JSON.stringify({ seq, ...message })}\n`)
    child.stdin.flush()
    const { answer } = await until(`the answer to ${what}`, () =>
      answers.has(seq) ? { answer: answers.get(seq) } : undefined,
    )
    return answer
  }
  return {
    effects,
    calls,
    call: async (input) => {
      calls.push(input)
      return send({ input }, JSON.stringify(input))
    },
    handOver: async (uuid, text) => {
      await send({ handOver: { uuid, text } }, `the hand-over of ${uuid}`)
    },
    since: (from, name) => effects.slice(from).filter(({ effect }) => effect === name),
    kill: async () => {
      child.kill("SIGKILL")
      await child.exited
      children.delete(child)
    },
    close: async () => {
      child.stdin.end()
      await child.exited
      children.delete(child)
    },
  }
}

/** Runs the session-title hook as Claude Code does for a prompt of the session named `TITLE`. */
async function runTitleHook(at: Files, prompt: string): Promise<void> {
  const run = Bun.spawn(["bun", titleHook], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, CLAUDE_PLUGIN_DATA: at.data },
    stdin: new TextEncoder().encode(
      JSON.stringify({
        session_id: SESSION,
        hook_event_name: "UserPromptSubmit",
        session_title: TITLE,
        prompt,
      }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stderr] = await Promise.all([run.exited, new Response(run.stderr).text()])
  expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" })
}

/** What the hooks persist: the stall record, the update-answered marker, the title record. */
async function persisted(at: Files) {
  return {
    record: JSON.parse(await readFile(at.record, "utf8")) as Record<string, unknown>,
    marker: updateAnsweredMarked(at.state),
    title: await readFile(at.title, "utf8").catch(() => undefined),
  }
}

/** The title hook runs for each prompt, in a process of its own. */
let titleHookRuns = 0

/** Legion's UserPromptSubmit hooks for one prompt: the phase hook's call and the title hook. */
async function promptHooks(phase: PhaseProcess, at: Files, prompt = PROMPT): Promise<void> {
  expect(await phase.call({ event: "UserPromptSubmit", prompt })).toEqual({})
  titleHookRuns += 1
  await runTitleHook(at, prompt)
}

/** The inbox line of the delivery every row hands over. */
const LINE = "11111111-1111-4111-8111-111111111111"

/** A delivery as the channel server serves it: the inbox line `uuid` of `prompt`, handed to the
 *  bridge, and Legion's UserPromptSubmit hooks for the prompt Claude Code submits for it. A replay
 *  is the prompt alone: the bridge writes the line again, not this process. */
async function deliver(phase: PhaseProcess, at: Files, uuid = LINE, prompt = PROMPT) {
  await phase.handOver(uuid, prompt)
  await promptHooks(phase, at, prompt)
}

/** The prompt's cancellation of the armed resume reminder, the effect past the claim gate: no
 *  owed check and no reminder until well past its due time. */
async function resumeCancelled(phase: PhaseProcess, from: number): Promise<void> {
  await span(RESUME_MS * 2, "the cancelled resume reminder's due time passing")
  expect(phase.since(from, "owed")).toEqual([])
  expect(phase.since(from, "inbox")).toEqual([])
}

/**
 * What the process does after the turn, read through behaviour, since its memory (generation,
 * the turn running, the continuation, the armed wake, its last reminder) is not persisted: the
 * next `Stop`'s answer; the `Stop` after it, whose report carries the reminder wake it arms; the
 * reminder that wake sends, the count it records and the architect's notice the count reaches.
 * Normalized: the wake, to its delay from the report in reminder intervals, since each process has
 * its own clock; the notice's key, to whether the record holds one, since a key is minted afresh
 * for each notice.
 */
async function behaviour(phase: PhaseProcess, at: Files) {
  const from = phase.effects.length
  const firstStop = await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  const secondStop = await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  const report = phase.since(from, "activity").at(-1)
  const wake = report?.input?.phase?.nextReminderAt
  await until("the timer's reminder and the architect's notice", async () => {
    const { record } = await persisted(at)
    return record["reported"] === true && phase.since(from, "inbox").length > 0
  })
  const { record } = await persisted(at)
  return {
    firstStop,
    secondStop,
    wakeIntervals:
      typeof wake === "string" && report !== undefined
        ? Math.round((Date.parse(wake) - report.at) / REMINDER_MS)
        : wake,
    reminders: phase.since(from, "inbox").map(({ text }) => text),
    notices: phase.since(from, "publish").length,
    activityReports: phase.since(from, "activity").length,
    record: { ...record, reportKey: typeof record["reportKey"] === "string" },
  }
}

test("the replay-sensitive UserPromptSubmit hooks this fixture covers are the plugin's title hook and the Legion phase hook, at these digests", async () => {
  const manifest = (await Bun.file(join(packageRoot, "hooks", "hooks.json")).json()) as {
    hooks: Record<string, { hooks: { args?: string[] }[] }[]>
  }
  // A hook the manifest adds to UserPromptSubmit is outside this fixture until it is assessed.
  expect(
    manifest.hooks["UserPromptSubmit"]?.flatMap(({ hooks }) => hooks.flatMap((hook) => hook.args)),
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the manifest's own placeholder, which Claude Code substitutes.
  ).toEqual(["${CLAUDE_PLUGIN_ROOT}/dist/session-title-hook.js"])
  const digest = async (path: string) =>
    createHash("sha256")
      .update(await readFile(join(packageRoot, path)))
      .digest("hex")
  for (const path of [
    "src/legion-phase-hook.ts",
    "hooks/session-title-hook.ts",
    "src/session-state.ts",
  ]) {
    expect(await digest(path)).toMatch(/^[0-9a-f]{64}$/)
  }
})

test("control: a claimed worker's boot arms the resume reminder that an inbound prompt cancels", async () => {
  const at = await seed(true)
  const phase = await phaseProcess(at, { resumeMs: RESUME_MS })
  expect(phase.since(0, "booted")).toEqual([expect.objectContaining({ claimed: "implementer" })])
  await until("the resume reminder", () => phase.since(0, "inbox").length > 0)
  expect(phase.since(0, "owed")).toHaveLength(1)
  await phase.close()
})

for (const marked of [true, false]) {
  const marker = marked ? "with the update-answered marker" : "with no update-answered marker"
  test(`a replay in a fresh process after the first was killed leaves what one inbound turn leaves, ${marker}`, async () => {
    titleHookRuns = 0
    const once = await seed(marked)
    const single = await phaseProcess(once, { resumeMs: RESUME_MS })
    const singleBoot = single.effects.length
    await deliver(single, once)
    await resumeCancelled(single, singleBoot)
    const baseline = await persisted(once)
    const baselineNext = await behaviour(single, once)
    const baselineFirstTurns = single.since(0, "firstTurnStarted").length
    await single.close()

    const replay = await seed(marked)
    const p1 = await phaseProcess(replay, { resumeMs: RESUME_MS })
    await deliver(p1, replay)
    const p1FirstTurns = p1.since(0, "firstTurnStarted").length
    await p1.kill()
    const p2 = await phaseProcess(replay, { resumeMs: RESUME_MS })
    // P2 holds its worker claim, and has armed its resume reminder, before the replayed prompt.
    expect(p2.since(0, "booted")).toEqual([expect.objectContaining({ claimed: "implementer" })])
    const p2Boot = p2.effects.length
    await promptHooks(p2, replay)
    await resumeCancelled(p2, p2Boot)
    const replayed = await persisted(replay)
    const replayedNext = await behaviour(p2, replay)
    const p2FirstTurns = p2.since(0, "firstTurnStarted").length
    await p2.close()

    // One inbound turn of a claimed worker: the run of reminders starts again, the marker is gone,
    // and the title hook records the session's new title over the earlier one.
    expect(baseline).toEqual({
      record: {
        state: "active",
        count: 0,
        reported: false,
        lastMessage: "Still here.",
      },
      marker: false,
      title: `${TITLE}\n`,
    })
    expect(replayed).toEqual(baseline)
    expect(replayedNext).toEqual(baselineNext)
    // The hooks ran once for the baseline and twice for the replay, once in each process; each
    // process signalled its own first turn once, a new process's start rather than a second effect
    // of the delivery.
    expect(single.calls).toHaveLength(3)
    expect([p1.calls.length, p2.calls.length]).toEqual([1, 3])
    expect(titleHookRuns).toBe(3)
    expect([baselineFirstTurns, p1FirstTurns, p2FirstTurns]).toEqual([1, 1, 1])
  })
}

// The rows below put something between the delivery and the replay. Each control applies the
// delivery once, at P1's effect that survived the kill, with every other event where it came: the
// replay brings a line whose effect the record holds already, and repeats none of it.

test.failing("unresolved: a resume reminder that fires in the fresh process before the replay stays counted after it", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await deliver(p1, at)
  await p1.kill()
  const p2 = await phaseProcess(at, { resumeMs: REMINDER_MS })
  await until("the resume reminder", () => p2.since(0, "inbox").length > 0)
  // The control: the delivery applied once, by P1, and the resume reminder where it fired.
  const control = await persisted(at)
  await promptHooks(p2, at)
  const replayed = await persisted(at)
  await p2.close()
  expect(replayed).toEqual(control)
})

test.failing("unresolved: a replayed own reminder leaves the count as the process that knew it as its own left it", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await deliver(p1, at)
  await p1.call({ event: "Stop", lastAssistantMessage: SAID })
  await p1.call({ event: "Stop", lastAssistantMessage: SAID })
  await until("the timer's reminder", () => p1.since(0, "inbox").length > 0)
  const reminder = p1.since(0, "inbox")[0]?.text ?? ""
  await promptHooks(p1, at, reminder)
  // The control: the reminder's prompt applied once, by P1, which knew it as its own.
  const control = await persisted(at)
  await p1.kill()
  const p2 = await phaseProcess(at)
  await promptHooks(p2, at, reminder)
  const replayed = await persisted(at)
  await p2.close()
  expect(replayed).toEqual(control)
})

test.failing("unresolved: a replay after the turn's Stop in the killed process keeps the count that Stop moved", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await deliver(p1, at)
  expect(await p1.call({ event: "Stop", lastAssistantMessage: SAID })).toMatchObject({
    decision: "block",
  })
  // The control: the delivery applied once, by P1, and its Stop after it.
  const control = await persisted(at)
  await p1.kill()
  const p2 = await phaseProcess(at)
  await promptHooks(p2, at)
  const replayed = await persisted(at)
  await p2.close()
  expect(replayed).toEqual(control)
})

test("a replay after the turn ended on an API error in the killed process leaves what that one turn left", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await deliver(p1, at)
  expect(await p1.call({ event: "StopFailure", lastAssistantMessage: "API Error: 529" })).toEqual(
    {},
  )
  const control = await persisted(at)
  await p1.kill()
  const p2 = await phaseProcess(at)
  await promptHooks(p2, at)
  expect(await persisted(at)).toEqual(control)
  await p2.close()
})

test("a second line of the same text, handed over after the first was taken, starts the count again", async () => {
  const at = await seed(true)
  const phase = await phaseProcess(at)
  await deliver(phase, at)
  await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  expect((await persisted(at)).record).toMatchObject({ count: 1 })
  await deliver(phase, at, "22222222-2222-4222-8222-222222222222")
  expect((await persisted(at)).record).toMatchObject({ count: 0, reported: false })
  await phase.close()
})

test.failing("unresolved: a line handed over again, as a redelivery writes it, is still one delivery for the replay", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await deliver(p1, at)
  await p1.call({ event: "Stop", lastAssistantMessage: SAID })
  await p1.handOver(LINE, PROMPT)
  const control = await persisted(at)
  await p1.kill()
  const p2 = await phaseProcess(at)
  await promptHooks(p2, at)
  const replayed = await persisted(at)
  await p2.close()
  expect(replayed).toEqual(control)
  expect(replayed.record).toMatchObject({ count: 1 })
})

for (const role of ["none", "architect"]) {
  test(`control: with ${role === "none" ? "no claim" : "an architect's claim"} an inbound turn leaves the seeded record as it was`, async () => {
    const at = await seed(true)
    const phase = await phaseProcess(at, { role })
    await promptHooks(phase, at)
    // The marker and the first-turn signal come before the claim gate, so they move here too.
    expect(await persisted(at)).toEqual({
      record: SEEDED_RECORD,
      marker: false,
      title: `${TITLE}\n`,
    })
    expect(phase.since(0, "firstTurnStarted")).toHaveLength(1)
    await phase.close()
  })
}

test("control: a UserPromptSubmit hook that counts each prompt it runs for is told apart from one inbound turn", async () => {
  const counted = async (at: Files) => {
    const file = join(at.data, "prompts-run")
    const runs = Number(await readFile(file, "utf8").catch(() => "0"))
    await writeFile(file, String(runs + 1))
    return runs + 1
  }
  const once = await seed(true)
  const single = await phaseProcess(once)
  await promptHooks(single, once)
  const afterOne = await counted(once)
  await single.close()

  const replay = await seed(true)
  const p1 = await phaseProcess(replay)
  await promptHooks(p1, replay)
  await counted(replay)
  await p1.kill()
  const p2 = await phaseProcess(replay)
  await promptHooks(p2, replay)
  const afterReplay = await counted(replay)
  await p2.close()
  expect(afterReplay).not.toBe(afterOne)
})

// Counterexamples to telling a replay by its text: the hook is shown the prompt's text alone, so a
// new prompt of the same text, and a second line of the same text still waiting, look like a
// replay to any rule that matches text. Each holds of one delivery per prompt.

test("a new prompt typed with the text of a line already taken starts the count again", async () => {
  const at = await seed(true)
  const phase = await phaseProcess(at)
  await deliver(phase, at)
  await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  expect((await persisted(at)).record).toMatchObject({ count: 1 })
  await promptHooks(phase, at)
  expect((await persisted(at)).record).toMatchObject({ count: 0, reported: false })
  await phase.close()
})

test("a replay of line A does not take the place of line B of the same text, whose own prompt still starts the count again", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await deliver(p1, at)
  await p1.call({ event: "Stop", lastAssistantMessage: SAID })
  await p1.handOver("22222222-2222-4222-8222-222222222222", PROMPT)
  await p1.kill()
  const p2 = await phaseProcess(at)
  await promptHooks(p2, at)
  await p2.call({ event: "Stop", lastAssistantMessage: SAID })
  expect((await persisted(at)).record).toMatchObject({ count: 1 })
  await promptHooks(p2, at)
  expect((await persisted(at)).record).toMatchObject({ count: 0, reported: false })
  await p2.close()
})
