import { expect, test } from "bun:test"
import { mkdtemp, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { codexInboxDirectory, inboxDeliveries } from "../src/codex/codex-inbox"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const hookEntry = join(packageRoot, "hooks", "session-hook.ts")
const sessionStart = {
  session_id: "s-1",
  source: "startup",
  cwd: "/tmp",
  hook_event_name: "SessionStart",
}

async function runHook(
  env: Record<string, string>,
  input: Record<string, unknown> = sessionStart,
  mode = "dispatch-first",
): Promise<{ readonly exitCode: number; readonly stdout: string; readonly stderr: string }> {
  const run = Bun.spawn(["bun", hookEntry, ...mode.split(" ")], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: new TextEncoder().encode(JSON.stringify(input)),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stdout, stderr] = await Promise.all([
    run.exited,
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
  ])
  return { exitCode, stdout, stderr }
}

const DISPATCH_TOKEN = fixtureSecret("dsp")
const withDispatch = { DISPATCH_URL: "http://127.0.0.1:9", DISPATCH_TOKEN }

test("with Dispatch configured, puts the plugin's dispatch-first skill into the session as SessionStart context", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-dispatch-first-"))
  try {
    const result = await runHook({ HOME: home, CLAUDE_PLUGIN_ROOT: packageRoot, ...withDispatch })

    expect(result.exitCode).toBe(0)
    const output = JSON.parse(result.stdout)
    expect(output.hookSpecificOutput.hookEventName).toBe("SessionStart")
    const context: string = output.hookSpecificOutput.additionalContext
    expect(context.startsWith(DISPATCH_FIRST_MARKER)).toBe(true)
    // Claude Code keeps an additionalContext string whole only up to 10,000 characters.
    expect(context.length).toBeLessThan(10_000)
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})

// In a Codex session the skill is one of the plugin's own SessionStart contexts: it is recorded in
// the session's inbox, bound to the rollout the hook is handed, so the live view shows it as the
// plugin's hook's rather than under a label.
test("under Codex, records the skill's context in the session's inbox as the plugin's own", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-dispatch-first-codex-"))
  try {
    const pluginData = join(home, "plugin-data")
    const rollout = join(home, "rollout.jsonl")
    await writeFile(rollout, `${"x".repeat(99)}\n`)
    const result = await runHook(
      { HOME: home, CLAUDE_PLUGIN_ROOT: packageRoot, PLUGIN_DATA: pluginData, ...withDispatch },
      { ...sessionStart, transcript_path: rollout },
      "dispatch-first --host codex",
    )

    expect(result.exitCode).toBe(0)
    const context: string = JSON.parse(result.stdout).hookSpecificOutput.additionalContext
    expect(context.startsWith(DISPATCH_FIRST_MARKER)).toBe(true)
    const inbox = codexInboxDirectory(pluginData, "s-1")
    expect(inboxDeliveries(inbox).context(context, 0)).toBeUndefined()
    expect(inboxDeliveries(inbox).context(context, 100)).toBe("start")
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})

// A role the daemon launched gets the skill under each profile, as a person's session does: the
// rebuilt role's own prompt points to the Dispatch skills and says nothing of how to use them.
for (const profile of [undefined, "legacy", "rebuilt"] as const) {
  test(`a daemon role under profile ${profile ?? "omitted"} gets the dispatch-first skill`, async () => {
    const home = await mkdtemp(join(tmpdir(), "claude-envoy-profile-"))
    try {
      const result = await runHook({
        HOME: home,
        CLAUDE_PLUGIN_ROOT: packageRoot,
        ...withDispatch,
        LEGION_ROLE: "tester",
        LEGION_BOOT_TOKEN_FILE: "/launch/boot-token",
        ...(profile === undefined ? {} : { LEGION_ROLE_PROFILE: profile }),
      })
      expect(result.exitCode).toBe(0)
      expect(
        JSON.parse(result.stdout).hookSpecificOutput.additionalContext.startsWith(
          DISPATCH_FIRST_MARKER,
        ),
      ).toBe(true)
      const ordinary = await runHook({
        HOME: home,
        CLAUDE_PLUGIN_ROOT: packageRoot,
        ...withDispatch,
        LEGION_ROLE_PROFILE: "rebuilt",
      })
      expect(ordinary.exitCode).toBe(0)
      expect(JSON.parse(ordinary.stdout).hookSpecificOutput.additionalContext).toEqual(
        expect.any(String),
      )
    } finally {
      await rm(home, { recursive: true, force: true })
    }
  })
}

test("a subagent gets the skill under its own SubagentStart event", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-dispatch-first-subagent-"))
  try {
    const result = await runHook(
      { HOME: home, CLAUDE_PLUGIN_ROOT: packageRoot, ...withDispatch },
      {
        session_id: "s-1",
        cwd: "/tmp",
        hook_event_name: "SubagentStart",
        agent_id: "agent-1",
        agent_type: "general-purpose",
      },
    )

    expect(result.exitCode).toBe(0)
    const output = JSON.parse(result.stdout)
    // Claude Code applies additionalContext only under the event that ran the hook.
    expect(output.hookSpecificOutput.hookEventName).toBe("SubagentStart")
    expect(output.hookSpecificOutput.additionalContext.startsWith(DISPATCH_FIRST_MARKER)).toBe(true)
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})

test("adds nothing when Dispatch is not configured", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-dispatch-first-off-"))
  try {
    const result = await runHook({ HOME: home, CLAUDE_PLUGIN_ROOT: packageRoot })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toBe("")
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})

test("a plugin installed without the skill fails the hook naming the missing file", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-dispatch-first-missing-"))
  try {
    const result = await runHook({ HOME: home, CLAUDE_PLUGIN_ROOT: home, ...withDispatch })

    expect(result.exitCode).not.toBe(0)
    expect(result.stdout).toBe("")
    expect(result.stderr).toContain(join(home, "skills", "dispatch-first", "SKILL.md"))
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})

test("a mode hooks.json does not name fails the hook naming the modes", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-session-hook-mode-"))
  try {
    const result = await runHook(
      { HOME: home, CLAUDE_PLUGIN_ROOT: packageRoot, ...withDispatch },
      sessionStart,
      "dispatch_first",
    )

    expect(result.exitCode).not.toBe(0)
    expect(result.stdout).toBe("")
    expect(result.stderr).toContain("open-asks, dispatch-first or answers")
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})
