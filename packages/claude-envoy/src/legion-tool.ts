import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client"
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

const BUILD = pluginBuildOf(pkg, import.meta.dir)

export const LEGION_TOOL_NAME = "legion"

export function legionToolDefinition() {
  return {
    name: LEGION_TOOL_NAME,
    description: legionToolDescription({
      envoyPublish: "mcp__legion__envoy_publish",
      before: PHASE_OP_SENTENCES.readRecord,
      after:
        PHASE_OP_SENTENCES.requestBackwardMove +
        PHASE_OP_SENTENCES.reportDefect +
        PHASE_OP_SENTENCES.readBuild,
    }),
    inputSchema: z.toJSONSchema(z.object({ op: z.enum(PHASE_OPS), ...phaseOpParameters(z) })),
  }
}

export interface LegionToolRuntime {
  readonly daemon: LegionDaemonClient
  readonly claim: () => ClaimCapability | undefined
  readonly env?: PhaseOpRuntime["env"]
  readonly handoffReport: PhaseOpRuntime["handoffReport"]
  readonly branchHead: PhaseOpRuntime["branchHead"]
  readonly dispatch?: (sessionID: string) => Promise<DispatchClient | undefined>
  readonly onWaitDeclared?: (id: string) => void | Promise<void>
  readonly tellAgent?: PhaseOpRuntime["tellAgent"]
  readonly reportHostSignal?: PhaseOpRuntime["reportHostSignal"]
}

export async function executeLegionTool(
  runtime: LegionToolRuntime,
  input: unknown,
  signal?: AbortSignal,
): Promise<unknown> {
  const claim = runtime.claim()
  if (claim === undefined) {
    throw new Error(
      "this session has no Legion claim yet: the pane registers with the daemon once its first turn starts",
    )
  }
  const { dispatch } = runtime
  return executePhaseOp(
    {
      daemon: runtime.daemon,
      claim,
      build: BUILD,
      handoffReport: runtime.handoffReport,
      branchHead: runtime.branchHead,
      ...(dispatch === undefined ? {} : { dispatch: () => dispatch(claim.sessionID) }),
      ...(runtime.onWaitDeclared === undefined ? {} : { onWaitDeclared: runtime.onWaitDeclared }),
      ...(runtime.tellAgent === undefined ? {} : { tellAgent: runtime.tellAgent }),
      reportHostSignal: runtime.reportHostSignal,
      ...(runtime.env === undefined ? {} : { env: runtime.env }),
      ...(signal === undefined ? {} : { restart: { signal } }),
    },
    input,
  )
}

export interface LegionToolHooks {
  readonly updateAnswered: () => void | Promise<void>
  readonly sessionStateDirectory: () => string
  readonly warn: (line: string) => void
  readonly waitDeclared?: (id: string) => void | Promise<void>
}

export async function answerLegionTool(
  runtime: LegionToolRuntime,
  args: Record<string, unknown>,
  hooks: LegionToolHooks,
  signal?: AbortSignal,
): Promise<unknown> {
  const answer = await executeLegionTool(
    {
      ...runtime,
      ...(hooks.waitDeclared === undefined ? {} : { onWaitDeclared: hooks.waitDeclared }),
    },
    args,
    signal,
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
