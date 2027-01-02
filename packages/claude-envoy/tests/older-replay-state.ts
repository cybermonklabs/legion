import type { ReplayStateFile } from "../src/replay-state"
import { writeAtomicStateFile } from "../src/session-state"

export const writeReplayState = (file: string, state: ReplayStateFile): Promise<void> =>
  writeAtomicStateFile(file, `${JSON.stringify(state)}\n`)
