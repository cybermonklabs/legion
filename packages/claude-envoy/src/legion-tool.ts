import { DAEMON_RESTART_BUDGET_MS } from "@legion/contracts/daemon-wait"
import { messageFor } from "@legion/envoy-client/errors"
import type { DaemonRestartRetry, LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import {
  type ClaimCapability,
  executePhaseOp,
  legionToolDescription,
  PHASE_OP_SENTENCES,
  PHASE_OPS,
  type PhaseOpRuntime,
  phaseOpParameters,
  pluginBuildOf,
} from "@legion/pi-shared/legion-phase-ops"
import { z } from "zod"
import pkg from "../package.json" with { type: "json" }
import { markUpdateAnswered } from "./update-answered-marker"

/** This plugin's own build, which `read_build` answers with: the manifest of the module this
 * process loaded, never a path read anywhere else. In a pod a Claude Code role installs no plugin
 * (the daemon's `NoPluginInstall`) and loads its image's own claude-envoy, so a relaunch keeps
 * this build and only the update round over the pod brings another. It is an Oh My Pi role's
 * relaunch that installs its plugin pair fresh under the role's state home. Its contract is
 * `daemonContract`'s, read as the module loads. */
const BUILD = pluginBuildOf(pkg, import.meta.dir)

/** The tool's name: Claude Code shows it as `mcp__legion__legion`, under the pane's one server. */
export const LEGION_TOOL_NAME = "legion"

/** The tool as `tools/list` declares it: one object schema, `op` choosing one of the phase ops
 * (`@legion/pi-shared/legion-phase-ops`), the operations a phase worker gets, `report_defect` and
 * `submit_review` among them. */
export function legionToolDefinition() {
  return {
    name: LEGION_TOOL_NAME,
    description: legionToolDescription({
      envoyPublish: "mcp__legion__envoy_publish",
      before: PHASE_OP_SENTENCES.readRecord + PHASE_OP_SENTENCES.readReleaseRecords,
      after:
        PHASE_OP_SENTENCES.requestBackwardMove +
        PHASE_OP_SENTENCES.reportDefect +
        PHASE_OP_SENTENCES.submitReview +
        PHASE_OP_SENTENCES.readBuild,
    }),
    inputSchema: z.toJSONSchema(z.object({ op: z.enum(PHASE_OPS), ...phaseOpParameters(z) })),
  }
}

export interface LegionToolRuntime {
  readonly daemon: LegionDaemonClient
  /** The pane's registered claim, or undefined while its boot is still registering. */
  readonly claim: () => ClaimCapability | undefined
  readonly env?: PhaseOpRuntime["env"]
  /** The daemon supplies the completion phase (`completionPhase`), and a record that names none is
   * refused; the delivered task supplies its working copy. A rated completion with no verdict
   * whose record says the claim serves a retro of no phase (`completionRetroReport`) asks it
   * nothing. */
  readonly handoffReport: PhaseOpRuntime["handoffReport"]
  readonly branchHead: PhaseOpRuntime["branchHead"]
  readonly onWaitDeclared?: (id: string) => void | Promise<void>
  readonly restart?: Omit<DaemonRestartRetry, "signal" | "toolCallId">
}

/** Runs one call of the `legion` tool and answers its JSON result; a refusal throws its reason.
 * `signal`, the MCP request's cancellation, ends a `handoff_complete` waiting out a daemon
 * restart. */
export async function executeLegionTool(
  runtime: LegionToolRuntime,
  input: unknown,
  signal?: AbortSignal,
  toolCallId?: string,
): Promise<unknown> {
  const claim = runtime.claim()
  if (claim === undefined) {
    throw new Error(
      "this session has no Legion claim yet: the pane registers with the daemon once its first turn starts",
    )
  }
  return executePhaseOp(
    {
      daemon: runtime.daemon,
      claim,
      build: BUILD,
      handoffReport: runtime.handoffReport,
      branchHead: runtime.branchHead,
      ...(runtime.onWaitDeclared === undefined ? {} : { onWaitDeclared: runtime.onWaitDeclared }),
      ...(runtime.env === undefined ? {} : { env: runtime.env }),
      restart: {
        ...runtime.restart,
        ...(signal === undefined ? {} : { signal }),
        ...(toolCallId === undefined ? {} : { toolCallId }),
        policy: { kind: "bounded", budgetMs: DAEMON_RESTART_BUDGET_MS },
      },
    },
    input,
  )
}

/** What the host does once a `ready_for_update` answered or a `declare_wait` recorded its wait
 * (`answerLegionTool`). */
export interface LegionToolHooks {
  /** Holds the phase reminder back: the `Stop` of the turn the worker answered in blocks nothing
   * (`updateAnswered`, `./legion-phase-hook`). */
  readonly updateAnswered: () => void | Promise<void>
  /** The session's Dispatch state directory (`sessionDirectory`,
   * `@legion/envoy-client/dispatch-session-directory`) for the session id live now, where the
   * update-answered marker goes (`./update-answered-marker`). A throw is reported, as a failed
   * write is. */
  readonly sessionStateDirectory: () => string
  /** Reports a marker that could not be written, one line. */
  readonly warn: (line: string) => void
  /** Told the id of the wait a `declare_wait` recorded, which the phase reminder keeps as the
   * session's standing wait (`waitDeclared`, `./legion-phase-hook`). */
  readonly waitDeclared?: (id: string) => void | Promise<void>
}

/** Runs one call of the `legion` tool, as executeLegionTool does, and tells the host once a
 * `ready_for_update` it ran answered the pod's update message: the worker then waits for its
 * process to be replaced, so the `Stop` of the turn it answered in blocks nothing, the phase
 * reminder's (`hooks.updateAnswered`) nor the turn-end stale-ask check's, which the marker in the
 * session's Dispatch state directory keeps quiet (`markUpdateAnswered`). A marker that could not
 * be written is reported and costs the answer nothing: the worst it leaves is one reminder of old
 * asks in a turn the pod's replacement ends. A completion and a look's report tell the host
 * nothing: the reminder asks the daemon what the claim owes. A refusal throws before any hook. */
export async function answerLegionTool(
  runtime: LegionToolRuntime,
  args: Record<string, unknown>,
  hooks: LegionToolHooks,
  signal?: AbortSignal,
  toolCallId?: string,
): Promise<unknown> {
  const answer = await executeLegionTool(
    {
      ...runtime,
      ...(hooks.waitDeclared === undefined ? {} : { onWaitDeclared: hooks.waitDeclared }),
    },
    args,
    signal,
    toolCallId,
  )
  if (args["op"] === "ready_for_update") {
    try {
      markUpdateAnswered(hooks.sessionStateDirectory())
    } catch (error) {
      hooks.warn(
        `legion: could not mark ready_for_update answered for the turn-end stale-ask check — ${messageFor(error)}`,
      )
    }
    await hooks.updateAnswered()
  }
  return answer
}
