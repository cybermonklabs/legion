import { expect } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { bootToken, codexRoleFixture, entry, registration, threadId } from "./codex-role-fixture"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

export function codexOutcomeFixture() {
  const { scratch } = codexRoleFixture()
  return { checkQueuedOutcome: checkQueuedOutcome.bind(null, scratch) }
}

type OutcomeRefusal = {
  readonly status: number
  readonly body: object
  readonly keepsLifecycle?: true
}

async function checkQueuedOutcome(
  scratch: TemporaryDirectoryMaker,
  response: "accepted" | "retry" | "permanent" | OutcomeRefusal,
): Promise<void> {
  const home = scratch()
  const marker = join(home, "thread.json")
  const transcriptPath = join(home, "sessions", `rollout-example-${threadId}.jsonl`)
  await writeFile(marker, JSON.stringify({ threadId, transcriptPath }), { mode: 0o600 })
  const tokenFile = join(home, "boot-token")
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
  const privateDir = join(home, "launch-private")
  await mkdir(privateDir, { mode: 0o700 })
  const codex = join(home, "codex")
  const queued = join(home, "queued")
  await writeFile(
    codex,
    `#!/bin/sh
[ -z "$LEGION_BOOT_TOKEN_FILE" ] && [ -z "$LEGION_CODEX_CLAIM_FILE" ] || exit 2
[ "$1" = queue ] && [ "$2" = --remote ] && [ "$3" = "unix://$CODEX_HOME/queue.sock" ] || exit 2
[ "$4" = --thread ] && [ "$5" = '${threadId}' ] || exit 2
printf '%s' "$6" > "$CODEX_HOME/queued"
`,
    { mode: 0o700 },
  )
  let wakeAt: string | undefined
  const owed = { owes: true, work: "the implementation of LEGION-208" }
  const tasks: unknown[] = []
  const outcomes: unknown[] = []
  const replyToRetry = Promise.withResolvers<void>()
  let readWait = false
  let prematureTask = false
  const daemon = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      switch (new URL(request.url).pathname) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/owed":
          wakeAt ??= new Date(Date.now() + 750).toISOString()
          if (Date.now() >= Date.parse(wakeAt)) return Response.json(owed)
          readWait = true
          return Response.json({ ...owed, wait: { id: "wait-1", waitingOn: "CI", wakeAt } })
        case "/legion/v1/claims/task":
          if (wakeAt === undefined || Date.now() < Date.parse(wakeAt)) prematureTask = true
          tasks.push(await request.json())
          return Response.json({ task: "Check the implementation run.", deliveryId: "outbox:42" })
        case "/legion/v1/claims/turn-ask":
          return Response.json({ start: true })
        case "/legion/v1/claims/turn-outcome":
          outcomes.push(await request.json())
          if (typeof response === "object" && outcomes.length === 1) {
            return Response.json(response.body, { status: response.status })
          }
          if (response === "permanent" || (response === "retry" && outcomes.length === 1)) {
            return Response.json(
              { code: "UNAVAILABLE", error: "fixture refused the report" },
              { status: 500 },
            )
          }
          if (response === "retry" && outcomes.length === 2) await replyToRetry.promise
          return Response.json({ refusedRun: 0, failed: false })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  const env = {
    ...NO_TRANSPILER_CACHE,
    HOME: home,
    CODEX_HOME: home,
    LEGION_CODEX_THREAD_FILE: marker,
    LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
    LEGION_CODEX_QUEUE_REMOTE: `unix://${join(home, "queue.sock")}`,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_ISSUE: registration.issue,
    LEGION_ROLE: registration.role,
    LEGION_GENERATION: "3",
    LEGION_STALL_RESUME_MS: "60000",
    LEGION_STALL_REMINDER_MS: "50",
  }
  const child = {
    cwd: home,
    env,
    stdout: "pipe",
    stderr: "pipe",
  } as const
  try {
    const register = Bun.spawn([process.execPath, entry, "register"], child)
    expect(await register.exited).toBe(0)
    const lifecycle = Bun.spawn([process.execPath, entry, "lifecycle", codex], {
      ...child,
      stdin: "pipe",
    })
    const progress = collected(lifecycle.stdout)
    const errors = new Response(lifecycle.stderr).text()
    try {
      lifecycle.stdin.write(
        `${JSON.stringify({ event: "turn-started", text: "Work on LEGION-208" })}\n` +
          `${JSON.stringify({ event: "turn-ended", lastAssistantText: "Waiting for CI." })}\n`,
      )
      await lifecycle.stdin.flush()
      await until("the lifecycle to read the declared wait", () => readWait)
      const sent = await until("the native queue to take the owed task", async () =>
        (await Bun.file(queued).exists()) ? Bun.file(queued).text() : "",
      )
      expect(sent).toContain("Check the implementation run.")
      expect(prematureTask).toBe(false)
      lifecycle.stdin.write(
        `${JSON.stringify({ event: "turn-started" })}\n` +
          `${JSON.stringify({ event: "turn-input", text: sent.slice("--message=".length) })}\n`,
      )
      await lifecycle.stdin.flush()
      await until("the daemon to receive the carried delivery", () =>
        tasks.some((task) => typeof task === "object" && task !== null && "carried" in task),
      )
      expect(tasks).toContainEqual({
        claimToken: registration.claimToken,
        secret: registration.secret,
        sessionId: threadId,
        carried: "outbox:42",
      })
      const failed = {
        event: "turn-ended",
        refused: true,
        outcome: {
          sequence: 2,
          providerError: { message: "Codex reported a provider error (HTTP 429)", httpStatus: 429 },
        },
      }
      const capability = {
        claimToken: registration.claimToken,
        secret: registration.secret,
        sessionId: threadId,
        generation: 3,
      }
      const refusal = {
        ...capability,
        sequence: 2,
        outcome: "refused",
        message: "Codex reported a provider error (HTTP 429)",
        httpStatus: 429,
        unprompted: true,
        carried: "outbox:42",
      }
      if (response !== "accepted") {
        const priorEvents = `ready\n${"handled\n".repeat(4)}`
        await until(
          "the lifecycle to acknowledge inputs before the outcome",
          () => progress.text() === priorEvents || lifecycle.exitCode !== null,
        )
        expect(progress.text()).toBe(priorEvents)
        lifecycle.stdin.write(`${JSON.stringify(failed)}\n`)
        await lifecycle.stdin.flush()
        if (typeof response === "object") {
          if (response.keepsLifecycle === true) {
            const handled = `${priorEvents}handled\n`
            await until(
              "the lifecycle to acknowledge the turn after the daemon refuses its outcome",
              () => lifecycle.exitCode !== null || progress.text() === handled,
            )
            expect(progress.text()).toBe(handled)
            expect(outcomes).toEqual([refusal])
            lifecycle.stdin.write(
              `${JSON.stringify({ event: "turn-started" })}\n` +
                `${JSON.stringify({ event: "turn-ended", outcome: { sequence: 3 } })}\n`,
            )
            await lifecycle.stdin.flush()
            await lifecycle.stdin.end()
            expect(
              await settled(
                "the lifecycle to exit after reporting a later event",
                lifecycle.exited,
              ),
            ).toBe(0)
            expect(await progress.ended).toBe(`${handled}handled\nhandled\n`)
            expect(outcomes).toEqual([
              refusal,
              { ...capability, sequence: 3, outcome: "clean", unprompted: true },
            ])
          } else {
            await until(
              "the lifecycle to exit or acknowledge the unrelated refusal",
              () => lifecycle.exitCode !== null || progress.text() !== priorEvents,
            )
            expect(progress.text()).toBe(priorEvents)
            expect(
              await settled("the lifecycle to exit after an unrelated refusal", lifecycle.exited),
            ).not.toBe(0)
            expect(await progress.ended).toBe(priorEvents)
            expect(outcomes).toEqual([refusal])
          }
          return
        }
        if (response === "permanent") {
          await until(
            "the lifecycle to exit or acknowledge the rejected outcome",
            () => lifecycle.exitCode !== null || progress.text() !== priorEvents,
          )
          expect(outcomes).toEqual([refusal, refusal, refusal])
          expect(progress.text()).toBe(priorEvents)
          expect(
            await settled("the lifecycle to exit after retry exhaustion", lifecycle.exited),
          ).not.toBe(0)
          expect(await progress.ended).toBe(priorEvents)
          return
        }
        await until(
          "the lifecycle to retry the carried outcome or finish handling it",
          () =>
            outcomes.length >= 2 || progress.text() !== priorEvents || lifecycle.exitCode !== null,
        )
        expect(outcomes).toEqual([refusal, refusal])
        expect(progress.text()).toBe(priorEvents)
        replyToRetry.resolve()
        await lifecycle.stdin.end()
        expect(
          await settled("the lifecycle to exit after the accepted retry", lifecycle.exited),
        ).toBe(0)
        expect(await progress.ended).toBe(`${priorEvents}handled\n`)
        expect(outcomes).toEqual([refusal, refusal])
        return
      }
      const events = [
        { event: "probe" },
        failed,
        failed,
        { event: "turn-started" },
        { event: "turn-ended", refused: true },
        { event: "turn-started" },
        {
          event: "turn-ended",
          refused: true,
          outcome: { sequence: 4, providerError: { message: "Invalid status", httpStatus: 700 } },
        },
        { event: "turn-started", text: "Direct daemon prompt" },
        { event: "turn-ended", lastAssistantText: "The prompt succeeded." },
        { event: "turn-started" },
        { event: "turn-ended", outcome: { sequence: 6 } },
        { event: "probe" },
      ]
      lifecycle.stdin.write(events.map((event) => `${JSON.stringify(event)}\n`).join(""))
      await lifecycle.stdin.flush()
      await until(
        "the lifecycle to report the queued outcomes",
        () => outcomes.length >= 2 || lifecycle.exitCode !== null,
      )
      expect(outcomes).toEqual([
        refusal,
        { ...capability, sequence: 6, outcome: "clean", unprompted: true },
      ])
      await lifecycle.stdin.end()
      expect(await lifecycle.exited).toBe(0)
      expect(await progress.ended).toBe(`ready\n${"handled\n".repeat(4 + events.length)}`)
      expect(await errors).toContain("the Codex bridge sent an invalid turn outcome")
    } finally {
      replyToRetry.resolve()
      if (lifecycle.exitCode === null) lifecycle.kill()
      await lifecycle.exited
    }
  } finally {
    await daemon.stop(true)
  }
}
