import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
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
  readonly dispatch?: (sessionID: string) => Promise<DispatchClient | undefined>
  readonly onWaitDeclared?: (id: string) => void | Promise<void>
  readonly tellAgent?: PhaseOpRuntime["tellAgent"]
  readonly publishWait?: PhaseOpRuntime["publishWait"]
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
      ...(dispatch === undefined ? {} : { dispatch: () => dispatch(claim.sessionID) }),
      ...(runtime.onWaitDeclared === undefined ? {} : { onWaitDeclared: runtime.onWaitDeclared }),
      ...(runtime.tellAgent === undefined ? {} : { tellAgent: runtime.tellAgent }),
      publishWait: runtime.publishWait,
      ...(runtime.env === undefined ? {} : { env: runtime.env }),
      ...(signal === undefined ? {} : { restart: { signal } }),
    },
    input,
  )
}

export interface LegionToolHooks {
  readonly waitDeclared?: (id: string) => void | Promise<void>
}

export async function answerLegionTool(
  runtime: LegionToolRuntime,
  args: Record<string, unknown>,
  hooks: LegionToolHooks,
  signal?: AbortSignal,
): Promise<unknown> {
  return executeLegionTool(
    {
      ...runtime,
      ...(hooks.waitDeclared === undefined ? {} : { onWaitDeclared: hooks.waitDeclared }),
    },
    args,
    signal,
  )
}
