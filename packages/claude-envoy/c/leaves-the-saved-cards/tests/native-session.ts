import { legacyAgentSubject } from "@legion/contracts"
import { createEnvoyClient, type EnvoyClient } from "@legion/envoy-client/transport"
import { until } from "@legion/test-fixtures/wait"
import { executeEnvoyTool } from "../src/envoy-channel-server"
import { type FakeClient, recordingClient } from "./channel-session-harness"
import { StandInEnvoy } from "./stand-in-envoy"
import { type ClaudeProcess, claudeProcess, Machine, SESSION } from "./stopped-session"

const MOST_LOOKS = 1_000

export async function lastLook<T>(
  what: string,
  look: () => T | Promise<T>,
  isThere: (seen: T) => boolean,
): Promise<T> {
  let seen = await look()
  let looks = 1
  await until(`${what}, or look ${MOST_LOOKS}`, async () => {
    if (isThere(seen) || looks === MOST_LOOKS) return true
    seen = await look()
    looks += 1
    return false
  })
  return seen
}

export const wordsOf = (name: string): string => `the words of ${name}`

export const agentMail = (name: string, fields: object = {}): string =>
  JSON.stringify({
    source: "agent",
    source_session: "sender",
    source_event_id: name,
    event_id: name,
    dedupe_key: name,
    trace_id: name,
    topic: legacyAgentSubject(SESSION),
    issued_at: Date.now(),
    payload_summary: wordsOf(name),
    ...fields,
  })

export interface NativeRun {
  readonly envoy: StandInEnvoy
  readonly machine: Machine
  readonly process: ClaudeProcess
}

export async function startSession(
  options: {
    readonly envoy?: StandInEnvoy
    readonly machine?: Machine
    readonly client?: Partial<FakeClient>
    readonly heartbeatMs?: number
  } = {},
): Promise<NativeRun> {
  const envoy = options.envoy ?? new StandInEnvoy()
  const machine = options.machine ?? (await new Machine().create())
  const process = await claudeProcess("a terminal", machine, {
    native: envoy.options,
    ...(options.client === undefined ? {} : { client: options.client }),
    ...(options.heartbeatMs === undefined ? {} : { heartbeatMs: options.heartbeatMs }),
  })
  return { envoy, machine, process }
}

export async function startNative(
  options: Parameters<typeof startSession>[0] = {},
): Promise<NativeRun> {
  const run = await startSession(options)
  await until("the native path to open", () => run.envoy.libraries.length > 0)
  return run
}

export function tool(
  { process }: NativeRun,
  name: string,
  input: object,
  client: FakeClient = recordingClient([]),
): Promise<unknown> {
  const unused = createEnvoyClient({ baseUrl: "http://127.0.0.1:9", fetch })
  return executeEnvoyTool(
    {
      identity: process.identity,
      client: { ...unused, ...client } satisfies EnvoyClient,
      session: process.session,
      clientInstanceID: "process-1",
    },
    name,
    input,
  )
}
