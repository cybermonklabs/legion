import { describe, expect, test } from "bun:test"
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/envoy-client/launcher-client"
import { PHASE_OPS, type PhaseOp } from "@legion/pi-shared/legion-phase-ops"
import { isLauncherConfigured } from "../src/claude-session"
import { channelToolDefinitions } from "../src/envoy-channel-server"
import { PHASE_HOOK_TOOL_NAME } from "../src/legion-phase-hook"
import {
  legionToolDefinition,
  LEGION_TOOL_NAME,
  MANAGED_EXCLUDED_OPS,
} from "../src/legion-tool"

function opsFromDefinition(
  def: ReturnType<typeof legionToolDefinition>,
): readonly string[] {
  const schema = def.inputSchema as { properties?: { op?: { enum?: string[] } } }
  return schema.properties?.op?.enum ?? []
}

const RETAINED_OPS: readonly PhaseOp[] = [
  "read_record",
  "request_backward_move",
  "ready_for_update",
  "acknowledge_wait",
  "read_build",
  "report_defect",
]

describe("production launcher socket detection (isLauncherConfigured)", () => {
  test("absent (undefined) is not configured", () => {
    expect(isLauncherConfigured(undefined)).toBe(false)
  })

  test("empty string is not configured", () => {
    expect(isLauncherConfigured("")).toBe(false)
  })

  test("whitespace-only is not configured", () => {
    expect(isLauncherConfigured("   ")).toBe(false)
  })

  test("placeholder ${...} is not configured", () => {
    expect(isLauncherConfigured("${LAUNCHER_SOCKET}")).toBe(false)
  })

  test("real path is configured", () => {
    expect(isLauncherConfigured("/run/launcher.sock")).toBe(true)
  })
})

describe("unmanaged positive control (no launcher)", () => {
  const def = legionToolDefinition()
  const ops = opsFromDefinition(def)

  test("tool is named correctly", () => {
    expect(def.name).toBe(LEGION_TOOL_NAME)
  })

  test("op enum contains all PHASE_OPS including handoff_complete and declare_wait", () => {
    for (const op of PHASE_OPS) {
      expect(ops).toContain(op)
    }
  })

  test("description mentions handoff_complete", () => {
    expect(def.description).toContain("handoff_complete")
  })

  test("description mentions declare_wait", () => {
    expect(def.description).toContain("declare_wait")
  })
})

describe("managed tool definition (launcher configured)", () => {
  const def = legionToolDefinition({ managed: true })
  const ops = opsFromDefinition(def)

  test("tool is named correctly", () => {
    expect(def.name).toBe(LEGION_TOOL_NAME)
  })

  test("op enum excludes every MANAGED_EXCLUDED_OPS entry", () => {
    for (const op of MANAGED_EXCLUDED_OPS) {
      expect(ops).not.toContain(op)
    }
  })

  test("op enum retains all non-excluded ops", () => {
    for (const op of RETAINED_OPS) {
      expect(ops).toContain(op)
    }
  })

  test("description omits handoff_complete", () => {
    expect(def.description).not.toContain("handoff_complete")
  })

  test("description omits declare_wait", () => {
    expect(def.description).not.toContain("declare_wait")
  })

  test("description still describes the tool", () => {
    expect(def.description).toContain("legion")
    expect(def.description.length).toBeGreaterThan(100)
  })
})

describe("MANAGED_EXCLUDED_OPS matches the handler guard", () => {
  test("excluded set is exactly handoff_complete and declare_wait", () => {
    expect([...MANAGED_EXCLUDED_OPS].sort()).toEqual(["declare_wait", "handoff_complete"])
  })

  test("excluded ops are a subset of PHASE_OPS", () => {
    for (const op of MANAGED_EXCLUDED_OPS) {
      expect(PHASE_OPS).toContain(op)
    }
  })
})

describe("envoy tools are independent of managed state", () => {
  const envoyTools = channelToolDefinitions()

  test("envoy tools exist", () => {
    expect(envoyTools.length).toBeGreaterThan(0)
  })

  test("envoy tools do not include the legion tool", () => {
    const names = envoyTools.map((t) => t.name)
    expect(names).not.toContain(LEGION_TOOL_NAME)
  })

  test("envoy tools do not include the phase hook tool", () => {
    const names = envoyTools.map((t) => t.name)
    expect(names).not.toContain(PHASE_HOOK_TOOL_NAME)
  })
})

describe("no legacy reminder or stop hook in managed mode", () => {
  test("managed tool list omits phase hook tool", () => {
    const managedTools = [
      ...channelToolDefinitions(),
      legionToolDefinition({ managed: true }),
    ]
    const names = managedTools.map((t) => t.name)
    expect(names).toContain(LEGION_TOOL_NAME)
    expect(names).not.toContain(PHASE_HOOK_TOOL_NAME)
  })

  test("unmanaged tool list includes phase hook tool", () => {
    const { phaseHookToolDefinition } = require("../src/legion-phase-hook")
    const unmanagedTools = [
      ...channelToolDefinitions(),
      legionToolDefinition(),
      phaseHookToolDefinition(),
    ]
    const names = unmanagedTools.map((t) => t.name)
    expect(names).toContain(LEGION_TOOL_NAME)
    expect(names).toContain(PHASE_HOOK_TOOL_NAME)
  })
})

describe("LAUNCHER_SOCKET_VARIABLE is the production env key", () => {
  test("variable name is defined", () => {
    expect(typeof LAUNCHER_SOCKET_VARIABLE).toBe("string")
    expect(LAUNCHER_SOCKET_VARIABLE.length).toBeGreaterThan(0)
  })
})
