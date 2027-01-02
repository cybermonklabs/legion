import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host"
import {
  openSessionTransport,
  type SessionTransport,
  type SessionTransportSetup,
} from "@legion/envoy-client/host/session-transport"
import type { ClaudeRecordRuntime } from "./claude-record-delivery"

export interface ClaudeSessionWaySetup
  extends Omit<SessionTransportSetup, "mail" | "save" | "sessionId" | "view"> {
  readonly runtime: ClaudeRecordRuntime
  readonly cardsMoved?: Promise<void> | undefined
  readonly recordOf: (session: string) => Promise<OpenRecord | undefined>
}

export interface ClaudeSessionWay {
  readonly sessionId: string
  readonly runtime: ClaudeRecordRuntime
  readonly transport: SessionTransport
  readonly started: Promise<void>
}

export function openClaudeSessionWay({
  runtime,
  cardsMoved,
  recordOf,
  ...setup
}: ClaudeSessionWaySetup): ClaudeSessionWay {
  const { binding, held, hold, records, waits } = runtime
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
      waits,
      held: held && { reporter: held, rowsInRecords: false },
      startsFirst: setup.replaces !== undefined || (await runtime.isFirstStart()),
      recordOf,
      cardsMoved,
    }),
  })
  return { sessionId, runtime, transport, started: transport.start() }
}
