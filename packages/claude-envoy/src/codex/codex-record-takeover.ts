import { messageFor } from "@legion/envoy-client/errors"
import type { Binding, HostRead, RecordView } from "@legion/envoy-client/host/records"
import { personIdentity, takeOverClaudeRecords } from "../claude-record-takeover"
import { firstAttempts, readUserTurnState, userTurnStateFile } from "../user-turn-state"
import type { CodexHostRecords, CodexQueueRun } from "./codex-host-records"
import { codexInboxDirectory, sentRuns } from "./codex-inbox"
import type { CodexSourceReads } from "./codex-source-reads"

export interface CodexTakeoverOptions {
  readonly binding: Binding
  readonly records: CodexHostRecords
  readonly stateDirectory: string
  readonly listenerTopics: () => Promise<readonly string[] | undefined>
}

async function earlierRuns(
  binding: Binding,
  threads: readonly string[],
  sources: readonly string[],
  stateDirectory: string,
  { read }: CodexSourceReads,
): Promise<readonly CodexQueueRun[]> {
  const { sessionId } = binding
  const { handled } = await readUserTurnState(userTurnStateFile(stateDirectory, sessionId))
  const firstAttempt = firstAttempts(handled)
  const runsOf = async (thread: string, session: string): Promise<readonly CodexQueueRun[]> =>
    (await sentRuns(codexInboxDirectory(stateDirectory, thread))).map(
      ({ runId, at, digest, clientId, ...sent }) => {
        const run = {
          runId,
          at,
          digest,
          outcome: "not-known" as const,
          ...(clientId === undefined ? {} : { clientId }),
        }
        if (sent.identity !== undefined) return { ...run, identities: [sent.identity] }
        const recipient = { ...binding, sessionId: sent.sessionId ?? session }
        const { messageId } = sent
        const known = recipient.sessionId === sessionId ? firstAttempt.get(messageId) : undefined
        return {
          ...run,
          legacy: true,
          identities: (["aside", "steer"] as const).map((mode) =>
            personIdentity(recipient, messageId, known ?? 1, mode),
          ),
        }
      },
    )
  const runs = await Promise.all([
    ...threads.map((thread) => runsOf(thread, sessionId)),
    ...sources.map(
      async (source) =>
        (await read(`the queue history of Codex thread ${source}`, () => runsOf(source, source))) ??
        [],
    ),
  ])
  return runs.flat()
}

export async function takeOverCodexRecords(
  options: CodexTakeoverOptions,
): Promise<HostRead<RecordView>> {
  const { binding, records, stateDirectory } = options
  try {
    const threads = await records.nameThread()
    if (threads.kind !== "found") return threads
    const sources = await records.sourceThreads()
    const runs = await earlierRuns(
      binding,
      threads.value,
      sources,
      stateDirectory,
      records.sourceReads,
    )
    const opened = await takeOverClaudeRecords({
      ...options,
      records: {
        ...records,
        listLegacyRows: async (_posts, people) => {
          const found = await records.listLegacyRows(runs, people)
          if (found.kind !== "found" || sources.length === 0) return found
          const value = found.value.map(({ markedAt: _, ...row }) => row)
          return { kind: "found", value }
        },
        takenLines: (_posts, people) => records.takenLines(runs, people),
      },
    })
    const own = runs.filter(({ identities }) =>
      identities.every(({ sessionId }) => sessionId === binding.sessionId),
    )
    if (opened.kind !== "found" || own.length === 0) return opened
    const saved = await records.importRuns(own)
    return saved.kind === "committed" ? await records.read(binding) : saved
  } catch (error) {
    return { kind: "unavailable", reason: messageFor(error) }
  }
}
