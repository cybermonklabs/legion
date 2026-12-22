import type { PhaseReminderLog } from "@legion/pi-shared/phase-reminder"
import { z } from "zod"

/**
 * What a Claude Code phase worker's launch knows of its own background work between turns, and
 * the bounds that end what it holds. Claude Code shows a hook the session's background tasks at
 * `Stop` alone (`${background_tasks}`), so the phase-hook endpoint keeps this reading from turn end
 * to turn end; a timer of its own ends what a bound ends, since no turn may come whose `Stop` would
 * (`legion-phase-hook.ts`, `armOwedBound`).
 */

/** The `${background_tasks}` payload: one entry per task of the session, of which the status and
 * the id decide anything here. Claude Code 2.1.310 writes each as
 * `{ id, type, status, description, command }`. */
const backgroundTaskList = z.array(
  z.object({ status: z.string(), id: z.string().optional() }).loose(),
)

/** What a `Stop`'s `${background_tasks}` shows of this session's own background work: whether a
 * task still runs, and the ids of every task it lists, running or still to start. */
export interface BackgroundTasks {
  readonly running: boolean
  readonly listedIds: ReadonlySet<string>
}

/**
 * Whether the turn now ending leaves background work of this session's own still running, from
 * `${background_tasks}` in the `Stop` hook's input, and which tasks it lists. Claude Code
 * substitutes it as that JSON array rendered to text, and as `[]` when there are none; measured
 * on 2.1.310 against a `Bash` call with `run_in_background: true`, whose task reads
 * `"status":"running"` at the `Stop` of the turn that started it. Claude Code 2.1.311 lists every
 * task still in flight, a pending one beside a running one, so each id listed is a task that has
 * not ended, whatever its status.
 *
 * A task that finished inside the turn is gone from the list (measured on 2.1.311), so this reads
 * only what has not ended; what the worker is still owed of a finished task is the launch's
 * reading (`HeldWork.unreported`). An argument an older binary does not substitute at all is read
 * as no background work, which is the behaviour before this field existed.
 */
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

/** One task of `HeldWork.unreported`: its id, which the `<task-id>` of its notification names;
 * the moment a `Stop` first no longer listed it (`owedSince`), absent while a `Stop` lists it; and
 * the moment a turn end that carries no task list (`StopFailure`, an operator's stop) first owed it
 * with no bound yet (`unlistedSince`). */
export interface UnreportedTask {
  readonly id: string
  readonly owedSince?: number
  readonly unlistedSince?: number
}

/** What one launch holds of the issue's working copy between turns, which the reports it sends
 * name as background work (`reportedWork`). */
export interface HeldWork {
  readonly backgroundWork: boolean
  /** Whether a tool has run since that turn end, the worker's or a subagent's: a tool call may
   * have started a background task that only the next `Stop` can see. */
  readonly toolSince: boolean
  /** The moment a turn end that carries no task list (`StopFailure`, an operator's stop) kept
   * `backgroundWork` true with no `Stop` since. A `Stop` reads the tasks afresh and drops it; past
   * the safety bound (`UNLISTED_TASK_SAFETY_BOUND_MS`) the work it kept no longer holds. */
  readonly retainedSince?: number
  /**
   * The background tasks the worker's own calls started whose result has not yet reached it. A
   * task that ends inside the turn that started it is gone from that turn's `${background_tasks}`,
   * and Claude Code hands its result over afterwards, as a `<task-notification>` prompt that
   * starts a turn of its own, or inside the turn when one more model call follows, depending on
   * when the task ends (both measured on 2.1.311): until that prompt, the worker may have a turn
   * to come that no `Stop` shows. A task `TaskStop` ended earns no such prompt, so it leaves the
   * list too, and so does one past its bound (`WorkBounds.dueOf`). Absent from the file when
   * empty.
   */
  readonly unreported: readonly UnreportedTask[]
}

/** How long a task whose result the worker is owed may hold the working copy after a `Stop` first
 * no longer lists it. Its result reaches the worker about 5 s after that `Stop` on Claude Code
 * 2.1.311; the bound is the limit of a result whose hook call the worker never made, as across a
 * restart of the endpoint's server, so a missed removal holds the working copy for this long, not
 * until the next launch. */
export const UNREPORTED_TASK_BOUND_MS = 10 * 60_000

/** How long a task, or the background work a turn end kept, may hold the working copy when no
 * turn end has said whether it still runs: owed at a `StopFailure` or an operator's stop, which
 * carry no task list, with no `Stop` since. It is the longest a background task may run in Claude
 * Code 2.1.311: a `run_in_background` command's `timeout` is capped at 7,200,000 ms (2 hours), at
 * which Claude Code stops it and notifies the worker. A background build often runs past 10
 * minutes, so the shorter bound would drop a task still running in the issue's working copy. */
export const UNLISTED_TASK_SAFETY_BOUND_MS = 2 * 60 * 60_000

/** A `<task-notification>` block that starts the prompt or a line of it, as Claude Code writes
 * one (`<task-notification>`, then `<task-id>` on the next line), with the task id it names. */
const TASK_NOTIFICATION = /(?:^|\n)<task-notification>\s*\n<task-id>([^<\n]+)<\/task-id>/g

/** The ids of the background tasks whose result `prompt` hands the worker. Only a notification
 * block that starts the prompt or a line of it counts, so a message that quotes one names none. */
export function notifiedTaskIds(prompt: string): string[] {
  return [...prompt.matchAll(TASK_NOTIFICATION)].map((match) => (match[1] ?? "").trim())
}

/** What a report says of the launch's background work: a task its last turn end left running, or
 * may have, and a task whose result the worker is still owed. */
export function reportedWork(work: HeldWork): boolean {
  return work.backgroundWork || work.unreported.length > 0
}

/** The bounds that end what a reading holds, read against one clock's moments. */
export interface WorkBounds {
  /** When `task` stops holding the working copy, or undefined while it may still run. */
  dueOf(task: UnreportedTask): number | undefined
  /** The earliest moment any bound of `work` passes, or undefined where none runs. */
  nextDue(work: HeldWork): number | undefined
  /** `work` with every bound that has passed by `at` applied, each logged once, or `work` itself
   * where none has. */
  settle(work: HeldWork, at: number): HeldWork
}

export function workBounds(options: {
  readonly unreportedBoundMs: number
  readonly safetyBoundMs: number
  readonly log: PhaseReminderLog
}): WorkBounds {
  const { unreportedBoundMs, safetyBoundMs, log } = options
  // A task's bound past the `Stop` that found it ended (`owedSince`), else its safety bound past
  // the turn end that could not tell (`unlistedSince`), else none while it may still run.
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
