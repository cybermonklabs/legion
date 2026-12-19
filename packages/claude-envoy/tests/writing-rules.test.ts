import { expect, test } from "bun:test"
import { join, resolve } from "node:path"
import { writingRulesCompactions } from "@legion/envoy-client/dispatch-session-state"
import {
  RULES_MARKER,
  RULES_SESSION,
  rulesCliChild,
  writingRulesEnvironment,
  writingRulesStandin,
} from "@legion/envoy-client/test/writing-rules"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const makeRoot = temporaryDirectories("claude-written-rules")
const hook = resolve(import.meta.dir, "../hooks/session-hook.ts")

async function hookStart(
  root: string,
  url: string,
  source: string,
  extra: Record<string, string> = {},
  event = "SessionStart",
) {
  const child = Bun.spawn([process.execPath, hook, "open-asks"], {
    cwd: root,
    env: {
      ...writingRulesEnvironment(root, url, {
        DISPATCH_HOST: "claude",
        CLAUDE_CODE_SESSION_ID: RULES_SESSION,
        ...extra,
      }),
      ...NO_TRANSPILER_CACHE,
    },
    stdin: new TextEncoder().encode(
      JSON.stringify({ session_id: RULES_SESSION, source, hook_event_name: event, cwd: root }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  const outcome = Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  try {
    const [code, stdout, stderr] = await settled(
      "the real compaction hook process to exit",
      outcome,
    )
    expect(code, stderr).toBe(0)
    expect(stderr).not.toContain("could not count the completed compaction")
    return { code, stdout, stderr }
  } finally {
    if (child.exitCode === null) child.kill("SIGKILL")
    await child.exited
  }
}

test("the first write is refused once with the rules, the second posts, and a compaction brings the refusal back once", async () => {
  const root = makeRoot(),
    dispatch = writingRulesStandin(),
    server = dispatch.serve()
  const env = { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: RULES_SESSION }
  try {
    await hookStart(root, server.url, "startup")
    const first = await rulesCliChild(root, server.url, env)
    expect(first.code).toBe(1)
    expect(first.stdout).toContain(RULES_MARKER)
    expect(dispatch.posted()).toHaveLength(0)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    await hookStart(root, server.url, "compact")
    expect((await rulesCliChild(root, server.url, env)).code).toBe(1)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    expect(dispatch.posted()).toHaveLength(2)
    expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(1)
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(2)
  } finally {
    server.stop()
  }
})

test("with the refusal off, nothing is refused, before or after a compaction", async () => {
  const root = makeRoot(),
    dispatch = writingRulesStandin(),
    server = dispatch.serve()
  dispatch.state.refusal = "off"
  const env = { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: RULES_SESSION }
  try {
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    await hookStart(root, server.url, "compact")
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    expect(dispatch.posted()).toHaveLength(4)
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(0)
  } finally {
    server.stop()
  }
})

test("a call a person typed (DISPATCH_PERSON_TYPED=1) is never refused, and asks nothing about the rules", async () => {
  const root = makeRoot(),
    dispatch = writingRulesStandin(),
    server = dispatch.serve()
  try {
    const env = { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: RULES_SESSION }
    expect(
      (await rulesCliChild(root, server.url, { ...env, DISPATCH_PERSON_TYPED: "1" })).code,
    ).toBe(0)
    expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(0)
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(0)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(1)
    expect(dispatch.posted()).toHaveLength(1)
  } finally {
    server.stop()
  }
})

test("only SessionStart compact advances the nonempty ENVOY_SESSION_ID override used by the CLI", async () => {
  const root = makeRoot(),
    dispatch = writingRulesStandin(),
    server = dispatch.serve()
  const override = "rules-override",
    env = {
      ENVOY_SESSION_ID: override,
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: RULES_SESSION,
    }
  try {
    expect((await rulesCliChild(root, server.url, env)).code).toBe(1)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    for (const source of ["startup", "resume", "fork", "clear"])
      await hookStart(root, server.url, source, env)
    await hookStart(root, server.url, "compact", env, "SubagentStart")
    const dir = join(root, "state", "sessions", override)
    expect(writingRulesCompactions(dir)).toBe(0)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
    await hookStart(root, server.url, "compact", env)
    expect(writingRulesCompactions(dir)).toBe(1)
    expect(writingRulesCompactions(join(root, "state", "sessions", RULES_SESSION))).toBe(0)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(1)
    expect((await rulesCliChild(root, server.url, env)).code).toBe(0)
  } finally {
    server.stop()
  }
})
