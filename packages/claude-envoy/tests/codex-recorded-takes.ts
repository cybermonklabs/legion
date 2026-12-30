import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { readRecordedTakesFile } from "../src/recorded-takes"
import { recordedTakes as markedTakes } from "./recorded-takes"

export async function recordedTakes(
  stateDirectory: string,
  sessionId: string,
): Promise<ReadonlySet<string>> {
  return new Set([
    ...(await markedTakes(stateDirectory, sessionId)),
    ...(await readRecordedTakesFile(codexHostRecordsFile(stateDirectory, sessionId), sessionId)),
  ])
}
