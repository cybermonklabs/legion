import { readFileSync } from "node:fs"
import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import { messageFor } from "@legion/envoy-client/errors"
import { type ConversationState, createLauncherClient } from "@legion/envoy-client/launcher-client"
import { readSecretFile } from "@legion/envoy-client/secret-file"
import { type SessionConfigFile, sessionSettings } from "@legion/envoy-client/session-settings"
import {
  createEnvoyClient,
  newClientInstanceID,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport"
import { configuredValue } from "../claude-session"
import { type ChannelToolRuntime, executeEnvoyTool } from "../envoy-channel-server"
import { inboundOffChannelSession } from "../envoy-off"
import { type LegionPane, logLegion, paneDaemonClient, startLegionClaim } from "../legion-claim"
import { SessionIdentity } from "../session-identity"
import { sessionTitle } from "../session-title"
import { beginStop } from "./codex-process-reads"
import { codexHome } from "./codex-session-record"

export interface CodexLauncherAgent {
  readonly done: Promise<void>
  readonly call: (name: string, args: unknown) => Promise<unknown>
}

type OpenConversation = Extract<ConversationState, { state: "open" }>

interface AgentProcess {
  readonly pid: number
  readonly parent: number
  readonly started: string
}

const ADAPTER_PROGRAM = "/codex-acp/dist/index.js"

function runningProcess(pid: number): AgentProcess | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8")
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ")
    const started = fields[19]
    if (fields[0] === "Z" || started === undefined) return undefined
    return { pid, parent: Number(fields[1]), started }
  } catch {
    return undefined
  }
}

function runsAdapter(pid: number): boolean {
  try {
    const program = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0")[1]
    return program?.endsWith(ADAPTER_PROGRAM) === true
  } catch {
    return false
  }
}

function endProcess({ pid, started }: AgentProcess): boolean {
  if (runningProcess(pid)?.started !== started) return false
  try {
    process.kill(pid, "SIGTERM")
    return true
  } catch {
    return false
  }
}

export function agentEnd(codexPid: number): () => void {
  const codex = runningProcess(codexPid)
  const adapter =
    codex !== undefined && runsAdapter(codex.parent) ? runningProcess(codex.parent) : undefined
  const known = codex === undefined || adapter === undefined ? [] : [adapter, codex]
  return () => {
    known.some(endProcess)
    void beginStop()
  }
}

async function legionAgent(env: NodeJS.ProcessEnv): Promise<LegionPane | undefined> {
  const pointer = configuredValue(env["LEGION_BOOT_TOKEN_FILE"])
  if (pointer === undefined) return undefined
  const daemonUrl = configuredValue(env["LEGION_DAEMON_URL"])
  if (daemonUrl === undefined) {
    throw new Error("LEGION_DAEMON_URL is required for Legion: the agent carries a boot token")
  }
  return {
    daemonUrl,
    bootToken: await readSecretFile("LEGION_BOOT_TOKEN_FILE", pointer),
    configDir: codexHome(env),
    launcherSaves: false,
  }
}

export function startCodexLauncherAgent(options: {
  readonly socketPath: string
  readonly endAgent: () => void
  readonly configFile: SessionConfigFile
  readonly stateDirectory: string
  readonly signal: AbortSignal
  readonly warn: (text: string) => void
}): CodexLauncherAgent {
  const { configFile, endAgent, signal, stateDirectory, warn } = options
  const env = process.env
  const opened = Promise.withResolvers<OpenConversation>()
  const firstTurn = Promise.withResolvers<void>()
  let notReady = "the launcher has not opened the conversation"
  let runtime: ChannelToolRuntime | undefined
  const launcher = createLauncherClient({
    socketPath: options.socketPath,
    signal,
    onError: (error) => warn(messageFor(error)),
  })
  launcher.watchConversation((state) => {
    if (state.state !== "open") return
    opened.resolve(state)
    if (state.turn !== undefined || state.ended !== undefined) firstTurn.resolve()
  })

  let said = ""
  const log = (line: string): void => {
    said = line
    logLegion(line)
  }
  const end = (): void => void launcher.ending(said).finally(endAgent)

  const start = async ({ conversation, cwd }: OpenConversation): Promise<void> => {
    notReady = "the agent's session is starting"
    const agent = await legionAgent(env)
    const identity = new SessionIdentity(conversation, cwd)
    const { envoy, notice } = await sessionSettings(configFile, env, { cwd, session: conversation })
    if (notice !== null) warn(notice)
    if (!envoy.enabled) throw new Error(`Envoy is off: ${envoy.error ?? envoy.notice}`)
    const title = await sessionTitle(
      { ENVOY_SESSION_TITLE: env["ENVOY_SESSION_TITLE"], TMUX: undefined, TMUX_PANE: undefined },
      cwd,
    )
    writeSessionTitle(dispatchSessionDirectory(env, conversation), title(conversation))
    const client = createEnvoyClient({
      baseUrl: envoy.url,
      credential: envoy.credential,
      noCredential: envoy.noCredential,
      fetch: globalThis.fetch,
      withoutCredential: withoutCredentialOncePerSession(
        (line) => warn(`dispatch: ${line}`),
        () => conversation,
      ),
      stopping: () => signal.aborted,
    })
    const session = inboundOffChannelSession({
      identity,
      stateDirectory,
      why: "Envoy's program beside this agent receives its messages",
      stopping: () => signal.aborted,
    })
    const clientInstanceID = newClientInstanceID()
    runtime = { identity, client, session, clientInstanceID }
    if (agent === undefined) return
    startLegionClaim({
      pane: agent,
      sessionID: conversation,
      daemon: paneDaemonClient(agent.daemonUrl),
      client,
      clientInstanceID,
      session,
      signal,
      log,
      stop: end,
      programRegisters: true,
      onFirstTurn: (claim) => void firstTurn.promise.then(claim),
    })
  }

  const aborted = Promise.withResolvers<void>()
  signal.addEventListener("abort", () => aborted.resolve(), { once: true })
  if (signal.aborted) aborted.resolve()
  void opened.promise.then(start).catch((error: unknown) => {
    if (signal.aborted) return
    notReady = messageFor(error)
    log(`${notReady}; stopping the agent so the daemon launches it again`)
    end()
  })
  return {
    done: aborted.promise,
    async call(name, args) {
      if (runtime === undefined) throw new Error(`Envoy is not ready: ${notReady}`)
      return await executeEnvoyTool(runtime, name, args)
    },
  }
}
