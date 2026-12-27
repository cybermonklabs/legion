import { messageFor } from "@legion/envoy-client/errors"
import type { Binding, HostRead, RecordView } from "@legion/envoy-client/host/records"
import { personIdentity, takeOverClaudeRecords } from "../claude-record-takeover"
import { readUserTurnState, userTurnStateFile } from "../user-turn-state"
import type { CodexHostRecords, CodexQueueRun } from "./codex-host-records"
import { codexInboxDirectory, legacyQueueRuns } from "./codex-inbox"
import { codexHostRecordsFile } from "./codex-thread-id"

export interface CodexTakeoverOptions {
  readonly binding: Binding
  readonly records: CodexHostRecords
  readonly stateDirectory: string
  readonly listenerTopics: () => Promise<readonly string[] | undefined>
}

async function earlierRuns(
  binding: Binding,
  stateDirectory: string,
): Promise<readonly CodexQueueRun[]> {
  const { sessionId } = binding
  const runs = await legacyQueueRuns(codexInboxDirectory(stateDirectory, sessionId))
  const { handled } = await readUserTurnState(userTurnStateFile(stateDirectory, sessionId))
  return runs
    .filter(({ take }) => take.sessionId === sessionId)
    .map(({ take, ...run }): CodexQueueRun => {
      const prefix = `${take.messageId}#`
      const attempts = handled.flatMap((key) =>
        key.startsWith(prefix) ? [Number(key.slice(prefix.length))] : [],
      )
      // The old list of attempts is bounded, so a run can outlive its own entry there.
      const known = attempts.length === 0 ? [1] : attempts
      return {
        ...run,
        outcome: "not-known",
        identities: known.flatMap((attempt) =>
          (["message", "comment"] as const).flatMap((resource) =>
            (["aside", "steer"] as const).map((mode) =>
              personIdentity(binding, take.messageId, attempt, mode, resource),
            ),
          ),
        ),
      }
    })
}

/**
 * Imports what an earlier release kept of the conversation, and what its rollouts already show.
 *
 * One look is enough for a fork too. Codex waits until the fork's own rollout holds its history, or
 * the reference to it, before it queues the SessionStart hook, and only that hook opens these records:
 * https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/core/src/session/session.rs#L2162-L2179
 */
export async function takeOverCodexRecords(
  options: CodexTakeoverOptions,
): Promise<HostRead<RecordView>> {
  const { binding, records, stateDirectory } = options
  try {
    const runs = await earlierRuns(binding, stateDirectory)
    const opened = await takeOverClaudeRecords({
      ...options,
      recordsFile: codexHostRecordsFile(stateDirectory, binding.sessionId),
    })
    if (opened.kind !== "found" || runs.length === 0) return opened
    // A row of these runs may still be unwritten, so the runs stay for a later look to match.
    const saved = await records.importRuns(runs)
    return saved.kind === "committed" ? await records.read(binding) : saved
  } catch (error) {
    return { kind: "unavailable", reason: messageFor(error) }
  }
}
