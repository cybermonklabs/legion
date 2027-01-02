import { afterEach, expect, jest, test } from "bun:test"
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { legacyAgentSubject, roleTopic } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { LegionWaitNewsRequest } from "@legion/contracts/legion-api"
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
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { until } from "@legion/test-fixtures/wait"
import { rateLimitedReminderEntry } from "../../pi-shared/test/phase-reminder-replies"
import pkg from "../package.json" with { type: "json" }
import { startChannelSession } from "../src/envoy-channel-server"
import {
  createPhaseHookEndpoint,
  PHASE_HOOK_REFUSAL,
  type PhaseHookDeps,
  type PhaseHookEndpoint,
  paneReminderLog,
  phaseStallFile,
} from "../src/legion-phase-hook"
import { SessionIdentity } from "../src/session-identity"
import { markUpdateAnswered, updateAnsweredMarked } from "../src/update-answered-marker"
import { FakeNats, sessionOptions, useScratchState, waitFor } from "./channel-session-harness"

const scratchState = useScratchState()

const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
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
const owesWork = () => Response.json({ owes: true, work: WORK })
const owesNothing = () => Response.json({ owes: false, work: "" })

const QUICK_LIMITS: Record<string, string> = {
  LEGION_STALL_REMINDER_MS: "20",
  LEGION_STALL_RESUME_MS: "20",
  LEGION_STALL_ARCHITECT_AFTER: "9",
}

function recorded(state: string, count: number, extra: Record<string, unknown> = {}): string {
  return JSON.stringify({ state, count, reported: false, ...extra })
}

interface Harness {
  readonly endpoint: PhaseHookEndpoint
  readonly file: string
  readonly record: () => Promise<unknown>
  readonly recordAtDaemonRead: () => unknown
  readonly drained: () => Promise<void>
  readonly daemonPaths: readonly string[]
  readonly inbox: readonly string[]
  readonly inboxCarried: readonly (string | undefined)[]
  readonly published: readonly PublishInput[]
  readonly reports: readonly ActivityInput[]
  readonly asked: readonly unknown[]
  readonly answersOwed: (answer: () => Response) => void
  readonly boot: () => void
  readonly turnsStarted: () => number
  readonly stateDirectory: string
  readonly lines: readonly string[]
  readonly close: () => Promise<void>
}

async function harness(
  options: {
    readonly record?: string
    readonly claim?: ClaimCapability
    readonly env?: Record<string, string | undefined>
    readonly inbox?: boolean
    readonly inboxAnswer?: (attempt: number) => Promise<void>
    readonly publish?: (
      input: PublishInput,
      attempt: number,
    ) => Promise<Pick<PublishResult, "kept">>
    readonly reportActivityFails?: boolean
    readonly owed?: (init: RequestInit | undefined) => Response | Promise<Response>
    readonly task?: (init: RequestInit | undefined) => Response | Promise<Response>
    readonly activity?: (init: RequestInit | undefined) => Response | Promise<Response>
    readonly news?: (init: RequestInit | undefined) => Response | Promise<Response>
    readonly scheduler?: Pick<PhaseHookDeps, "now" | "armTimer">
    readonly unreportedTaskBoundMs?: number
    readonly unlistedTaskSafetyBoundMs?: number
    readonly now?: () => number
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
  let pending = 0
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
      if (pathname === "/legion/v1/claims/wait-news" && options.news !== undefined) {
        return await options.news(init)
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
    ...options.scheduler,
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
      endpoint.stop()
      await rm(directory, { recursive: true, force: true })
    },
  }
}

afterEach(() => {
  jest.useRealTimers()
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
    const said = { reported: false, lastMessage: "I pushed the branch." }
    expect(recordAtDaemonRead()).toEqual({ state: "active", count: 0, ...said })
    expect(await record()).toEqual({ state: "active", count: 1, ...said })
    expect([...daemonPaths].sort()).toEqual([
      "/legion/v1/claims/activity",
      "/legion/v1/claims/owed",
    ])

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

function backgroundReading(
  backgroundWork: boolean,
  toolSince: boolean,
  generation = implementer.generation,
): Record<string, unknown> {
  return { backgroundReading: { generation, backgroundWork, toolSince } }
}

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
  let readsAtReport: number | undefined
  const { endpoint, record, reports, asked, boot, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
    activity: () => {
      readsAtReport ??= asked.length
      return new Response(null, { status: 204 })
    },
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

    await waitFor(
      async () => readsAtReport !== undefined,
      "the refused turn's timer's report to reach the daemon",
    )
    expect(readsAtReport).toBe(1)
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
    await endpoint.handle({ event: "PostToolUse", toolName: "Bash", agentId: "" })
    expect(await record()).toMatchObject(backgroundReading(false, true))
    expect(
      await endpoint.handle({
        event: "StopFailure",
        lastAssistantMessage: "API Error: Overloaded",
      }),
    ).toEqual({})
    await waitFor(async () => reports.length > 0, "the refused turn's timer's report")
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[0]?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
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
    boot()
    await waitFor(async () => reports.length > 0, "the resume timer's report")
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
    await waitFor(async () => reports.length > 0, "the resume timer's report")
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
    expect(await record()).toMatchObject(backgroundReading(true, false))
    await waitFor(async () => reports.length > 1, "the timer's report")
    expect(reports[1]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[1]?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
  } finally {
    await close()
  }
})

test("the report a timer sends after clearing the wake is not cut off at the turn-end bound", async () => {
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

    jest.advanceTimersByTime(ACTIVITY_REPORT_BOUND_MS + 300)
    await turnsUntil("the next timer's report to reach the daemon", () => signals.length === 3)
    expect(signals[1]?.aborted).toBe(false)

    for (const release of releases) release(new Response(null, { status: 204 }))
    await turn()
    expect(
      lines.filter((line) => line.includes("activity report did not reach the daemon")),
    ).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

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

const BOUND_PASSED = "never reached this worker within its bound"
const boundWarnings = (lines: readonly string[]): number =>
  lines.filter((line) => line.includes(BOUND_PASSED)).length

// If this test fails because it is brittle, delete it.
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
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    expect(boundWarnings(lines)).toBe(1)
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

const SAFETY_BOUND_PASSED = "within the longest a background task may run"
const safetyWarnings = (lines: readonly string[]): number =>
  lines.filter((line) => line.includes(SAFETY_BOUND_PASSED)).length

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
    jest.advanceTimersByTime(400)
    await drained()
    expect(boundWarnings(lines) + safetyWarnings(lines)).toBe(0)
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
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
  // If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

test("a Stop finishes inside its bound when the daemon answers no route", async () => {
  const owed = answersNever()
  const activity = answersNever()
  jest.useFakeTimers()
  const { endpoint, inbox, lines, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owed.route,
    activity: activity.route,
    env: { LEGION_STALL_REMINDER_MS: "600000" },
  })
  try {
    const started = performance.now()
    const stopping = endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })
    for (const [what, { signals }, boundMs] of [
      ["what the claim owes", owed, OWED_READ_BOUND_MS],
      ["for a place to report to", activity, ACTIVITY_REPORT_BOUND_MS],
    ] as const) {
      await turnsUntil(`the daemon to be asked ${what}`, () => signals.length === 1)
      jest.advanceTimersByTime(boundMs - 1)
      expect(signals[0]?.aborted).toBe(false)
      jest.advanceTimersByTime(1)
      expect(signals[0]?.aborted).toBe(true)
    }
    const answer = await settledInRealTime("the Stop to be answered", stopping)

    expect(performance.now() - started).toBeLessThan(7_000)
    expect(answer).toEqual({})
    expect(inbox).toEqual([])
    expect(owed.signals).toHaveLength(1)
    expect(activity.signals).toHaveLength(1)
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
    jest.useRealTimers()
  }
})

test("a session holding no claim reports nothing", async () => {
  const { endpoint, reports, close } = await harness({ record: recorded("active", 0) })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual({})
    expect(reports).toEqual([])
  } finally {
    await close()
  }
})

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
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      lastMessage: "I pushed the branch.",
    })
    expect(inbox).toEqual([])
    jest.advanceTimersByTime(20)
    await turnsUntil("the reminder the refused turn's timer carries", () => inbox.length > 0)
    expect(inbox).toEqual([REMINDER])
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
    await settledInRealTime(
      "the stop-settled activity report reaching the fake daemon",
      reportStarted.promise,
    )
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

test("a ready_for_update answer blocks no Stop: the answering turn ends, and nothing is armed in the wait", async () => {
  jest.useFakeTimers()
  const { endpoint, record, inbox, drained, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
  })
  try {
    endpoint.updateAnswered()
    expect(await record()).toEqual({ state: "waiting", count: 0, reported: false })
    expect(await endpoint.handle({ event: "PostToolUse" })).toEqual({})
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
  expect(worker.turnsStarted()).toBe(2)
  expect(await worker.endpoint.handle({ event: "WhateverIsThis" })).toEqual({
    error: PHASE_HOOK_REFUSAL,
  })
  expect(worker.turnsStarted()).toBe(2)
  await worker.close()
})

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
    await turn()
    expect(inbox[0]).toContain("`legion/LEGION-208`")
    expect(inbox[0]).toContain("dispatch handoff-read --issue LEGION-208")
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      recreatedNoticeSent: true,
    })
    await endpoint.handle({ event: "UserPromptSubmit", prompt: inbox[0] ?? "" })
    expect(await record()).toEqual({
      state: "active",
      count: 0,
      reported: false,
      recreatedNoticeSent: true,
    })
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

  const produced = await rateLimitedReminderEntry(1_793_000_000_000, "60")
  const floor = produced.reportNotBefore
  if (floor === undefined) throw new Error("the rate-limited reply set no floor")
  let clock = floor - 1
  const timers: (() => void | Promise<void>)[] = []
  const scheduler = {
    now: () => clock,
    armTimer: (callback: () => void | Promise<void>) => {
      timers.push(callback)
    },
  }
  const deferred = await harness({
    record: JSON.stringify(produced),
    claim: implementer,
    env: { LEGION_STALL_ARCHITECT_AFTER: "3" },
    scheduler,
  })
  let persisted: string
  try {
    deferred.boot()
    await until("the restored worker's armed reminder", () => timers.length === 1)
    await timers[0]?.()
    expect(deferred.inbox).toEqual([REMINDER])
    expect(deferred.published).toEqual([])
    const saved = await deferred.record()
    expect(saved).toMatchObject({
      reported: false,
      reportKey: produced.reportKey,
      reportNotBefore: floor,
    })
    persisted = JSON.stringify(saved)
  } finally {
    await deferred.close()
  }
  clock = floor
  timers.length = 0
  const ready = await harness({
    record: persisted,
    claim: implementer,
    env: { LEGION_STALL_ARCHITECT_AFTER: "3" },
    scheduler,
  })
  try {
    ready.boot()
    await until("the eligible worker's armed reminder", () => timers.length === 1)
    await timers[0]?.()
    expect(ready.inbox).toEqual([REMINDER])
    expect(ready.published).toHaveLength(1)
    expect(ready.published[0]?.idempotencyKey).toBe(produced.reportKey)
    expect(await ready.record()).toMatchObject({ reported: true, reportKey: produced.reportKey })
  } finally {
    await ready.close()
  }
})

test("a relaunch from the state file keeps a 429 wait of 400 digits: the worker is still reminded, and its architect is not told before it ends", async () => {
  const produced = await rateLimitedReminderEntry(1_793_000_000_000, "9".repeat(400))
  const floor = produced.reportNotBefore
  if (floor === undefined) throw new Error("the rate-limited reply set no floor")
  const timers: (() => void | Promise<void>)[] = []
  const relaunched = await harness({
    record: JSON.stringify(produced),
    claim: implementer,
    env: { LEGION_STALL_ARCHITECT_AFTER: "2" },
    scheduler: {
      armTimer: (callback) => {
        timers.push(callback)
      },
    },
  })
  try {
    relaunched.boot()
    await until("the relaunched worker's armed reminder", () => timers.length === 1)
    await timers[0]?.()
    expect(relaunched.published).toEqual([])
    expect(relaunched.inbox).toEqual([REMINDER])
    expect(await relaunched.record()).toMatchObject({
      count: 3,
      reported: false,
      reportKey: produced.reportKey,
      reportNotBefore: floor,
    })
    expect(Number.isFinite(floor)).toBe(true)
  } finally {
    await relaunched.close()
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

const recordedTask = (task: string) =>
  `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${task}`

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

const UPDATE_ASK_KEY = `envoy.role.forward.legion-update-ask:${implementer.claimToken}:42:1760000000000000`
const PROGRAM_TOPIC = "notifications.team.program.deploys"

for (const { label, source, subject, topic, reportedKey, stopped } of [
  {
    label: "a program's message under the claim's own update ask key ends the declared wait",
    source: "program",
    subject: PROGRAM_TOPIC,
    topic: PROGRAM_TOPIC,
    reportedKey: `envoy.program.${PROGRAM_TOPIC} ${UPDATE_ASK_KEY}`,
    stopped: { decision: "block" as const, reason: REMINDER },
  },
  {
    label: "the daemon's update ask leaves the declared wait standing",
    source: "agent",
    subject: legacyAgentSubject(SESSION),
    topic: roleTopic(implementer.claimToken),
    reportedKey: UPDATE_ASK_KEY,
    stopped: {},
  },
]) {
  test(label, async () => {
    const wait = { id: "wait-for-ci", waitingOn: "CI", wakeAt: "2099-01-01T00:00:00Z" }
    let standing = true
    const reported: (string | undefined)[] = []
    const { endpoint, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: () => Response.json({ owes: true, work: WORK, ...(standing ? { wait } : {}) }),
      news: (init) => {
        const { deliveryKey } = LegionWaitNewsRequest.parse(JSON.parse(String(init?.body)))
        reported.push(deliveryKey)
        if (deliveryKey === UPDATE_ASK_KEY) return Response.json({ ended: false, updateAsk: true })
        standing = false
        return Response.json({ ended: true })
      },
    })
    const nats = new FakeNats()
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
        connection: nats,
        deliveryWritten: (key) => void endpoint.news(key),
      }),
    )
    try {
      await session.follow([PROGRAM_TOPIC])
      endpoint.waitDeclared(wait.id)
      nats.emitRelay(SESSION, {
        subject,
        seq: 1,
        reply: "_INBOX.mail",
        raw: JSON.stringify({
          event_id: "evt-mail",
          source,
          source_event_id: "source-mail",
          topic,
          dedupe_key: UPDATE_ASK_KEY,
          issued_at: 1_760_000_000_000,
          payload_summary: "The deploy started.",
          trace_id: "trace-mail",
        }),
      })
      expect(await nats.settled("_INBOX.mail")).toBe("done")
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "I read the message." }),
      ).toEqual(stopped)
      expect(reported).toEqual([reportedKey])
    } finally {
      await session.shutdown()
      await close()
    }
  })
}
