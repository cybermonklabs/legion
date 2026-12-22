import { mkdirSync, rmSync, writeFileSync } from "node:fs"
import { dirname } from "node:path"
import {
  dispatchUrl as configuredDispatchUrl,
  dispatchSettings,
} from "@legion/envoy-client/dispatch-config"
import { readEnvoyConfig } from "@legion/envoy-client/envoy-config"
import { messageFor } from "@legion/envoy-client/errors"
import {
  sessionConfigFile,
  sessionDispatchSettings,
  sessionDispatchUrl,
} from "@legion/envoy-client/session-settings"
import { cachedGoalContext } from "@legion/pi-shared/goal-context"
import { z } from "zod"
import { readClaudeGoal } from "../src/claude-goal"
import { claudeProjectDirectory } from "../src/claude-session"
import { launchedArchitectIssue } from "../src/legion-pane"
import {
  awaitReader,
  leavesReadToReader,
  ReaderStamp,
  readerFiles,
  runReader,
} from "./detached-reader"
import { goalPromptMarker } from "./goal-prompt"

export const GOAL_REFRESH = "goal-refresh"
const GOAL_HOOK_BUDGET_MS = 18_000
const GoalInput = z.object({
  session_id: z.string().min(1),
  hook_event_name: z.enum(["SessionStart", "UserPromptSubmit"]),
  cwd: z.string().optional(),
})
const GoalReaderOutcome = ReaderStamp.extend({
  goal_started_at: z.number(),
  text: z.string().nullable(),
  goal_stale: z.boolean().optional(),
  reason: z.string().nullable().optional(),
})

export function goalReaderRequest(
  session: string,
  cwd: string,
  dispatchUrl: string,
  leaveTree: boolean,
) {
  const { lock, file } = readerFiles(session, GOAL_REFRESH)
  const since = performance.timeOrigin
  return {
    command: [Bun.main, GOAL_REFRESH, session, cwd, String(since + GOAL_HOOK_BUDGET_MS)],
    lock,
    file,
    schema: GoalReaderOutcome,
    dispatchUrl,
    leaveTree,
    since,
    by: GOAL_HOOK_BUDGET_MS,
    what: "the Dispatch goal context read",
    accepts: (outcome: z.infer<typeof GoalReaderOutcome>) => outcome.goal_started_at >= since,
  }
}

async function readHookGoal(
  session: string,
  cwd: string | undefined,
  issue: string | undefined,
  userAgent: string,
): Promise<{ readonly text: string; readonly stale: boolean } | undefined> {
  const directory = claudeProjectDirectory(
    { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
    cwd ?? process.cwd(),
  )
  const file = sessionConfigFile("claude", process.env)
  const { dispatch } = await sessionDispatchSettings(file, process.env, {
    cwd: directory,
    commands: "kept",
    session,
  })
  if (dispatch.enabled && !leavesReadToReader(dispatch)) {
    return readClaudeGoal(dispatch, session, userAgent, issue)
  }
  // The reader, not a cancellable hook, may refresh the device login.
  const url = dispatch.enabled
    ? dispatch.url
    : dispatch.error === null
      ? undefined
      : await sessionDispatchUrl(file, process.env, { cwd: directory })
  if (url === undefined) return undefined
  const waited = await awaitReader(goalReaderRequest(session, directory, url, dispatch.enabled))
  const failure = "reason" in waited ? waited.reason : (waited.outcome.reason ?? undefined)
  if (failure === undefined && "outcome" in waited && waited.outcome.text !== null) {
    return { text: waited.outcome.text, stale: waited.outcome.goal_stale ?? false }
  }
  if (failure === undefined) return undefined
  const context = cachedGoalContext({
    server: url,
    sessionId: session,
    ...(issue === undefined ? {} : { issue }),
    failure,
  })
  if (context === undefined) process.stderr.write(`envoy: ${failure}\n`)
  return context
}

export async function addGoalContext(text: string, userAgent: string): Promise<void> {
  try {
    const parsed = GoalInput.safeParse(JSON.parse(text))
    if (!parsed.success) return
    const { session_id: session, cwd, hook_event_name: event } = parsed.data
    const issue = await launchedArchitectIssue(process.env, session)
    if (event === "UserPromptSubmit" && issue === undefined) return
    const context = await readHookGoal(session, cwd, issue, userAgent)
    if (issue !== undefined) {
      const marker = goalPromptMarker(session)
      if (context?.stale === false) {
        rmSync(marker, { force: true })
      } else if (event === "SessionStart") {
        mkdirSync(dirname(marker), { recursive: true, mode: 0o700 })
        writeFileSync(marker, "", { mode: 0o600 })
      }
    }
    if (context !== undefined) {
      process.stdout.write(
        JSON.stringify({
          hookSpecificOutput: { hookEventName: event, additionalContext: context.text },
        }),
      )
    }
  } catch (error) {
    process.stderr.write(`envoy: Dispatch goal context was not added — ${messageFor(error)}\n`)
  }
}

export function refreshGoalContext(
  session: string,
  cwd: string,
  deadline: number,
  userAgent: string,
) {
  return runReader(GOAL_REFRESH, session, async () => {
    const file = sessionConfigFile("claude", process.env)
    if (file.path === null) return undefined
    const config = await readEnvoyConfig(file.path, process.env, { cwd })
    const dispatch = await dispatchSettings(process.env, config, { session })
    const issue = await launchedArchitectIssue(process.env, session)
    const started = performance.timeOrigin + performance.now()
    const remaining = Math.floor(deadline - started)
    const reason =
      remaining <= 0
        ? "the Dispatch goal context read reached its deadline"
        : dispatch.enabled
          ? undefined
          : (dispatch.error ?? undefined)
    const context =
      remaining > 0 && dispatch.enabled
        ? await readClaudeGoal(dispatch, session, userAgent, issue, AbortSignal.timeout(remaining))
        : undefined
    return {
      finished_at: Date.now(),
      goal_started_at: started,
      dispatch_url: dispatch.enabled
        ? dispatch.url
        : ((await configuredDispatchUrl(process.env, config)) ?? null),
      text: context?.text ?? null,
      goal_stale: context?.stale,
      reason,
    } satisfies z.infer<typeof GoalReaderOutcome>
  })
}
