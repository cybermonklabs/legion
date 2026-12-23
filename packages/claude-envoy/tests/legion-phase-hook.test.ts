import { afterEach, expect, jest, test } from "bun:test"
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import {
  EnvoyApiError,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport"
import { type ActivityInput, createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { OWED_READ_BOUND_MS } from "@legion/pi-shared/phase-reminder"
import { owedReminder } from "@legion/pi-shared/phase-stall"
import { ACTIVITY_REPORT_BOUND_MS } from "@legion/pi-shared/session-activity"
import { answersNever } from "@legion/pi-shared/test/daemon-state"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import pkg from "../package.json" with { type: "json" }
import {
  createPhaseHookEndpoint,
  PHASE_HOOK_REFUSAL,
  PHASE_HOOK_TOOL_NAME,
  type PhaseHookEndpoint,
  paneReminderLog,
  phaseHookToolDefinition,
  phaseStallFile,
} from "../src/legion-phase-hook"
import { markUpdateAnswered, updateAnsweredMarked } from "../src/update-answered-marker"
import { waitFor } from "./channel-session-harness"

const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
/** The contract this build speaks, as `legion-claim.ts` reads it (`daemonContract`): this
 * checkout's. */
const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir)

const implementer: ClaimCapability = {
  sessionID: SESSION,
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "U2VjcmV0",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 1,
}

const WORK = "the implementing phase of LEGION-208"
const REMINDER = owedReminder(WORK)
/** The stand-in daemon's answers to `POST /legion/v1/claims/owed`. */
const owesWork = () => Response.json({ owes: true, work: WORK })
const owesNothing = () => Response.json({ owes: false, work: "" })

/**
 * The four numbers every case runs on, through the environment the endpoint is given: no test
 * waits a production interval. The architect is held off at nine reminders so only the case that
 * drives the notice reaches it.
 *
 * A case about what the endpoint's own `setTimeout` does runs on Bun's fake clock: it turns
 * `jest.useFakeTimers()` on before `harness()` builds the endpoint, moves the clock past the timer
 * with `jest.advanceTimersByTime`, and turns the real clock back on in its `finally`. The timer's
 * callback then asks the stand-in daemon, which reads the record from disk on real turns of the
 * event loop, so the case waits on those turns: for the fact it is about with `turnsUntil`, or,
 * where it asserts that nothing happens, until every timer it fired has ended its run and
 * everything the endpoint sent is answered (`drained`). A boot arms its resume timer one turn after
 * `boot()` (`deps.booted.then`), so a case takes that turn before it moves the clock. The other
 * cases wait on the real clock with `waitFor`.
 */
const QUICK_LIMITS: Record<string, string> = {
  LEGION_STALL_REMINDER_MS: "20",
  LEGION_STALL_RESUME_MS: "20",
  LEGION_STALL_ARCHITECT_AFTER: "9",
}

/** One record on disk, as an earlier run of this server, or an earlier release, left it. */
function recorded(state: string, count: number, extra: Record<string, unknown> = {}): string {
  return JSON.stringify({ state, count, reported: false, ...extra })
}

interface Harness {
  readonly endpoint: PhaseHookEndpoint
  readonly file: string
  /** The record on disk, or undefined when nothing has been written. */
  readonly record: () => Promise<unknown>
  /** The record as it stood when the daemon was asked what the claim owes. */
  readonly recordAtDaemonRead: () => unknown
  /** Settles once every timer the endpoint fired has ended its run (`timerRan`), every request,
   *  report, inbox write and publish the endpoint made of the stand-ins has been answered, and one
   *  more turn has passed for what each answer set going: what a case on the fake clock waits for
   *  before it asserts what a timer it moved past did, or that it did nothing. A run that rejected
   *  fails the case here. */
  readonly drained: () => Promise<void>
  /** Every route this endpoint asked the daemon for, in order. */
  readonly daemonPaths: readonly string[]
  /** The lines this endpoint wrote into the bridge's inbox, in order. */
  readonly inbox: readonly string[]
  /** The delivery id each inbox line named as the answered task it is (`carried`), in order. */
  readonly inboxCarried: readonly (string | undefined)[]
  readonly published: readonly PublishInput[]
  readonly reports: readonly ActivityInput[]
  /** Every question this endpoint asked the daemon about what the claim owes, in order. */
  readonly asked: readonly unknown[]
  /** What the daemon answers `claims/owed` from now on: its record has moved. */
  readonly answersOwed: (answer: () => Response) => void
  /** Settles the claim's boot, as `startLegionClaim`'s `booted` does. */
  readonly boot: () => void
  /** How often the endpoint has said a turn of this session started (`firstTurnStarted`). */
  readonly turnsStarted: () => number
  /** The session's Dispatch state directory, where `update-answered` lives. */
  readonly stateDirectory: string
  readonly lines: readonly string[]
  readonly close: () => Promise<void>
}

async function harness(
  options: {
    readonly record?: string
    readonly claim?: ClaimCapability
    readonly env?: Record<string, string | undefined>
    /** False for a session outside a Legion pane, which has no inbox at all. */
    readonly inbox?: boolean
    /** What the bridge answers the `attempt`th inbox write; queued by default. */
    readonly inboxAnswer?: (attempt: number) => Promise<void>
    /** What the listener answers the `attempt`th publish; accepted by default. */
    readonly publish?: (
      input: PublishInput,
      attempt: number,
    ) => Promise<Pick<PublishResult, "kept">>
    /** Whether the daemon refuses every activity report: the hook still answers its worker. */
    readonly reportActivityFails?: boolean
    /** What the daemon answers `claims/owed`: that the claim owes `WORK`, unless given. */
    readonly owed?: (init: RequestInit | undefined) => Response | Promise<Response>
    /** What the daemon answers `claims/task`: that it records no task for the claim, unless
     * given. */
    readonly task?: (init: RequestInit | undefined) => Response | Promise<Response>
    /** What the daemon answers `claims/activity`: the empty 204, unless given. */
    readonly activity?: (init: RequestInit | undefined) => Response | Promise<Response>
    /** The bound of a task whose result is owed (`UNREPORTED_TASK_BOUND_MS` when absent). */
    readonly unreportedTaskBoundMs?: number
    /** The safety bound of a task owed at a turn end with no task list
     * (`UNLISTED_TASK_SAFETY_BOUND_MS` when absent). */
    readonly unlistedTaskSafetyBoundMs?: number
    /** The clock the owed bound reads (`Date.now` when absent). */
    readonly now?: () => number
    /** Whether the claim stays unregistered until `boot` runs, as the channel server builds the
     * endpoint before the claim boots. */
    readonly claimAfterBoot?: boolean
  } = {},
): Promise<Harness> {
  const directory = await mkdtemp(join(tmpdir(), "claude-envoy-phase-hook-"))
  const file = phaseStallFile(directory, SESSION)
  const stateDirectory = join(directory, "dispatch-state", SESSION)
  if (options.record !== undefined) await writeFile(file, options.record)
  const record = async (): Promise<unknown> => {
    const raw = await readFile(file, "utf8").catch(() => undefined)
    return raw === undefined ? undefined : JSON.parse(raw)
  }
  let atRead: unknown
  let owed = options.owed ?? owesWork
  const asked: unknown[] = []
  const paths: string[] = []
  /** The endpoint's work that the stand-ins have not finished: daemon requests, activity reports,
   *  inbox writes and publishes. A timer's run sends its report after a cleared wake without
   *  waiting for it, so its run can end before that report does. */
  let pending = 0
  /** Each fired timer's run, and how it ended (`timerRan`). */
  const runs: { ended: boolean; failure?: { readonly error: unknown } }[] = []
  let failuresSeen = 0
  const tracked = async <T>(work: () => Promise<T>): Promise<T> => {
    pending += 1
    try {
      return await work()
    } finally {
      pending -= 1
    }
  }
  // The reminder's owed check asks one route, never the whole project (dispatch://INFRA-2694).
  const fetchStub = (async (input, init) => {
    pending += 1
    try {
      const { pathname } = new URL(input.toString())
      paths.push(pathname)
      if (pathname === "/legion/v1/claims/owed") {
        atRead = await record()
        asked.push(JSON.parse(String(init?.body)))
        return await owed(init)
      }
      if (pathname === "/legion/v1/claims/task") {
        return (await options.task?.(init)) ?? Response.json({ task: "" })
      }
      if (pathname === "/legion/v1/claims/activity") {
        return (await options.activity?.(init)) ?? new Response(null, { status: 204 })
      }
      return Response.json({ error: "no stand-in route" }, { status: 404 })
    } finally {
      pending -= 1
    }
  }) as typeof fetch
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: PLUGIN_CONTRACT,
    fetch: fetchStub,
  })
  const lines: string[] = []
  const inbox: string[] = []
  const inboxCarried: (string | undefined)[] = []
  const published: PublishInput[] = []
  const reports: ActivityInput[] = []
  let turnsStarted = 0
  const booted = Promise.withResolvers<void>()
  // The channel server builds the endpoint before the claim registers; a case that holds the claim
  // back until `boot` reads it as production does.
  let claimed = options.claimAfterBoot !== true
  const endpoint = createPhaseHookEndpoint({
    stateFile: file,
    claim: () => (claimed ? options.claim : undefined),
    booted: booted.promise,
    firstTurnStarted: () => {
      turnsStarted += 1
    },
    sessionStateDirectory: () => stateDirectory,
    readOwed: (question, signal) => tracked(() => daemon.owed(question, { signal })),
    readTask: (question, signal) => tracked(() => daemon.task(question, { signal })),
    reportNews: (input, signal) => tracked(() => daemon.waitNews(input, { signal })),
    // Through the daemon client, as the channel server sends it, so the signal the bound aborts
    // reaches the stand-in daemon's request.
    reportActivity: (input, signal) =>
      tracked(async () => {
        reports.push(input)
        if (options.reportActivityFails === true) throw new Error("the daemon refused the report")
        await daemon.activity(input, { signal })
      }),
    inbox:
      options.inbox === false
        ? undefined
        : (text, carried) =>
            tracked(async () => {
              inbox.push(text)
              inboxCarried.push(carried)
              if (options.inboxAnswer !== undefined) await options.inboxAnswer(inbox.length)
            }),
    publish: (input) =>
      tracked(async () => {
        published.push(input)
        return options.publish === undefined ? {} : options.publish(input, published.length)
      }),
    env: { LEGION_PROJECT: "legion", ...QUICK_LIMITS, ...options.env },
    log: paneReminderLog((line) => lines.push(line)),
    ...(options.unreportedTaskBoundMs === undefined
      ? {}
      : { unreportedTaskBoundMs: options.unreportedTaskBoundMs }),
    ...(options.unlistedTaskSafetyBoundMs === undefined
      ? {}
      : { unlistedTaskSafetyBoundMs: options.unlistedTaskSafetyBoundMs }),
    ...(options.now === undefined ? {} : { now: options.now }),
    timerRan: (run) => {
      const entry: (typeof runs)[number] = { ended: false }
      runs.push(entry)
      run.then(
        () => {
          entry.ended = true
        },
        (error: unknown) => {
          entry.ended = true
          entry.failure = { error }
        },
      )
    },
  })
  return {
    endpoint,
    file,
    record,
    recordAtDaemonRead: () => atRead,
    drained: async () => {
      await turnsUntil(
        "every fired timer's run ended and everything the endpoint sent answered",
        () => pending === 0 && runs.every((entry) => entry.ended),
        {
          state: () =>
            `${runs.filter((entry) => !entry.ended).length} timer run(s) open, ${pending} send(s) pending`,
        },
      )
      await turn()
      const failures = runs.flatMap((entry) => (entry.failure === undefined ? [] : [entry.failure]))
      const failure = failures[failuresSeen]
      failuresSeen = failures.length
      if (failure !== undefined) throw failure.error
    },
    inbox,
    inboxCarried,
    daemonPaths: paths,
    published,
    reports,
    asked,
    answersOwed: (answer) => {
      owed = answer
    },
    boot: () => {
      claimed = true
      booted.resolve()
    },
    turnsStarted: () => turnsStarted,
    stateDirectory,
    lines,
    close: async () => {
      // As the server's own `stop` does: no armed timer outlives the case that armed it.
      endpoint.stop()
      await rm(directory, { recursive: true, force: true })
    },
  }
}

// Each case on the fake clock turns the real one back on in its `finally`; this also covers one
// whose `harness()` threw before its `try`, so no later case starts on a held clock.
afterEach(() => {
  jest.useRealTimers()
})

test("the tool is declared under its own name, describes itself with the refusal a model's call gets, and takes the hook events", () => {
  const definition = phaseHookToolDefinition()
  expect(definition.name).toBe(PHASE_HOOK_TOOL_NAME)
  expect(definition.description).toBe(PHASE_HOOK_REFUSAL)
  expect(definition.inputSchema).toMatchObject({
    properties: {
      event: {
        enum: ["Stop", "StopFailure", "PostToolUse", "PostToolUseFailure", "UserPromptSubmit"],
      },
    },
    required: ["event"],
  })
})

test("a turn settling while the daemon says the claim owes work is blocked once, with the reminder naming that work, and the count is recorded before the answer", async () => {
  const { endpoint, record, recordAtDaemonRead, inbox, asked, daemonPaths, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
  })
  try {
    expect(
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "I pushed the branch.",
        stopHookActive: "false",
      }),
    ).toEqual({ decision: "block", reason: REMINDER })
    expect(REMINDER).toContain(`Your turn ended with ${WORK} still owed`)
    expect(asked).toEqual([
      { claimToken: implementer.claimToken, sessionId: SESSION, secret: implementer.secret },
    ])
    // The daemon is asked before the reminder is counted, and the count is on disk by the time
    // the hook answers: a reminder the worker has been given is never uncounted. What the worker
    // said rides the record with it, for a relaunch's architect notice to quote.
    const said = { reported: false, lastMessage: "I pushed the branch." }
    expect(recordAtDaemonRead()).toEqual({ state: "active", count: 0, ...said })
    expect(await record()).toEqual({ state: "active", count: 1, ...said })
    expect([...daemonPaths].sort()).toEqual([
      "/legion/v1/claims/activity",
      "/legion/v1/claims/owed",
    ])

    // The second settle of the run lets the turn end and carries its reminder from the timer, so
    // the daemon sees the turn end and can deliver a queued task.
    expect(
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "Still here.",
        stopHookActive: "true",
      }),
    ).toEqual({})
    expect(inbox).toEqual([])
    await waitFor(async () => inbox.length > 0, "the timer's reminder to reach the inbox")
    expect(inbox).toEqual([REMINDER])
    expect(await record()).toEqual({
      state: "active",
      count: 2,
      reported: false,
      lastMessage: "Still here.",
    })
  } finally {
    await close()
  }
})

// Both ways on this host: the daemon's answer that the claim owes nothing blocks no `Stop`,
// and its timer, which asks again when it is due, writes nothing into the session.
test("a turn the daemon says owes nothing is blocked by nothing, from the Stop or its timer", async () => {
  jest.useFakeTimers()
  const { endpoint, record, inbox, asked, reports, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    expect(
      await endpoint.handle({ event: "Stop", lastAssistantMessage: "Completed the phase." }),
    ).toEqual({})
    // The restored count makes this settle's reminder a timer's; it asks the daemon when it is
    // due, and the answer is the same. The timer's check ends in the report that clears the
    // wake, or in a reminder written into the session, which is what this case says never comes.
    jest.advanceTimersByTime(20)
    await turnsUntil("the timer's check to end", () => reports.length === 2 || inbox.length > 0)
    expect(asked).toHaveLength(1)
    expect(inbox).toEqual([])
    expect(await record()).toEqual({
      state: "active",
      count: 1,
      reported: false,
      lastMessage: "Completed the phase.",
    })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a retired claim's owed answer writes no warning, unlike a live claim's 403", async () => {
  for (const [status, body, wantWarning] of [
    [200, { owes: false, work: "" }, false],
    [403, { error: "Invalid session secret" }, true],
  ] as const) {
    const { endpoint, lines, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: () => Response.json(body, { status }),
    })
    try {
      await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })
      const warned = lines.some((line) =>
        line.includes("the daemon did not say what this claim owes"),
      )
      expect(warned).toBe(wantWarning)
    } finally {
      await close()
    }
  }
})

test("a daemon that does not say what the claim owes blocks no Stop and sends no reminder", async () => {
  for (const [failure, answer] of [
    ["a refusal", () => Response.json({ error: "the daemon is restarting" }, { status: 503 })],
    ["an answer the contract refuses", () => Response.json({ owes: true, work: "" })],
  ] as const) {
    jest.useFakeTimers()
    const { endpoint, inbox, reports, boot, lines, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: answer,
    })
    try {
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." }),
        failure,
      ).toEqual({})
      boot()
      await turn()
      // The resume timer's check ends in the report that clears the wake, or in a reminder
      // written into the session, which is what this case says never comes.
      jest.advanceTimersByTime(20)
      await turnsUntil(
        `the resume timer's check to end (${failure})`,
        () => reports.length === 2 || inbox.length > 0,
      )
      expect(inbox, failure).toEqual([])
      expect(
        lines.filter((line) =>
          line.startsWith(
            "warn: legion: the daemon did not say what this claim owes; no reminder is sent",
          ),
        ),
        failure,
      ).toHaveLength(1)
    } finally {
      await close()
      jest.useRealTimers()
    }
  }
})

// A timer whose check decides that nothing is owed clears the wake it armed, and this host, which
// otherwise reports only at `Stop`, reports that at once: a reported wake that is due and past
// holds the pod from its idle release. A timer whose read fails arms the next timer instead and
// reports that wake at once, so the claim is asked again (p-plugin-resend P2).
test("a timer that decides nothing is owed clears the wake and sends a report, and one whose read fails reports the next timer's wake", async () => {
  for (const [label, answer, cleared] of [
    ["an answer that the claim owes nothing", owesNothing, true],
    [
      "a refusal",
      () => Response.json({ error: "the daemon is restarting" }, { status: 503 }),
      false,
    ],
  ] as const) {
    const { endpoint, inbox, reports, close } = await harness({
      record: recorded("active", 1),
      claim: implementer,
      owed: answer,
    })
    try {
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." }),
        label,
      ).toEqual({})
      expect(reports, label).toHaveLength(1)
      expect(
        Date.parse(String(reports[0]?.activity.phase.nextReminderAt)),
        "the settle's report carries the wake its timer is due at",
      ).not.toBeNaN()

      await waitFor(async () => reports.length >= 2, "the timer's report")
      if (cleared) {
        expect(reports[1]?.activity.phase, label).toEqual({ nextReminderAt: null })
      } else {
        expect(
          Date.parse(String(reports[1]?.activity.phase.nextReminderAt)),
          `${label}: the timer's report carries the next timer's wake`,
        ).toBeGreaterThan(Date.parse(String(reports[0]?.activity.phase.nextReminderAt)))
      }
      expect(reports[1]?.activity.backgroundWork, label).toEqual({ running: false, kinds: [] })
      expect(inbox, label).toEqual([])
    } finally {
      await close()
    }
  }
})

// The report a timer sends after it clears the wake says what this launch's own background work
// is, from the reading the record keeps of it (`backgroundReading`). A launch moves the claim's
// generation and clears the daemon's stored report, and no task of the process it replaced
// outlives that process, so a fresh launch reports no background work, and reports it even when
// its first turn ended in a `StopFailure`, which reports nothing itself: a claim never reported
// holds its pod. A server Claude Code restarts inside one `claude` process keeps the claim's
// generation and repeats that generation's reading, since a task the last `Stop` saw may still be
// running. `StopFailure` carries no `${background_tasks}`, so a refused turn that ran a tool
// counts as leaving background work. Every case here ends on a timer whose check finds nothing
// owed.

function backgroundReading(
  backgroundWork: boolean,
  toolSince: boolean,
  generation = implementer.generation,
): Record<string, unknown> {
  return { backgroundReading: { generation, backgroundWork, toolSince } }
}

/** The prompt Claude Code submits when a background task's result reaches the worker, as 2.1.311
 * writes it for a backgrounded command (`${prompt}` of the `UserPromptSubmit` that follows). */
function taskNotification(taskId: string): string {
  return [
    "<task-notification>",
    `<task-id>${taskId}</task-id>`,
    "<tool-use-id>toolu_01</tool-use-id>",
    `<output-file>/tmp/claude-1000/work/session/tasks/${taskId}.output</output-file>`,
    "<status>completed</status>",
    '<summary>Background command "Build" completed (exit code 0)</summary>',
    "</task-notification>",
  ].join("\n")
}

test("a fresh launch whose first turn ends in StopFailure is reported by the timer that follows, with no background work", async () => {
  const { endpoint, record, reports, asked, boot, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    boot()
    await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
    expect(
      await endpoint.handle({
        event: "StopFailure",
        lastAssistantMessage: "API Error: Overloaded",
      }),
    ).toEqual({})
    expect(reports).toEqual([])
    expect(await record()).toEqual({ state: "active", count: 0, reported: false })

    await waitFor(async () => reports.length === 1, "the refused turn's timer's report")
    expect(asked).toHaveLength(1)
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[0]?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a fresh launch whose refused turn ran a tool is reported by the timer as background work", async () => {
  const { endpoint, record, reports, boot, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    boot()
    await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
    // The tool may have started a background task, and the `StopFailure` that ends the turn
    // cannot say whether it did.
    await endpoint.handle({ event: "PostToolUse", toolName: "Bash", agentId: "" })
    expect(await record()).toMatchObject(backgroundReading(false, true))
    expect(
      await endpoint.handle({
        event: "StopFailure",
        lastAssistantMessage: "API Error: Overloaded",
      }),
    ).toEqual({})
    await waitFor(async () => reports.length === 1, "the refused turn's timer's report")
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[0]?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    // The record keeps it, so a server restarted before the next `Stop` reports it too.
    expect(await record()).toMatchObject(backgroundReading(true, false))
  } finally {
    await close()
  }
})

test("a server restarted inside its launch repeats that launch's background work from its first timer", async () => {
  const { reports, boot, close } = await harness({
    record: recorded("active", 0, backgroundReading(true, false)),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    // No `Stop` has reached this server: the resume timer's report is all it sends.
    boot()
    await waitFor(async () => reports.length === 1, "the resume timer's report")
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[0]?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
  } finally {
    await close()
  }
})

test("a relaunch whose record holds the background work of the launch before it reports none", async () => {
  const relaunched: ClaimCapability = { ...implementer, generation: implementer.generation + 1 }
  const { reports, boot, close } = await harness({
    record: recorded("active", 0, backgroundReading(true, false, implementer.generation)),
    claim: relaunched,
    owed: owesNothing,
  })
  try {
    boot()
    await waitFor(async () => reports.length === 1, "the resume timer's report")
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[0]?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a restored declared wait reports the launch's background work at boot without a reminder wake", async () => {
  const waitId = "wait-restored"
  const { reports, inbox, boot, close } = await harness({
    record: recorded("active", 0, { ...backgroundReading(true, false), waitId }),
    claim: implementer,
    owed: () => Response.json({ owes: true, work: WORK, wait: { id: waitId } }),
  })
  try {
    boot()
    await waitFor(async () => {
      expect(inbox).toEqual([])
      return reports.length === 1
    }, "the restored wait's boot activity report with no reminder")
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[0]?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    expect(inbox).toEqual([])
  } finally {
    await close()
  }
})

test("a timer that clears the wake after a Stop repeats the background work that Stop saw", async () => {
  const { endpoint, record, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Waiting for the build.",
      backgroundTasks: JSON.stringify([{ id: "bg_1", status: "running" }]),
    })
    expect(reports).toHaveLength(1)
    expect(reports[0]?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    // The reading a server restarted after this `Stop` repeats.
    expect(await record()).toMatchObject(backgroundReading(true, false))
    await waitFor(async () => reports.length === 2, "the timer's report")
    expect(reports[1]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[1]?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
  } finally {
    await close()
  }
})

// No handler waits for the report a timer sends after it clears the wake, so the `Stop`'s 3 s
// bound does not cut it off: a daemon slower than that still takes it.
test("the report a timer sends after clearing the wake is not cut off at the turn-end bound", async () => {
  // The `Stop`'s report is answered at once. Each timer's is held until the case releases it,
  // and fails as `fetch` does if its caller aborts it.
  const signals: (AbortSignal | undefined)[] = []
  const releases: ((answer: Response) => void)[] = []
  const activity = (init: RequestInit | undefined): Response | Promise<Response> => {
    const signal = init?.signal ?? undefined
    signals.push(signal)
    if (signals.length === 1) return new Response(null, { status: 204 })
    const answer = Promise.withResolvers<Response>()
    signal?.addEventListener("abort", () => answer.reject(signal.reason), { once: true })
    releases.push(answer.resolve)
    return answer.promise
  }
  // The restored count makes the settle's reminder a timer's.
  jest.useFakeTimers()
  const { endpoint, reports, lines, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
    owed: owesNothing,
    activity,
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual({})
    jest.advanceTimersByTime(20)
    await turnsUntil("the timer's report to reach the daemon", () => signals.length === 2)
    expect(reports[1]?.activity.phase).toEqual({ nextReminderAt: null })

    // Past the turn-end bound: the bound is a `setTimeout` inside `withBound`, which the fake
    // clock fires here, so a report sent under it is aborted by now. The timer that found nothing
    // owed armed the next, which asks again inside that time and sends a report of its own (R42).
    jest.advanceTimersByTime(ACTIVITY_REPORT_BOUND_MS + 300)
    await turnsUntil("the next timer's report to reach the daemon", () => signals.length === 3)
    expect(signals[1]?.aborted).toBe(false)

    for (const release of releases) release(new Response(null, { status: 204 }))
    // A report that lands writes nothing; one that failed is logged within the turn its answer
    // settles in.
    await turn()
    expect(
      lines.filter((line) => line.includes("activity report did not reach the daemon")),
    ).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// INFRA-945: every settle tells the daemon what this session is doing, so the idle rule can
// decide whether the pane's pod may be released. A turn ending with a background task of the
// worker's own still running names it; a report the daemon refuses costs the worker nothing.
test("the Stop hook reports what this session is doing to the daemon", async () => {
  const { endpoint, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
  })
  try {
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Waiting for the build.",
      backgroundTasks: JSON.stringify([{ id: "bg_1", status: "running" }]),
    })
    expect(reports).toHaveLength(1)
    expect(reports[0]).toMatchObject({
      claimToken: "legion-legion-legion-208-implementer",
      sessionId: SESSION,
      secret: implementer.secret,
      activity: {
        backgroundWork: { running: true, kinds: ["claude-background-task"] },
      },
    })
    expect(Date.parse(String(reports[0]?.activity.at))).not.toBeNaN()

    // The task has ended: the next settle says so, and reports again even though the turn
    // earned no reminder — a claim with no report after its last turn is never released.
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Done.", backgroundTasks: "[]" })
    expect(reports).toHaveLength(2)
    expect(reports[1]?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
    expect(
      Date.parse(String(reports[1]?.activity.phase.nextReminderAt)),
      "the second settle's reminder is armed on a timer, and the report says when",
    ).not.toBeNaN()
  } finally {
    await close()
  }
})

// A background task that finishes inside the turn that started it is gone from that turn's
// `${background_tasks}`, and its result reaches the worker afterwards, as a prompt that starts a
// turn of its own (measured on Claude Code 2.1.311). Until that prompt, the worker has a turn to
// come that nothing else announces, so the turn end reports background work, as a task still
// running does; the turn the result starts reports what it leaves.
for (const [kind, launch, taskId] of [
  [
    "a backgrounded command",
    { event: "PostToolUse", toolName: "Bash", agentId: "", backgroundTaskId: "b8k2m4q1x" },
    "b8k2m4q1x",
  ],
  [
    "a background subagent",
    {
      event: "PostToolUse",
      toolName: "Agent",
      agentId: "",
      launchedAgentId: "a1d33537539ac42d6",
      launchStatus: "async_launched",
    },
    "a1d33537539ac42d6",
  ],
] as const) {
  test(`${kind} that finished inside its turn is reported as background work until its result starts a turn`, async () => {
    const { endpoint, record, reports, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: owesNothing,
    })
    try {
      await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
      await endpoint.handle(launch)
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "I will be woken when the task is done.",
        backgroundTasks: "[]",
      })
      expect(reports.at(-1)?.activity.backgroundWork).toEqual({
        running: true,
        kinds: ["claude-background-task"],
      })
      // A server Claude Code restarts before the result arrives still knows the task is owed.
      expect(await record()).toMatchObject({
        backgroundReading: { generation: implementer.generation, unreported: [{ id: taskId }] },
      })

      await endpoint.handle({ event: "UserPromptSubmit", prompt: taskNotification(taskId) })
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "The task is done.",
        backgroundTasks: "[]",
      })
      expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
    } finally {
      await close()
    }
  })
}

test("a background task whose result reached the worker inside its turn holds nothing at the turn end", async () => {
  const { endpoint, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
    await endpoint.handle({
      event: "PostToolUse",
      toolName: "Bash",
      agentId: "",
      backgroundTaskId: "b8k2m4q1x",
    })
    // Claude Code hands a result that arrives between two model calls of the turn to the worker
    // as a prompt inside that turn.
    await endpoint.handle({ event: "UserPromptSubmit", prompt: taskNotification("b8k2m4q1x") })
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Done.", backgroundTasks: "[]" })
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a background task the worker stopped is owed no result", async () => {
  const { endpoint, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    await endpoint.handle({
      event: "PostToolUse",
      toolName: "Bash",
      agentId: "",
      backgroundTaskId: "b8k2m4q1x",
    })
    // Claude Code sends no result for a task `TaskStop` ended (measured on 2.1.311).
    await endpoint.handle({
      event: "PostToolUse",
      toolName: "TaskStop",
      agentId: "",
      stoppedTaskId: "b8k2m4q1x",
    })
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Done.", backgroundTasks: "[]" })
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a call that started no background task, or a helper agent's that did, leaves nothing owed", async () => {
  const { endpoint, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    // A subagent run in the foreground answers the call itself, and a call with no task id
    // started nothing. A helper agent's background task reports to that helper, not the worker.
    for (const call of [
      {
        event: "PostToolUse",
        toolName: "Agent",
        agentId: "",
        launchedAgentId: "a9",
        launchStatus: "completed",
      },
      { event: "PostToolUse", toolName: "Bash", agentId: "", backgroundTaskId: "" },
      {
        event: "PostToolUse",
        toolName: "Bash",
        agentId: "a1d33537539ac42d6",
        backgroundTaskId: "b2",
      },
    ]) {
      await endpoint.handle(call)
    }
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Done.", backgroundTasks: "[]" })
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a relaunch owes no result of a task the launch before it started", async () => {
  const relaunched: ClaimCapability = { ...implementer, generation: implementer.generation + 1 }
  const { endpoint, reports, close } = await harness({
    record: recorded("active", 0, {
      backgroundReading: {
        generation: implementer.generation,
        backgroundWork: true,
        toolSince: false,
        unreported: [{ id: "b8k2m4q1x", owedSince: 1 }],
      },
    }),
    claim: relaunched,
    owed: owesNothing,
  })
  try {
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Done.", backgroundTasks: "[]" })
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a helper agent's stop of the worker's own background task ends what the worker was owed of it", async () => {
  const { endpoint, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    await endpoint.handle({
      event: "PostToolUse",
      toolName: "Bash",
      agentId: "",
      backgroundTaskId: "b8k2m4q1x",
    })
    // Claude Code's `TaskStop` takes any task of the session, and a stopped task earns no result.
    await endpoint.handle({
      event: "PostToolUse",
      toolName: "TaskStop",
      agentId: "a1d33537539ac42d6",
      stoppedTaskId: "b8k2m4q1x",
    })
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Done.", backgroundTasks: "[]" })
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a message that quotes a task notification ends nothing the worker is owed", async () => {
  const { endpoint, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    await endpoint.handle({
      event: "PostToolUse",
      toolName: "Bash",
      agentId: "",
      backgroundTaskId: "b8k2m4q1x",
    })
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Done.",
      backgroundTasks: "[]",
    })
    await endpoint.handle({
      event: "UserPromptSubmit",
      prompt: `The reviewer pasted this into its message: ${taskNotification("b8k2m4q1x")}`,
    })
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Done.",
      backgroundTasks: "[]",
    })
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
  } finally {
    await close()
  }
})

/** The warning the endpoint logs when an owed task's bound passes. */
const BOUND_PASSED = "never reached this worker within its bound"
const boundWarnings = (lines: readonly string[]): number =>
  lines.filter((line) => line.includes(BOUND_PASSED)).length

// The bound is the limit of a result whose hook call never came: past it, the task holds the
// working copy no more, and the endpoint tells the daemon so at once, since no turn may come whose
// `Stop` would. The controls are a task still running and a task still to start at the turn end,
// which `${background_tasks}` lists, and whose bounds do not start.
test("a task owed past its bound since a turn end found it ended no longer holds the working copy", async () => {
  const { endpoint, reports, lines, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
    unreportedTaskBoundMs: 50,
  })
  try {
    for (const id of ["b8k2m4q1x", "b3running", "b4pending"]) {
      await endpoint.handle({
        event: "PostToolUse",
        toolName: "Bash",
        agentId: "",
        backgroundTaskId: id,
      })
    }
    // The first task ended inside the turn; the second runs and the third waits to start at its end.
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Done.",
      backgroundTasks: JSON.stringify([
        { id: "b3running", type: "local_bash", status: "running" },
        { id: "b4pending", type: "local_bash", status: "pending" },
      ]),
    })
    const atStop = reports.length
    await waitFor(
      async () => boundWarnings(lines) >= 1 && reports.length > atStop,
      "the ended task's bound",
    )
    // The two listed tasks are still owed, with no bound running, so the report still names
    // background work, and no second warning follows.
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    expect(boundWarnings(lines)).toBe(1)
    // Both then end inside a later turn: their bounds start at that turn's end.
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Done.",
      backgroundTasks: "[]",
    })
    await waitFor(async () => boundWarnings(lines) === 3, "the later tasks' bounds")
    await waitFor(
      async () => reports.at(-1)?.activity.backgroundWork.running === false,
      "a report naming no background work",
    )
  } finally {
    await close()
  }
})

/** The warning the endpoint logs when a task's safety bound passes. */
const SAFETY_BOUND_PASSED = "within the longest a background task may run"
const safetyWarnings = (lines: readonly string[]): number =>
  lines.filter((line) => line.includes(SAFETY_BOUND_PASSED)).length

// A StopFailure carries no task list, so it cannot tell an owed task that ended from one still
// running, a long background build say: the task keeps holding the working copy past the
// 10-minute bound, until a `Stop` no longer lists it or its notification comes, and only the
// safety bound ends that hold when neither ever does.
test("a task owed at a StopFailure is still held when the bound of an ended task has passed", async () => {
  jest.useFakeTimers()
  const { endpoint, reports, lines, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
    unreportedTaskBoundMs: 50,
  })
  try {
    await endpoint.handle({
      event: "PostToolUse",
      toolName: "Bash",
      agentId: "",
      backgroundTaskId: "b8k2m4q1x",
    })
    await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error: 529" })
    // Eight times the bound of an ended task: every timer that fired has ended its run, and none
    // ended the hold.
    jest.advanceTimersByTime(400)
    await drained()
    expect(boundWarnings(lines) + safetyWarnings(lines)).toBe(0)
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    // A `Stop` that no longer lists the task starts its bound, which then ends the hold.
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Done.",
      backgroundTasks: "[]",
    })
    jest.advanceTimersByTime(50)
    await turnsUntil("the bound the Stop started", () => boundWarnings(lines) === 1)
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// The safety bound ends the whole hold a StopFailure kept, so the daemon releases the working copy
// even when no `Stop` ever comes: the owed task, and the background work the turn's tool call kept
// (`toolSince`), which otherwise holds until the next `Stop`. The second row is a turn whose tool
// call started no task, which only that kept work held.
for (const [label, call] of [
  [
    "a task owed at a StopFailure that no turn end lists again",
    { event: "PostToolUse", toolName: "Bash", agentId: "", backgroundTaskId: "b8k2m4q1x" },
  ],
  [
    "the background work a StopFailure kept for a tool call",
    { event: "PostToolUse", toolName: "Bash", agentId: "" },
  ],
] as const) {
  test(`${label} no longer holds the working copy past the safety bound`, async () => {
    const { endpoint, reports, lines, record, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: owesNothing,
      unreportedTaskBoundMs: 50,
      unlistedTaskSafetyBoundMs: 150,
    })
    try {
      await endpoint.handle(call)
      await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error: 529" })
      await waitFor(async () => safetyWarnings(lines) >= 1, "the safety bound")
      expect(boundWarnings(lines)).toBe(0)
      await waitFor(
        async () => reports.at(-1)?.activity.backgroundWork.running === false,
        "a report naming no background work",
      )
      const saved = (await record()) as { backgroundReading?: unknown }
      expect(saved.backgroundReading).toBeUndefined()
    } finally {
      await close()
    }
  })
}

// A later turn that runs tools before it too ends in a StopFailure may have started work of its
// own, a helper's background build say, which no owed task follows: the kept work's safety bound
// starts again at that turn's end. A failure that follows with no tool between keeps the first's
// moment, so repeated failures cannot hold the copy past the bound. Each case reads the moment the
// record keeps (`retainedSince`) on a clock the test sets, so no scheduling delay decides it; the
// cases above hold that the timer then releases the hold at that moment plus the bound.
for (const [label, between, kept] of [
  [
    "a StopFailure after a turn that ran tools starts the kept work's safety bound again",
    [
      {
        event: "PostToolUse",
        toolName: "Bash",
        agentId: "a1d33537539ac42d6",
        backgroundTaskId: "b7helper",
      },
    ],
    1_090,
  ],
  [
    "a StopFailure that follows another with no tool between keeps the first's safety bound",
    [],
    1_000,
  ],
] as const) {
  test(label, async () => {
    let clock = 1_000
    const { endpoint, record, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: owesNothing,
      now: () => clock,
    })
    try {
      await endpoint.handle({ event: "PostToolUse", toolName: "Read", agentId: "" })
      await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error: 529" })
      clock = 1_090
      await endpoint.handle({ event: "UserPromptSubmit", prompt: "Carry on." })
      for (const call of between) await endpoint.handle(call)
      await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error: 529" })
      const saved = (await record()) as { backgroundReading?: { retainedSince?: number } }
      expect(saved.backgroundReading?.retainedSince).toBe(kept)
    } finally {
      await close()
    }
  })
}

// The channel server builds the endpoint before the claim registers, so the bound of a task the
// predecessor recorded is run on at the claim's boot, and one already past is dropped before the
// boot's report names it.
test("a server Claude Code restarts runs on the bound of a task its predecessor recorded", async () => {
  jest.useFakeTimers()
  const { reports, lines, boot, close } = await harness({
    record: recorded("active", 0, {
      backgroundReading: {
        generation: implementer.generation,
        backgroundWork: false,
        toolSince: false,
        unreported: [{ id: "b8k2m4q1x", owedSince: Date.now() - 1_000 }],
      },
    }),
    claim: implementer,
    owed: owesNothing,
    unreportedTaskBoundMs: 50,
    claimAfterBoot: true,
  })
  try {
    // The recorded bound is already past, and the claim boots after it came due with no claim to
    // read, as a server whose claim boots late meets it: nothing is armed before the boot.
    jest.advanceTimersByTime(50)
    boot()
    await turnsUntil("the recorded task's bound at the boot", () => boundWarnings(lines) === 1)
    await turnsUntil("the boot's report", () => reports.length > 0)
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// A task a launch before this one owed is no task of this launch's (`readingOf`), so its recorded
// bound arms nothing: a timer armed for it would find nothing to drop and arm itself again at
// once, without end.
test("a relaunch arms no bound of a task the launch before it owed", async () => {
  jest.useFakeTimers()
  let clockReads = 0
  const { lines, boot, drained, close } = await harness({
    record: recorded("active", 0, {
      backgroundReading: {
        generation: implementer.generation,
        backgroundWork: false,
        toolSince: false,
        unreported: [{ id: "b8k2m4q1x", owedSince: Date.now() - 1_000 }],
      },
    }),
    claim: { ...implementer, generation: implementer.generation + 1 },
    owed: owesNothing,
    unreportedTaskBoundMs: 50,
    now: () => {
      clockReads += 1
      return Date.now()
    },
  })
  try {
    boot()
    await turn()
    // Six times the bound: every timer that fired has ended its run, and a bound timer armed again
    // at once would have read the clock on each run.
    jest.advanceTimersByTime(300)
    await drained()
    expect(boundWarnings(lines)).toBe(0)
    expect(clockReads).toBeLessThan(10)
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("an agent-named worker's Stop reports activity under its registered claim", async () => {
  const claim = { ...implementer, claimToken: "legion-legion-legion-208-implementer-2" }
  const requests: unknown[] = []
  const { endpoint, close } = await harness({
    record: recorded("active", 0),
    claim,
    env: { LEGION_PROJECT: undefined },
    activity: (init) => {
      requests.push(JSON.parse(String(init?.body)))
      return new Response(null, { status: 204 })
    },
  })
  try {
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })
    expect(requests).toEqual([
      expect.objectContaining({
        claimToken: "legion-legion-legion-208-implementer-2",
        sessionId: SESSION,
        secret: implementer.secret,
      }),
    ])
  } finally {
    await close()
  }
})

test("a Stop report for a retired claim writes no warning", async () => {
  const { endpoint, reports, lines, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    activity: () =>
      Response.json({ code: "CLAIM_RETIRED", error: "the claim is retired" }, { status: 409 }),
  })
  try {
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })
    expect(reports).toHaveLength(1)
    expect(
      lines.filter((line) => line.includes("activity report did not reach the daemon")),
    ).toEqual([])
  } finally {
    await close()
  }
})

test("a report the daemon refuses still leaves the worker its reminder", async () => {
  const { endpoint, reports, lines, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    reportActivityFails: true,
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual({
      decision: "block",
      reason: REMINDER,
    })
    expect(reports).toHaveLength(1)
    expect(
      lines.some((line) => line.includes("activity report did not reach the daemon")),
    ).toBeTrue()
  } finally {
    await close()
  }
})

// INFRA-2746 R7: the `Stop` hook awaits the owed read and then the activity report, and Claude
// Code ends the hook at 30 s. Each wait has its bound, so a daemon that answers neither route costs
// the turn end the two bounds, about 6 s, and is left no open request.
test(
  "a Stop finishes inside its bound when the daemon answers no route",
  async () => {
    useRowGuard(OWED_READ_BOUND_MS + ACTIVITY_REPORT_BOUND_MS + 10_000)
    const owed = answersNever()
    const activity = answersNever()
    const { endpoint, inbox, lines, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: owed.route,
      activity: activity.route,
      // The read the bound cuts off arms the next timer at the reminder's interval
      // (p-plugin-resend P2); this case is about the `Stop` alone, so that timer is put past it.
      env: { LEGION_STALL_REMINDER_MS: "600000" },
    })
    try {
      const started = performance.now()
      const answer = await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })
      const elapsed = performance.now() - started

      // R7's literal bound, well inside Claude Code's 30 s hook limit, so a raised bound fails.
      expect(elapsed).toBeLessThan(7_000)
      expect(answer).toEqual({})
      expect(inbox).toEqual([])
      expect(owed.signals).toHaveLength(1)
      expect(owed.signals[0]?.aborted).toBe(true)
      expect(activity.signals).toHaveLength(1)
      expect(activity.signals[0]?.aborted).toBe(true)
      expect(
        lines.filter(
          (line) =>
            line.startsWith(
              "warn: legion: the daemon did not say what this claim owes; no reminder is sent",
            ) && line.includes(`"cause":"no answer within ${OWED_READ_BOUND_MS}ms"`),
        ),
      ).toHaveLength(1)
      expect(
        lines.filter(
          (line) =>
            line.startsWith(
              "warn: legion: this session's activity report did not reach the daemon",
            ) && line.includes(`"error":"no answer within ${ACTIVITY_REPORT_BOUND_MS}ms"`),
        ),
      ).toHaveLength(1)
    } finally {
      await close()
    }
  },
  OWED_READ_BOUND_MS + ACTIVITY_REPORT_BOUND_MS + 10_000,
)

test("a session holding no claim reports nothing", async () => {
  const { endpoint, reports, close } = await harness({ record: recorded("active", 0) })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual({})
    expect(reports).toEqual([])
  } finally {
    await close()
  }
})

// No host reads a WAITING line any more: a worker that waits declares its wait with
// `declare_wait`, and a reply's words buy nothing, so the run's first reminder blocks the Stop.
test("a settle with a WAITING line buys no quiet wait: the run's first reminder blocks its Stop", async () => {
  const { endpoint, record, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
  })
  try {
    expect(
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "WAITING on CI to go green on the branch.",
      }),
    ).toEqual({ decision: "block", reason: REMINDER })
    expect(await record()).toMatchObject({ state: "active", count: 1 })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// `StopFailure` runs instead of `Stop` when the turn ended on an API error, and its
// `${last_assistant_message}` is the error text rather than anything the worker said ("Hooks
// reference", code.claude.com/docs/en/hooks). That is the provider refusing the turn, so the
// answer carries no continuation: the host would turn one into another turn at once and the
// provider would refuse that one the same way, as it did for dispatch://INFRA-264's implementer.
// One timer is armed all the same, because the task that refused turn carried ended with it and
// nothing else would wake this worker: a single transient refusal would otherwise leave the issue
// idle. A refusal that can clear fails no claim (dispatch://INFRA-4508), so the reminders keep
// their pace; the daemon fails the claim at once for a refusal whose status cannot clear, a
// reminder's own turn included, which it judges from the bridge's turn-outcome report, and
// answers then that it owes nothing, and the test below this one holds that a failed claim's
// session is reminded of nothing.
test("a turn that ended on an API error carries no continuation, and is woken once by its timer", async () => {
  jest.useFakeTimers()
  const { endpoint, record, inbox, drained, close } = await harness({
    record: recorded("active", 0, { lastMessage: "I pushed the branch." }),
    claim: implementer,
  })
  try {
    expect(
      await endpoint.handle({
        event: "StopFailure",
        lastAssistantMessage: "API Error: Rate limit reached",
      }),
    ).toEqual({})
    // The words the worker last said stand: the provider's error text is not one of them, and a
    // turn the worker never read moves nothing.
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      lastMessage: "I pushed the branch.",
    })
    // Nothing is sent as the turn ends; the reminder comes from the timer instead.
    expect(inbox).toEqual([])
    jest.advanceTimersByTime(20)
    await turnsUntil("the reminder the refused turn's timer carries", () => inbox.length > 0)
    expect(inbox).toEqual([REMINDER])
    // One wake, not a run of them: the next refusal arms the next one. Three times the reminder
    // interval the harness sets above brings nothing more.
    jest.advanceTimersByTime(60)
    await drained()
    expect(inbox).toEqual([REMINDER])
    expect(await record()).toEqual({
      state: "active",
      count: 1,
      reported: false,
      lastMessage: "I pushed the branch.",
    })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a stop that ends a worker's turn reports its activity and arms the reminder at its pace, as StopFailure does", async () => {
  const daemon = Promise.withResolvers<Response>()
  const reportStarted = Promise.withResolvers<void>()
  const { endpoint, reports, asked, inbox, close } = await harness({
    claim: implementer,
    activity: () => {
      reportStarted.resolve()
      return daemon.promise
    },
  })
  try {
    await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
    jest.useFakeTimers()
    const stoppedAt = Date.now()
    expect(endpoint.bridgeStopSettled("stopped")).toBeUndefined()
    await reportStarted.promise
    const wake = Date.parse(reports[0]?.activity.phase.nextReminderAt ?? "")
    const pace = Number(QUICK_LIMITS["LEGION_STALL_REMINDER_MS"])
    expect(wake).toBe(stoppedAt + pace)
    jest.advanceTimersByTime(pace)
    jest.useRealTimers()
    await waitFor(async () => inbox.length === 1, "the usual reminder while activity is unanswered")
    expect(inbox).toEqual([REMINDER])
    expect(asked).toHaveLength(1)
  } finally {
    jest.useRealTimers()
    daemon.resolve(new Response(null, { status: 204 }))
    await close()
  }
})

test("a stop that ends a worker's turn gives no Stop continuation", async () => {
  const { endpoint, record, asked, inbox, close } = await harness({
    claim: implementer,
    record: recorded("active", 0),
  })
  try {
    await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
    jest.useFakeTimers()
    expect(endpoint.bridgeStopSettled("stopped")).toBeUndefined()
    await Promise.resolve()
    expect(asked).toEqual([])
    expect(inbox).toEqual([])
    expect(await record()).toMatchObject({ count: 0 })
    jest.advanceTimersByTime(Number(QUICK_LIMITS["LEGION_STALL_REMINDER_MS"]))
    jest.useRealTimers()
    await waitFor(async () => inbox.length === 1, "the timer's own delivery")
    expect(inbox).toEqual([REMINDER])
  } finally {
    jest.useRealTimers()
    await close()
  }
})

test("a stop answered nothing to stop, or one that did not take, changes nothing in the reminder", async () => {
  const { endpoint, record, reports, asked, inbox, close } = await harness({ claim: implementer })
  try {
    await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
    const before = await record()
    jest.useFakeTimers()
    endpoint.bridgeStopSettled("nothing")
    endpoint.bridgeStopSettled("not_taken")
    jest.advanceTimersByTime(3 * Number(QUICK_LIMITS["LEGION_STALL_REMINDER_MS"]))
    await Promise.resolve()
    expect(await record()).toEqual(before)
    expect(reports).toEqual([])
    expect(asked).toEqual([])
    expect(inbox).toEqual([])
    jest.useRealTimers()
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual({
      decision: "block",
      reason: REMINDER,
    })
  } finally {
    jest.useRealTimers()
    await close()
  }
})

// The daemon failing this role's claim is its word that this session is finished. The daemon
// answers that the failed claim owes nothing, so the owed check drops the reminder: nothing is
// written into a session nobody can act on, and the reminding ends.
// It is what ends the reminding here, since this host sees a refused turn only as the
// `StopFailure` of the turn it refused: the timer that turn arms asks the daemon, and reminds
// nothing.
test("a refused turn whose claim the daemon has failed is reminded of nothing", async () => {
  jest.useFakeTimers()
  const { endpoint, record, inbox, reports, lines, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    expect(
      await endpoint.handle({
        event: "StopFailure",
        lastAssistantMessage: "API Error: Refusal (reasoning_extraction)",
      }),
    ).toEqual({})
    // The timer the refused turn armed asks the daemon, and its check ends in the report that
    // clears the wake, or in a reminder written into the session, which is what this case says
    // never comes.
    jest.advanceTimersByTime(20)
    await turnsUntil(
      "the owed check the refused turn's timer runs to end",
      () => reports.length === 1 || inbox.length > 0,
    )
    expect(inbox).toEqual([])
    expect(await record()).toEqual({ state: "active", count: 1, reported: false })
    expect(lines.some((line) => line.includes("the daemon says this claim owes nothing"))).toBe(
      true,
    )
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// INFRA-484: the update message reaches Claude Code as an inbound message, and
// `ready_for_update` finishes nothing the daemon records. The `Stop` of the turn the worker
// answers in must still block nothing: a blocked `Stop` continues that same turn, so the work it
// did would go with the pod, and before the round's bound the daemon waits for every turn to end.
test("a ready_for_update answer blocks no Stop: the answering turn ends, and nothing is armed in the wait", async () => {
  jest.useFakeTimers()
  const { endpoint, record, inbox, drained, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
  })
  try {
    // What the server's CallTool handler does once `ready_for_update` returned without throwing
    // (`./src/envoy-channel-server`): the worker has pushed what it wants kept and waits for its
    // process to be replaced.
    endpoint.updateAnswered()
    expect(await record()).toEqual({ state: "waiting", count: 0, reported: false })
    // Claude Code's own `PostToolUse` for the call that answered: the worker ran a real tool
    // call, which does not take the wait back.
    expect(await endpoint.handle({ event: "PostToolUse" })).toEqual({})
    // It may have started a background task, so the launch's reading notes a tool since.
    expect(await record()).toEqual({
      state: "waiting",
      count: 0,
      reported: false,
      ...backgroundReading(false, true),
    })

    const answered = "Pushed everything and answered; waiting for the new pod."
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: answered })).toEqual({})
    const said = { reported: false, lastMessage: answered }
    expect(await record()).toEqual({ state: "waiting", count: 0, ...said })
    // Nothing is written into the wait the answer created, and nothing ever will be: it arms no
    // timer at all. The daemon's update round is its watchdog, and a reminder fired here would be
    // a prompt, which starts a turn of work the replacement throws away, and before the round's
    // bound a running turn holds that replacement back (INFRA-484, the `awaiting-update` state of
    // `@legion/pi-shared/phase-stall`, which a record holds as the plain `waiting`). The clock
    // moves past the quiet wait itself, and so past every wait this endpoint arms. The WAITING
    // reply's own wait keeps its reminder, which its own case holds.
    jest.advanceTimersByTime(200)
    await drained()
    expect(inbox).toEqual([])
    expect(await record()).toEqual({ state: "waiting", count: 0, ...said })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("the prompt that carries this endpoint's own reminder does not reset its count", async () => {
  const { endpoint, record, inbox, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    await waitFor(async () => inbox.length > 0, "the timer's reminder to reach the inbox")
    const said = { reported: false, lastMessage: "Still here." }
    expect(await record()).toEqual({ state: "active", count: 2, ...said })
    expect(await endpoint.handle({ event: "UserPromptSubmit", prompt: inbox[0] ?? "" })).toEqual({})
    expect(await record()).toEqual({ state: "active", count: 2, ...said })
  } finally {
    await close()
  }
})

test("every prompt submitted says a turn of this session has started, before the phase gate", async () => {
  // The claim's first-turn signal, which the channel server answers by taking this session's
  // Envoy name when its claim boot has registered the step by then, and by nothing when it has
  // not (`onFirstTurn`, `src/envoy-channel-server.ts`). This endpoint draws no such line: it
  // fires the signal before the gate below, for the bridge's seeding `/rename` turn — which
  // runs before any claim exists, since it writes the transcript the boot waits for — as for
  // an architect's turn, and the server decides what each comes to.
  const seeding = await harness()
  expect(await seeding.endpoint.handle({ event: "UserPromptSubmit", prompt: "/rename" })).toEqual(
    {},
  )
  expect(seeding.turnsStarted()).toBe(1)
  await seeding.close()

  const architect = await harness({ claim: { ...implementer, role: "architect" } })
  await architect.endpoint.handle({ event: "UserPromptSubmit", prompt: "plan it" })
  expect(architect.turnsStarted()).toBe(1)
  await architect.close()

  const worker = await harness({ record: recorded("active", 0), claim: implementer })
  await worker.endpoint.handle({ event: "PostToolUse", toolName: "Bash" })
  await worker.endpoint.handle({ event: "Stop" })
  expect(worker.turnsStarted()).toBe(0)
  await worker.endpoint.handle({ event: "UserPromptSubmit", prompt: "implement it" })
  await worker.endpoint.handle({ event: "UserPromptSubmit", prompt: "and again" })
  // Once per prompt: the step behind the signal claims once however often it is run
  // (`claimRoleAtFirstTurn`, `@legion/pi-shared/legion-claim-core`).
  expect(worker.turnsStarted()).toBe(2)
  // A call the model made itself is refused before anything moves, this signal included.
  expect(await worker.endpoint.handle({ event: "WhateverIsThis" })).toEqual({
    error: PHASE_HOOK_REFUSAL,
  })
  expect(worker.turnsStarted()).toBe(2)
  await worker.close()
})

// `UserPromptSubmit` also removes the `ready_for_update` marker the `legion` tool left for the
// turn-end stale-ask check (`../src/update-answered-marker`), before the claim gate, so a pane
// with no claim yet and an architect's pane clear it too: the new turn is a run the check may
// continue again, and a refused call moves nothing.
test("UserPromptSubmit removes the update-answered marker, with or without a claim and for an architect", async () => {
  for (const [label, claim] of [
    ["with no claim yet", undefined],
    ["for an architect", { ...implementer, role: "architect" as const }],
    ["for a phase worker", implementer],
  ] as const) {
    const run = await harness(claim === undefined ? {} : { claim })
    try {
      markUpdateAnswered(run.stateDirectory)
      expect(updateAnsweredMarked(run.stateDirectory), `${label}: marked before`).toBe(true)
      // An unknown event is refused before anything runs, marker removal included.
      expect(await run.endpoint.handle({ event: "WhateverIsThis" })).toEqual({
        error: PHASE_HOOK_REFUSAL,
      })
      expect(updateAnsweredMarked(run.stateDirectory), `${label}: still marked after refusal`).toBe(
        true,
      )
      expect(
        await run.endpoint.handle({ event: "UserPromptSubmit", prompt: "Start the next turn." }),
      ).toEqual({})
      expect(
        updateAnsweredMarked(run.stateDirectory),
        `${label}: cleared on UserPromptSubmit`,
      ).toBe(false)
    } finally {
      await run.close()
    }
  }
})

// Every prompt but this endpoint's own reminder is an inbound message — the daemon's task, an
// Envoy delivery this server wrote, a person's message — and moves the rhythm's count and
// nothing else.
test("every other prompt is an inbound message, which starts the count again", async () => {
  const { endpoint, record, close } = await harness({
    record: recorded("active", 2),
    claim: implementer,
  })
  try {
    for (const prompt of [
      "Envoy delivery from the architect: the architect asks for a status",
      "Implement INFRA-220.",
    ]) {
      expect(await endpoint.handle({ event: "UserPromptSubmit", prompt })).toEqual({})
      expect(await record()).toEqual({ state: "active", count: 0, reported: false })
    }
  } finally {
    await close()
  }
})

// The daemon's own update message reaches a role whose phase has closed as a prompt like any
// other, an Envoy delivery this server wrote. With no model of the phase, nothing a prompt moves
// can decide that a reminder goes out, so the daemon's answer that the claim owes nothing keeps it
// quiet: no guard says so, the construction does.
test("an update message sent to a role whose phase is closed produces no reminder", async () => {
  jest.useFakeTimers()
  const { endpoint, inbox, asked, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    expect(
      await endpoint.handle({ event: "PostToolUse", toolName: "mcp__legion__legion" }),
    ).toEqual({})
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Handed off." })).toEqual(
      {},
    )

    expect(
      await endpoint.handle({
        event: "UserPromptSubmit",
        prompt: "Your pod is being updated: push what you keep.",
      }),
    ).toEqual({})
    expect(
      await endpoint.handle({ event: "Stop", lastAssistantMessage: "Nothing of mine to push." }),
    ).toEqual({})
    expect(
      await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still nothing." }),
    ).toEqual({})
    // Past every interval the harness sets, nothing is written: each settle asked the daemon, the
    // timer the last settle armed asked again (R42), and each answer was that nothing is owed.
    jest.advanceTimersByTime(200)
    await drained()
    expect(asked).toHaveLength(4)
    expect(inbox).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a helper agent's tool call is not the worker working, and does not reset the count", async () => {
  const { endpoint, record, close } = await harness({
    record: recorded("active", 2),
    claim: implementer,
  })
  try {
    // A helper's call is noted in the launch's background reading all the same: it may have
    // started a background task too.
    for (const event of ["PostToolUse", "PostToolUseFailure"]) {
      expect(await endpoint.handle({ event, toolName: "Bash", agentId: "agent-7" })).toEqual({})
      expect(await record()).toEqual({
        state: "active",
        count: 2,
        reported: false,
        ...backgroundReading(false, true),
      })
    }
    expect(await endpoint.handle({ event: "PostToolUse", toolName: "Bash", agentId: "" })).toEqual(
      {},
    )
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      ...backgroundReading(false, true),
    })
  } finally {
    await close()
  }
})

test("a tool call that failed is work too, and resets the count", async () => {
  const { endpoint, record, close } = await harness({
    record: recorded("active", 2),
    claim: implementer,
  })
  try {
    expect(
      await endpoint.handle({ event: "PostToolUseFailure", toolName: "Bash", agentId: "" }),
    ).toEqual({})
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      ...backgroundReading(false, true),
    })
  } finally {
    await close()
  }
})

test("the architect is told at the threshold, asked again when the listener kept nothing, and never twice", async () => {
  const { endpoint, record, inbox, published, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
    env: { LEGION_STALL_ARCHITECT_AFTER: "2" },
    publish: async (_input, attempt) => {
      if (attempt > 1) return {}
      // The listener's "nothing was kept for that role". The notice is the shared one
      // (`createPhaseReminder`, packages/pi-shared/src/phase-reminder.ts), which sends no `keep`
      // field, so a listener keeps it for an architect role no live session holds and answers
      // 202. It answers this 404 when its keep failed, and a listener of an earlier release
      // answers it for a holder that is not live. Either way the architect was not told, and the
      // next delivered reminder publishes again under the same key.
      throw new EnvoyApiError({
        method: "POST",
        url: "http://listener.test/v1/messages/publish",
        status: 404,
        responseBody: JSON.stringify({ error: "no holder", reason: "unclaimed" }),
      })
    },
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    await waitFor(async () => published.length === 1, "the architect to be told")
    const refused = (await record()) as { reported: boolean; reportKey: string }
    expect(refused.reported).toBe(false)
    expect(refused.reportKey).toMatch(/^[0-9a-f-]{36}$/)
    expect(published[0]?.topic).toContain("architect")
    expect(published[0]?.message).toContain(
      `has let 2 reminders go unanswered: its turns keep ending with ${WORK} still owed`,
    )
    expect(JSON.parse(String(published[0]?.payload)).work).toBe(WORK)

    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    await waitFor(async () => published.length === 2, "the architect to be told again")
    expect(published[1]?.idempotencyKey).toBe(refused.reportKey)
    expect(await record()).toEqual({
      state: "active",
      count: 3,
      reported: true,
      reportKey: refused.reportKey,
      lastMessage: "Still here.",
    })

    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    await waitFor(async () => inbox.length === 3, "the third reminder of the run")
    expect(published.length).toBe(2)
  } finally {
    await close()
  }
})

// The notice goes to the architect the daemon names as the claim's owner in its owed answer: a
// child's own architect while that claim holds its role, the tree's once the daemon names it in
// its stead, and the tree's, named from the claim, when the answer names none.
test("the architect notice of a child goes to the architect the daemon names as its owner, else to the tree's", async () => {
  const child: ClaimCapability = {
    ...implementer,
    issue: "LEGION-209",
    claimToken: "legion-legion-legion-209-implementer",
  }
  const work = "the implementing phase of LEGION-209"
  for (const [named, topic] of [
    ["legion-legion-legion-209-architect", "notifications.role.legion-legion-legion-209-architect"],
    ["legion-legion-legion-208-architect", "notifications.role.legion-legion-legion-208-architect"],
    [undefined, "notifications.role.legion-legion-legion-208-architect"],
  ] as const) {
    const { endpoint, published, close } = await harness({
      record: recorded("active", 1),
      claim: child,
      env: { LEGION_STALL_ARCHITECT_AFTER: "2" },
      owed: () =>
        Response.json({ owes: true, work, ...(named === undefined ? {} : { architect: named }) }),
    })
    try {
      expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
        {},
      )
      await waitFor(async () => published.length === 1, "the architect to be told")
      expect(published[0]?.topic, String(named)).toBe(topic)
      expect(published[0]?.message).toContain("The implementer of LEGION-209")
    } finally {
      await close()
    }
  }
})

test("a timer whose turn has started again writes nothing", async () => {
  jest.useFakeTimers()
  const { endpoint, record, inbox, drained, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    expect(
      await endpoint.handle({ event: "UserPromptSubmit", prompt: "Carry on with INFRA-220." }),
    ).toEqual({})
    // Three times the 20 ms the armed reminder was waiting for.
    jest.advanceTimersByTime(60)
    await drained()
    expect(inbox).toEqual([])
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      lastMessage: "Still here.",
    })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a resumed session the daemon says owes work is reminded once its claim has booted", async () => {
  jest.useFakeTimers()
  const { record, inbox, boot, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
  })
  try {
    // Nothing is armed before the claim has booted: the reminder needs the claim it gates on.
    jest.advanceTimersByTime(40)
    await drained()
    expect(inbox).toEqual([])
    boot()
    await turn()
    jest.advanceTimersByTime(20)
    await turnsUntil("the resume reminder", () => inbox.length > 0)
    expect(inbox).toEqual([REMINDER])
    expect(await record()).toEqual({ state: "active", count: 1, reported: false })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// A resumed worker whose run holds a standing declared wait is woken by the daemon at the wait's
// time. Its relaunched process holds no copy of that wait, so its boot arms the resume timer, and
// that timer's read of what the claim owes names the wait: it sends nothing into the wait. The row
// above is its control: the same timer with no standing wait reminds.
test("a resumed session whose standing wait only the daemon names is sent nothing by its resume timer", async () => {
  jest.useFakeTimers()
  const { asked, inbox, boot, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: () =>
      Response.json({
        owes: true,
        work: WORK,
        wait: {
          id: "wait-208",
          waitingOn: "CI on the pull request",
          wakeAt: "2099-01-01T00:00:00Z",
        },
      }),
  })
  try {
    boot()
    await turn()
    jest.advanceTimersByTime(20)
    await turnsUntil("the resume timer's read of what the claim owes", () => asked.length === 1)
    // Nothing is sent into the wait: past twice the resume interval, every timer that fired has
    // ended its run and none wrote into the session.
    jest.advanceTimersByTime(40)
    await drained()
    expect(inbox).toEqual([])
    expect(asked).toHaveLength(1)
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a resumed session whose task arrives first is not reminded on top of it", async () => {
  jest.useFakeTimers()
  const { endpoint, inbox, boot, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
  })
  try {
    // The daemon re-sending an interrupted task arrives as a prompt, and drops the resume
    // reminder through the same generation guard.
    expect(
      await endpoint.handle({ event: "UserPromptSubmit", prompt: "Carry on with INFRA-220." }),
    ).toEqual({})
    boot()
    await turn()
    jest.advanceTimersByTime(60)
    await drained()
    expect(inbox).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a worker whose workspace was recreated is told once, as a turn of its own", async () => {
  jest.useFakeTimers()
  const { endpoint, record, inbox, boot, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    env: { LEGION_WORKSPACE_RECREATED: "true" },
    owed: owesNothing,
  })
  try {
    boot()
    // The booted claim writes the notice one turn after the boot (`deps.booted.then`).
    await turn()
    expect(inbox[0]).toContain("from what was pushed to legion/LEGION-208")
    // Recorded in the record the rhythm and count live in, so a server Claude Code restarts
    // inside the same process does not repeat it.
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      recreatedNoticeSent: true,
    })
    // The turn it starts is an inbound message like any other: it says nothing of what is owed.
    await endpoint.handle({ event: "UserPromptSubmit", prompt: inbox[0] ?? "" })
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      recreatedNoticeSent: true,
    })
    // The prompt dropped the resume timer, so nothing comes after the notice.
    jest.advanceTimersByTime(40)
    await drained()
    expect(inbox.length).toBe(1)
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a record that already says the recreated-workspace notice was sent earns no second one", async () => {
  jest.useFakeTimers()
  const { inbox, reports, boot, close } = await harness({
    record: recorded("active", 0, { recreatedNoticeSent: true }),
    claim: implementer,
    env: { LEGION_WORKSPACE_RECREATED: "true" },
    owed: owesNothing,
  })
  try {
    boot()
    await turn()
    // The resume timer's check ends in the report that clears the wake, or the boot has written
    // a second notice into the session, which is what this case says never comes.
    jest.advanceTimersByTime(20)
    await turnsUntil(
      "the resume timer's check to end",
      () => reports.length === 1 || inbox.length > 0,
    )
    expect(inbox).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a workspace recreated again, after a launch that recreated nothing, is told again", async () => {
  // Three launches of one session, each a server reading the record the one before it left: the
  // first recreated the workspace, the second did not, and the third recreated it again. The
  // launcher decides `LEGION_WORKSPACE_RECREATED` afresh for every launch, so the third is a new
  // recreation the worker has not been told of.
  useRowGuard(20_000)
  const launch = async (record: string, recreated: "true" | "false") => {
    const {
      inbox,
      boot,
      record: written,
      close,
    } = await harness({
      record,
      claim: implementer,
      env: { LEGION_WORKSPACE_RECREATED: recreated, LEGION_STALL_RESUME_MS: "600000" },
    })
    try {
      boot()
      // The booted claim writes the notice one turn after the boot (`deps.booted.then`), and the
      // 600 s resume timer is not due before the launch is closed.
      await turn()
      return { told: inbox.length, record: JSON.stringify(await written()) }
    } finally {
      await close()
    }
  }
  const first = await launch(recorded("active", 0), "true")
  expect(first.told).toBe(1)
  const second = await launch(first.record, "false")
  expect(second.told).toBe(0)
  const third = await launch(second.record, "true")
  expect(third.told).toBe(1)
}, 20_000)

test("the architect notice a resumed worker's reminder earns names what the worker last said before its relaunch", async () => {
  const before = await harness({
    record: recorded("active", 0),
    claim: implementer,
    env: { LEGION_STALL_ARCHITECT_AFTER: "3" },
  })
  let carried: string
  try {
    expect(
      await before.endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed the change." }),
    ).toEqual({ decision: "block", reason: REMINDER })
    expect(
      await before.endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "Still pushing the change.",
      }),
    ).toEqual({})
    await waitFor(async () => before.inbox.length === 1, "the timer's reminder")
    carried = JSON.stringify(await before.record())
  } finally {
    await before.close()
  }

  const after = await harness({
    record: carried,
    claim: implementer,
    env: { LEGION_STALL_ARCHITECT_AFTER: "3" },
  })
  try {
    after.boot()
    await waitFor(async () => after.published.length === 1, "the architect notice")
    const notice = after.published[0]
    expect(notice?.message).toContain("Still pushing the change.")
    expect(JSON.parse(String(notice?.payload)).lastMessage).toBe("Still pushing the change.")
  } finally {
    await after.close()
  }
})

test("a launcher that recreated nothing sends no notice and records no key", async () => {
  jest.useFakeTimers()
  const { record, inbox, reports, boot, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    boot()
    await turn()
    // The resume timer's check ends in the report that clears the wake, or the boot has written
    // a notice into the session, which is what this case says never comes.
    jest.advanceTimersByTime(20)
    await turnsUntil(
      "the resume timer's check to end",
      () => reports.length === 1 || inbox.length > 0,
    )
    expect(inbox).toEqual([])
    expect(await record()).toEqual({ state: "active", count: 0, reported: false })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// A restarted server reminds no role the daemon says owes nothing (dispatch://INFRA-2746): a
// server made afresh — with no record, or with one an earlier release wrote, its phase
// closed or open — holds nothing a restart could reset. While the daemon answers that the claim
// owes nothing it reports nothing, from its resume timer or from a `Stop`; once it answers that
// the work is owed, the same fresh server reminds.
test("a reminder made afresh reports nothing while the daemon answers that the claim owes nothing", async () => {
  for (const record of [undefined, recorded("closed", 0), recorded("open", 3)]) {
    const label = record ?? "no record"
    jest.useFakeTimers()
    const { endpoint, inbox, asked, boot, answersOwed, drained, close } = await harness({
      ...(record === undefined ? {} : { record }),
      claim: implementer,
      owed: owesNothing,
    })
    try {
      boot()
      await turn()
      jest.advanceTimersByTime(20)
      await turnsUntil(`the resume timer to ask the daemon (${label})`, () => asked.length === 1)
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Idle." }),
        label,
      ).toEqual({})
      // Three times the reminder interval: a timer the settle armed has asked the daemon by now.
      jest.advanceTimersByTime(60)
      await drained()
      expect(inbox, label).toEqual([])

      answersOwed(owesWork)
      expect(
        await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement it." }),
        label,
      ).toEqual({})
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Started." }),
        label,
      ).toEqual({ decision: "block", reason: REMINDER })
    } finally {
      await close()
      jest.useRealTimers()
    }
  }
})

for (const deployed of ["quiet", "text-call"]) {
  test(`a record an earlier build wrote as ${deployed} reads as the rhythm's start, with no reminders yet`, async () => {
    const { endpoint, record, close } = await harness({
      record: JSON.stringify({ state: deployed }),
      claim: implementer,
    })
    try {
      expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "" })).toEqual({
        decision: "block",
        reason: REMINDER,
      })
      expect(await record()).toEqual({ state: "active", count: 1, reported: false })
    } finally {
      await close()
    }
  })
}

test("a session holding no claim, as the bridge's seeding /rename turn does, is never reminded", async () => {
  const { endpoint, record, close } = await harness({ record: recorded("active", 0) })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Renamed." })).toEqual({})
    expect(await record()).toEqual({ state: "active", count: 0, reported: false })
  } finally {
    await close()
  }
})

/** What a timer writes with a task the daemon records for the claim: one lead line, then the task
 * as the daemon wrote it (`@legion/pi-shared/phase-reminder`). */
const recordedTask = (task: string) =>
  `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${task}`

// p-plugin-resend P4 on the Claude Code host: an architect's `Stop` settles the reminder, which
// arms the architect's timer, and the timer writes the task the daemon records for the architect.
// The owed route is never asked for an architect, and nothing is counted.
test("an architect's session is never asked what it owes, and its timer writes the task the daemon records for it", async () => {
  jest.useFakeTimers()
  const ownerTask = "Accept LEGION-208: read its record and sign off or send it back."
  const { endpoint, record, asked, inbox, drained, close } = await harness({
    record: recorded("active", 0),
    claim: { ...implementer, role: "architect" },
    task: () => Response.json({ task: ownerTask }),
  })
  try {
    expect(
      await endpoint.handle({ event: "Stop", lastAssistantMessage: "Started the tester." }),
    ).toEqual({})
    jest.advanceTimersByTime(Number(QUICK_LIMITS["LEGION_STALL_REMINDER_MS"]))
    await drained()
    expect(inbox).toEqual([recordedTask(ownerTask)])
    expect(await record()).toEqual({ state: "active", count: 0, reported: false })
    expect(asked).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// p-plugin-resend: the Claude Code host wires the task read (`readTask`). A worker whose resume
// timer finds that it owes its phase is written the task the daemon records for its step, as the
// Oh My Pi host steers it in.
test("the Claude Code host writes the task the daemon records for a worker's step from its resume timer", async () => {
  jest.useFakeTimers()
  const task = "Working copy: /workspace/LEGION-208\n\nImplement task a of the plan."
  const { inbox, daemonPaths, boot, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    task: () => Response.json({ task }),
  })
  try {
    boot()
    await turn()
    jest.advanceTimersByTime(Number(QUICK_LIMITS["LEGION_STALL_RESUME_MS"]))
    await drained()
    expect(inbox).toEqual([recordedTask(task)])
    expect(daemonPaths).toContain("/legion/v1/claims/task")
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// The daemon confirms an answered delivery only on the plugin's word that a turn carries its text.
// On the Claude Code host that turn is the `UserPromptSubmit` of the line this endpoint wrote: it
// names the delivery to the daemon as `carried`, once. A prompt of another input names nothing.
test("the Claude Code host names a written task's delivery when its line starts a turn, and no other prompt does", async () => {
  jest.useFakeTimers()
  const task = "Working copy: /workspace/LEGION-208\n\nImplement task a of the plan."
  const bodies: unknown[] = []
  const { inbox, inboxCarried, endpoint, boot, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    task: (init) => {
      bodies.push(JSON.parse(String(init?.body)))
      return Response.json({ task, deliveryId: "outbox:42" })
    },
  })
  const carried = () =>
    bodies.flatMap((body) =>
      typeof body === "object" && body !== null && "carried" in body ? [body.carried] : [],
    )
  try {
    boot()
    await turn()
    jest.advanceTimersByTime(Number(QUICK_LIMITS["LEGION_STALL_RESUME_MS"]))
    await drained()
    expect(inbox).toEqual([recordedTask(task)])
    // The line names the delivery it is, so the bridge's report of the turn it starts names it.
    expect(inboxCarried).toEqual(["outbox:42"])
    expect(
      await endpoint.handle({ event: "UserPromptSubmit", prompt: "Look at the CI run." }),
    ).toEqual({})
    expect(carried()).toEqual([])
    expect(
      await endpoint.handle({ event: "UserPromptSubmit", prompt: recordedTask(task) }),
    ).toEqual({})
    await drained()
    expect(carried()).toEqual(["outbox:42"])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// A turn Claude Code starts on its own, as a background task's result does, can start while the
// resume timer reads the task. The line the timer would write waits behind that turn as a turn of
// its own (the inbox queues it), and that turn's end ends the answer's mark, so the text's turn
// would confirm nothing and the daemon would send the task again. The answer is named back to the
// daemon as `forget` instead: no line is written, and no turn is named as carrying it.
test("a pending delivery read while Claude Code starts a turn of its own is named back to forget, and no line is written", async () => {
  jest.useFakeTimers()
  const task = "Working copy: /workspace/LEGION-208\n\nImplement task a of the plan."
  const bodies: Record<string, unknown>[] = []
  const reading = Promise.withResolvers<void>()
  const answer = Promise.withResolvers<Response>()
  const { inbox, endpoint, boot, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    task: (init) => {
      const body = JSON.parse(String(init?.body)) as Record<string, unknown>
      bodies.push(body)
      if ("forget" in body) return Response.json({ task: "" })
      reading.resolve()
      return answer.promise
    },
  })
  const named = (word: string) => bodies.flatMap((body) => (word in body ? [body[word]] : []))
  try {
    boot()
    await turn()
    jest.advanceTimersByTime(Number(QUICK_LIMITS["LEGION_STALL_RESUME_MS"]))
    await turnsUntil("the resume timer's task read", () => bodies.length === 1)
    await reading.promise
    expect(
      await endpoint.handle({
        event: "UserPromptSubmit",
        prompt:
          "<task-notification><task-id>bg-1</task-id><status>completed</status></task-notification>",
      }),
    ).toEqual({})
    answer.resolve(Response.json({ task, deliveryId: "outbox:42" }))
    await turnsUntil("the answer named back to forget", () => named("forget").length === 1)
    await drained()
    expect(named("forget")).toEqual(["outbox:42"])
    expect(inbox).toEqual([])
    expect(named("carried")).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

// R42 on the Claude Code host: an empty answer does not end the asking while the session is
// between turns. An architect's timer that finds no task recorded, and a worker's that the daemon
// answers owes nothing (as a worker a merge forward holds), each asks again at the reminder's
// interval; once the daemon records the task, with no turn between, the next timer writes it.
test("a timer whose answer is empty asks again, and writes the task once the daemon records it", async () => {
  const ownerTask = "Accept LEGION-208: read its record and sign off or send it back."
  const workerTask = "Working copy: /workspace/LEGION-208\n\nImplement task a of the plan."
  for (const [label, claim, written] of [
    ["an architect", { ...implementer, role: "architect" as const }, ownerTask],
    ["a worker the daemon answers owes nothing", implementer, workerTask],
  ] as const) {
    jest.useFakeTimers()
    let task = ""
    const { endpoint, inbox, answersOwed, drained, close } = await harness({
      record: recorded("active", 1),
      claim,
      owed: owesNothing,
      task: () => Response.json({ task }),
    })
    try {
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Started the tester." }),
        label,
      ).toEqual({})
      jest.advanceTimersByTime(Number(QUICK_LIMITS["LEGION_STALL_REMINDER_MS"]))
      await drained()
      expect(inbox, label).toEqual([])

      task = written
      answersOwed(owesWork)
      jest.advanceTimersByTime(Number(QUICK_LIMITS["LEGION_STALL_REMINDER_MS"]))
      await drained()
      expect(inbox, label).toEqual([recordedTask(written)])
    } finally {
      await close()
      jest.useRealTimers()
    }
  }
})

test("a call naming no event, or one this endpoint does not know, is refused and moves nothing", async () => {
  const { endpoint, record, close } = await harness({
    record: recorded("active", 2),
    claim: implementer,
  })
  try {
    for (const call of [{}, { event: "SessionEnd" }, "Stop", undefined]) {
      expect(await endpoint.handle(call)).toEqual({ error: PHASE_HOOK_REFUSAL })
    }
    expect(await record()).toEqual({ state: "active", count: 2, reported: false })
  } finally {
    await close()
  }
})

test("a session outside a Legion pane has no inbox, and says so rather than losing the reminder", async () => {
  const { endpoint, lines, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
    inbox: false,
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    await waitFor(
      async () => lines.some((line) => line.includes("has no way to reach this worker")),
      "the log line naming the missing inbox",
    )
  } finally {
    await close()
  }
})

// No turn starts on a line the bridge did not queue, so no `Stop` would arm the next reminder: the
// failed one is not counted, and the reminder is written again from the timer.
test("an inbox write the bridge refused is not counted, and the reminder comes again", async () => {
  const { endpoint, record, inbox, lines, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
    inboxAnswer: async (attempt) => {
      if (attempt === 1) throw new Error("the bridge did not queue the line")
    },
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    await waitFor(async () => inbox.length === 2, "the refused reminder to be written again")
    expect(inbox).toEqual([REMINDER, REMINDER])
    expect(lines.some((line) => line.includes("a phase reminder did not reach this worker"))).toBe(
      true,
    )
    expect(await record()).toEqual({
      state: "active",
      count: 2,
      reported: false,
      lastMessage: "Still here.",
    })
  } finally {
    await close()
  }
})
