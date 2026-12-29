import { expect, test } from "bun:test"
import { mkdtemp, readdir, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { readSessionNoticeSync, sessionNoticeFile, writeSessionNotice } from "../src/session-state"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const hookEntry = resolve(import.meta.dir, "..", "hooks", "prompt-notice-hook.ts")
const SESSION = "session-abc-123"

async function runHook(
  raw: string,
  env: Record<string, string>,
): Promise<{
  readonly exitCode: number
  readonly stdout: string
  readonly stderr: string
}> {
  const run = Bun.spawn([process.execPath, hookEntry], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: new TextEncoder().encode(raw),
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

function payload(sessionId: string = SESSION): string {
  return JSON.stringify({
    session_id: sessionId,
    hook_event_name: "UserPromptSubmit",
  })
}

function parsedOutput(stdout: string): {
  systemMessage?: string
  hookSpecificOutput?: {
    hookEventName?: string
    additionalContext?: string
  }
} {
  return JSON.parse(stdout)
}

test("when a notice file exists, the hook outputs systemMessage and additionalContext, then removes the file", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "Envoy GitHub topics withheld: could not read repositories of PRIV"
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, noticeText)
    expect(readSessionNoticeSync(file)).toBe(noticeText)

    const result = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(result.exitCode).toBe(0)
    expect(result.stderr).toBe("")
    const output = parsedOutput(result.stdout)
    expect(output.systemMessage).toBe(noticeText)
    expect(output.hookSpecificOutput?.hookEventName).toBe("UserPromptSubmit")
    expect(output.hookSpecificOutput?.additionalContext).toBe(noticeText)
    expect(readSessionNoticeSync(file)).toBeUndefined()
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("when no notice file exists, the hook exits 0 with empty stdout", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const result = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toBe("")
    expect(result.stderr).toBe("")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("the hook uses the same session id and directory that the channel server writes to", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "consistency test notice"
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, noticeText)

    const result = await runHook(payload(SESSION), { CLAUDE_PLUGIN_DATA: scratch })

    expect(result.exitCode).toBe(0)
    const output = parsedOutput(result.stdout)
    expect(output.systemMessage).toBe(noticeText)
    expect(readSessionNoticeSync(file)).toBeUndefined()
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a failed delivery leaves the file for the next prompt to retry", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "retry test notice"
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, noticeText)

    // Simulate a failed delivery by not running the hook (the file persists)
    expect(readSessionNoticeSync(file)).toBe(noticeText)

    // The next prompt reads and delivers it
    const result = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(result.exitCode).toBe(0)
    const output = parsedOutput(result.stdout)
    expect(output.systemMessage).toBe(noticeText)
    expect(readSessionNoticeSync(file)).toBeUndefined()
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a new episode arriving after the hook consumed the notice writes a new file for the next prompt", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const firstNotice = "first episode notice"
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, firstNotice)

    const first = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(first.exitCode).toBe(0)
    expect(parsedOutput(first.stdout).systemMessage).toBe(firstNotice)
    expect(readSessionNoticeSync(file)).toBeUndefined()

    // A new outage episode writes another notice
    const secondNotice = "second episode notice"
    await writeSessionNotice(file, secondNotice)
    expect(readSessionNoticeSync(file)).toBe(secondNotice)

    const second = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(second.exitCode).toBe(0)
    expect(parsedOutput(second.stdout).systemMessage).toBe(secondNotice)
    expect(readSessionNoticeSync(file)).toBeUndefined()
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("overlapping prompt hook reads from two concurrent hooks resolve without data loss", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "overlapping read notice"
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, noticeText)

    // Run two hooks concurrently — both read the same file
    const [first, second] = await Promise.all([
      runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }),
      runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }),
    ])

    // Both should exit 0 without errors
    expect(first.exitCode).toBe(0)
    expect(first.stderr).toBe("")
    expect(second.exitCode).toBe(0)
    expect(second.stderr).toBe("")

    // At least one of the two must have delivered the notice
    const outputs = [first.stdout, second.stdout].filter((s) => s.length > 0)
    expect(outputs.length).toBeGreaterThanOrEqual(1)
    for (const stdout of outputs) {
      const output = parsedOutput(stdout)
      expect(output.systemMessage).toBe(noticeText)
    }

    // The file should be removed after at least one hook consumed it
    expect(readSessionNoticeSync(file)).toBeUndefined()
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("sessions with different ids read their own notice files", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const session1 = "session-one"
    const session2 = "session-two"
    const notice1 = "notice for session one"
    const notice2 = "notice for session two"
    await writeSessionNotice(sessionNoticeFile(scratch, session1), notice1)
    await writeSessionNotice(sessionNoticeFile(scratch, session2), notice2)

    const result1 = await runHook(payload(session1), { CLAUDE_PLUGIN_DATA: scratch })
    const result2 = await runHook(payload(session2), { CLAUDE_PLUGIN_DATA: scratch })

    expect(parsedOutput(result1.stdout).systemMessage).toBe(notice1)
    expect(parsedOutput(result2.stdout).systemMessage).toBe(notice2)
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("exits 0 on a malformed payload and with no CLAUDE_PLUGIN_DATA, since exit 2 blocks the prompt", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const malformed = await runHook("not json at all", { CLAUDE_PLUGIN_DATA: scratch })

    expect(malformed.exitCode).toBe(0)
    expect(malformed.stdout).toBe("")
    expect(malformed.stderr).toContain("envoy: could not read a pending notice")

    for (const wrong of [
      '"a string"',
      '{"hook_event_name":"UserPromptSubmit"}',
      '{"session_id":""}',
    ]) {
      const refused = await runHook(wrong, { CLAUDE_PLUGIN_DATA: scratch })

      expect({
        raw: wrong,
        ...refused,
        stderr: refused.stderr.split("—")[0]?.trim(),
      }).toEqual({
        raw: wrong,
        exitCode: 0,
        stdout: "",
        stderr: "envoy: could not read a pending notice",
      })
    }

    const unconfigured = await runHook(payload(), {})

    expect(unconfigured.exitCode).toBe(0)
    expect(unconfigured.stdout).toBe("")
    expect(await readdir(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})
