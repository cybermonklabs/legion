import { createHash } from "node:crypto"
import { realpath, rm, stat } from "node:fs/promises"
import { dirname, isAbsolute, join, relative, resolve } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { holdSecret, scrub, scrubError } from "@legion/contracts/held-secrets"
import { LegionRegisterResponse } from "@legion/contracts/legion-api"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { readSecretFile } from "@legion/envoy-client/secret-file"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import {
  callReadyWithRetry,
  createLegionDaemonClient,
  LegionDaemonApiError,
  type LegionDaemonClient,
} from "@legion/pi-shared/daemon-client"
import { findPushedBranchHead, paneHandoffReport } from "@legion/pi-shared/handoff-record"
import { registerWhileDaemonStarts } from "@legion/pi-shared/legion-claim-core"
import {
  type ClaimCapability,
  executePhaseOp,
  phaseOpParameters,
  pluginBuildOf,
  PULL_REQUEST_REPORT_RULE,
  replayPendingTaskReports,
  taskReportWaitPublisher,
} from "@legion/pi-shared/legion-phase-ops"
import type { EnvoyPublish } from "@legion/pi-shared/phase-reminder"
import { REGISTER_RETRY_BUDGET_MS } from "@legion/pi-shared/register-retry-budget"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { z } from "zod"
import pkg from "../../package.json" with { type: "json" }
import { writeAtomicStateFile } from "../session-state"
import { markVersionedUpdateAnswered } from "../update-answered-marker"
import {
  codexEnvoyPublisher,
  REMIND_COMMAND,
  runCodexPhaseLifecycle,
  sendCodexReminder,
} from "./codex-phase-lifecycle"
import {
  confirmCodexWait,
  JOURNAL_PAUSE_MS,
  prepareCodexWait,
  refuseCodexWait,
} from "./codex-phase-news"
import {
  CodexRoleBinding,
  CodexThreadMarker,
  codexRoleBindingPath,
  readCodexThreadMarker,
  readPrivateRoleState,
} from "./codex-role-binding"
import { codexWorkspaceJj, prepareWorkingCopy, WORKING_COPY_PARAMETERS } from "./codex-working-copy"

const BUILD = pluginBuildOf(pkg, import.meta.dir)
const CLAIM_READY_POLL_MS = 1_000
const ROLE = "implementer"
const BoundClaim = z.strictObject({
  marker: CodexThreadMarker,
  bootTokenHash: z.string(),
  registration: LegionRegisterResponse,
})
const ImplementerOp = z.enum([
  "read_record",
  "prepare_working_copy",
  "handoff_complete",
  "request_backward_move",
  "ready_for_update",
  "declare_wait",
  "read_build",
  "report_defect",
])
const ToolOp = z.object({ op: ImplementerOp })
const ToolInput = ToolOp.extend({ ...phaseOpParameters(z), ...WORKING_COPY_PARAMETERS })
const tool = {
  name: "legion",
  description:
    "Perform a workflow operation for this Legion implementer. " +
    "Use read_record to read the daemon's issue record. " +
    "Use prepare_working_copy to open your assigned branch. Use the returned workspace when preparation succeeds. Follow the role's recovery instructions when it fails. " +
    "Pass from when the task names a branch's starting revision, or base and merged_head when it names the merge a next change starts from. " +
    "Call handoff_complete with a summary and the implementation report as JSON text after pushing the commit you name in head on the assigned branch. " +
    "Open or reuse a pull request only when the assignment calls for one. Give the exact pushed head and omit pull_request when the assignment calls only for a push. " +
    PULL_REQUEST_REPORT_RULE +
    "A refused completion moves nothing. " +
    "Follow its remedy and retry only when the response tells you to. If the response is lost, repeat the same call once. " +
    "Use request_backward_move to request an earlier phase of your own task. " +
    "Use declare_wait to tell the daemon what you are waiting on and when to wake you. " +
    "Use ready_for_update for the round named in the daemon's pod update message after pushing your work. " +
    "Use report_defect for a defect the daemon permits this claim to report, or read_build for the plugin and daemon contract versions.",
  inputSchema: z.toJSONSchema(ToolInput),
}

interface RoleConfig {
  readonly generation: number
  readonly home: string
  readonly markerFile: string
  readonly updateDirectory: string
  readonly bootTokenFile: string
  readonly claimFile: string
  readonly issue: string
  readonly daemon: LegionDaemonClient
}

function requiredEnv(name: string): string {
  const value = process.env[name]
  if (!value) throw new Error(`${name} is required to run the Codex Legion role`)
  return value
}

function roleConfig(): RoleConfig {
  if (process.env["LEGION_ROLE"] !== ROLE) {
    throw new Error("The Codex Legion role requires LEGION_ROLE=implementer")
  }
  const generation = Number(requiredEnv("LEGION_GENERATION"))
  if (!Number.isSafeInteger(generation) || generation < 1) {
    throw new Error("The Codex Legion role requires a positive LEGION_GENERATION")
  }
  const home = requiredEnv("CODEX_HOME")
  const markerFile = requiredEnv("LEGION_CODEX_THREAD_FILE")
  const bootTokenFile = requiredEnv("LEGION_BOOT_TOKEN_FILE")
  const claimFile = requiredEnv("LEGION_CODEX_CLAIM_FILE")
  if (![home, markerFile, bootTokenFile, claimFile].every(isAbsolute)) {
    throw new Error("CODEX_HOME and the Codex thread, claim and boot token paths must be absolute")
  }
  return {
    generation,
    home,
    markerFile,
    updateDirectory: `${markerFile}.update`,
    bootTokenFile,
    claimFile,
    issue: requiredEnv("LEGION_ISSUE"),
    daemon: createLegionDaemonClient(requiredEnv("LEGION_DAEMON_URL"), {
      pluginContract: BUILD.pluginContract,
    }),
  }
}

async function privateRoleDirectory(path: string, name: string): Promise<string> {
  const actual = await realpath(path)
  const info = await stat(actual)
  if (!info.isDirectory() || (info.mode & 0o777) !== 0o700 || info.uid !== process.getuid?.()) {
    throw new Error(`${name} must be a private directory owned by the worker`)
  }
  return actual
}

function transcriptWithin(home: string, transcriptPath: string): boolean {
  const inside = relative(join(home, "sessions"), transcriptPath)
  return inside !== ".." && !inside.startsWith("../") && !isAbsolute(inside)
}

async function registerRole(config: RoleConfig): Promise<void> {
  const marker = await readCodexThreadMarker(config.markerFile)
  const home = await privateRoleDirectory(config.home, "CODEX_HOME")
  await privateRoleDirectory(dirname(config.claimFile), "The Codex claim directory")
  const { threadId, transcriptPath } = marker
  if (
    !isAbsolute(transcriptPath) ||
    resolve(transcriptPath) !== transcriptPath ||
    !transcriptPath.endsWith(".jsonl") ||
    (!transcriptWithin(home, transcriptPath) && !transcriptWithin(config.home, transcriptPath))
  ) {
    throw new Error("The Codex thread marker does not name a transcript in CODEX_HOME/sessions")
  }
  const bootToken = await readSecretFile("LEGION_BOOT_TOKEN_FILE", config.bootTokenFile)
  const quiet = () => undefined
  const registration = await registerWhileDaemonStarts(
    {
      daemon: config.daemon,
      registration: {
        bootToken,
        sessionId: threadId,
        ompSessionFile: transcriptPath,
        agentId: threadId,
        pluginContract: BUILD.pluginContract,
      },
      log: quiet,
    },
    AbortSignal.timeout(REGISTER_RETRY_BUDGET_MS),
  ).catch(() => {
    throw new Error("The daemon did not register the native Codex thread")
  })
  if (
    registration.role !== ROLE ||
    registration.generation !== config.generation ||
    registration.issue !== config.issue
  ) {
    throw new Error("The daemon registered a claim for a different Codex worker launch")
  }

  const { claimToken, replaces, secret, generation } = registration
  const bindingFile = codexRoleBindingPath(config.markerFile)
  const bootTokenHash = createHash("sha256").update(bootToken).digest("hex")
  await writeAtomicStateFile(
    config.claimFile,
    JSON.stringify({ marker, bootTokenHash, registration }),
  )
  try {
    await callReadyWithRetry(
      "claims/ready",
      () => config.daemon.ready({ claimToken, sessionId: threadId, secret, generation }),
      { log: quiet },
    ).catch(() => {
      throw new Error("The daemon refused or did not acknowledge Codex claim readiness")
    })
    await writeAtomicStateFile(bindingFile, JSON.stringify({ threadId, claimToken, replaces }))
  } catch (error) {
    await rm(config.claimFile, { force: true })
    throw error
  }
}

async function authorizedClaim(
  config: RoleConfig,
  requestedThread: unknown,
): Promise<ClaimCapability> {
  const marker = await readCodexThreadMarker(config.markerFile)
  if (typeof requestedThread !== "string" || requestedThread !== marker.threadId) {
    throw new Error("The Legion tool is available only to the native parent thread")
  }
  let bound: z.output<typeof BoundClaim>
  let binding: z.output<typeof CodexRoleBinding>
  try {
    binding = CodexRoleBinding.parse(
      await readPrivateRoleState(codexRoleBindingPath(config.markerFile), "Codex role receipt"),
    )
    await privateRoleDirectory(dirname(config.claimFile), "The Codex claim directory")
    bound = BoundClaim.parse(await readPrivateRoleState(config.claimFile, "Codex claim"))
  } catch {
    throw new Error("The native Codex thread has no ready Legion claim")
  }
  const token = await readSecretFile("LEGION_BOOT_TOKEN_FILE", config.bootTokenFile)
  const bootTokenHash = createHash("sha256").update(token).digest("hex")
  const { registration } = bound
  if (
    binding.threadId !== marker.threadId ||
    binding.claimToken !== registration.claimToken ||
    bound.marker.threadId !== marker.threadId ||
    bound.marker.transcriptPath !== marker.transcriptPath ||
    bound.bootTokenHash !== bootTokenHash ||
    registration.generation !== config.generation ||
    registration.issue !== config.issue ||
    registration.role !== ROLE
  ) {
    throw new Error("The ready Codex claim belongs to a different thread or launch")
  }
  return { ...registration, secret: holdSecret(registration.secret), sessionID: marker.threadId }
}

async function roleDispatch(session: string): Promise<DispatchClient | undefined> {
  const env = process.env
  const settings = await sessionDispatchSettings(sessionConfigFile("codex", env), env, {
    cwd: process.cwd(),
    session,
  })
  const active = activeDispatchSettings(settings.dispatch)
  return active === null ? undefined : new DispatchClient(active.url, active.credential)
}

async function serveRole(config: RoleConfig): Promise<void> {
  const server = new Server(
    { name: "legion", version: BUILD.version },
    { capabilities: { tools: {} } },
  )
  const stopping = new AbortController()
  server.onclose = () => stopping.abort()
  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools: [tool] }))
  let waitDeclaration = Promise.resolve()
  let replayed = false
  const warn = (message: string): void => {
    process.stderr.write(`legion: ${scrub(message)}\n`)
  }
  const env = process.env
  const missing = ["ENVOY_URL", "LEGION_PROJECT"].filter((name) => !env[name])
  let warned = false
  const warnUnavailable = (reason: string): undefined => {
    if (!warned) {
      warned = true
      warn(`Task report wait notice could not be sent: ${reason}`)
    }
    return undefined
  }
  const publishWaitFor = (claim: ClaimCapability) => {
    let publish: EnvoyPublish | undefined
    return taskReportWaitPublisher(
      () => claim,
      env["LEGION_PROJECT"],
      async () => {
        if (missing.length > 0) return warnUnavailable(`missing ${missing.join(", ")}`)
        publish ??= await codexEnvoyPublisher(env, () => claim.sessionID, stopping.signal, warn)
        return publish ?? warnUnavailable("Envoy is disabled")
      },
      (input, signal) => config.daemon.owed(input, { signal }),
    )
  }
  const replayReports = (claim: ClaimCapability): void => {
    if (replayed) return
    replayed = true
    void replayPendingTaskReports({
      session: claim.sessionID,
      dispatch: () => roleDispatch(claim.sessionID),
      publishWait: publishWaitFor(claim),
      signal: stopping.signal,
      warn,
    })
  }
  server.setRequestHandler(CallToolRequestSchema, async (request, { signal }) => {
    if (request.params.name !== tool.name) throw new Error("Unknown Legion tool")
    const operation = ToolOp.safeParse(request.params.arguments)
    if (!operation.success) {
      throw new Error("This operation is unavailable to the Codex implementer")
    }
    const claim = await authorizedClaim(config, request.params._meta?.["threadId"])
    replayReports(claim)
    const daemon = config.daemon
    const cancelled = AbortSignal.any([signal, stopping.signal])
    const untilCancelled = { home: config.home, ...claim, retryLockedUntil: cancelled }
    const untilStopped = { ...untilCancelled, retryLockedUntil: stopping.signal }
    const declareWait: LegionDaemonClient["declareWait"] = async (wait) => {
      const sequence = await prepareCodexWait(untilCancelled, wait)
      await delay(JOURNAL_PAUSE_MS)
      if (cancelled.aborted) {
        await refuseCodexWait(untilStopped, sequence)
        cancelled.throwIfAborted()
      }
      const answer = await daemon.declareWait(wait).catch(async (error: unknown) => {
        if (
          error instanceof LegionDaemonApiError &&
          error.refusalShape &&
          [400, 401, 403, 404, 409, 422].includes(error.status)
        )
          await refuseCodexWait(untilStopped, sequence)
        throw error
      })
      await confirmCodexWait(
        untilStopped,
        sequence,
        answer.wait.id,
        answer.wait.wakeAt ?? wait.wakeAt,
      )
      return answer
    }
    const runtime = { daemon: { ...daemon, declareWait }, claim, env: process.env, signal }
    const jj = codexWorkspaceJj(process.env, signal)
    const args = request.params.arguments
    const execute = () =>
      operation.data.op === "prepare_working_copy"
        ? prepareWorkingCopy(runtime, args)
        : executePhaseOp(
            {
              ...runtime,
              build: BUILD,
              handoffReport: paneHandoffReport(process.env, jj),
              branchHead: (step) => findPushedBranchHead({ env: process.env, step, jj }),
              dispatch: () => roleDispatch(claim.sessionID),
              publishWait: publishWaitFor(claim),
              restart: { signal },
            },
            args,
          )
    const running = operation.data.op === "declare_wait" ? waitDeclaration.then(execute) : execute()
    if (operation.data.op === "declare_wait") {
      waitDeclaration = running.then(
        () => undefined,
        () => undefined,
      )
    }
    const answer = await running.catch((error: unknown) => {
      throw scrubError(error)
    })
    if (operation.data.op === "ready_for_update") {
      try {
        await markVersionedUpdateAnswered(config.updateDirectory)
      } catch {
        process.stderr.write("legion: could not mark the Codex update acknowledgment locally\n")
      }
    }
    return { content: [{ type: "text" as const, text: scrub(JSON.stringify(answer)) }] }
  })
  await server.connect(new StdioServerTransport())
  process.stdin.once("end", () => stopping.abort())
  while (!replayed && !stopping.signal.aborted) {
    try {
      const { threadId } = await readCodexThreadMarker(config.markerFile)
      replayReports(await authorizedClaim(config, threadId))
    } catch {
      await delay(CLAIM_READY_POLL_MS, undefined, { signal: stopping.signal }).catch(
        () => undefined,
      )
    }
  }
}

async function runCommand(command: readonly string[]): Promise<void> {
  const [name, threadId, clientId, text] = command
  if (name === REMIND_COMMAND && threadId && clientId && text) {
    return sendCodexReminder(threadId, clientId, text)
  }
  const config = roleConfig()
  if (command.length === 0) await serveRole(config)
  else if (command.length === 1 && command[0] === "register") await registerRole(config)
  else if (command.length === 2 && command[0] === "lifecycle") {
    const marker = await readCodexThreadMarker(config.markerFile)
    const claim = await authorizedClaim(config, marker.threadId)
    const home = await privateRoleDirectory(config.home, "CODEX_HOME")
    await runCodexPhaseLifecycle({
      entry: import.meta.path,
      daemon: config.daemon,
      claim,
      home,
      stateFile: join(home, `phase-${claim.sessionID}.json`),
      updateDirectory: config.updateDirectory,
    })
  } else throw new Error("usage: codex-role-server [register | lifecycle <Codex executable>]")
}

if (import.meta.main) {
  try {
    await runCommand(process.argv.slice(2))
  } catch (error) {
    process.stderr.write(
      `legion: ${error instanceof Error ? error.message : "Codex role failed"}\n`,
    )
    process.exitCode = 1
  }
}
