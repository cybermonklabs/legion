import { expect, test } from "bun:test"
import { mkdtemp, readdir, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import {
  claimSessionNotice,
  readSessionNoticeSync,
  releaseSessionNotice,
  removeSessionNotice,
  sessionNoticeFile,
  writeSessionNotice,
} from "../src/session-state"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const hookEntry = resolve(import.meta.dir, "..", "hooks", "prompt-notice-hook.ts")
const SESSION = "session-abc-123"

type StdoutTarget = "pipe" | { readonly path: string }

async function runHook(
  raw: string,
  env: Record<string, string>,
  stdoutTarget: StdoutTarget = "pipe",
): Promise<{
  readonly exitCode: number
  readonly stdout: string
  readonly stderr: string
}> {
  const stdout = stdoutTarget === "pipe" ? ("pipe" as const) : Bun.file(stdoutTarget.path)
  const run = Bun.spawn([process.execPath, hookEntry], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: new TextEncoder().encode(raw),
    stdout,
    stderr: "pipe",
  })
  const [exitCode, stdoutText, stderr] = await Promise.all([
    run.exited,
    stdoutTarget === "pipe" ? new Response(run.stdout).text() : Promise.resolve(""),
    new Response(run.stderr).text(),
  ])
  return { exitCode, stdout: stdoutText, stderr }
}

function payload(sessionId: string = SESSION, hookEventName: string = "UserPromptSubmit"): string {
  return JSON.stringify({ session_id: sessionId, hook_event_name: hookEventName })
}

interface HookOutput {
  readonly systemMessage?: string
  readonly hookSpecificOutput?: {
    readonly hookEventName?: string
    readonly additionalContext?: string
  }
}

function parsedOutput(stdout: string): HookOutput {
  return JSON.parse(stdout)
}

/** List only non-empty notice-related files in the notices directory. */
async function noticeFiles(scratch: string): Promise<string[]> {
  try {
    return await readdir(join(scratch, "notices"))
  } catch {
    return []
  }
}

test("when a notice file exists, the hook outputs systemMessage and additionalContext with hookEventName UserPromptSubmit, then removes the file", async () => {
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
    expect(await noticeFiles(scratch)).toEqual([])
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

    const result = await runHook(payload(SESSION), {
      CLAUDE_PLUGIN_DATA: scratch,
    })

    expect(result.exitCode).toBe(0)
    const output = parsedOutput(result.stdout)
    expect(output.systemMessage).toBe(noticeText)
    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("when stdout write fails (/dev/full), the hook parks the notice at the retry path and the next prompt delivers it visibly", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "write failure notice"
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, noticeText)

    // First prompt: stdout goes to /dev/full, write fails
    const failed = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }, { path: "/dev/full" })

    expect(failed.exitCode).toBe(0)
    expect(failed.stderr).toContain("envoy: could not read a pending notice")

    const files = await noticeFiles(scratch)
    expect(files.length).toBe(1)
    expect(files[0]).toContain(".retry")
    expect(readSessionNoticeSync(file)).toBe(noticeText)

    // Second prompt: retry path is claimed first, notice delivered visibly
    const retried = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(retried.exitCode).toBe(0)
    expect(retried.stderr).toBe("")
    const output = parsedOutput(retried.stdout)
    expect(output.systemMessage).toBe(noticeText)
    expect(output.hookSpecificOutput?.hookEventName).toBe("UserPromptSubmit")
    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("when stdout write fails and a second same-text episode arrives before retry, both episodes are delivered on separate prompts", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "repositories_unknown: same text both times"
    const file = sessionNoticeFile(scratch, SESSION)

    await writeSessionNotice(file, noticeText)

    const failed = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }, { path: "/dev/full" })
    expect(failed.exitCode).toBe(0)
    expect(failed.stderr).toContain("envoy: could not read a pending notice")

    await writeSessionNotice(file, noticeText)

    const files = await noticeFiles(scratch)
    expect(files.length).toBe(2)

    const firstDelivery = await runHook(payload(), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    expect(firstDelivery.exitCode).toBe(0)
    expect(parsedOutput(firstDelivery.stdout).systemMessage).toBe(noticeText)

    const secondDelivery = await runHook(payload(), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    expect(secondDelivery.exitCode).toBe(0)
    expect(parsedOutput(secondDelivery.stdout).systemMessage).toBe(noticeText)

    expect(await noticeFiles(scratch)).toEqual([])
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
    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("a later episode with identical text is delivered as a separate notice", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "repositories_unknown: same text both times"
    const file = sessionNoticeFile(scratch, SESSION)

    // First episode
    await writeSessionNotice(file, noticeText)
    const first = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(first.exitCode).toBe(0)
    expect(parsedOutput(first.stdout).systemMessage).toBe(noticeText)
    expect(await noticeFiles(scratch)).toEqual([])

    // Second episode with identical bytes
    await writeSessionNotice(file, noticeText)
    expect(readSessionNoticeSync(file)).toBe(noticeText)
    const second = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })

    expect(second.exitCode).toBe(0)
    expect(parsedOutput(second.stdout).systemMessage).toBe(noticeText)
    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("exactly one of two concurrent hooks emits the notice; the other emits nothing", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const noticeText = "overlapping read notice"
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, noticeText)

    // Run two hooks concurrently — atomic rename ensures exactly one wins
    const [first, second] = await Promise.all([
      runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }),
      runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }),
    ])

    // Both must exit 0 without errors
    expect(first.exitCode).toBe(0)
    expect(first.stderr).toBe("")
    expect(second.exitCode).toBe(0)
    expect(second.stderr).toBe("")

    // Exactly one of the two must have emitted the notice
    const outputs = [first.stdout, second.stdout].filter((s) => s.length > 0)
    expect(outputs).toHaveLength(1)
    const output = parsedOutput(outputs[0] as string)
    expect(output.systemMessage).toBe(noticeText)
    expect(output.hookSpecificOutput?.hookEventName).toBe("UserPromptSubmit")

    // No notice or claimed files remain
    expect(await noticeFiles(scratch)).toEqual([])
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

    const result1 = await runHook(payload(session1), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    const result2 = await runHook(payload(session2), {
      CLAUDE_PLUGIN_DATA: scratch,
    })

    expect(parsedOutput(result1.stdout).systemMessage).toBe(notice1)
    expect(parsedOutput(result2.stdout).systemMessage).toBe(notice2)
    expect(parsedOutput(result1.stdout).hookSpecificOutput?.hookEventName).toBe("UserPromptSubmit")
    expect(parsedOutput(result2.stdout).hookSpecificOutput?.hookEventName).toBe("UserPromptSubmit")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("the hook rejects a hook_event_name that is not UserPromptSubmit", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const file = sessionNoticeFile(scratch, SESSION)
    await writeSessionNotice(file, "should not be delivered")

    const result = await runHook(payload(SESSION, "Stop"), {
      CLAUDE_PLUGIN_DATA: scratch,
    })

    expect(result.exitCode).toBe(0)
    expect(result.stdout).toBe("")
    expect(result.stderr).toContain("envoy: could not read a pending notice")
    expect(result.stderr).toContain("UserPromptSubmit")
    // The notice file must still be pending — the hook did not claim it
    expect(readSessionNoticeSync(file)).toBe("should not be delivered")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("exits 0 on a malformed payload and with no CLAUDE_PLUGIN_DATA, since exit 2 blocks the prompt; error messages do not echo raw input", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const malformed = await runHook("not json at all", {
      CLAUDE_PLUGIN_DATA: scratch,
    })

    expect(malformed.exitCode).toBe(0)
    expect(malformed.stdout).toBe("")
    expect(malformed.stderr).toContain("envoy: could not read a pending notice")
    // The raw malformed input must not appear in the error output
    expect(malformed.stderr).not.toContain("not json at all")

    for (const wrong of [
      '"a string"',
      '{"hook_event_name":"UserPromptSubmit"}',
      '{"session_id":""}',
    ]) {
      const refused = await runHook(wrong, { CLAUDE_PLUGIN_DATA: scratch })

      expect(refused.exitCode).toBe(0)
      expect(refused.stdout).toBe("")
      expect(refused.stderr).toContain("envoy: could not read a pending notice")
      // No raw payload echoed in stderr
      expect(refused.stderr).not.toContain(wrong)
    }

    const unconfigured = await runHook(payload(), {})

    expect(unconfigured.exitCode).toBe(0)
    expect(unconfigured.stdout).toBe("")
    expect(await readdir(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("multiple stdout failures each create distinct retry files and all are delivered on subsequent prompts", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const file = sessionNoticeFile(scratch, SESSION)

    await writeSessionNotice(file, "first failure")
    const fail1 = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }, { path: "/dev/full" })
    expect(fail1.exitCode).toBe(0)
    expect(fail1.stderr).toContain("envoy: could not read a pending notice")

    await writeSessionNotice(file, "second failure")
    const fail2 = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch }, { path: "/dev/full" })
    expect(fail2.exitCode).toBe(0)
    expect(fail2.stderr).toContain("envoy: could not read a pending notice")

    const afterFailures = await noticeFiles(scratch)
    expect(afterFailures).toHaveLength(2)

    await writeSessionNotice(file, "third episode")
    expect(await noticeFiles(scratch)).toHaveLength(3)

    const delivered: string[] = []
    for (let i = 0; i < 3; i++) {
      const result = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })
      expect(result.exitCode).toBe(0)
      expect(result.stderr).toBe("")
      delivered.push(parsedOutput(result.stdout).systemMessage as string)
    }
    expect(delivered.sort()).toEqual(["first failure", "second failure", "third episode"].sort())

    expect(await noticeFiles(scratch)).toEqual([])

    const empty = await runHook(payload(), { CLAUDE_PLUGIN_DATA: scratch })
    expect(empty.stdout).toBe("")
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("claimSessionNotice and releaseSessionNotice: interleaved write-claim-write-claim produces distinct claims with different contents, and release creates distinct retry files that are all consumed", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const file = sessionNoticeFile(scratch, SESSION)

    // Write first notice, claim it
    await writeSessionNotice(file, "notice-A")
    const claimA = claimSessionNotice(file)
    expect(claimA).toBeDefined()
    if (claimA === undefined) throw new Error("claimA must be defined")
    expect(claimA.text).toBe("notice-A")

    // Write second notice at the same original path, claim it
    await writeSessionNotice(file, "notice-B")
    const claimB = claimSessionNotice(file)
    expect(claimB).toBeDefined()
    if (claimB === undefined) throw new Error("claimB must be defined")
    expect(claimB.text).toBe("notice-B")

    // The two claimed paths must be different
    expect(claimA.claimed).not.toBe(claimB.claimed)

    // Release both — simulating two failed stdout writes
    releaseSessionNotice(claimA.claimed, claimA.original)
    releaseSessionNotice(claimB.claimed, claimB.original)

    // Two distinct retry files
    const retryFiles = (await noticeFiles(scratch)).filter((f) => f.endsWith(".retry"))
    expect(retryFiles).toHaveLength(2)
    expect(retryFiles[0]).not.toBe(retryFiles[1])

    // Three successive claims: the two retries then nothing
    const texts: string[] = []
    for (let i = 0; i < 3; i++) {
      const claim = claimSessionNotice(file)
      if (claim === undefined) break
      texts.push(claim.text)
      await removeSessionNotice(claim.claimed)
    }
    expect(texts.sort()).toEqual(["notice-A", "notice-B"].sort())

    // Nothing remains
    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("retry files for one session do not interfere with another session", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const session1 = "session-one"
    const session2 = "session-two"
    const file1 = sessionNoticeFile(scratch, session1)
    const file2 = sessionNoticeFile(scratch, session2)

    // Session 1: write and fail
    await writeSessionNotice(file1, "s1-notice")
    const fail1 = await runHook(
      payload(session1),
      { CLAUDE_PLUGIN_DATA: scratch },
      { path: "/dev/full" },
    )
    expect(fail1.exitCode).toBe(0)

    // Session 2: write and succeed
    await writeSessionNotice(file2, "s2-notice")
    const success2 = await runHook(payload(session2), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    expect(success2.exitCode).toBe(0)
    expect(parsedOutput(success2.stdout).systemMessage).toBe("s2-notice")

    // Session 1's retry is still pending — session 2's delivery did not consume it
    const files = await noticeFiles(scratch)
    const s1Files = files.filter((f) => f.includes("session-one"))
    expect(s1Files).toHaveLength(1)
    expect(s1Files[0]).toContain(".retry")

    // Session 1 retries and delivers
    const retry1 = await runHook(payload(session1), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    expect(retry1.exitCode).toBe(0)
    expect(parsedOutput(retry1.stdout).systemMessage).toBe("s1-notice")

    // All consumed
    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("session ab does not read or claim files belonging to session ab.txt-other or ab.txt.other", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const ab = "ab"
    const abDash = "ab.txt-other"
    const abDot = "ab.txt.other"
    const fileAb = sessionNoticeFile(scratch, ab)
    const fileDash = sessionNoticeFile(scratch, abDash)
    const fileDot = sessionNoticeFile(scratch, abDot)

    await writeSessionNotice(fileDash, "dash-pending")
    await writeSessionNotice(fileDot, "dot-pending")

    expect(readSessionNoticeSync(fileAb)).toBeUndefined()
    expect(readSessionNoticeSync(fileDash)).toBe("dash-pending")
    expect(readSessionNoticeSync(fileDot)).toBe("dot-pending")

    const claimAb = claimSessionNotice(fileAb)
    expect(claimAb).toBeUndefined()

    const hookAb = await runHook(payload(ab), { CLAUDE_PLUGIN_DATA: scratch })
    expect(hookAb.exitCode).toBe(0)
    expect(hookAb.stdout).toBe("")

    expect(readSessionNoticeSync(fileDash)).toBe("dash-pending")
    expect(readSessionNoticeSync(fileDot)).toBe("dot-pending")

    const hookDash = await runHook(payload(abDash), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    expect(hookDash.exitCode).toBe(0)
    expect(parsedOutput(hookDash.stdout).systemMessage).toBe("dash-pending")

    const hookDot = await runHook(payload(abDot), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    expect(hookDot.exitCode).toBe(0)
    expect(parsedOutput(hookDot.stdout).systemMessage).toBe("dot-pending")

    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})

test("session ab does not read or claim retry files belonging to session ab.txt-other", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "claude-envoy-notice-hook-"))
  try {
    const ab = "ab"
    const abDash = "ab.txt-other"
    const fileAb = sessionNoticeFile(scratch, ab)
    const fileDash = sessionNoticeFile(scratch, abDash)

    await writeSessionNotice(fileDash, "dash-retry")
    const failDash = await runHook(
      payload(abDash),
      { CLAUDE_PLUGIN_DATA: scratch },
      { path: "/dev/full" },
    )
    expect(failDash.exitCode).toBe(0)

    expect(readSessionNoticeSync(fileAb)).toBeUndefined()
    expect(readSessionNoticeSync(fileDash)).toBe("dash-retry")

    const hookAb = await runHook(payload(ab), { CLAUDE_PLUGIN_DATA: scratch })
    expect(hookAb.exitCode).toBe(0)
    expect(hookAb.stdout).toBe("")

    expect(readSessionNoticeSync(fileDash)).toBe("dash-retry")

    const retryDash = await runHook(payload(abDash), {
      CLAUDE_PLUGIN_DATA: scratch,
    })
    expect(retryDash.exitCode).toBe(0)
    expect(parsedOutput(retryDash.stdout).systemMessage).toBe("dash-retry")

    expect(await noticeFiles(scratch)).toEqual([])
  } finally {
    await rm(scratch, { recursive: true, force: true })
  }
})
