import { describe, expect, test } from "bun:test"
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/envoy-client/launcher-client"
import { PHASE_OPS, type PhaseOp } from "@legion/pi-shared/legion-phase-ops"
import { configuredValue } from "../src/claude-session"
import { phaseHookToolDefinition, PHASE_HOOK_TOOL_NAME } from "../src/legion-phase-hook"
import { legionToolDefinition, LEGION_TOOL_NAME } from "../src/legion-tool"

const LEGACY_OPS: readonly PhaseOp[] = ["handoff_complete", "declare_wait"]
const RETAINED_OPS: readonly PhaseOp[] = [
  "read_record",
  "request_backward_move",
  "ready_for_update",
  "acknowledge_wait",
  "read_build",
  "report_defect",
]

function launcherConfiguredFrom(
  env: Record<string, string | undefined>,
): boolean {
  const raw = env[LAUNCHER_SOCKET_VARIABLE]
  return (
    raw !== undefined && !raw.startsWith("${") && configuredValue(raw) !== undefined
  )
}

describe("launcher socket detection", () => {
  test("absent env var is not configured", () => {
    expect(launcherConfiguredFrom({})).toBe(false)
  })

  test("empty string is not configured", () => {
    expect(launcherConfiguredFrom({ [LAUNCHER_SOCKET_VARIABLE]: "" })).toBe(false)
  })

  test("whitespace-only is not configured", () => {
    expect(launcherConfiguredFrom({ [LAUNCHER_SOCKET_VARIABLE]: "   " })).toBe(false)
  })

  test("placeholder ${...} is not configured", () => {
    expect(
      launcherConfiguredFrom({ [LAUNCHER_SOCKET_VARIABLE]: "${LAUNCHER_SOCKET}" }),
    ).toBe(false)
  })

  test("real path is configured", () => {
    expect(
      launcherConfiguredFrom({ [LAUNCHER_SOCKET_VARIABLE]: "/run/launcher.sock" }),
    ).toBe(true)
  })
})

describe("tool listing: unmanaged (no launcher socket)", () => {
  test("legionToolDefinition includes handoff_complete and declare_wait in the op enum", () => {
    const def = legionToolDefinition()
    expect(def.name).toBe(LEGION_TOOL_NAME)
    const schema = def.inputSchema as { properties?: { op?: { enum?: string[] } } }
    const ops = schema.properties?.op?.enum ?? []
    for (const op of LEGACY_OPS) {
      expect(ops).toContain(op)
    }
    for (const op of RETAINED_OPS) {
      expect(ops).toContain(op)
    }
  })

  test("legionToolDefinition description mentions handoff_complete and declare_wait", () => {
    const def = legionToolDefinition()
    expect(def.description).toContain("handoff_complete")
    expect(def.description).toContain("declare_wait")
  })

  test("phaseHookToolDefinition is present", () => {
    const def = phaseHookToolDefinition()
    expect(def.name).toBe(PHASE_HOOK_TOOL_NAME)
  })
})

describe("tool listing: managed (launcher socket configured)", () => {
  test("managed legionToolDefinition excludes handoff_complete and declare_wait from op enum", () => {
    const def = legionToolDefinition({ managed: true })
    const schema = def.inputSchema as { properties?: { op?: { enum?: string[] } } }
    const ops = schema.properties?.op?.enum ?? []
    for (const op of LEGACY_OPS) {
      expect(ops).not.toContain(op)
    }
    for (const op of RETAINED_OPS) {
      expect(ops).toContain(op)
    }
  })

  test("managed legionToolDefinition description omits handoff_complete and declare_wait", () => {
    const def = legionToolDefinition({ managed: true })
    expect(def.description).not.toContain("handoff_complete")
    expect(def.description).not.toContain("declare_wait")
  })

  test("managed legionToolDefinition still names the tool correctly", () => {
    const def = legionToolDefinition({ managed: true })
    expect(def.name).toBe(LEGION_TOOL_NAME)
  })
})

describe("retained envoy tools are independent of launcher state", () => {
  test("PHASE_OPS includes both legacy and retained ops", () => {
    for (const op of [...LEGACY_OPS, ...RETAINED_OPS]) {
      expect(PHASE_OPS).toContain(op)
    }
  })
})

describe("reminder text references handoff_complete and declare_wait", () => {
  test("owedReminder text mentions the legacy operations", async () => {
    const { owedReminder } = await import("@legion/pi-shared/phase-stall")
    const text = owedReminder("test work")
    expect(text).toContain("handoff_complete")
    expect(text).toContain("declare_wait")
  })
})
