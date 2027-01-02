import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host"
import {
  openSessionTransport,
  type RelayStart,
  type SessionTransport,
  type SessionTransportSetup,
} from "@legion/envoy-client/host/session-transport"
import type { ClaudeRecordRuntime } from "./claude-record-delivery"

export interface ClaudeSessionWaySetup
  extends Omit<SessionTransportSetup, "mail" | "save" | "sessionId" | "startRelay" | "view"> {
  readonly runtime: ClaudeRecordRuntime
  readonly isResumed: boolean
  readonly recordOf: (session: string) => Promise<OpenRecord | undefined>
  readonly startRelay: (given: RelayStart) => Promise<{ close(): Promise<void> }>
}

export interface ClaudeSessionWay {
  readonly sessionId: string
  readonly runtime: ClaudeRecordRuntime
  readonly transport: SessionTransport
  readonly started: Promise<void>
}

export function openClaudeSessionWay({
  runtime,
  isResumed,
  recordOf,
  startRelay,
  ...setup
}: ClaudeSessionWaySetup): ClaudeSessionWay {
  const { binding, held, hold, records } = runtime
  const { sessionId } = binding
  const transport = openSessionTransport({
    ...setup,
    sessionId,
    view: runtime.read,
    async save(payload) {
      await runtime.append([runtime.record("native-session", payload)])
    },
    mail: async () => ({
      binding,
      records,
      hold,
      held: held && { reporter: held, rowsInRecords: false },
      startsFirst: setup.replaces !== undefined || (!isResumed && (await runtime.isFirstStart())),
      isRecordNew: runtime.isRecordNew(),
      hasNoPast: runtime.hasNoPast(),
      recordOf,
    }),
    async startRelay(given) {
      const relay = await startRelay(given)
      return { ...relay, sendFrame: () => false, onOrder: () => undefined }
    },
  })
  return { sessionId, runtime, transport, started: transport.start() }
}
