import type { PhaseReminderLog } from "@legion/pi-shared/phase-reminder"
import { z } from "zod"

const backgroundTaskList = z.array(
  z.object({ status: z.string(), id: z.string().optional() }).loose(),
)

export interface BackgroundTasks {
  readonly running: boolean
  readonly listedIds: ReadonlySet<string>
}

export function readBackgroundTasks(tasks: string | undefined): BackgroundTasks {
  const none: BackgroundTasks = { running: false, listedIds: new Set() }
  if (tasks === undefined || tasks.trim() === "") return none
  let parsed: unknown
  try {
    parsed = JSON.parse(tasks)
  } catch {
    return none
  }
  const list = backgroundTaskList.safeParse(parsed)
  if (!list.success) return none
  return {
    running: list.data.some((task) => task.status === "running"),
    listedIds: new Set(list.data.flatMap((task) => (task.id === undefined ? [] : [task.id]))),
  }
}

export interface UnreportedTask {
  readonly id: string
  readonly owedSince?: number
  readonly unlistedSince?: number
}

export interface HeldWork {
  readonly backgroundWork: boolean
  readonly toolSince: boolean
  readonly retainedSince?: number
  readonly unreported: readonly UnreportedTask[]
}

export const UNREPORTED_TASK_BOUND_MS = 10 * 60_000

export const UNLISTED_TASK_SAFETY_BOUND_MS = 2 * 60 * 60_000

const TASK_NOTIFICATION = /(?:^|\n)<task-notification>\s*\n<task-id>([^<\n]+)<\/task-id>/g

export function notifiedTaskIds(prompt: string): string[] {
  return [...prompt.matchAll(TASK_NOTIFICATION)].map((match) => (match[1] ?? "").trim())
}

export function reportedWork(work: HeldWork): boolean {
  return work.backgroundWork || work.unreported.length > 0
}

export interface WorkBounds {
  dueOf(task: UnreportedTask): number | undefined
  nextDue(work: HeldWork): number | undefined
  settle(work: HeldWork, at: number): HeldWork
}

export function workBounds(options: {
  readonly unreportedBoundMs: number
  readonly safetyBoundMs: number
  readonly log: PhaseReminderLog
}): WorkBounds {
  const { unreportedBoundMs, safetyBoundMs, log } = options
  const dueOf = (task: UnreportedTask): number | undefined =>
    task.owedSince !== undefined
      ? task.owedSince + unreportedBoundMs
      : task.unlistedSince !== undefined
        ? task.unlistedSince + safetyBoundMs
        : undefined
  return {
    dueOf,
    nextDue(work) {
      const due = work.unreported.flatMap((task) => {
        const until = dueOf(task)
        return until === undefined ? [] : [until]
      })
      if (work.retainedSince !== undefined) due.push(work.retainedSince + safetyBoundMs)
      return due.length === 0 ? undefined : Math.min(...due)
    },
    settle(work, at) {
      const unreported = work.unreported.filter((task) => {
        const until = dueOf(task)
        return until === undefined || at < until
      })
      for (const task of work.unreported) {
        if (unreported.includes(task)) continue
        if (task.owedSince !== undefined) {
          log.warn(
            "legion: a background task's result never reached this worker within its bound; the task no longer holds the working copy",
            { task: task.id, boundMs: unreportedBoundMs },
          )
        } else {
          log.warn(
            "legion: a background task no turn end has listed or reported within the longest a background task may run; it no longer holds the working copy",
            { task: task.id, boundMs: safetyBoundMs },
          )
        }
      }
      const lapsed = work.retainedSince !== undefined && at >= work.retainedSince + safetyBoundMs
      if (lapsed) {
        log.warn(
          "legion: background work a turn end without a task list kept was confirmed by no Stop within the longest a background task may run; it no longer holds the working copy",
          { boundMs: safetyBoundMs },
        )
      }
      if (!lapsed && unreported.length === work.unreported.length) return work
      if (!lapsed) return { ...work, unreported }
      const { retainedSince: _ended, ...rest } = work
      return { ...rest, backgroundWork: false, unreported }
    },
  }
}
