import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import { messageFor } from "@legion/envoy-client/errors"
import {
  PROGRAM_SOCKET_VAR,
  type ProgramBeside,
  programBesideAt,
  registryBeside,
} from "@legion/envoy-client/host/program-beside"
import { type ConversationState, createLauncherClient } from "@legion/envoy-client/launcher-client"
import { readSecretFile } from "@legion/envoy-client/secret-file"
import { type SessionConfigFile, sessionSettings } from "@legion/envoy-client/session-settings"
import { refusingEmptyTopics } from "@legion/envoy-client/stream-topics"
import { EnvoyToolOperation, envoyToolSpecs } from "@legion/envoy-client/tool-contract"
import {
  createEnvoyClient,
  expandSubscriptionTopics,
  newClientInstanceID,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport"
import { configuredValue } from "../claude-session"
import { type ChannelToolRuntime, executeEnvoyTool, parseArguments } from "../envoy-channel-server"
import { inboundOffChannelSession } from "../envoy-off"
import { type LegionPane, logLegion, paneDaemonClient, startLegionClaim } from "../legion-claim"
import { procStat, SessionIdentity } from "../session-identity"
import { sessionTitle } from "../session-title"
import { beginStop } from "./codex-process-reads"
import { codexHome, commandLine } from "./codex-session-record"

export type CodexLauncherTools = (name: string, args: unknown) => Promise<unknown>

type OpenConversation = Extract<ConversationState, { state: "open" }>

interface AgentProcess {
  readonly pid: number
  readonly parent: number
  readonly started: string
}

const ADAPTER_PROGRAM = "/codex-acp/dist/index.js"

function runningProcess(pid: number): AgentProcess | undefined {
  const stat = procStat(pid)
  const started = stat?.[19]
  if (stat === undefined || started === undefined || stat[0] === "Z") return undefined
  return { pid, parent: Number(stat[1]), started }
}

function runsAdapter(pid: number): boolean {
  const command = commandLine(pid)
  return (
    command !== undefined &&
    "argv" in command &&
    command.argv[1]?.endsWith(ADAPTER_PROGRAM) === true
  )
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

async function executeBesideProgram(
  program: ProgramBeside,
  runtime: ChannelToolRuntime,
  name: string,
  input: unknown,
  signal: AbortSignal,
): Promise<unknown> {
  const spec = envoyToolSpecs.find((candidate) => candidate.name === name)
  switch (spec?.operation) {
    case EnvoyToolOperation.subscribe: {
      const { named, refusals } = refusingEmptyTopics(parseArguments(spec, input).topics)
      const answer = await program.subscribe(expandSubscriptionTopics(named), signal)
      return { ...answer, warnings: [...refusals, ...answer.warnings] }
    }
    case EnvoyToolOperation.unsubscribe: {
      const { topics } = parseArguments(spec, input)
      return await program.unsubscribe(topics && expandSubscriptionTopics(topics), signal)
    }
    case EnvoyToolOperation.listInterests: {
      parseArguments(spec, input)
      const { session, topics, ...row } = await program.session(signal)
      return {
        session_id: session,
        ...row,
        topics: topics.map(({ topic }) => topic),
        interests: topics,
      }
    }
    case EnvoyToolOperation.inbox:
      parseArguments(spec, input)
      return await program.inbox(signal)
    case EnvoyToolOperation.setRole: {
      const { role } = parseArguments(spec, input)
      return { role, ...(await program.takeRole(role, signal)) }
    }
    default:
      return await executeEnvoyTool(runtime, name, input)
  }
}

export function startCodexLauncherAgent(options: {
  readonly socketPath: string
  readonly endAgent: () => void
  readonly configFile: SessionConfigFile
  readonly stateDirectory: string
  readonly signal: AbortSignal
  readonly warn: (text: string) => void
}): CodexLauncherTools {
  const { configFile, endAgent, signal, stateDirectory, warn } = options
  const env = process.env
  const program = programBesideAt(configuredValue(env[PROGRAM_SOCKET_VAR]) ?? "")
  let notReady = "the launcher has not opened the conversation"
  let runtime: ChannelToolRuntime | undefined

  const openConversation = async (): Promise<OpenConversation> => {
    const opened = Promise.withResolvers<OpenConversation>()
    const launcher = createLauncherClient({
      socketPath: options.socketPath,
      signal,
      onError: (error) => warn(messageFor(error)),
    })
    launcher.watchConversation((state) => {
      if (state.state === "open") opened.resolve(state)
    })
    const conversation = await opened.promise
    launcher.destroy()
    return conversation
  }

  const start = async (): Promise<void> => {
    const { conversation, cwd } = await openConversation()
    notReady = "the agent's session is starting"
    const agent = await legionAgent(env)
    const identity = new SessionIdentity(conversation, cwd)
    const { envoy, notice } = await sessionSettings(configFile, env, {
      cwd,
      nats: false,
      session: conversation,
    })
    if (notice !== null) warn(notice)
    if (!envoy.enabled) throw new Error(`Envoy is off: ${envoy.error ?? envoy.notice}`)
    const title = await sessionTitle({ ENVOY_SESSION_TITLE: env["ENVOY_SESSION_TITLE"] }, cwd)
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
      client: registryBeside(program, () => conversation),
      clientInstanceID,
      session,
      signal,
      log: logLegion,
      stop: endAgent,
      onFirstTurn: (claim) => claim(),
    })
  }

  void start().catch((error: unknown) => {
    if (signal.aborted) return
    notReady = messageFor(error)
    logLegion(`${notReady}; stopping the agent so the daemon launches it again`)
    endAgent()
  })
  return async (name, args) => {
    if (runtime === undefined) throw new Error(`Envoy is not ready: ${notReady}`)
    return await executeBesideProgram(program, runtime, name, args, signal)
  }
}
