import { afterEach, expect, jest, test } from "bun:test"
import { readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import type { PublishInput } from "@legion/envoy-client/transport"
import { OWED_READ_BOUND_MS } from "@legion/pi-shared/claim-owed"
import { type ActivityInput, createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { ACTIVITY_REPORT_BOUND_MS } from "@legion/pi-shared/session-activity"
import { answersNever } from "@legion/pi-shared/test/daemon-state"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import pkg from "../package.json" with { type: "json" }
import {
  createPhaseHookEndpoint,
  legionSessionStateFile,
  type PhaseHookEndpoint,
} from "../src/legion-turn-hook"
import { markUpdateAnswered, updateAnsweredMarked } from "../src/update-answered-marker"
import { waitFor } from "./channel-session-harness"

const directories = temporaryDirectories("claude-envoy-turn-hook")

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
const continuation = { decision: "block", reason: expect.stringMatching(/\S/) } as const
const owesWork = () => Response.json({ owes: true, work: WORK })
const owesNothing = () => Response.json({ owes: false, work: "" })
const owedReadWarning = expect.objectContaining({
  issue: "LEGION-208",
  claimToken: "legion-legion-legion-208-implementer",
  cause: expect.stringMatching(/\S/),
})
const activityWarning = expect.objectContaining({
  issue: "LEGION-208",
  error: expect.stringMatching(/\S/),
})

type WarningContext = Readonly<Record<string, unknown>> | undefined

function recorded(state: string, count: number, extra: Record<string, unknown> = {}): string {
  return JSON.stringify({ state, count, reported: false, ...extra })
}

interface Harness {
  readonly endpoint: PhaseHookEndpoint
  readonly file: string
  readonly record: () => Promise<unknown>
  readonly drained: () => Promise<void>
  readonly daemonPaths: readonly string[]
  readonly inbox: readonly string[]
  readonly published: readonly PublishInput[]
  readonly reports: readonly ActivityInput[]
  readonly asked: readonly unknown[]
  readonly boot: () => void
  readonly stateDirectory: string
  readonly warnings: readonly WarningContext[]
  readonly close: () => Promise<void>
}

async function harness(
  options: {
    readonly record?: string
    readonly claim?: ClaimCapability
    readonly env?: Record<string, string | undefined>
    readonly inbox?: boolean
    readonly owed?: (init: RequestInit | undefined) => Response | Promise<Response>
    readonly activity?: (init: RequestInit | undefined) => Response | Promise<Response>
    readonly unreportedTaskBoundMs?: number
    readonly unlistedTaskSafetyBoundMs?: number
    readonly now?: () => number
    readonly claimAfterBoot?: boolean
    readonly readResponseId?: () => Promise<string | undefined>
  } = {},
): Promise<Harness> {
  const directory = await directories()
  const file = legionSessionStateFile(directory, SESSION)
  const stateDirectory = join(directory, "dispatch-state", SESSION)
  if (options.record !== undefined) await writeFile(file, options.record)
  const record = async (): Promise<unknown> => {
    const raw = await readFile(file, "utf8").catch(() => undefined)
    return raw === undefined ? undefined : JSON.parse(raw)
  }
  const owed = options.owed ?? owesWork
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
        asked.push(JSON.parse(String(init?.body)))
        return await owed(init)
      }
      if (pathname === "/legion/v1/claims/wait-news") {
        return Response.json({ ended: true })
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
  const warnings: WarningContext[] = []
  const inbox: string[] = []
  const published: PublishInput[] = []
  const reports: ActivityInput[] = []
  const booted = Promise.withResolvers<void>()
  let claimed = options.claimAfterBoot !== true
  let responses = 0
  const endpoint = createPhaseHookEndpoint({
    stateFile: file,
    claim: () => (claimed ? options.claim : undefined),
    booted: booted.promise,
    sessionStateDirectory: () => stateDirectory,
    readResponseId: options.readResponseId ?? (async () => `reply-${++responses}`),
    readOwed: (question, signal) => tracked(() => daemon.owed(question, { signal })),
    reportNews: (input, signal) => tracked(() => daemon.waitNews(input, { signal })),
    reportActivity: (input, signal) =>
      tracked(async () => {
        reports.push(input)
        await daemon.activity(input, { signal })
      }),
    inbox:
      options.inbox === false
        ? undefined
        : async (text) => {
            inbox.push(text)
          },
    publish: async (input) => {
      published.push(input)
      return {}
    },
    env: { LEGION_PROJECT: "legion", ...options.env },
    log: {
      debug: () => {},
      warn: (_message, context) => {
        warnings.push(context)
      },
    },
    ...(options.unreportedTaskBoundMs === undefined
      ? {}
      : { unreportedTaskBoundMs: options.unreportedTaskBoundMs }),
    ...(options.unlistedTaskSafetyBoundMs === undefined
      ? {}
      : { unlistedTaskSafetyBoundMs: options.unlistedTaskSafetyBoundMs }),
    ...(options.now === undefined ? {} : { now: options.now }),
    backgroundBoundRan: (run) => {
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
    daemonPaths: paths,
    published,
    reports,
    asked,
    boot: () => {
      claimed = true
      booted.resolve()
    },
    stateDirectory,
    warnings,
    close: async () => {
      endpoint.stop()
    },
  }
}

afterEach(() => {
  jest.useRealTimers()
})

test("a turn settling while the daemon says the claim owes work is blocked once and then notifies the architect", async () => {
  const { endpoint, inbox, asked, daemonPaths, published, close } = await harness({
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
    ).toEqual(continuation)
    expect(asked).toEqual([
      { claimToken: implementer.claimToken, sessionId: SESSION, secret: implementer.secret },
    ])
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
    expect(published).toEqual([
      expect.objectContaining({
        topic: "notifications.role.legion-legion-legion-208-architect",
        sourceSessionID: SESSION,
        message: expect.stringMatching(/\S/),
      }),
    ])
    expect(JSON.parse(published[0]?.payload ?? "null")).toEqual({
      issue: "LEGION-208",
      role: "implementer",
      work: "the implementing phase of LEGION-208",
      lastMessage: "Still here.",
    })
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still idle." })).toEqual(
      {},
    )
    expect(published).toHaveLength(1)
  } finally {
    await close()
  }
})

test("replaying a native Stop for the same response does not notify the architect early", async () => {
  let responseId = "msg_first"
  const { endpoint, published, close } = await harness({
    claim: implementer,
    readResponseId: async () => responseId,
  })
  const first = {
    event: "Stop",
    lastAssistantMessage: "Still working.",
  }
  try {
    expect(await endpoint.handle(first)).toEqual(continuation)
    expect(await endpoint.handle({ ...first })).toEqual({})
    expect(published).toEqual([])
    responseId = "msg_second"
    expect(await endpoint.handle({ ...first })).toEqual({})
    expect(published).toHaveLength(1)
  } finally {
    await close()
  }
})

test("a retired claim's owed answer writes no warning, unlike a live claim's 403", async () => {
  for (const [status, body, wantWarning] of [
    [200, { owes: false, work: "" }, false],
    [403, { error: "Invalid session secret" }, true],
  ] as const) {
    const { endpoint, warnings, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: () => Response.json(body, { status }),
    })
    try {
      expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual({})
      expect(warnings).toEqual(wantWarning ? [owedReadWarning] : [])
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
    const { endpoint, inbox, reports, warnings, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: answer,
    })
    try {
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." }),
        failure,
      ).toEqual({})
      expect(reports).toHaveLength(1)
      expect(inbox, failure).toEqual([])
      expect(warnings, failure).toEqual([owedReadWarning])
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

test("a fresh launch whose first turn ends in StopFailure reports no background work", async () => {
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
    expect(asked).toEqual([])
    expect(await record()).toEqual({})
    expect(reports).toHaveLength(1)
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(reports[0]?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
  }
})

test("a fresh launch whose refused turn ran a tool reports background work", async () => {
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
    expect(reports).toHaveLength(1)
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

test("a server restarted inside its launch reports that launch's background work at boot", async () => {
  const { reports, boot, close } = await harness({
    record: recorded("active", 0, backgroundReading(true, false)),
    claim: implementer,
    owed: owesNothing,
  })
  try {
    boot()
    await waitFor(async () => reports.length === 1, "the boot's activity report")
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
    await waitFor(async () => reports.length === 1, "the boot's activity report")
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

test("the boot activity report is not cut off at the turn-end bound", async () => {
  const signals: (AbortSignal | undefined)[] = []
  const releases: ((answer: Response) => void)[] = []
  const activity = (init: RequestInit | undefined): Response | Promise<Response> => {
    const signal = init?.signal ?? undefined
    signals.push(signal)
    const answer = Promise.withResolvers<Response>()
    signal?.addEventListener("abort", () => answer.reject(signal.reason), { once: true })
    releases.push(answer.resolve)
    return answer.promise
  }
  jest.useFakeTimers()
  const { boot, warnings, close } = await harness({
    record: recorded("active", 1),
    claim: implementer,
    owed: owesNothing,
    activity,
  })
  try {
    boot()
    await turnsUntil("the boot report to reach the daemon", () => signals.length === 1)
    jest.advanceTimersByTime(ACTIVITY_REPORT_BOUND_MS + 300)
    expect(signals[0]?.aborted).toBe(false)

    for (const release of releases) release(new Response(null, { status: 204 }))
    await turn()
    expect(warnings).toEqual([])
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
    expect(reports.map((report) => report.activity.phase)).toEqual([
      { nextReminderAt: null },
      { nextReminderAt: null },
    ])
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

const endedTaskBoundMs = 50
const safetyBoundMs = 150
const endedTaskWarnings = (warnings: readonly WarningContext[]) =>
  warnings.filter((warning) => warning?.["boundMs"] === endedTaskBoundMs)

test("a task owed past its bound since a turn end found it ended no longer holds the working copy", async () => {
  const { endpoint, reports, warnings, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
    unreportedTaskBoundMs: endedTaskBoundMs,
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
      async () => endedTaskWarnings(warnings).length >= 1 && reports.length > atStop,
      "the ended task's bound",
    )
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    expect(endedTaskWarnings(warnings)).toEqual([{ task: "b8k2m4q1x", boundMs: endedTaskBoundMs }])
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Done.",
      backgroundTasks: "[]",
    })
    await waitFor(async () => endedTaskWarnings(warnings).length === 3, "the later tasks' bounds")
    expect(endedTaskWarnings(warnings)).toEqual(
      expect.arrayContaining([
        { task: "b3running", boundMs: endedTaskBoundMs },
        { task: "b4pending", boundMs: endedTaskBoundMs },
      ]),
    )
    await waitFor(
      async () => reports.at(-1)?.activity.backgroundWork.running === false,
      "a report naming no background work",
    )
  } finally {
    await close()
  }
})

test("a task owed at a StopFailure is still held when the bound of an ended task has passed", async () => {
  jest.useFakeTimers()
  const { endpoint, reports, warnings, drained, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesNothing,
    unreportedTaskBoundMs: endedTaskBoundMs,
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
    expect(warnings).toEqual([])
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({
      running: true,
      kinds: ["claude-background-task"],
    })
    await endpoint.handle({
      event: "Stop",
      lastAssistantMessage: "Done.",
      backgroundTasks: "[]",
    })
    jest.advanceTimersByTime(endedTaskBoundMs)
    await turnsUntil("the bound the Stop started", () => endedTaskWarnings(warnings).length === 1)
    expect(endedTaskWarnings(warnings)).toEqual([{ task: "b8k2m4q1x", boundMs: endedTaskBoundMs }])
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
  test(`${label} no longer holds the working copy past the safety bound`, async () => {
    const { endpoint, reports, warnings, record, close } = await harness({
      record: recorded("active", 0),
      claim: implementer,
      owed: owesNothing,
      unreportedTaskBoundMs: endedTaskBoundMs,
      unlistedTaskSafetyBoundMs: safetyBoundMs,
    })
    try {
      await endpoint.handle(call)
      await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error: 529" })
      await waitFor(
        async () => warnings.some((warning) => warning?.["boundMs"] === safetyBoundMs),
        "the safety bound",
      )
      const expected =
        "backgroundTaskId" in call
          ? { task: call.backgroundTaskId, boundMs: safetyBoundMs }
          : { boundMs: safetyBoundMs }
      expect(warnings).toContainEqual(expected)
      expect(endedTaskWarnings(warnings)).toEqual([])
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
  const { reports, warnings, boot, close } = await harness({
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
    unreportedTaskBoundMs: endedTaskBoundMs,
    claimAfterBoot: true,
  })
  try {
    jest.advanceTimersByTime(endedTaskBoundMs)
    boot()
    await turnsUntil(
      "the recorded task's bound at the boot",
      () => endedTaskWarnings(warnings).length === 1,
    )
    expect(endedTaskWarnings(warnings)).toEqual([{ task: "b8k2m4q1x", boundMs: endedTaskBoundMs }])
    await turnsUntil("the boot's report", () => reports.length > 0)
    expect(reports.at(-1)?.activity.backgroundWork).toEqual({ running: false, kinds: [] })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a relaunch arms no bound of a task the launch before it owed", async () => {
  jest.useFakeTimers()
  let clockReads = 0
  const { warnings, boot, drained, close } = await harness({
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
    unreportedTaskBoundMs: endedTaskBoundMs,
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
    expect(warnings).toEqual([])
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
  const { endpoint, reports, warnings, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    activity: () =>
      Response.json({ code: "CLAIM_RETIRED", error: "the claim is retired" }, { status: 409 }),
  })
  try {
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })
    expect(reports).toHaveLength(1)
    expect(warnings).toEqual([])
  } finally {
    await close()
  }
})

test("a report the daemon refuses still leaves the worker its reminder", async () => {
  const { endpoint, reports, daemonPaths, warnings, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    activity: () => new Response(null, { status: 503 }),
  })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual(
      continuation,
    )
    expect(reports).toHaveLength(1)
    expect(daemonPaths).toContain("/legion/v1/claims/activity")
    expect(warnings).toEqual([activityWarning])
  } finally {
    await close()
  }
})

test("a Stop finishes inside its bound when the daemon answers no route", async () => {
  useRowGuard(OWED_READ_BOUND_MS + ACTIVITY_REPORT_BOUND_MS + 10_000)
  const owed = answersNever()
  const activity = answersNever()
  const { endpoint, inbox, warnings, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owed.route,
    activity: activity.route,
  })
  try {
    const started = performance.now()
    const answer = await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })
    const elapsed = performance.now() - started

    expect(elapsed).toBeLessThan(7_000)
    expect(answer).toEqual({})
    expect(inbox).toEqual([])
    expect(owed.signals).toHaveLength(1)
    expect(owed.signals[0]?.aborted).toBe(true)
    expect(activity.signals).toHaveLength(1)
    expect(activity.signals[0]?.aborted).toBe(true)
    expect(warnings).toEqual([owedReadWarning, activityWarning])
  } finally {
    await close()
  }
}, 16_000)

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
  const { endpoint, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
  })
  try {
    expect(
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "WAITING on CI to go green on the branch.",
      }),
    ).toEqual(continuation)
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a bridge stop that ends a worker's turn reports activity", async () => {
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
    expect(endpoint.bridgeStopSettled("stopped")).toBeUndefined()
    await reportStarted.promise
    expect(reports[0]?.activity.phase).toEqual({ nextReminderAt: null })
    expect(inbox).toEqual([])
    expect(asked).toEqual([])
  } finally {
    jest.useRealTimers()
    daemon.resolve(new Response(null, { status: 204 }))
    await close()
  }
})

test("a stop answered nothing to stop, or one that did not take, changes nothing in the reminder", async () => {
  const { endpoint, record, reports, asked, inbox, close } = await harness({ claim: implementer })
  try {
    await endpoint.handle({ event: "UserPromptSubmit", prompt: "Implement LEGION-208." })
    const before = await record()
    endpoint.bridgeStopSettled("nothing")
    endpoint.bridgeStopSettled("not_taken")
    await Promise.resolve()
    expect(await record()).toEqual(before)
    expect(reports).toEqual([])
    expect(asked).toEqual([])
    expect(inbox).toEqual([])
    jest.useRealTimers()
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed." })).toEqual(
      continuation,
    )
  } finally {
    jest.useRealTimers()
    await close()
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
    expect(await endpoint.handle({ event: "PostToolUse" })).toEqual({})
    expect(await record()).toEqual(backgroundReading(false, true))

    const answered = "Pushed everything and answered; waiting for the new pod."
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: answered })).toEqual({})
    jest.advanceTimersByTime(200)
    await drained()
    expect(inbox).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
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
        error: expect.stringMatching(/\S/),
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
    expect(asked).toHaveLength(3)
    expect(inbox).toEqual([])
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a worker's failed tool call is retained as activity for an interrupted turn", async () => {
  const { endpoint, record, close } = await harness({
    record: recorded("active", 2),
    claim: implementer,
  })
  try {
    expect(
      await endpoint.handle({ event: "PostToolUseFailure", toolName: "Bash", agentId: "" }),
    ).toEqual({})
    expect(await record()).toEqual(backgroundReading(false, true))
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
      claim: child,
      owed: () =>
        Response.json({ owes: true, work, ...(named === undefined ? {} : { architect: named }) }),
    })
    try {
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Pushed the change." }),
      ).toMatchObject({ decision: "block" })
      expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
        {},
      )
      expect(published).toHaveLength(1)
      expect(published[0]?.topic, String(named)).toBe(topic)
      expect(JSON.parse(published[0]?.payload ?? "null")).toEqual({
        issue: "LEGION-209",
        role: "implementer",
        work: "the implementing phase of LEGION-209",
        lastMessage: "Still here.",
      })
    } finally {
      await close()
    }
  }
})

test("a resumed session whose standing wait only the daemon names ends quietly", async () => {
  jest.useFakeTimers()
  const { endpoint, asked, inbox, boot, close } = await harness({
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
    expect(
      await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still waiting." }),
    ).toEqual({})
    expect(inbox).toEqual([])
    expect(asked).toHaveLength(1)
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
    expect(inbox).toEqual([expect.stringMatching(/\S/)])
    expect(await record()).toEqual({
      recreatedNoticeSent: true,
    })
    await endpoint.handle({ event: "UserPromptSubmit", prompt: inbox[0] ?? "" })
    expect(await record()).toEqual({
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
    await turnsUntil("the boot activity report", () => reports.length === 1 || inbox.length > 0)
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
      env: { LEGION_WORKSPACE_RECREATED: recreated },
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
    await turnsUntil("the boot activity report", () => reports.length === 1 || inbox.length > 0)
    expect(inbox).toEqual([])
    expect(await record()).toEqual({ state: "active", count: 0, reported: false })
  } finally {
    await close()
    jest.useRealTimers()
  }
})

test("a session holding no claim, as the bridge's seeding /rename turn does, is never reminded", async () => {
  const { endpoint, record, close } = await harness({ record: recorded("active", 0) })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Renamed." })).toEqual({})
    expect(await record()).toEqual({ state: "active", count: 0, reported: false })
  } finally {
    await close()
  }
})

test("a call naming no event, or one this endpoint does not know, is refused and moves nothing", async () => {
  const { endpoint, record, close } = await harness({
    record: recorded("active", 2),
    claim: implementer,
  })
  try {
    for (const call of [{}, { event: "SessionEnd" }, "Stop", undefined]) {
      expect(await endpoint.handle(call)).toEqual({ error: expect.stringMatching(/\S/) })
    }
    expect(await record()).toEqual({ state: "active", count: 2, reported: false })
  } finally {
    await close()
  }
})

test("a running Claude background task defers the unreported turn until its result arrives", async () => {
  const { endpoint, published, reports, close } = await harness({
    record: recorded("active", 0),
    claim: implementer,
    owed: owesWork,
  })
  try {
    const running = JSON.stringify([{ id: "own-build", status: "running" }])
    for (const reply of ["The build is running.", "The build still runs."]) {
      expect(
        await endpoint.handle({
          event: "Stop",
          lastAssistantMessage: reply,
          backgroundTasks: running,
        }),
      ).toEqual({})
      expect(published).toEqual([])
      expect(reports.at(-1)?.activity.backgroundWork.running).toBe(true)
    }
    await endpoint.handle({ event: "UserPromptSubmit", prompt: taskNotification("own-build") })
    expect(
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "The build finished.",
        backgroundTasks: "[]",
      }),
    ).toEqual(continuation)
    expect(reports.at(-1)?.activity.backgroundWork.running).toBe(false)
    expect(published).toEqual([])
    expect(
      await endpoint.handle({
        event: "Stop",
        lastAssistantMessage: "Still unreported.",
        backgroundTasks: "[]",
      }),
    ).toEqual({})
    expect(published).toHaveLength(1)
  } finally {
    await close()
  }
})
