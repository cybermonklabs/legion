import { messageFor } from "@legion/envoy-client/errors"
import type { Binding, HostRead, RecordView } from "@legion/envoy-client/host/records"
import { personIdentity, takeOverClaudeRecords } from "../claude-record-takeover"
import { readUserTurnState, userTurnStateFile } from "../user-turn-state"
import type { CodexHostRecords, CodexQueueRun } from "./codex-host-records"
import { codexInboxDirectory, legacyQueueRuns } from "./codex-inbox"

export interface CodexTakeoverOptions {
  readonly binding: Binding
  readonly records: CodexHostRecords
  readonly stateDirectory: string
  readonly listenerTopics: () => Promise<readonly string[] | undefined>
}

async function earlierRuns(
  binding: Binding,
  threads: readonly string[],
  stateDirectory: string,
): Promise<readonly CodexQueueRun[]> {
  const { sessionId } = binding
  const inboxes = threads.map((thread) => codexInboxDirectory(stateDirectory, thread))
  const runs = (await Promise.all(inboxes.map(legacyQueueRuns))).flat()
  const { handled } = await readUserTurnState(userTurnStateFile(stateDirectory, sessionId))
  return runs
    .filter((run) => run.sessionId === undefined || run.sessionId === sessionId)
    .map(({ messageId, sessionId: _taker, ...run }): CodexQueueRun => {
      const prefix = `${messageId}#`
      const attempts = handled.flatMap((key) =>
        key.startsWith(prefix) ? [Number(key.slice(prefix.length))] : [],
      )
      const known = attempts.length === 0 ? [1] : attempts
      return {
        ...run,
        outcome: "not-known",
        identities: known.flatMap((attempt) =>
          (["message", "comment"] as const).flatMap((resource) =>
            (["aside", "steer"] as const).map((mode) =>
              personIdentity(binding, messageId, attempt, mode, resource),
            ),
          ),
        ),
      }
    })
}

export async function takeOverCodexRecords(
  options: CodexTakeoverOptions,
): Promise<HostRead<RecordView>> {
  const { binding, records, stateDirectory } = options
  try {
    const threads = await records.nameThread()
    if (threads.kind !== "found") return threads
    const runs = await earlierRuns(binding, threads.value, stateDirectory)
    const opened = await takeOverClaudeRecords({
      ...options,
      records: { ...records, listLegacyRows: () => records.listLegacyRows(runs) },
    })
    if (opened.kind !== "found" || runs.length === 0) return opened
    const saved = await records.importRuns(runs)
    return saved.kind === "committed" ? await records.read(binding) : saved
  } catch (error) {
    return { kind: "unavailable", reason: messageFor(error) }
  }
}
