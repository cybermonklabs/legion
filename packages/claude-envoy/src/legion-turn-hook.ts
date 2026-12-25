import { randomUUID } from "node:crypto"
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import type { LegionWaitNews } from "@legion/contracts/legion-api"
import { messageFor } from "@legion/envoy-client/errors"
import type { ReadOwed } from "@legion/pi-shared/claim-owed"
import type { ActivityInput, WaitNewsInput } from "@legion/pi-shared/daemon-client"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import {
  CLAUDE_BACKGROUND_TASK_KIND,
  reportActivityBetweenTurns,
  reportActivityWithin,
  sessionActivity,
  sessionActivityRequest,
} from "@legion/pi-shared/session-activity"
import { createWaitNews, type WaitNewsState, waitNewsStateFrom } from "@legion/pi-shared/wait-news"
import {
  createWorkerTurnEnd,
  type EnvoyPublish,
  type TurnEndLog,
} from "@legion/pi-shared/worker-turn-end"
import { workspaceRecreated, workspaceRecreatedNotice } from "@legion/pi-shared/workspace-recreated"
import { z } from "zod"
import {
  type HeldWork,
  notifiedTaskIds,
  readBackgroundTasks,
  reportedWork,
  UNLISTED_TASK_SAFETY_BOUND_MS,
  UNREPORTED_TASK_BOUND_MS,
  workBounds,
} from "./background-tasks"
import type { BridgeStopOutcome } from "./legion-inbox"
import { clearUpdateAnswered } from "./update-answered-marker"

export const PHASE_HOOK_TOOL_NAME = "legion_phase_hook"

export const PHASE_HOOK_REFUSAL =
  "legion_phase_hook is Claude Code's hook endpoint for Legion's worker turn and activity reports: Claude Code's " +
  "own hooks call it with the event they fire for, and it does nothing for a call the model " +
  "makes. Do not call it."

const HOOK_EVENTS = [
  "Stop",
  "StopFailure",
  "PostToolUse",
  "PostToolUseFailure",
  "UserPromptSubmit",
] as const

const hookArguments = z.object({
  event: z.enum(HOOK_EVENTS),
  lastAssistantMessage: z.string().optional(),
  stopHookActive: z.string().optional(),
  backgroundTasks: z.string().optional(),
  toolName: z.string().optional(),
  agentId: z.string().optional(),
  backgroundTaskId: z.string().optional(),
  launchedAgentId: z.string().optional(),
  launchStatus: z.string().optional(),
  stoppedTaskId: z.string().optional(),
  prompt: z.string().optional(),
})

export function phaseHookToolDefinition() {
  return {
    name: PHASE_HOOK_TOOL_NAME,
    description: PHASE_HOOK_REFUSAL,
    inputSchema: z.toJSONSchema(hookArguments),
  }
}

export interface PhaseHookAnswer {
  readonly decision?: "block"
  readonly reason?: string
  readonly error?: string
}

export interface PhaseHookEndpoint {
  readonly handle: (input: unknown) => Promise<PhaseHookAnswer>
  readonly bridgeStopSettled: (outcome: BridgeStopOutcome["outcome"]) => void
  readonly updateAnswered: () => void
  readonly news: (deliveryKey?: string) => Promise<void>
  readonly taskTaken: () => void
  readonly waitDeclared: (id: string) => void
  readonly stop: () => void
}

export interface PhaseHookDeps {
  readonly stateFile: string
  readonly claim: () => ClaimCapability | undefined
  readonly booted: Promise<void>
  readonly sessionStateDirectory: () => string
  readonly readResponseId: () => Promise<string | undefined>
  readonly readOwed: ReadOwed
  readonly reportNews: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>
  readonly reportActivity: (input: ActivityInput, signal: AbortSignal) => Promise<void>
  readonly inbox: ((text: string) => Promise<void>) | undefined
  readonly now?: () => number
  readonly unreportedTaskBoundMs?: number
  readonly unlistedTaskSafetyBoundMs?: number
  readonly publish: EnvoyPublish | undefined
  readonly env: Readonly<Record<string, string | undefined>>
  readonly log: TurnEndLog
  readonly backgroundBoundRan?: (run: Promise<void>) => void
}

export function legionSessionStateFile(configDir: string, sessionID: string): string {
  return join(configDir, `legion-phase-stall-${sessionID}.json`)
}

export function paneTurnLog(write: (line: string) => void): TurnEndLog {
  const line = (level: string, message: string, context?: Record<string, unknown>): void => {
    write(
      context === undefined
        ? `${level}: ${message}`
        : `${level}: ${message} ${JSON.stringify(context)}`,
    )
  }
  return {
    debug: (message, context) => line("debug", message, context),
    warn: (message, context) => line("warn", message, context),
  }
}

interface LegionSessionState {
  readonly waitNews: WaitNewsState | undefined
  readonly recreatedNoticeSent: boolean
  readonly backgroundReading: BackgroundReading | undefined
}

export interface BackgroundReading extends HeldWork {
  readonly generation: number
}

const recordedBackgroundReading = z.object({
  generation: z.number().int(),
  backgroundWork: z.boolean(),
  toolSince: z.boolean(),
  retainedSince: z.number().optional(),
  unreported: z
    .array(
      z.object({
        id: z.string(),
        owedSince: z.number().optional(),
        unlistedSince: z.number().optional(),
      }),
    )
    .optional(),
})

const NO_RECORD: LegionSessionState = {
  waitNews: undefined,
  recreatedNoticeSent: false,
  backgroundReading: undefined,
}

function readLegionSessionState(file: string, log: TurnEndLog): LegionSessionState {
  let raw: string
  try {
    raw = readFileSync(file, "utf8")
  } catch (error) {
    const missing =
      typeof error === "object" && error !== null && "code" in error && error.code === "ENOENT"
    if (!missing) {
      log.warn("legion: the session state could not be read; this session starts afresh", {
        file,
        error: messageFor(error),
      })
    }
    return NO_RECORD
  }
  let data: unknown
  try {
    data = JSON.parse(raw)
  } catch (error) {
    log.warn("legion: the session state is not JSON; this session starts afresh", {
      file,
      error: messageFor(error),
    })
    return NO_RECORD
  }
  if (typeof data !== "object" || data === null) {
    log.warn("legion: the session state is not an object; this session starts afresh", { file })
    return NO_RECORD
  }
  const reading = recordedBackgroundReading.safeParse(
    "backgroundReading" in data ? data.backgroundReading : undefined,
  )
  return {
    waitNews: waitNewsStateFrom(data),
    recreatedNoticeSent: "recreatedNoticeSent" in data && data.recreatedNoticeSent === true,
    backgroundReading: reading.success
      ? {
          generation: reading.data.generation,
          backgroundWork: reading.data.backgroundWork,
          toolSince: reading.data.toolSince,
          ...(reading.data.retainedSince === undefined
            ? {}
            : { retainedSince: reading.data.retainedSince }),
          unreported: (reading.data.unreported ?? []).map((task) => ({
            id: task.id,
            ...(task.owedSince === undefined ? {} : { owedSince: task.owedSince }),
            ...(task.unlistedSince === undefined ? {} : { unlistedSince: task.unlistedSince }),
          })),
        }
      : undefined,
  }
}

function writeLegionSessionState(file: string, state: LegionSessionState, log: TurnEndLog): void {
  const temporary = join(dirname(file), `.legion-session-${randomUUID()}`)
  try {
    writeFileSync(
      temporary,
      JSON.stringify({
        ...state.waitNews,
        ...(state.recreatedNoticeSent ? { recreatedNoticeSent: true } : {}),
        ...(state.backgroundReading === undefined
          ? {}
          : {
              backgroundReading: {
                ...state.backgroundReading,
                unreported:
                  state.backgroundReading.unreported.length === 0
                    ? undefined
                    : state.backgroundReading.unreported,
              },
            }),
      }),
      { mode: 0o600 },
    )
    renameSync(temporary, file)
  } catch (error) {
    rmSync(temporary, { force: true })
    log.warn("legion: the session state is not recorded for a relaunch", {
      file,
      error: messageFor(error),
    })
  }
}

export function createPhaseHookEndpoint(deps: PhaseHookDeps): PhaseHookEndpoint {
  const restored = readLegionSessionState(deps.stateFile, deps.log)
  let savedWait = restored.waitNews
  let recreatedNoticeSent = restored.recreatedNoticeSent
  let reading = restored.backgroundReading
  const saveRecord = (): void =>
    writeLegionSessionState(
      deps.stateFile,
      { waitNews: savedWait, recreatedNoticeSent, backgroundReading: reading },
      deps.log,
    )
  if (recreatedNoticeSent && !workspaceRecreated(deps.env)) {
    recreatedNoticeSent = false
    saveRecord()
  }

  const writeToSession = async (text: string, what: string): Promise<void> => {
    const { inbox } = deps
    if (inbox === undefined) {
      deps.log.warn(`legion: ${what} has no way to reach this worker: this session has no inbox`, {
        text,
      })
      return
    }
    await inbox(text)
  }

  const readingOf = (claim: ClaimCapability): Omit<BackgroundReading, "generation"> =>
    reading?.generation === claim.generation
      ? reading
      : { backgroundWork: false, toolSince: false, unreported: [] }
  const keepReading = (
    claim: ClaimCapability,
    next: Omit<BackgroundReading, "generation">,
  ): void => {
    reading =
      next.backgroundWork || next.toolSince || next.unreported.length > 0
        ? { generation: claim.generation, ...next }
        : undefined
    saveRecord()
  }
  const now = deps.now ?? Date.now
  const bounds = workBounds({
    unreportedBoundMs: deps.unreportedTaskBoundMs ?? UNREPORTED_TASK_BOUND_MS,
    safetyBoundMs: deps.unlistedTaskSafetyBoundMs ?? UNLISTED_TASK_SAFETY_BOUND_MS,
    log: deps.log,
  })
  const applyBounds = (claim: ClaimCapability): Promise<void> => {
    const before = readingOf(claim)
    const settled = bounds.settle(before, now())
    if (settled === before) return Promise.resolve()
    keepReading(claim, settled)
    return sendActivity(claim, reportedWork(readingOf(claim)), reportActivityBetweenTurns)
  }
  let owedTimer: ReturnType<typeof setTimeout> | undefined
  const dropOwedBound = (): void => {
    if (owedTimer === undefined) return
    clearTimeout(owedTimer)
    owedTimer = undefined
  }
  const armOwedBound = (): void => {
    dropOwedBound()
    const claim = deps.claim()
    if (closed || claim === undefined) return
    const due = bounds.nextDue(readingOf(claim))
    if (due === undefined) return
    owedTimer = setTimeout(
      () => {
        owedTimer = undefined
        const current = deps.claim()
        if (closed || current === undefined) return
        const run = applyBounds(current)
        armOwedBound()
        deps.backgroundBoundRan?.(run)
      },
      Math.max(0, due - now()),
    )
  }
  const waitNews = createWaitNews({
    claim: deps.claim,
    reportNews: deps.reportNews,
    save: (state) => {
      savedWait = state
      saveRecord()
    },
    log: deps.log,
  })
  waitNews.restore(savedWait)
  const workerTurnEnd = createWorkerTurnEnd({
    readOwed: deps.readOwed,
    waitNews,
    publisher: async () => deps.publish,
    project: deps.env["LEGION_PROJECT"]?.trim() || undefined,
    log: deps.log,
  })

  const sendActivity = async (
    claim: ClaimCapability,
    backgroundWork: boolean,
    bounded: typeof reportActivityWithin,
  ): Promise<void> => {
    const request = sessionActivityRequest({
      claim,
      report: sessionActivity(backgroundWork ? [CLAUDE_BACKGROUND_TASK_KIND] : []),
    })
    try {
      await bounded(deps.reportActivity, request)
    } catch (error) {
      deps.log.warn("legion: this session's activity report did not reach the daemon", {
        issue: claim.issue,
        error: messageFor(error),
      })
    }
  }

  const sendRecreatedNotice = (issue: string): void => {
    if (recreatedNoticeSent) return
    const notice = workspaceRecreatedNotice(deps.env, issue)
    if (notice === undefined) return
    recreatedNoticeSent = true
    saveRecord()
    void writeToSession(notice.content, "the recreated-workspace notice").catch(
      (error: unknown) => {
        deps.log.warn("legion: the recreated-workspace notice did not reach this worker", {
          error: messageFor(error),
        })
      },
    )
  }

  let turnEvents = 0
  void deps.booted.then(async () => {
    const claim = deps.claim()
    if (claim === undefined) return
    void applyBounds(claim)
    armOwedBound()
    sendRecreatedNotice(claim.issue)
    await waitNews.flush()
    if (turnEvents === 0 && !closed) {
      await sendActivity(claim, reportedWork(readingOf(claim)), reportActivityBetweenTurns)
    }
  })

  const retainBackgroundReading = (claim: ClaimCapability): boolean => {
    const before = readingOf(claim)
    const at = now()
    const backgroundWork = before.backgroundWork || before.toolSince
    const next = {
      backgroundWork,
      toolSince: false,
      unreported: before.unreported.map((task) =>
        task.owedSince === undefined && task.unlistedSince === undefined
          ? { id: task.id, unlistedSince: at }
          : task,
      ),
      ...(backgroundWork
        ? { retainedSince: before.toolSince ? at : (before.retainedSince ?? at) }
        : {}),
    }
    keepReading(claim, next)
    armOwedBound()
    return reportedWork(next)
  }
  let closed = false
  let updateAnswered = false
  armOwedBound()

  return {
    bridgeStopSettled(outcome) {
      if (outcome !== "stopped" || closed) return
      const claim = deps.claim()
      if (claim === undefined) return
      const backgroundWork = retainBackgroundReading(claim)
      void sendActivity(claim, backgroundWork, reportActivityBetweenTurns)
    },
    updateAnswered: () => {
      updateAnswered = true
    },
    news: waitNews.news,
    taskTaken: () => {
      const claim = deps.claim()
      if (claim !== undefined) workerTurnEnd.newWork(claim)
    },
    waitDeclared: (id) => {
      waitNews.waitDeclared(id)
      const claim = deps.claim()
      if (claim !== undefined) workerTurnEnd.waitDeclared(claim)
    },
    stop() {
      closed = true
      dropOwedBound()
    },
    handle: async (input) => {
      const parsed = hookArguments.safeParse(input)
      if (!parsed.success) return { error: PHASE_HOOK_REFUSAL }
      const event = parsed.data
      if (event.event === "UserPromptSubmit") {
        updateAnswered = false
        try {
          clearUpdateAnswered(deps.sessionStateDirectory())
        } catch (error) {
          deps.log.warn(
            "legion: could not clear this session's ready_for_update mark for the turn-end stale-ask check",
            { error: messageFor(error) },
          )
        }
      }
      const claim = deps.claim()
      if (claim === undefined) return {}
      turnEvents += 1
      switch (event.event) {
        case "Stop": {
          const before = readingOf(claim)
          const tasks = readBackgroundTasks(event.backgroundTasks)
          const at = now()
          const { unreported } = bounds.settle(
            {
              backgroundWork: false,
              toolSince: false,
              unreported: before.unreported.map((task) =>
                tasks.listedIds.has(task.id)
                  ? { id: task.id }
                  : { id: task.id, owedSince: task.owedSince ?? at },
              ),
            },
            at,
          )
          keepReading(claim, { backgroundWork: tasks.running, toolSince: false, unreported })
          armOwedBound()
          const backgroundWork = tasks.running || unreported.length > 0
          deps.log.debug("legion: a Claude Code phase worker's turn is settling", {
            issue: claim.issue,
            role: claim.role,
            stopHookActive: event.stopHookActive ?? "",
            backgroundWork,
            unreported: unreported.map((task) => task.id),
          })
          const completing = !updateAnswered && !backgroundWork
          const responseId = completing
            ? await deps.readResponseId().catch((error: unknown) => {
                deps.log.warn("legion: could not identify the completed Claude Code response", {
                  error: messageFor(error),
                })
                return undefined
              })
            : undefined
          const prompt = await workerTurnEnd.settle(claim, event.lastAssistantMessage ?? "", {
            current: () => !closed,
            responseId,
            completing,
          })
          await sendActivity(claim, backgroundWork, reportActivityWithin)
          return prompt === undefined ? {} : { decision: "block", reason: prompt }
        }
        case "StopFailure": {
          const backgroundWork = retainBackgroundReading(claim)
          await sendActivity(claim, backgroundWork, reportActivityWithin)
          return {}
        }
        case "PostToolUse":
        case "PostToolUseFailure": {
          const before = readingOf(claim)
          const workers = (event.agentId ?? "") === ""
          const started =
            (event.backgroundTaskId ?? "") !== ""
              ? (event.backgroundTaskId ?? "")
              : event.launchStatus === "async_launched"
                ? (event.launchedAgentId ?? "")
                : ""
          const stopped = event.toolName === "TaskStop" ? (event.stoppedTaskId ?? "") : ""
          let unreported = before.unreported
          if (workers && started !== "" && !unreported.some((task) => task.id === started)) {
            unreported = [...unreported, { id: started }]
          }
          if (stopped !== "") unreported = unreported.filter((task) => task.id !== stopped)
          if (!before.toolSince || unreported !== before.unreported) {
            keepReading(claim, { ...before, toolSince: true, unreported })
            armOwedBound()
          }
          return {}
        }
        case "UserPromptSubmit": {
          const prompt = event.prompt ?? ""
          const handedOver = notifiedTaskIds(prompt)
          const before = readingOf(claim)
          const unreported = before.unreported.filter((task) => !handedOver.includes(task.id))
          if (unreported.length !== before.unreported.length) {
            keepReading(claim, { ...before, unreported })
            armOwedBound()
          }
          return {}
        }
      }
    },
  }
}
