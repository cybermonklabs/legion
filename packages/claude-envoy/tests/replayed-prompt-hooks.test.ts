import { afterEach, expect, test } from "bun:test"
import { createHash, randomUUID } from "node:crypto"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { span, until } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import { writeLegionHooks } from "../scripts/build"
import { phaseStallFile } from "../src/legion-phase-hook"
import { sessionTitleFile } from "../src/session-state"
import { markUpdateAnswered, updateAnsweredMarked } from "../src/update-answered-marker"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

// A delivery the Legion bridge replays after the process that served its first hand-over died
// reaches Claude Code as the same input frame again, and Claude Code runs Legion's
// UserPromptSubmit hooks for it again: the phase hook (`../src/legion-phase-hook`), in the pane's
// channel server, and the session-title hook (`../hooks/session-title-hook.ts`), a process of its
// own. What those hooks persist, and what the next process does from it, must be what the turns
// Claude Code saved leave.
//
// The component fixture: P1 serves the hand-over and runs the hooks, P1 is killed (SIGKILL) and
// takes no further part, P2 starts over the same files. Claude Code is the stand-in `submit`
// below, which does what the prompt identity probe saw Claude Code 2.1.310 and 2.1.311 do. Each
// control is a process that saw the same saved turns with nothing killed. No row runs Claude
// Code, and whether the bridge replays at all (C1) is not shown here.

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
/** The resume reminder a booted claimed worker arms, which a prompt cancels. */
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

/** The input frames the bridge writes: the delivery every row hands over, and others. */
const LINE = "11111111-1111-4111-8111-111111111111"
const SECOND_LINE = "22222222-2222-4222-8222-222222222222"
const TYPED = "33333333-3333-4333-8333-333333333333"

const children = new Set<Subprocess>()
afterEach(() => {
  for (const child of children) child.kill("SIGKILL")
  children.clear()
})

interface Effect {
  readonly effect: string
  readonly at: number
  readonly text?: string
  readonly frame?: string
  readonly claimed?: string | null
  readonly input?: { readonly phase?: { readonly nextReminderAt: string | null } }
}

interface Files {
  readonly record: string
  readonly state: string
  readonly title: string
  readonly data: string
  readonly config: string
  readonly transcript: string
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
    transcript: join(config, "projects", "-work", `${SESSION}.jsonl`),
  }
}

/** The state every row starts from: the seeded record, the update-answered marker where
 *  `marked`, a title the session had before, and a transcript with no user row yet. */
async function seed(marked: boolean): Promise<Files> {
  const at = files(scratch())
  await mkdir(join(at.config, "projects", "-work"), { recursive: true })
  await writeFile(at.transcript, "")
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
  return {
    effects,
    calls,
    call: async (input) => {
      calls.push(input)
      sent += 1
      const seq = sent
      child.stdin.write(`${JSON.stringify({ seq, input })}\n`)
      child.stdin.flush()
      const { answer } = await until(`the answer to ${JSON.stringify(input)}`, () =>
        answers.has(seq) ? { answer: answers.get(seq) } : undefined,
      )
      return answer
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
async function runTitleHook(at: Files): Promise<void> {
  const run = Bun.spawn(["bun", titleHook], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, CLAUDE_PLUGIN_DATA: at.data },
    stdin: new TextEncoder().encode(
      JSON.stringify({
        session_id: SESSION,
        hook_event_name: "UserPromptSubmit",
        session_title: TITLE,
        prompt: PROMPT,
      }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stderr] = await Promise.all([run.exited, new Response(run.stderr).text()])
  expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" })
}

/** What the hooks persist: the reminder's record as the shared machine keeps it, the
 *  update-answered marker and the title record. The prompts and frames the endpoint keeps beside
 *  that record differ by process, and are compared through what they do. */
async function persisted(at: Files) {
  const {
    pendingPrompts: _pending,
    countedFrames: _counted,
    ownFrames: _own,
    ...record
  } = JSON.parse(await readFile(at.record, "utf8")) as Record<string, unknown>
  return {
    record,
    marker: updateAnsweredMarked(at.state),
    title: await readFile(at.title, "utf8").catch(() => undefined),
  }
}

/** The title hook runs for each prompt, in a process of its own. */
let titleHookRuns = 0

/** The input frames of the user rows Claude Code has written. */
async function savedFrames(at: Files): Promise<Set<string>> {
  const rows = (await readFile(at.transcript, "utf8"))
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as { uuid: string; mergedSendUuids?: string[] })
  return new Set(rows.flatMap((row) => [row.uuid, ...(row.mergedSendUuids ?? [])]))
}

/**
 * Claude Code submitting the input frames `frames` (one, or a fold of several, oldest first) as
 * one prompt, as the probe saw it: a frame whose user row exists is never submitted again, and
 * the rest run Legion's UserPromptSubmit hooks under a fresh `prompt_id`, then get one user row
 * after those hooks return, the last frame its `uuid` and the earlier ones its
 * `mergedSendUuids`. `written: false` is a process killed inside the hook: it writes no row.
 * Answers the prompt id, or undefined where every frame had its row.
 */
async function submit(
  phase: PhaseProcess,
  at: Files,
  frames: readonly string[],
  options: { readonly written?: boolean } = {},
): Promise<string | undefined> {
  const saved = await savedFrames(at)
  const fresh = frames.filter((frame) => !saved.has(frame))
  if (fresh.length === 0) return undefined
  const promptId = randomUUID()
  expect(await phase.call({ event: "UserPromptSubmit", promptId })).toEqual({})
  titleHookRuns += 1
  await runTitleHook(at)
  if (options.written === false) return promptId
  const merged = fresh.slice(0, -1)
  await appendFile(
    at.transcript,
    `${JSON.stringify({
      type: "user",
      sessionId: SESSION,
      uuid: fresh.at(-1),
      promptId,
      ...(merged.length === 0 ? {} : { mergedSendUuids: merged }),
      message: { role: "user", content: [{ type: "text", text: PROMPT }] },
    })}\n`,
  )
  return promptId
}

/** The phase hook's confirmation of the submission `promptId` names. */
async function confirmed(at: Files, promptId: string | undefined): Promise<void> {
  expect(promptId).toBeDefined()
  await until(`the submission of ${promptId} to be confirmed`, async () => {
    const { pendingPrompts } = JSON.parse(await readFile(at.record, "utf8")) as {
      pendingPrompts?: { promptId: string }[]
    }
    return !(pendingPrompts ?? []).some((prompt) => prompt.promptId === promptId)
  })
}

/** Submits `frames`, saved, and waits for the phase hook to confirm them. */
async function saved(phase: PhaseProcess, at: Files, frames: readonly string[]): Promise<void> {
  await confirmed(at, await submit(phase, at, frames))
}

/** The prompt's cancellation of the armed resume reminder, the effect past the claim gate: no
 *  owed check and no reminder until well past its due time. */
async function resumeCancelled(phase: PhaseProcess, from: number): Promise<void> {
  await span(RESUME_MS * 2, "the cancelled resume reminder's due time passing")
  expect(phase.since(from, "owed")).toEqual([])
  expect(phase.since(from, "inbox")).toEqual([])
}

/** The timer's reminder after a turn's two `Stop`s, from a count of 0: its inbox line's input
 *  frame, once the architect's notice its count reaches is recorded too, so no later prompt
 *  races that notice's record. */
async function timerReminder(phase: PhaseProcess, at: Files): Promise<string> {
  const from = phase.effects.length
  await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  const line = await until("the timer's reminder", () => phase.since(from, "inbox")[0])
  await until("the architect's notice the reminder's count reaches", async () => {
    return (await persisted(at)).record["reported"] === true
  })
  return line.frame ?? ""
}

/**
 * What the process does after the turn, read through behaviour, since its memory (generation,
 * the turn running, the continuation, the armed wake) is not persisted: the next `Stop`'s answer;
 * the `Stop` after it, whose report carries the reminder wake it arms; the reminder that wake
 * sends, the count it records and the architect's notice the count reaches. Normalized: the wake,
 * to its delay from the report in reminder intervals, since each process has its own clock; the
 * notice's key, to whether the record holds one, since a key is minted afresh for each notice.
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

const ONE_INBOUND_TURN = {
  state: "active",
  count: 0,
  reported: false,
  lastMessage: "Still here.",
}

test("the replay-sensitive UserPromptSubmit hooks this fixture covers are the plugin's title hook and the Legion phase hook, which is given the submission's prompt id alone", async () => {
  const manifest = (await Bun.file(join(packageRoot, "hooks", "hooks.json")).json()) as {
    hooks: Record<string, { hooks: { args?: string[] }[] }[]>
  }
  // A hook the manifest adds to UserPromptSubmit is outside this fixture until it is assessed.
  expect(
    manifest.hooks["UserPromptSubmit"]?.flatMap(({ hooks }) => hooks.flatMap((hook) => hook.args)),
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the manifest's own placeholder, which Claude Code substitutes.
  ).toEqual(["${CLAUDE_PLUGIN_ROOT}/dist/session-title-hook.js"])
  // The phase hook's entry, as the build writes it into each role's Legion plugin.
  const role = scratch()
  await mkdir(role, { recursive: true })
  await writeLegionHooks(role)
  const legion = (await Bun.file(join(role, "hooks", "hooks.json")).json()) as {
    hooks: Record<string, unknown>
  }
  expect(legion.hooks["UserPromptSubmit"]).toEqual([
    {
      hooks: [
        {
          type: "mcp_tool",
          server: "legion",
          tool: "legion_phase_hook",
          // biome-ignore lint/suspicious/noTemplateCurlyInString: Claude Code's own placeholder.
          input: { event: "UserPromptSubmit", promptId: "${prompt_id}" },
          timeout: 10,
        },
      ],
    },
  ])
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

test("control: a claimed worker's boot arms the resume reminder that a prompt cancels", async () => {
  const at = await seed(true)
  const phase = await phaseProcess(at, { resumeMs: RESUME_MS })
  expect(phase.since(0, "booted")).toEqual([expect.objectContaining({ claimed: "implementer" })])
  await until("the resume reminder", () => phase.since(0, "inbox").length > 0)
  expect(phase.since(0, "owed")).toHaveLength(1)
  await phase.close()
})

for (const marked of [true, false]) {
  const marker = marked ? "with the update-answered marker" : "with no update-answered marker"
  test(`a replay in a fresh process after the first was killed inside the hook leaves what one inbound turn leaves, ${marker}`, async () => {
    titleHookRuns = 0
    const once = await seed(marked)
    const single = await phaseProcess(once, { resumeMs: RESUME_MS })
    const singleBoot = single.effects.length
    await saved(single, once, [LINE])
    await resumeCancelled(single, singleBoot)
    const baseline = await persisted(once)
    const baselineNext = await behaviour(single, once)
    const baselineFirstTurns = single.since(0, "firstTurnStarted").length
    await single.close()

    const replay = await seed(marked)
    const p1 = await phaseProcess(replay, { resumeMs: RESUME_MS })
    await submit(p1, replay, [LINE], { written: false })
    const p1FirstTurns = p1.since(0, "firstTurnStarted").length
    await p1.kill()
    const p2 = await phaseProcess(replay, { resumeMs: RESUME_MS })
    // P2 holds its worker claim, and has armed its resume reminder, before the replayed prompt.
    expect(p2.since(0, "booted")).toEqual([expect.objectContaining({ claimed: "implementer" })])
    const p2Boot = p2.effects.length
    await saved(p2, replay, [LINE])
    await resumeCancelled(p2, p2Boot)
    const replayed = await persisted(replay)
    const replayedNext = await behaviour(p2, replay)
    const p2FirstTurns = p2.since(0, "firstTurnStarted").length
    await p2.close()

    // One inbound turn of a claimed worker: the run of reminders starts again, the marker is gone,
    // and the title hook records the session's new title over the earlier one.
    expect(baseline).toEqual({ record: ONE_INBOUND_TURN, marker: false, title: `${TITLE}\n` })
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

test("a prompt whose hook ran in a process killed before its row moves nothing the record or the marker keeps", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await submit(p1, at, [LINE], { written: false })
  await p1.kill()
  const p2 = await phaseProcess(at)
  await span(REMINDER_MS * 5, "P2's start, and its look for rows, settling")
  // The title hook's record is the session's name, which the prompt's hook wrote as Claude Code
  // gave it; the phase hook's effects wait for a turn Claude Code saved, and none was.
  expect(await persisted(at)).toEqual({
    record: SEEDED_RECORD,
    marker: true,
    title: `${TITLE}\n`,
  })
  await p2.close()
})

// The rows below put something between the delivery and the replay, or replay a frame Claude Code
// has already saved. Each control is the turns Claude Code saved, in one process.

test("a resume reminder that fires in the fresh process before the replay is followed by the replayed turn, which starts the count again", async () => {
  const once = await seed(true)
  const single = await phaseProcess(once, { resumeMs: REMINDER_MS })
  await until("the control's resume reminder", () => single.since(0, "inbox").length > 0)
  await saved(single, once, [LINE])
  const control = await persisted(once)
  await single.close()

  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await submit(p1, at, [LINE], { written: false })
  await p1.kill()
  const p2 = await phaseProcess(at, { resumeMs: REMINDER_MS })
  await until("the resume reminder", () => p2.since(0, "inbox").length > 0)
  await saved(p2, at, [LINE])
  const replayed = await persisted(at)
  await p2.close()
  // P1's hook never had a saved turn: the count follows the turns Claude Code saved, the resume
  // reminder's and then the replayed delivery's.
  expect(control).toEqual({ record: ONE_INBOUND_TURN, marker: false, title: `${TITLE}\n` })
  expect(replayed).toEqual(control)
})

test("a replayed own reminder leaves the count as the process that sent it left it", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await saved(p1, at, [LINE])
  const reminder = await timerReminder(p1, at)
  await submit(p1, at, [reminder], { written: false })
  // The control: the reminder's own turn, saved, moves no count, so it is the state as P1 left it.
  const control = await persisted(at)
  expect(control.record).toMatchObject({ count: 2, reported: true })
  await p1.kill()
  const p2 = await phaseProcess(at)
  await saved(p2, at, [reminder])
  const replayed = await persisted(at)
  await p2.close()
  expect(replayed).toEqual(control)
})

test("a replayed fold of an own reminder and an inbound delivery starts the count again once", async () => {
  const once = await seed(true)
  const single = await phaseProcess(once)
  await saved(single, once, [LINE])
  const singleReminder = await timerReminder(single, once)
  await saved(single, once, [SECOND_LINE, singleReminder])
  const control = await persisted(once)
  await single.close()

  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await saved(p1, at, [LINE])
  const reminder = await timerReminder(p1, at)
  await submit(p1, at, [SECOND_LINE, reminder], { written: false })
  await p1.kill()
  const p2 = await phaseProcess(at)
  await saved(p2, at, [SECOND_LINE, reminder])
  const replayed = await persisted(at)
  await p2.close()
  // The fold's inbound delivery starts the count again; the worker's last words are its Stops'.
  expect(control).toEqual({
    record: { ...ONE_INBOUND_TURN, lastMessage: SAID },
    marker: false,
    title: `${TITLE}\n`,
  })
  expect(replayed).toEqual(control)
})

test("a process killed after a confirmed prompt and its Stop leaves the next process's resume reminder counting on from that Stop", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await saved(p1, at, [LINE])
  expect(await p1.call({ event: "Stop", lastAssistantMessage: SAID })).toMatchObject({
    decision: "block",
  })
  expect((await persisted(at)).record).toMatchObject({ count: 1 })
  await p1.kill()
  const p2 = await phaseProcess(at, { resumeMs: REMINDER_MS })
  await until("the resume reminder and the architect's notice its count reaches", async () => {
    return p2.since(0, "inbox").length > 0 && (await persisted(at)).record["reported"] === true
  })
  expect((await persisted(at)).record).toMatchObject({ count: 2, reported: true })
  await p2.close()
})

// A frame whose row exists is never submitted again: the replays below run no hook, which is what
// leaves the count where the saved turns left it. The bridge's own refusal to replay such a frame
// is the bridge's test.

test("a frame replayed after the turn's Stop in the killed process runs no hook, and the count stays where that Stop moved it", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await saved(p1, at, [LINE])
  expect(await p1.call({ event: "Stop", lastAssistantMessage: SAID })).toMatchObject({
    decision: "block",
  })
  const control = await persisted(at)
  await p1.kill()
  const p2 = await phaseProcess(at)
  expect(await submit(p2, at, [LINE])).toBeUndefined()
  await span(REMINDER_MS * 5, "P2's start, and any look for rows, settling")
  expect(p2.calls).toEqual([])
  expect(await persisted(at)).toEqual(control)
  expect(control.record).toMatchObject({ count: 1 })
  await p2.close()
})

test("a frame replayed after the turn ended on an API error in the killed process runs no hook, and leaves what that turn left", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await saved(p1, at, [LINE])
  expect(await p1.call({ event: "StopFailure", lastAssistantMessage: "API Error: 529" })).toEqual(
    {},
  )
  const control = await persisted(at)
  await p1.kill()
  const p2 = await phaseProcess(at)
  expect(await submit(p2, at, [LINE])).toBeUndefined()
  await span(REMINDER_MS * 5, "P2's start, and any look for rows, settling")
  expect(p2.calls).toEqual([])
  expect(await persisted(at)).toEqual(control)
  await p2.close()
})

test("a frame the bridge hands over again after its row was written runs no hook in either process, and stays one delivery", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await saved(p1, at, [LINE])
  await p1.call({ event: "Stop", lastAssistantMessage: SAID })
  expect(await submit(p1, at, [LINE])).toBeUndefined()
  const control = await persisted(at)
  await p1.kill()
  const p2 = await phaseProcess(at)
  expect(await submit(p2, at, [LINE])).toBeUndefined()
  await span(REMINDER_MS * 5, "P2's start, and any look for rows, settling")
  expect(await persisted(at)).toEqual(control)
  expect(control.record).toMatchObject({ count: 1 })
  await p2.close()
})

for (const role of ["none", "architect"]) {
  test(`control: with ${role === "none" ? "no claim" : "an architect's claim"} a saved inbound turn leaves the seeded record as it was`, async () => {
    const at = await seed(true)
    const phase = await phaseProcess(at, { role })
    await saved(phase, at, [LINE])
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
  await saved(single, once, [LINE])
  const afterOne = await counted(once)
  await single.close()

  const replay = await seed(true)
  const p1 = await phaseProcess(replay)
  await submit(p1, replay, [LINE], { written: false })
  await counted(replay)
  await p1.kill()
  const p2 = await phaseProcess(replay)
  await saved(p2, replay, [LINE])
  const afterReplay = await counted(replay)
  await p2.close()
  expect(afterReplay).not.toBe(afterOne)
})

// Counterexamples to telling a replay by its text: every prompt here has the same text, and each
// is a delivery of its own, with an input frame of its own.

test("a second line of the same text, handed over after the first was taken, starts the count again", async () => {
  const at = await seed(true)
  const phase = await phaseProcess(at)
  await saved(phase, at, [LINE])
  await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  expect((await persisted(at)).record).toMatchObject({ count: 1 })
  await saved(phase, at, [SECOND_LINE])
  expect((await persisted(at)).record).toMatchObject({ count: 0, reported: false })
  await phase.close()
})

test("a person's new prompt with the text of a line already taken starts the count again", async () => {
  const at = await seed(true)
  const phase = await phaseProcess(at)
  await saved(phase, at, [LINE])
  await phase.call({ event: "Stop", lastAssistantMessage: SAID })
  expect((await persisted(at)).record).toMatchObject({ count: 1 })
  await saved(phase, at, [TYPED])
  expect((await persisted(at)).record).toMatchObject({ count: 0, reported: false })
  await phase.close()
})

test("a replay of line A does not take the place of line B of the same text, whose own prompt still starts the count again", async () => {
  const at = await seed(true)
  const p1 = await phaseProcess(at)
  await saved(p1, at, [LINE])
  await p1.call({ event: "Stop", lastAssistantMessage: SAID })
  // Line B is handed over and still waiting when P1 dies.
  await p1.kill()
  const p2 = await phaseProcess(at)
  expect(await submit(p2, at, [LINE])).toBeUndefined()
  await span(REMINDER_MS * 5, "P2's start, and any look for rows, settling")
  expect((await persisted(at)).record).toMatchObject({ count: 1 })
  await saved(p2, at, [SECOND_LINE])
  expect((await persisted(at)).record).toMatchObject({ count: 0, reported: false })
  await p2.close()
})
