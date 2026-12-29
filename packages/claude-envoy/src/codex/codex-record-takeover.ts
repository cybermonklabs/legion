import { messageFor } from "@legion/envoy-client/errors"
import type { Binding, HostRead, RecordView } from "@legion/envoy-client/host/records"
import { personIdentity, takeOverClaudeRecords } from "../claude-record-takeover"
import { readUserTurnState, userTurnStateFile } from "../user-turn-state"
import type { CodexHostRecords, CodexQueueRun } from "./codex-host-records"
import { codexInboxDirectory, sentRuns } from "./codex-inbox"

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
  const runs = (await Promise.all(inboxes.map(sentRuns))).flat()
  const { handled } = await readUserTurnState(userTurnStateFile(stateDirectory, sessionId))
  return runs
    .filter((run) => run.sessionId === undefined || run.sessionId === sessionId)
    .map(({ runId, at, digest, clientId, ...sent }): CodexQueueRun => {
      const run = {
        runId,
        at,
        digest,
        outcome: "not-known" as const,
        ...(clientId === undefined ? {} : { clientId }),
      }
      if (sent.identity !== undefined) return { ...run, identities: [sent.identity] }
      const { messageId } = sent
      const prefix = `${messageId}#`
      const takenAttempt = handled.find((key) => key.startsWith(prefix))
      const attempt = takenAttempt === undefined ? 1 : Number(takenAttempt.slice(prefix.length))
      return {
        ...run,
        legacy: true,
        identities: (["aside", "steer"] as const).map((mode) =>
          personIdentity(binding, messageId, attempt, mode),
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
      records: {
        ...records,
        listLegacyRows: (_posts, people) => records.listLegacyRows(runs, people),
        takenLines: (_posts, people) => records.takenLines(runs, people),
      },
    })
    if (opened.kind !== "found" || runs.length === 0) return opened
    const saved = await records.importRuns(runs)
    return saved.kind === "committed" ? await records.read(binding) : saved
  } catch (error) {
    return { kind: "unavailable", reason: messageFor(error) }
  }
}
