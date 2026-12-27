import { createHash } from "node:crypto"
import { realpath, rm, stat } from "node:fs/promises"
import { dirname, isAbsolute, join, relative, resolve } from "node:path"
import { isStepRole } from "@legion/contracts"
import { holdSecret, scrub, scrubError } from "@legion/contracts/held-secrets"
import {
  LegionControllerRegisterResponse,
  LegionRegisterResponse,
} from "@legion/contracts/legion-api"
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
import { pluginBuildOf, type RoleClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { roleToolDescription } from "@legion/pi-shared/legion-role-descriptions"
import {
  executeRoleOp,
  legionToolRole,
  ROLE_OPERATIONS,
  roleOpSession,
  roleToolFields,
} from "@legion/pi-shared/legion-role-ops"
import { REGISTER_RETRY_BUDGET_MS } from "@legion/pi-shared/register-retry-budget"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { z } from "zod"
import pkg from "../../package.json" with { type: "json" }
import { writeAtomicStateFile } from "../session-state"
import { markVersionedUpdateAnswered } from "../update-answered-marker"
import { runCodexPhaseLifecycle } from "./codex-phase-lifecycle"
import { confirmCodexWait, prepareCodexWait, refuseCodexWait } from "./codex-phase-news"
import {
  CodexRoleBinding,
  CodexThreadMarker,
  codexRoleBindingPath,
  readCodexThreadMarker,
  readPrivateRoleState,
} from "./codex-role-binding"
import { codexWorkspaceJj, prepareWorkingCopy, WORKING_COPY_PARAMETERS } from "./codex-working-copy"

const BUILD = pluginBuildOf(pkg, import.meta.dir)
const BoundClaim = z.strictObject({
  marker: CodexThreadMarker,
  bootTokenHash: z.string(),
  registration: z.union([
    LegionRegisterResponse,
    LegionControllerRegisterResponse.extend({ role: z.literal("controller") }),
  ]),
})
const PREPARE_WORKING_COPY = "prepare_working_copy"

function roleTool(role: string) {
  const kind = legionToolRole(role)
  const hasWorkingCopy = kind !== "controller"
  const operations = [...ROLE_OPERATIONS[kind], ...(hasWorkingCopy ? [PREPARE_WORKING_COPY] : [])]
  return {
    operations,
    definition: {
      name: "legion",
      description:
        (hasWorkingCopy
          ? "Use prepare_working_copy to open your assigned branch and use the workspace it returns as your working directory. " +
            "Pass from when the task names a branch's starting revision, or base and merged_head when it names the merge a next change starts from.\n\n"
          : "") + roleToolDescription(kind, "envoy_publish"),
      inputSchema: z.toJSONSchema(
        z.object({
          op: z.enum(operations),
          ...roleToolFields(z, [kind]),
          ...(hasWorkingCopy ? WORKING_COPY_PARAMETERS : {}),
        }),
      ),
    },
  }
}

interface RoleConfig {
  readonly role: string
  readonly generation: number
  readonly home: string
  readonly markerFile: string
  readonly updateDirectory: string
  readonly bootTokenFile: string
  readonly claimFile: string
  readonly issue: string | undefined
  readonly daemon: LegionDaemonClient
}

function requiredEnv(name: string): string {
  const value = process.env[name]
  if (!value) throw new Error(`${name} is required to run the Codex Legion role`)
  return value
}

function roleConfig(): RoleConfig {
  const role = requiredEnv("LEGION_ROLE")
  if (role !== "controller" && !isStepRole(role)) {
    throw new Error(`LEGION_ROLE ${JSON.stringify(role)} is not a Legion role`)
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
    role,
    generation,
    home,
    markerFile,
    updateDirectory: `${markerFile}.update`,
    bootTokenFile,
    claimFile,
    issue: role === "controller" ? undefined : requiredEnv("LEGION_ISSUE"),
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
    registration.role !== config.role ||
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
): Promise<RoleClaimCapability> {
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
  const claim: RoleClaimCapability = {
    ...bound.registration,
    secret: holdSecret(bound.registration.secret),
    sessionID: marker.threadId,
  }
  if (
    binding.threadId !== marker.threadId ||
    binding.claimToken !== claim.claimToken ||
    bound.marker.threadId !== marker.threadId ||
    bound.marker.transcriptPath !== marker.transcriptPath ||
    bound.bootTokenHash !== bootTokenHash ||
    claim.generation !== config.generation ||
    claim.issue !== config.issue ||
    claim.role !== config.role
  ) {
    throw new Error("The ready Codex claim belongs to a different thread or launch")
  }
  return claim
}

async function threadDispatchClient(thread: string): Promise<DispatchClient | undefined> {
  const { dispatch } = await sessionDispatchSettings(
    sessionConfigFile("codex", process.env),
    process.env,
    { cwd: process.cwd(), session: thread },
  )
  const active = activeDispatchSettings(dispatch)
  return active === null
    ? undefined
    : new DispatchClient(active.url, active.credential, fetch, {
        userAgent: `codex-envoy/${BUILD.version}`,
      })
}

async function serveRole(config: RoleConfig): Promise<void> {
  const server = new Server(
    { name: "legion", version: BUILD.version },
    { capabilities: { tools: {} } },
  )
  const tool = roleTool(config.role)
  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools: [tool.definition] }))
  let waitDeclaration = Promise.resolve()
  server.setRequestHandler(CallToolRequestSchema, async (request, { signal }) => {
    if (request.params.name !== tool.definition.name) throw new Error("Unknown Legion tool")
    const args = request.params.arguments ?? {}
    const operation = tool.operations.find((offered) => offered === args["op"])
    if (operation === undefined) {
      throw new Error(`This operation is unavailable to the Codex ${config.role}`)
    }
    const claim = await authorizedClaim(config, request.params._meta?.["threadId"])
    const daemon = config.daemon
    const phaseSource = { home: config.home, ...claim }
    const declareWait: LegionDaemonClient["declareWait"] = async (wait) => {
      const sequence = await prepareCodexWait(phaseSource, wait)
      const answer = await daemon.declareWait(wait).catch(async (error: unknown) => {
        if (
          error instanceof LegionDaemonApiError &&
          error.refusalShape &&
          [400, 401, 403, 404, 409, 422].includes(error.status)
        )
          await refuseCodexWait(phaseSource, sequence)
        throw error
      })
      await confirmCodexWait(
        phaseSource,
        sequence,
        answer.wait.id,
        answer.wait.wakeAt ?? wait.wakeAt,
      )
      return answer
    }
    const env = process.env
    const roleDaemon = { ...daemon, declareWait }
    const jj = codexWorkspaceJj(env, signal)
    const execute = (): Promise<unknown> =>
      operation === PREPARE_WORKING_COPY && claim.issue !== undefined
        ? prepareWorkingCopy({ daemon: roleDaemon, claim, env, signal }, args)
        : executeRoleOp(
            {
              daemon: roleDaemon,
              session: roleOpSession(roleDaemon, claim),
              env,
              build: BUILD,
              handoffReport: paneHandoffReport(env, jj),
              branchHead: (step) => findPushedBranchHead({ env, step, jj }),
              dispatch: () => threadDispatchClient(claim.sessionID),
              restart: { signal },
            },
            args,
          )
    const running = operation === "declare_wait" ? waitDeclaration.then(execute) : execute()
    if (operation === "declare_wait") {
      waitDeclaration = running.then(
        () => undefined,
        () => undefined,
      )
    }
    const answer = await running.catch((error: unknown) => {
      throw scrubError(error)
    })
    if (operation === "ready_for_update") {
      try {
        await markVersionedUpdateAnswered(config.updateDirectory)
      } catch {
        process.stderr.write("legion: could not mark the Codex update acknowledgment locally\n")
      }
    }
    const text = typeof answer === "string" ? answer : JSON.stringify(answer)
    return { content: [{ type: "text" as const, text: scrub(text) }] }
  })
  await server.connect(new StdioServerTransport())
}

if (import.meta.main) {
  try {
    const command = process.argv.slice(2)
    const config = roleConfig()
    if (command.length === 0) await serveRole(config)
    else if (command.length === 1 && command[0] === "register") await registerRole(config)
    else if (command.length === 2 && command[0] === "lifecycle" && command[1] !== undefined) {
      const marker = await readCodexThreadMarker(config.markerFile)
      const claim = await authorizedClaim(config, marker.threadId)
      if (claim.issue === undefined) {
        throw new Error("The Codex phase lifecycle needs a claim on an issue")
      }
      const home = await privateRoleDirectory(config.home, "CODEX_HOME")
      await runCodexPhaseLifecycle({
        daemon: config.daemon,
        claim,
        executable: command[1],
        home,
        stateFile: join(home, `phase-${claim.sessionID}.json`),
        updateDirectory: config.updateDirectory,
      })
    } else throw new Error("usage: codex-role-server [register | lifecycle <Codex executable>]")
  } catch (error) {
    process.stderr.write(
      `legion: ${error instanceof Error ? error.message : "Codex role failed"}\n`,
    )
    process.exitCode = 1
  }
}
