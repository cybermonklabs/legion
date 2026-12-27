import { messageFor } from "@legion/envoy-client/errors"
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import {
  type PhaseOpRuntime,
  pluginBuildOf,
  type RoleClaimCapability,
} from "@legion/pi-shared/legion-phase-ops"
import { roleToolDescription } from "@legion/pi-shared/legion-role-descriptions"
import {
  executeRoleOp,
  legionToolRole,
  ROLE_OPERATIONS,
  type RoleOpRuntime,
  roleOpSession,
  roleToolFields,
} from "@legion/pi-shared/legion-role-ops"
import { z } from "zod"
import pkg from "../package.json" with { type: "json" }
import { markUpdateAnswered } from "./update-answered-marker"

const BUILD = pluginBuildOf(pkg, import.meta.dir)

export const LEGION_TOOL_NAME = "legion"

/** The `legion` tool of a session whose launch names `role`. */
export function legionToolDefinition(role: string) {
  const kind = legionToolRole(role)
  return {
    name: LEGION_TOOL_NAME,
    description: roleToolDescription(kind, "mcp__legion__envoy_publish"),
    inputSchema: z.toJSONSchema(
      z.object({ op: z.enum(ROLE_OPERATIONS[kind]), ...roleToolFields(z, [kind]) }),
    ),
  }
}

export interface LegionToolRuntime {
  readonly daemon: LegionDaemonClient
  readonly claim: () => RoleClaimCapability | undefined
  readonly env?: PhaseOpRuntime["env"]
  readonly handoffReport: PhaseOpRuntime["handoffReport"]
  readonly branchHead: PhaseOpRuntime["branchHead"]
  readonly dispatch: RoleOpRuntime["dispatch"]
  readonly onWaitDeclared?: (id: string) => void | Promise<void>
}

export async function executeLegionTool(
  runtime: LegionToolRuntime,
  input: Record<string, unknown>,
  signal?: AbortSignal,
): Promise<unknown> {
  const claim = runtime.claim()
  if (claim === undefined) {
    throw new Error(
      "this session has no Legion claim yet. The pane registers when its transcript is available. Retry this Legion tool call after the pane registers.",
    )
  }
  return executeRoleOp(
    {
      daemon: runtime.daemon,
      session: roleOpSession(runtime.daemon, claim),
      build: BUILD,
      handoffReport: runtime.handoffReport,
      branchHead: runtime.branchHead,
      dispatch: runtime.dispatch,
      ...(runtime.onWaitDeclared === undefined ? {} : { onWaitDeclared: runtime.onWaitDeclared }),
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
