import { existsSync } from "node:fs"
import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host"
import { hostFileSteps } from "../host-file-records"
import {
  type CodexHostRecords,
  type CodexHostRecordsOptions,
  codexHostRecordsFile,
  createCodexHostRecords,
  inputsIn,
} from "./codex-host-records"

export interface CodexLeftRecords {
  of(sessionId: string): Promise<OpenRecord | undefined>
  latestTurn: CodexHostRecords["latestTurn"]
  close(): Promise<void>
}

export function codexLeftRecords(
  options: Pick<CodexHostRecordsOptions, "stateDirectory"> & {
    readonly codexHome: () => string
  },
): CodexLeftRecords {
  const { codexHome, stateDirectory } = options
  const steps = hostFileSteps()
  const opened = new Map<string, CodexHostRecords>()
  const storeOf = (sessionId: string): CodexHostRecords => {
    const store =
      opened.get(sessionId) ??
      createCodexHostRecords({
        binding: { sessionId, journalId: sessionId },
        codexHome: codexHome(),
        stateDirectory,
        steps,
        isOnlyRead: true,
      })
    opened.set(sessionId, store)
    return store
  }
  return {
    latestTurn: (sessionId) => storeOf(sessionId).latestTurn(sessionId),
    async of(sessionId) {
      if (!existsSync(codexHostRecordsFile(stateDirectory, sessionId))) return undefined
      const binding = { sessionId, journalId: sessionId }
      const store = storeOf(sessionId)
      const records: OpenRecord["records"] = {
        ...store,
        async read(address) {
          const read = await store.read(address)
          if (read.kind !== "found") return read
          const queued = inputsIn(read.value).map(({ identity }) => identity)
          return {
            kind: "found",
            value: { ...read.value, handOvers: [...read.value.handOvers, ...queued] },
          }
        },
      }
      return { binding, records }
    },
    async close() {
      await Promise.all([...opened.values()].map((store) => store.close()))
    },
  }
}
