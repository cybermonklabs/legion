import { expect } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { legacyAgentSubject, type SessionAnswer } from "@legion/contracts"
import { URL_NOT_PRINTED } from "@legion/contracts/log-text"
import {
  renderSessionAnswers,
  SESSION_ANSWERS_MARKER,
  sessionAnswersFailureLine,
} from "@legion/envoy-client/session-answers"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { createCodexHostRecords } from "../src/codex/codex-host-records"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { hostFileSteps } from "../src/host-file-records"
import { SessionIdentity } from "../src/session-identity"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import {
  allowedOutcome,
  answer,
  answersHookFixture,
  answersRead,
  BEFORE_TOKEN,
  COMMAND_TOKEN,
  cleanup,
  contextOf,
  DISPATCH_TOKEN,
  expectReadBudget,
  expectWithinDeadline,
  fileWritten,
  leftBehind,
  leftBehindStarted,
  notFinishedReason,
  preloadAfterRefresher,
  processEnded,
  READ_MISSED,
  READ_MISSED_LEAST_WAIT,
  refresherFinished,
  refresherHoldsLock,
  refresherMissed,
  refreshersEnded,
  runHook,
  SESSION,
  scratch,
  sessionStart,
  standinDispatch,
  test,
} from "./answers-hook-fixture"
import { openDelivery, shellQuote } from "./channel-session-harness"
import { writeRollout } from "./codex-record-fixture"
import { personPostFrame } from "./dispatch-frames"

answersHookFixture()

test("puts the list into context at every SessionStart source and at SubagentStart, read for the session the input names", async () => {
  const dispatch = standinDispatch()
  const items = [
    answer("ask-2", "Go the second way; keep the cache.", 5),
    answer("ask-1", "Not yet.", 60),
  ]
  dispatch.route = { kind: "list", items }
  const { home, state } = await scratch()
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }
  const expected = renderSessionAnswers(items, { now: Date.now(), total: items.length }).text
  expect(expected?.startsWith(SESSION_ANSWERS_MARKER)).toBe(true)

  const outcomes: string[] = []
  for (const source of ["startup", "resume", "clear", "compact", "fork"]) {
    const run = await runHook(env, sessionStart(source, home))
    outcomes.push(allowedOutcome(contextOf(run, "SessionStart"), items, READ_MISSED))
  }
  const subagent = await runHook(env, {
    session_id: SESSION,
    cwd: home,
    hook_event_name: "SubagentStart",
    agent_id: "agent-1",
    agent_type: "general-purpose",
  })
  outcomes.push(allowedOutcome(contextOf(subagent, "SubagentStart"), items, READ_MISSED))
  expect(dispatch.requests.length).toBeGreaterThanOrEqual(1)
  expect(dispatch.requests.length).toBeLessThanOrEqual(6)
  for (const request of dispatch.requests) {
    expect(request).toBe(`Bearer ${DISPATCH_TOKEN} /api/v2/agents/${SESSION}/answers`)
  }
  if (outcomes.includes("fresh")) {
    const file = join(state, "sessions", SESSION, "answers.json")
    expect(JSON.parse(await readFile(file, "utf8")).items).toEqual(items)
  }
})

test("with Dispatch hanging, answers by the hook's deadline with the list a hook read before", async () => {
  const dispatch = standinDispatch()
  const items = [answer("ask-3", "Read before Dispatch hung.", 2)]
  dispatch.route = { kind: "list", items }
  const { home, state } = await scratch()
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }
  contextOf(await runHook(env, sessionStart("startup", home)), "SessionStart")
  const cache = JSON.parse(await readFile(join(state, "sessions", SESSION, "answers.json"), "utf8"))

  dispatch.route = { kind: "hang" }
  const run = await runHook(env, sessionStart("compact", home))
  const context = contextOf(run, "SessionStart")
  const waited =
    /^.*\nAs read at .*; this read failed: Dispatch did not answer within (\d+) ms\.\n/.exec(
      context,
    )
  expect(waited).not.toBeNull()
  expect(context).toBe(
    renderSessionAnswers(items, {
      now: Date.now(),
      total: 1,
      cached: { readAt: cache.read_at, reason: `Dispatch did not answer within ${waited?.[1]} ms` },
    }).text as string,
  )
  expect(context).toContain("Read before Dispatch hung.")
  expectWithinDeadline(run)
  expectReadBudget(run, Number(waited?.[1]))
  expect(dispatch.requests).toHaveLength(2)
})

test("with Dispatch hanging after a read gave an empty list, the failure line names the wait rather than nothing", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "hang" }
  const { home, state } = await scratch()
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }
  await answersRead(state, dispatch.base, [])

  const context = contextOf(await runHook(env, sessionStart("resume", home)), "SessionStart")
  const waited =
    /^\[Dispatch: people's answers from the last 72 hours could not be read \(Dispatch did not answer within (\d+) ms\); run `dispatch answers`\.\]$/.exec(
      context,
    )
  expect(waited).not.toBeNull()
})

test("with Dispatch hanging and no list ever read, the failure line names the wait", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "hang" }
  const { home, state } = await scratch()
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }

  const run = await runHook(env, sessionStart("startup", home))
  const context = contextOf(run, "SessionStart")
  const waited =
    /^\[Dispatch: people's answers from the last 72 hours could not be read \(Dispatch did not answer within (\d+) ms\); run `dispatch answers`\.\]$/.exec(
      context,
    )
  expect(waited).not.toBeNull()
  expect(context).toBe(
    sessionAnswersFailureLine(`Dispatch did not answer within ${waited?.[1]} ms`),
  )
  expectWithinDeadline(run)
  expectReadBudget(run, Number(waited?.[1]))
})

test("a list past the cap stays under 8,000 characters with the left-out line", async () => {
  const dispatch = standinDispatch()
  const items = Array.from({ length: 12 }, (_, index) =>
    answer(`ask-${index}`, `${index}: ${"word ".repeat(180)}`, index + 1),
  )
  dispatch.route = { kind: "list", items }
  const { home, state } = await scratch()
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }

  let shown: string | undefined
  for (const source of ["startup", "resume", "clear"]) {
    const context = contextOf(await runHook(env, sessionStart(source, home)), "SessionStart")
    if (allowedOutcome(context, items, READ_MISSED) !== "failure") {
      shown = context
      break
    }
  }
  expect(shown).toBeDefined()
  expect((shown as string).length).toBeLessThan(8_000)
  expect(shown).toMatch(
    /\n\n\d+ older items left out to stay under 8,000 characters: run `dispatch answers` to read every one in full\.$/,
  )
})

test("adds nothing when the list is empty or Dispatch is not configured", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "list", items: [] }
  const { home, state } = await scratch()

  const empty = await runHook(
    {
      HOME: home,
      DISPATCH_STATE_DIR: state,
      DISPATCH_URL: dispatch.base,
      DISPATCH_TOKEN,
    },
    sessionStart("startup", home),
  )
  if (empty.stdout !== "") {
    expect(allowedOutcome(contextOf(empty, "SessionStart"), [], READ_MISSED)).toBe("failure")
  }
  expect(empty.exitCode).toBe(0)
  const off = await runHook(
    { HOME: home, DISPATCH_STATE_DIR: state },
    sessionStart("startup", home),
  )
  expect(off).toMatchObject({ exitCode: 0, stdout: "", stderr: "" })
  const expectedRequests = empty.stdout === "" ? [1] : [0, 1]
  expect(expectedRequests).toContain(dispatch.requests.length)
})

function noRouteLine(base: string): string {
  return `envoy: Dispatch at ${base} has no answers route (its build is older than the route), so people's answers cannot be read from it\n`
}

test("a Dispatch with no answers route adds nothing to the context, and the hook says so once on stderr", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "missing" }
  const { home, state } = await scratch()
  const run = await runHook(
    {
      HOME: home,
      DISPATCH_STATE_DIR: state,
      DISPATCH_URL: dispatch.base,
      DISPATCH_TOKEN,
    },
    sessionStart("startup", home),
  )
  expect(run.exitCode).toBe(0)
  if (run.stdout === "") {
    expect(run.stderr).toBe(noRouteLine(dispatch.base))
  } else {
    expect(allowedOutcome(contextOf(run, "SessionStart"), [], READ_MISSED)).toBe("failure")
    expect(run.stderr).toBe("")
  }
  expect(run.stdout).not.toContain("answers route")
  expect(existsSync(join(state, "sessions", SESSION, "answers.json"))).toBe(false)
})

test("a 200 that is no answers list, and a proxy's 404 page, carry the failure line naming them", async () => {
  for (const [kind, reason] of [
    ["not-a-list", /^Dispatch answered with something that is not an answers list$/],
    ["proxy-404", /answered 404( Not Found)? with a body that is not Dispatch's error JSON/],
  ] as const) {
    const dispatch = standinDispatch()
    dispatch.route = { kind }
    const { home, state } = await scratch()
    const run = await runHook(
      {
        HOME: home,
        DISPATCH_STATE_DIR: state,
        DISPATCH_URL: dispatch.base,
        DISPATCH_TOKEN,
      },
      sessionStart("startup", home),
    )
    const named = new RegExp(`${reason.source}|${READ_MISSED.source}`)
    expect(allowedOutcome(contextOf(run, "SessionStart"), [], named)).toBe("failure")
    expect(run.stderr).toBe("")
  }
})

test("a refresher that met a Dispatch with no answers route hands the hook its notice, and no line", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "missing" }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({ dispatch: { serverUrl: dispatch.base, token: `!printf ${COMMAND_TOKEN}` } }),
  )

  const ready = join(home, "ready")
  const preload = await preloadAfterRefresher(state, ready)
  const waiting = runHook(env, sessionStart("resume", home), { preload })
  await fileWritten(ready)
  const starting = await runHook(env, sessionStart("startup", home))
  const carried = await waiting

  expect(carried).toMatchObject({ exitCode: 0, stdout: "", stderr: noRouteLine(dispatch.base) })
  expect(starting.exitCode).toBe(0)
  expect(starting.stdout).not.toContain("answers route")
  expect(dispatch.requests).toContain(`Bearer ${COMMAND_TOKEN} /api/v2/agents/${SESSION}/answers`)
})

test("a quick `!` token command runs outside the hook and gives the bearer, and the next hook carries the list its refresher read", async () => {
  const dispatch = standinDispatch()
  const items = [answer("ask-4", "Token from a command.", 1)]
  dispatch.route = { kind: "list", items }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({ dispatch: { serverUrl: dispatch.base, token: `!printf ${COMMAND_TOKEN}` } }),
  )

  const quickSince = Date.now()
  const quick = await runHook(env, sessionStart("startup", home))
  allowedOutcome(contextOf(quick, "SessionStart"), items, refresherMissed(quick))
  expectWithinDeadline(quick)
  await refresherFinished(state, quickSince)
  expect(dispatch.requests).toEqual([`Bearer ${COMMAND_TOKEN} /api/v2/agents/${SESSION}/answers`])
  const next = await runHook(env, sessionStart("clear", home))
  expect(contextOf(next, "SessionStart")).toContain("Token from a command.")
})

test("a slow `!` token command cannot hold the hook, and its refresher still reads with the token it printed and leaves nothing running", async () => {
  const dispatch = standinDispatch()
  const items = [answer("ask-4", "Token from a command.", 1)]
  dispatch.route = { kind: "list", items }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  await answersRead(state, dispatch.base, items)

  const gate = join(home, "gate")
  const left = join(home, "left-behind")
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({
      dispatch: {
        serverUrl: dispatch.base,
        token: `!${leftBehind(left, home)}while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf late`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))
  const slowSince = Date.now()
  const hanging = await runHook(env, sessionStart("resume", home))
  const context = contextOf(hanging, "SessionStart")
  expect(context.split("\n")[1]).toStartWith("As read at ")
  expect(context.split("\n")[1]).toEndWith(`; this read failed: ${notFinishedReason(hanging)}.`)
  expect(context).toContain("Token from a command.")
  expectWithinDeadline(hanging)

  await refresherHoldsLock(state)
  await rm(join(state, "sessions", SESSION, "answers.json"))
  const uncached = await runHook(env, sessionStart("compact", home))
  expect(contextOf(uncached, "SessionStart")).toBe(
    sessionAnswersFailureLine(notFinishedReason(uncached)),
  )
  expectWithinDeadline(uncached)
  expect(uncached.timing.refresher).toBeNull()
  expect(dispatch.requests).toEqual([])

  const behind = await leftBehindStarted(left)
  await writeFile(gate, "")
  await refresherFinished(state, slowSince)
  expect(dispatch.requests).toEqual([`Bearer late /api/v2/agents/${SESSION}/answers`])
  await processEnded(behind)
  expect(await readdir(tmp)).toEqual([])
})

test("a token command slower than the hook's deadline finishes and cleans up after the hook, and the next hook carries the list it read", async () => {
  const dispatch = standinDispatch()
  const items = [answer("ask-5", "Read with a slow command's token.", 1)]
  dispatch.route = { kind: "list", items }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const gate = join(home, "gate")
  const left = join(home, "left-behind")
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({
      dispatch: {
        serverUrl: dispatch.base,
        token: `!${leftBehind(left, home)}while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf ${DISPATCH_TOKEN}`,
      },
    }),
  )

  const firstSince = Date.now()
  cleanup.push(() => writeFile(gate, ""))
  const first = await runHook(env, sessionStart("startup", home))
  expect(contextOf(first, "SessionStart")).toBe(sessionAnswersFailureLine(notFinishedReason(first)))
  expectWithinDeadline(first)
  const behind = await leftBehindStarted(left)

  await writeFile(gate, "")
  await refresherFinished(state, firstSince)
  expect(await readdir(tmp)).toEqual([])
  await processEnded(behind)
  expect(dispatch.requests).toEqual([`Bearer ${DISPATCH_TOKEN} /api/v2/agents/${SESSION}/answers`])

  await rm(gate)
  const second = await runHook(env, sessionStart("resume", home))
  const context = contextOf(second, "SessionStart")
  expect(context.split("\n")[1]).toStartWith("As read at ")
  expect(context.split("\n")[1]).toEndWith(`; this read failed: ${notFinishedReason(second)}.`)
  expect(context).toContain("Read with a slow command's token.")
  expectWithinDeadline(second)
})

test("with a slow token command, a list read from another Dispatch than envoy.json names now never stands in", async () => {
  const before = standinDispatch()
  const beforeItems = [answer("ask-a", "Read from the Dispatch before.", 1)]
  before.route = { kind: "list", items: beforeItems }
  const now = standinDispatch()
  now.route = { kind: "list", items: [answer("ask-b", "Read from the Dispatch now.", 1)] }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const envoyJson = join(config, "envoy.json")

  await writeFile(
    envoyJson,
    JSON.stringify({ dispatch: { serverUrl: before.base, token: `!printf ${BEFORE_TOKEN}` } }),
  )
  const firstSince = Date.now()
  const first = await runHook(env, sessionStart("startup", home))
  allowedOutcome(contextOf(first, "SessionStart"), beforeItems, refresherMissed(first))
  await refresherFinished(state, firstSince)
  expect(before.requests).toEqual([`Bearer ${BEFORE_TOKEN} /api/v2/agents/${SESSION}/answers`])
  const cache = JSON.parse(await readFile(join(state, "sessions", SESSION, "answers.json"), "utf8"))
  expect(cache.dispatch_url).toBe(before.base)

  const gate = join(home, "gate")
  await writeFile(
    envoyJson,
    JSON.stringify({
      dispatch: {
        serverUrl: now.base,
        token: `!while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf now-token`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))
  const hanging = await runHook(env, sessionStart("resume", home))
  expect(contextOf(hanging, "SessionStart")).toBe(
    sessionAnswersFailureLine(notFinishedReason(hanging)),
  )
  expectWithinDeadline(hanging)
})

test("a refresher started for the Dispatch envoy.json named before never hands its list to a hook for the Dispatch it names now", async () => {
  const before = standinDispatch()
  before.route = { kind: "list", items: [answer("ask-x", "Read from the Dispatch before.", 1)] }
  const now = standinDispatch()
  now.route = { kind: "list", items: [] }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const envoyJson = join(config, "envoy.json")
  const gate = join(home, "gate")
  const started = join(home, "command-started")
  const user = "user-7f2a"
  const secret = "pw-4c7e19"
  const beforeUrl = before.base.replace("://", `://${user}:${secret}@`)

  await writeFile(
    envoyJson,
    JSON.stringify({
      dispatch: {
        serverUrl: beforeUrl,
        token: `!: > ${shellQuote(started)}; while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf ${BEFORE_TOKEN}`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))
  const first = await runHook(env, sessionStart("startup", home))
  expect(contextOf(first, "SessionStart")).toBe(sessionAnswersFailureLine(notFinishedReason(first)))

  await fileWritten(started)

  const nowGate = join(home, "now-gate")
  await writeFile(
    envoyJson,
    JSON.stringify({
      dispatch: {
        serverUrl: now.base,
        token: `!while [ ! -e ${shellQuote(nowGate)} ]; do sleep 0.02; done; printf now-token`,
      },
    }),
  )
  cleanup.push(() => writeFile(nowGate, ""))
  const preload = await preloadAfterRefresher(state, gate)
  const context = contextOf(
    await runHook(env, sessionStart("resume", home), { preload }),
    "SessionStart",
  )

  expect(before.requests).toEqual([`Bearer ${BEFORE_TOKEN} /api/v2/agents/${SESSION}/answers`])
  expect(context).not.toContain("Read from the Dispatch before.")
  expect(context).toBe(
    sessionAnswersFailureLine(
      `the refresher read another Dispatch URL ${URL_NOT_PRINTED}, not the Dispatch envoy.json names now`,
    ),
  )
  expect(context).not.toContain(user)
  expect(context).not.toContain(secret)
})

test("a refresher started after one read the Dispatch envoy.json named before reads the Dispatch it names now, with the token its own command printed", async () => {
  const before = standinDispatch()
  const beforeItems = [answer("ask-x", "Read from the Dispatch before.", 1)]
  before.route = { kind: "list", items: beforeItems }
  const now = standinDispatch()
  now.route = { kind: "list", items: [] }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  await answersRead(state, before.base, beforeItems)
  await refresherOutcome(
    state,
    before.base,
    renderSessionAnswers(beforeItems, { now: Date.now(), total: 1 }).text as string,
  )
  const gate = join(home, "gate")
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({
      dispatch: {
        serverUrl: now.base,
        token: `!while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf now-token`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))

  const context = contextOf(await runHook(env, sessionStart("resume", home)), "SessionStart")
  expect(context).toBe(
    sessionAnswersFailureLine(
      `the refresher read ${before.base}, not the Dispatch envoy.json names now`,
    ),
  )
  await writeFile(gate, "")
  await refreshersEnded()
  expect(now.requests).toEqual([`Bearer now-token /api/v2/agents/${SESSION}/answers`])
  expect(before.requests).toEqual([])
})

test("a token command that fails gives the hook its error, not a Dispatch envoy.json no longer names", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "list", items: [answer("ask-f", "Never read: the token failed.", 1)] }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const envoyJson = join(config, "envoy.json")
  await writeFile(
    envoyJson,
    JSON.stringify({ dispatch: { serverUrl: dispatch.base, token: "!echo boom >&2; exit 3" } }),
  )
  const failed = sessionAnswersFailureLine(
    `${envoyJson}: dispatch.token's command exited with status 3`,
  )

  const ready = join(home, "ready")
  const preload = await preloadAfterRefresher(state, ready)
  const waiting = runHook(env, sessionStart("resume", home), { preload })
  await fileWritten(ready)
  const starting = await runHook(env, sessionStart("startup", home))
  const context = contextOf(await waiting, "SessionStart")

  expect(context).toBe(failed)
  expect(context).toContain("exited with status 3")
  expect(context).not.toContain("not the Dispatch envoy.json names now")
  expect([failed, sessionAnswersFailureLine(notFinishedReason(starting))]).toContain(
    contextOf(starting, "SessionStart"),
  )
  expect(dispatch.requests).toEqual([])
})

test("a token command that fails reads no Dispatch and leaves nothing in TMPDIR", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "list", items: [answer("ask-f", "Never read: the token failed.", 1)] }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const envoyJson = join(config, "envoy.json")
  await writeFile(
    envoyJson,
    JSON.stringify({ dispatch: { serverUrl: dispatch.base, token: "!echo boom >&2; exit 3" } }),
  )

  const since = Date.now()
  const run = await runHook(env, sessionStart("startup", home))
  expect([
    sessionAnswersFailureLine(`${envoyJson}: dispatch.token's command exited with status 3`),
    sessionAnswersFailureLine(notFinishedReason(run)),
  ]).toContain(contextOf(run, "SessionStart"))
  await refresherFinished(state, since)
  expect(dispatch.requests).toEqual([])
  expect(await readdir(tmp)).toEqual([])
})

async function refresherOutcome(state: string, dispatchUrl: string | null, text: string) {
  const directory = join(state, "sessions", SESSION)
  await mkdir(directory, { recursive: true })
  await writeFile(
    join(directory, "answers-refresh.json"),
    JSON.stringify({
      finished_at: Date.now() + 60_000,
      dispatch_url: dispatchUrl,
      text,
      snapshot: null,
      reason: null,
    }),
  )
}

async function legacyRefresherOutcome(directory: string, dispatchUrl: string, text: string) {
  await writeFile(
    join(directory, "answers-refresh.json"),
    JSON.stringify({
      finished_at: Date.now() + 60_000,
      dispatch_url: dispatchUrl,
      text,
      notice: null,
    }),
  )
}

test("with envoy.json unreadable, a list read from another Dispatch never stands in: the failure line names why", async () => {
  const other = standinDispatch()
  const items = [answer("ask-o", "Read from a Dispatch envoy.json no longer names.", 1)]
  other.route = { kind: "list", items }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const envoyJson = join(config, "envoy.json")
  const otherToken = fixtureSecret("dsp")

  await writeFile(
    envoyJson,
    JSON.stringify({ dispatch: { serverUrl: other.base, token: `!printf ${otherToken}` } }),
  )
  const since = Date.now()
  await runHook(env, sessionStart("startup", home))
  await refresherFinished(state, since)
  const cache = JSON.parse(await readFile(join(state, "sessions", SESSION, "answers.json"), "utf8"))
  expect(cache.dispatch_url).toBe(other.base)
  await refresherOutcome(
    state,
    other.base,
    renderSessionAnswers(items, { now: Date.now(), total: 1 }).text as string,
  )

  await writeFile(envoyJson, '{ "dispatch": ')
  const run = await runHook(env, sessionStart("resume", home))
  const context = contextOf(run, "SessionStart")
  const [opening, closing] = sessionAnswersFailureLine("\u0000").split("\u0000") as [string, string]
  expect(context.startsWith(opening) && context.endsWith(closing)).toBe(true)
  expect(context).toContain(envoyJson)
  expect(context).not.toContain("Read from a Dispatch envoy.json no longer names.")
  expect(context).not.toContain("As read at")
  expectWithinDeadline(run)
  expect(run.timing.refresher).toBeNull()
  expect(other.requests).toHaveLength(1)
})

test("a list read for the Dispatch envoy.json names stands in even when a refresher read none", async () => {
  const dispatch = standinDispatch()
  const items = [answer("ask-s", "Read for the Dispatch envoy.json names.", 1)]
  dispatch.route = { kind: "list", items }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const envoyJson = join(config, "envoy.json")
  const sameToken = fixtureSecret("dsp")

  await writeFile(
    envoyJson,
    JSON.stringify({ dispatch: { serverUrl: dispatch.base, token: `!printf ${sameToken}` } }),
  )
  const firstSince = Date.now()
  await runHook(env, sessionStart("startup", home))
  await refresherFinished(state, firstSince)
  expect(dispatch.requests).toEqual([`Bearer ${sameToken} /api/v2/agents/${SESSION}/answers`])

  await refresherOutcome(state, null, sessionAnswersFailureLine("envoy.json: invalid JSON"))
  const gate = join(home, "gate")
  await writeFile(
    envoyJson,
    JSON.stringify({
      dispatch: {
        serverUrl: dispatch.base,
        token: `!while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf ${sameToken}`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))
  const run = await runHook(env, sessionStart("resume", home))
  const context = contextOf(run, "SessionStart")

  expect(allowedOutcome(context, items, /not the Dispatch envoy\.json names now$/)).toBe("cached")
  expect(context).toContain("the refresher read no Dispatch, not the Dispatch envoy.json names now")
  expect(context).not.toContain("invalid JSON")
  expectWithinDeadline(run)
})

test("hooks started together run a slow token command once", async () => {
  const dispatch = standinDispatch()
  dispatch.route = { kind: "list", items: [answer("ask-6", "One run.", 1)] }
  const { home, state, config, tmp } = await scratch()
  const env = { HOME: home, DISPATCH_STATE_DIR: state, CLAUDE_CONFIG_DIR: config, TMPDIR: tmp }
  const runs = join(home, "runs")
  const gate = join(home, "gate")
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({
      dispatch: {
        serverUrl: dispatch.base,
        token: `!printf 'run\\n' >> ${shellQuote(runs)}; while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf ${DISPATCH_TOKEN}`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))

  const hooks = await Promise.all([
    runHook(env, sessionStart("startup", home)),
    runHook(env, {
      session_id: SESSION,
      cwd: home,
      hook_event_name: "SubagentStart",
      agent_id: "agent-1",
      agent_type: "general-purpose",
    }),
    runHook(env, {
      session_id: SESSION,
      cwd: home,
      hook_event_name: "SubagentStart",
      agent_id: "agent-2",
      agent_type: "general-purpose",
    }),
  ])
  for (const hook of hooks) expect(hook.exitCode).toBe(0)
  await refresherHoldsLock(state)
  await writeFile(gate, "")
  await refreshersEnded()
  expect(await readFile(runs, "utf8")).toBe("run\n")
  expect(dispatch.requests).toHaveLength(1)
  expect(await readdir(tmp)).toEqual([])
})

test("a hook input it cannot read adds nothing and still exits 0", async () => {
  const { home } = await scratch()
  const run = await runHook(
    { HOME: home, DISPATCH_URL: "http://127.0.0.1:9", DISPATCH_TOKEN: "t" },
    {
      hook_event_name: "SessionStart",
    },
  )
  expect(run.exitCode).toBe(0)
  expect(run.stdout).toBe("")
  expect(run.stderr).toContain("envoy: people's answers were not added")
})

// If this test fails because it is brittle, delete it.
test("a hook whose start-up took past 800 ms still gives Dispatch its least wait, never none", async () => {
  const dispatch = standinDispatch()
  const items = [answer("ask-slow", "SLOW-START-ANSWER: written before this resume.", 1)]
  dispatch.route = { kind: "list", items }
  const { home, state } = await scratch()
  const preloadDirectory = await mkdtemp(join(bunModuleRoot(), "claude-envoy-answers-slow-start-"))
  cleanup.push(() => rm(preloadDirectory, { recursive: true, force: true }))
  const preload = join(preloadDirectory, "slow-start.ts")
  await writeFile(preload, "while (performance.now() < 820) {}\n")
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
  }
  const run = await runHook(env, sessionStart("resume", home), { preload })

  const outcome = allowedOutcome(contextOf(run, "SessionStart"), items, READ_MISSED_LEAST_WAIT)
  expect(run.timing.began).toBeGreaterThanOrEqual(820)
  expectWithinDeadline(run)
  const read = `Bearer ${DISPATCH_TOKEN} /api/v2/agents/${SESSION}/answers`
  if (outcome === "fresh") expect(dispatch.requests).toEqual([read])
  else expect(dispatch.requests.filter((request) => request !== read)).toEqual([])
})

function targetedMessage(
  id: string,
  extra: Partial<SessionAnswer> = {},
  includeTarget = true,
): SessionAnswer {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id,
    at: new Date().toISOString(),
    text: id,
    author: { kind: "user", id: "person@example.com" },
    owner: null,
    ref: null,
    href: `/agents/${SESSION}/live`,
    ...(includeTarget ? { targeted: true } : {}),
    ...extra,
  }
}

for (const host of ["claude", "codex"] as const) {
  test(`${host} answers admit durable takes and legacy rows, never handled attempts or command notices`, async () => {
    const dispatch = standinDispatch()
    const { home, state } = await scratch()
    const pluginData = join(home, "plugin-data")
    const env = {
      HOME: home,
      DISPATCH_STATE_DIR: state,
      DISPATCH_URL: dispatch.base,
      DISPATCH_TOKEN,
      CLAUDE_PLUGIN_DATA: host === "claude" ? pluginData : join(home, "wrong-plugin-data"),
      ...(host === "codex" ? { PLUGIN_DATA: pluginData } : {}),
    }
    const items = [
      targetedMessage("waiting"),
      targetedMessage("waiting-comment", { kind: "comment" }),
      targetedMessage("taken-comment", { kind: "comment" }),
      targetedMessage("legacy"),
      targetedMessage("marker"),
      targetedMessage("notice", { command_outcome: "not_known" }),
      ...(["ran", "refused", "not_sent"] as const).map((command_outcome) =>
        targetedMessage(`final-${command_outcome}`, { command_outcome }),
      ),
      targetedMessage("ended", { command_outcome: "not_known" }),
      targetedMessage("untargeted", { targeted: false }),
      targetedMessage("old-server", {}, false),
      targetedMessage("same-words", { targeted: false, text: "waiting" }),
      answer("answer-unchanged", "waiting", 1),
    ]
    dispatch.route = { kind: "list", items }
    await answersRead(state, dispatch.base, items)
    await mkdir(join(pluginData, "turns"), { recursive: true })
    await writeFile(
      userTurnStateFile(pluginData, SESSION),
      JSON.stringify({
        handled: ["waiting#1", "notice#1"],
        commands: [["notice#1", "answered"]],
        rows: [{ row: "row-old-release", message_id: "legacy" }],
      }),
    )
    await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: "marker" })
    await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: "ended" })
    await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: "taken-comment" })
    const untaken = new Set(["waiting", "waiting-comment", "notice"])
    const allowed = items.filter((item) => !untaken.has(item.id))
    const before = await runHook(env, sessionStart("resume", home), { host })
    expect(allowedOutcome(contextOf(before, "SessionStart"), allowed, READ_MISSED)).not.toBe(
      "failure",
    )
    expectWithinDeadline(before)
    await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: "waiting" })
    await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: "waiting-comment" })
    const after = await runHook(
      env,
      {
        ...sessionStart("resume", home),
        hook_event_name: host === "claude" ? "SubagentStart" : "SessionStart",
      },
      { host },
    )
    expect(
      allowedOutcome(
        contextOf(after, host === "claude" ? "SubagentStart" : "SessionStart"),
        items.filter((item) => item.id !== "notice"),
        READ_MISSED,
      ),
    ).not.toBe("failure")
    expectWithinDeadline(after)
  })
}

for (const host of ["claude", "codex"] as const) {
  test(`${host} answers admit a message that only the session's records show it got, and none once they are lost`, async () => {
    const dispatch = standinDispatch()
    const { home, state, config } = await scratch()
    const pluginData = join(home, "plugin-data")
    const env = {
      HOME: home,
      DISPATCH_STATE_DIR: state,
      DISPATCH_URL: dispatch.base,
      DISPATCH_TOKEN,
      CLAUDE_PLUGIN_DATA: host === "claude" ? pluginData : join(home, "wrong-plugin-data"),
      CLAUDE_CONFIG_DIR: config,
      ...(host === "codex" ? { PLUGIN_DATA: pluginData } : {}),
    }
    const answered = targetedMessage("answered")
    const accepted = targetedMessage("accepted")
    const untargeted = targetedMessage("untargeted", { targeted: false })
    const items = [answered, accepted, untargeted]
    dispatch.route = { kind: "list", items }
    await answersRead(state, dispatch.base, items)

    const binding = { sessionId: SESSION, journalId: SESSION }
    const transcriptPath = join(config, `${SESSION}.jsonl`)
    await writeFile(transcriptPath, "")
    writeRollout(home, { thread: SESSION, made: 1 })
    const file =
      host === "claude"
        ? join(config, `envoy-host-records-${SESSION}.ndjson`)
        : join(pluginData, "codex-host-records", `${SESSION}.jsonl`)
    const runtime = createClaudeRecordRuntime({
      binding,
      records:
        host === "claude"
          ? createClaudeHostRecords({ binding, configDir: config, transcriptPath })
          : createCodexHostRecords({
              binding,
              codexHome: home,
              stateDirectory: pluginData,
              steps: hostFileSteps(),
            }),
    })
    const person = (id: string) => ({
      sessionId: SESSION,
      source: "dispatch",
      eventId: `evt-${id}`,
      person: {
        resource: "message" as const,
        id,
        attempt: 1,
        mode: "btw" as const,
        target: `session:${SESSION}`,
      },
    })
    try {
      await runtime.append([
        runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
        runtime.record("acceptance-attempt", { identity: person("accepted"), acceptedAt: 1 }),
      ])
      await runtime.complete(person("answered"), {
        kind: "answered-side-question",
        shown: true,
        answer: {
          kind: "dispatch-answer",
          resource: "message",
          id: "answered",
          attempt: 1,
          confirmedAt: 1,
        },
      })
    } finally {
      await runtime.close()
    }

    const run = await runHook(env, sessionStart("resume", home), { host })
    expect(
      allowedOutcome(contextOf(run, "SessionStart"), [answered, untargeted], READ_MISSED),
    ).not.toBe("failure")
    expect(run.stderr).not.toContain("could not read message takes")
    expectWithinDeadline(run)

    await rm(file)
    const lost = await runHook(env, sessionStart("resume", home), { host })
    expect(allowedOutcome(contextOf(lost, "SessionStart"), [untargeted], READ_MISSED)).not.toBe(
      "failure",
    )
    expect(lost.stderr).toContain("could not read message takes")
  })
}

test("unreadable or unset take state excludes only targeted items, a damaged file hides no other take, and old servers keep their entire list", async () => {
  const dispatch = standinDispatch()
  const { home, state } = await scratch()
  const pluginData = join(home, "plugin-data")
  const unrelated = targetedMessage("unrelated", { targeted: false })
  const taken = targetedMessage("taken")
  const items = [targetedMessage("targeted"), taken, unrelated]
  dispatch.route = { kind: "list", items }
  await answersRead(state, dispatch.base, items)
  const env = { HOME: home, DISPATCH_STATE_DIR: state, DISPATCH_URL: dispatch.base, DISPATCH_TOKEN }
  const unset = await runHook(env, sessionStart("resume", home))
  expect(allowedOutcome(contextOf(unset, "SessionStart"), [unrelated], READ_MISSED)).not.toBe(
    "failure",
  )
  expect(unset.stderr).toContain("could not read message takes")
  await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: taken.id })
  await writeFile(userTurnStateFile(pluginData, SESSION), "not JSON")
  const malformed = await runHook(
    { ...env, CLAUDE_PLUGIN_DATA: pluginData },
    sessionStart("resume", home),
  )
  expect(
    allowedOutcome(contextOf(malformed, "SessionStart"), [taken, unrelated], READ_MISSED),
  ).not.toBe("failure")
  expect(malformed.stderr).toContain(userTurnStateFile(pluginData, SESSION))
  await writeFile(userTurnStateFile(pluginData, SESSION), JSON.stringify({ rows: [] }))
  const markers = takenMessagesDirectory(pluginData, SESSION)
  await writeFile(join(markers, "unrelated-history.taken"), "never read")
  await writeFile(join(markers, "targeted.taken"), "malformed")
  const brokenMarker = await runHook(
    { ...env, CLAUDE_PLUGIN_DATA: pluginData },
    sessionStart("resume", home),
  )
  expect(
    allowedOutcome(contextOf(brokenMarker, "SessionStart"), [taken, unrelated], READ_MISSED),
  ).not.toBe("failure")
  expect(brokenMarker.stderr).toContain(join(markers, "targeted.taken"))
  const notDirectory = join(home, "not-a-directory")
  await writeFile(notDirectory, "")
  const unreadable = await runHook(
    { ...env, CLAUDE_PLUGIN_DATA: notDirectory },
    sessionStart("resume", home),
  )
  expect(allowedOutcome(contextOf(unreadable, "SessionStart"), [unrelated], READ_MISSED)).not.toBe(
    "failure",
  )
  expect(unreadable.stderr).toContain("could not read message takes")
  const oldItems = items.map(({ targeted: _targeted, ...item }) => item)
  dispatch.route = { kind: "list", items: oldItems }
  await answersRead(state, dispatch.base, oldItems)
  const oldServer = await runHook(env, sessionStart("resume", home))
  expect(allowedOutcome(contextOf(oldServer, "SessionStart"), oldItems, READ_MISSED)).not.toBe(
    "failure",
  )
  expect(oldServer.stderr).not.toContain("could not read message takes")
})

for (const host of ["claude", "codex"] as const) {
  test(`${host} answers read only the markers of targeted messages the list prints: a corrupt marker of a capped or expired one hides nothing`, async () => {
    const dispatch = standinDispatch()
    const { home, state } = await scratch()
    const pluginData = join(home, "plugin-data")
    const env = {
      HOME: home,
      DISPATCH_STATE_DIR: state,
      DISPATCH_URL: dispatch.base,
      DISPATCH_TOKEN,
      CLAUDE_PLUGIN_DATA: host === "claude" ? pluginData : join(home, "wrong-plugin-data"),
      ...(host === "codex" ? { PLUGIN_DATA: pluginData } : {}),
    }
    const printed = targetedMessage("printed-taken", { text: "PRINTED-TAKEN-WORDS" })
    const unrelated = targetedMessage("unrelated", { targeted: false, text: "UNRELATED-WORDS" })
    const fillers = Array.from({ length: 4 }, (_, index) =>
      answer(`ask-filler-${index}`, `FILLER-${index}: ${"word ".repeat(380)}`, index + 1),
    )
    const capped = targetedMessage("capped-untaken", { text: "CAPPED-TARGET-WORDS" })
    const expired = targetedMessage("expired-untaken", {
      text: "EXPIRED-TARGET-WORDS",
      at: new Date(Date.now() - 73 * 3_600_000).toISOString(),
    })
    const items = [printed, unrelated, ...fillers, capped, expired]
    const main = renderSessionAnswers(items, { now: Date.now(), total: items.length })
    const shown = main.shown.map(({ id }) => id)
    expect(shown).toContain(printed.id)
    expect(shown).toContain(unrelated.id)
    expect(shown).not.toContain(capped.id)
    expect(shown).not.toContain(expired.id)
    expect(main.text).toContain("older item")
    dispatch.route = { kind: "list", items }
    await answersRead(state, dispatch.base, items)
    await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: printed.id })
    const markers = takenMessagesDirectory(pluginData, SESSION)
    await writeFile(join(markers, takenMarkerName(capped.id)), "corrupt")
    await writeFile(join(markers, takenMarkerName(expired.id)), "corrupt")
    const run = await runHook(env, sessionStart("resume", home), { host })
    expect(allowedOutcome(contextOf(run, "SessionStart"), items, READ_MISSED)).not.toBe("failure")
    expect(run.stderr).not.toContain("could not read message takes")
    expectWithinDeadline(run)
  })
}

function issueMention(id: string): SessionAnswer {
  return {
    kind: "comment",
    relation: "mentioned_you",
    id,
    at: new Date().toISOString(),
    text: `MENTION-${id}`,
    author: { kind: "user", id: "person@example.com" },
    owner: { issue: { key: "CORE-7", title: "The work" } },
    ref: `dispatch://CORE-7/comment/${id}`,
    href: `/issues/CORE-7#comment-${id}`,
    targeted: true,
  }
}

function mentionCard(pluginData: string, postId: string): () => Promise<void> {
  const taking = Promise.withResolvers<void>()
  const writes: Promise<void>[] = []
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, "/tmp"),
    notifier: {
      notification: async () => {
        await taking.promise
        return "taken" as const
      },
    },
    taken: (take) => {
      writes.push(recordTakenMessage(pluginData, take))
    },
    reply: async () => undefined,
    stderr: () => undefined,
  })
  const shown = delivery.enqueue(
    {
      subject: legacyAgentSubject(SESSION),
      raw: personPostFrame({
        session: SESSION,
        eventId: `evt-${postId}`,
        postId,
        body: `MENTION-${postId}`,
        mode: "aside",
        owner: { direct_session_id: null, issue_key: "CORE-7", artifact_id: null },
      }),
    },
    openDelivery,
  )
  cleanup.push(async () => {
    taking.resolve()
    await shown.catch(() => undefined)
  })
  return async () => {
    taking.resolve()
    await shown
    await Promise.all(writes)
  }
}

// If this test fails because it is brittle, delete it.
test("a card's take of an issue mention is recorded and read", async () => {
  const dispatch = standinDispatch()
  const { home, state } = await scratch()
  const pluginData = join(home, "plugin-data")
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    DISPATCH_URL: dispatch.base,
    DISPATCH_TOKEN,
    CLAUDE_PLUGIN_DATA: pluginData,
  }
  const mention = issueMention("33333333-3333-4333-8333-333333333333")
  const items = [mention, answer("ask-kept", "untouched answer", 1)]
  dispatch.route = { kind: "list", items }
  await answersRead(state, dispatch.base, items)
  const take = mentionCard(pluginData, mention.id)
  const before = await runHook(env, sessionStart("resume", home))
  expect(allowedOutcome(contextOf(before, "SessionStart"), items.slice(1), READ_MISSED)).not.toBe(
    "failure",
  )
  await take()
  const after = await runHook(env, sessionStart("resume", home))
  expect(allowedOutcome(contextOf(after, "SessionStart"), items, READ_MISSED)).not.toBe("failure")
  expect(after.stderr).not.toContain("could not read")
  expectWithinDeadline(after)
})

test("the detached answers refresher retains the snapshot and the receiving hook gates it by current takes", async () => {
  const dispatch = standinDispatch()
  const items = [
    targetedMessage("waiting-for-frame"),
    targetedMessage("taken-card"),
    answer("ask-kept", "untouched answer", 1),
  ]
  dispatch.route = { kind: "list", items }
  const { home, state, config, tmp } = await scratch()
  const pluginData = join(home, "plugin-data")
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    CLAUDE_CONFIG_DIR: config,
    TMPDIR: tmp,
    CLAUDE_PLUGIN_DATA: pluginData,
  }
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({
      dispatch: { serverUrl: dispatch.base, token: `!printf ${COMMAND_TOKEN}` },
    }),
  )
  const since = Date.now()
  await runHook(env, sessionStart("resume", home))
  await refresherFinished(state, since)
  const outcomeFile = join(state, "sessions", SESSION, "answers-refresh.json")
  const outcome = JSON.parse(await readFile(outcomeFile, "utf8"))
  expect(outcome.snapshot.items).toEqual(items)
  await writeFile(outcomeFile, JSON.stringify({ ...outcome, finished_at: Date.now() + 60_000 }))
  await recordTakenMessage(pluginData, { sessionId: SESSION, messageId: "taken-card" })
  const gate = join(home, "gate")
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({
      dispatch: {
        serverUrl: dispatch.base,
        token: `!while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf ${COMMAND_TOKEN}`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))
  const run = await runHook(env, sessionStart("resume", home))
  expect(allowedOutcome(contextOf(run, "SessionStart"), items.slice(1), READ_MISSED)).not.toBe(
    "failure",
  )
  expectWithinDeadline(run)
})

for (const cache of ["matching", "absent"] as const) {
  test(`an earlier release's refresher list is carried only through a verified snapshot (${cache} cache)`, async () => {
    const dispatch = standinDispatch()
    const kept = answer("ask-legacy", "LEGACY-KEPT-ANSWER", 1)
    const items = [targetedMessage("legacy-untaken", { text: "LEGACY-UNTAKEN-WORDS" }), kept]
    dispatch.route = { kind: "list", items }
    const { home, state, config, tmp } = await scratch()
    const env = {
      HOME: home,
      DISPATCH_STATE_DIR: state,
      CLAUDE_CONFIG_DIR: config,
      TMPDIR: tmp,
      CLAUDE_PLUGIN_DATA: join(home, "plugin-data"),
    }
    const gate = join(home, "gate")
    await writeFile(
      join(config, "envoy.json"),
      JSON.stringify({
        dispatch: {
          serverUrl: dispatch.base,
          token: `!while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf ${COMMAND_TOKEN}`,
        },
      }),
    )
    cleanup.push(() => writeFile(gate, ""))
    const text = renderSessionAnswers(items, { now: Date.now(), total: items.length }).text
    if (text === undefined) throw new Error("the fixture must render a list")
    if (cache === "matching") await answersRead(state, dispatch.base, items)
    const directory = join(state, "sessions", SESSION)
    await mkdir(directory, { recursive: true })
    await legacyRefresherOutcome(directory, dispatch.base, text)
    const run = await runHook(env, sessionStart("resume", home))
    const context = contextOf(run, "SessionStart")
    expect(context).not.toContain("LEGACY-UNTAKEN-WORDS")
    if (cache === "matching") {
      expect(allowedOutcome(context, [kept], READ_MISSED)).toBe("fresh")
    } else {
      expect(context).toBe(
        sessionAnswersFailureLine(
          "the refresher's list came from an earlier release and could not be checked against this session's takes",
        ),
      )
    }
    expectWithinDeadline(run)
  })
}

test("an earlier release's cached refresher list is recovered with the failure its read line names", async () => {
  const dispatch = standinDispatch()
  const kept = answer("ask-legacy-cached", "LEGACY-CACHED-KEPT-ANSWER", 1)
  const items = [targetedMessage("legacy-cached-untaken", { text: "LEGACY-CACHED-UNTAKEN" }), kept]
  dispatch.route = { kind: "list", items }
  const { home, state, config, tmp } = await scratch()
  const env = {
    HOME: home,
    DISPATCH_STATE_DIR: state,
    CLAUDE_CONFIG_DIR: config,
    TMPDIR: tmp,
    CLAUDE_PLUGIN_DATA: join(home, "plugin-data"),
  }
  const gate = join(home, "gate")
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({
      dispatch: {
        serverUrl: dispatch.base,
        token: `!while [ ! -e ${shellQuote(gate)} ]; do sleep 0.02; done; printf ${COMMAND_TOKEN}`,
      },
    }),
  )
  cleanup.push(() => writeFile(gate, ""))
  const readAt = new Date(Date.now() - 60_000).toISOString()
  const reason = "Dispatch did not answer within 800 ms"
  const cached = { readAt, reason }
  const text = renderSessionAnswers(items, { now: Date.now(), total: items.length, cached }).text
  if (text === undefined) throw new Error("the fixture must render a list")
  expect(text).toContain(`As read at ${readAt}; this read failed: ${reason}.`)
  await answersRead(state, dispatch.base, items, readAt)
  await legacyRefresherOutcome(join(state, "sessions", SESSION), dispatch.base, text)
  const run = await runHook(env, sessionStart("resume", home))
  const context = contextOf(run, "SessionStart")
  expect(context).not.toContain("LEGACY-CACHED-UNTAKEN")
  expect(context).toBe(
    renderSessionAnswers([kept], { now: Date.now(), total: 1, cached }).text as string,
  )
  expectWithinDeadline(run)
})
