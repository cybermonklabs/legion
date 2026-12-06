import { Database } from "bun:sqlite"
import { afterEach, expect, mock, spyOn, test } from "bun:test"
import { chmodSync, mkdirSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import shippedHooks from "../codex/hooks/hooks.json" with { type: "json" }
import {
  admissionHeld,
  admissionHookCommand,
  admissionHookReady,
  admissionHookResolved,
  claimAdmission,
  claimantAlive,
  hookResolutionArguments,
  hostBypassesTrust,
  nativeAdmissionReady,
  nativeMessageRows,
  observeAdmissionHook,
} from "../src/codex/codex-admission"
import type { NativeConfigLayer } from "../src/codex/codex-cli"
import { codexInboxDirectory, inboxContext, putInbox, takeInbox } from "../src/codex/codex-inbox"
import {
  dispatchPrompt,
  hookContextEntry,
  hookMessageIds,
  messageIdsOf,
} from "../src/codex/codex-message-id"
import { processStarted } from "../src/codex/codex-session-record"

const scratch = temporaryDirectories("codex-admission")
const host = { pid: process.pid, started: processStarted(process.pid) ?? "" }
restoreEnvironment(["CODEX_HOME"])
afterEach(() => mock.restore())

function setup() {
  const root = scratch()
  process.env["CODEX_HOME"] = root
  const transcriptPath = join(root, "rollout.jsonl")
  writeFileSync(transcriptPath, "")
  return { stateDirectory: root, sessionId: "session", transcriptPath }
}

function userRow(id: string): string {
  return `${JSON.stringify({
    type: "response_item",
    payload: {
      type: "message",
      role: "user",
      id: "native-1",
      content: [{ type: "input_text", text: dispatchPrompt(id, "words") }],
      internal_chat_message_metadata_passthrough: { content_item_kinds: ["user.text"] },
    },
  })}\n`
}

test("a complete claim belongs to the host and blocks another admission until death", () => {
  const options = setup()
  expect(claimAdmission(options, "m", host)).toBe(true)
  expect(admissionHeld(options, "m")).toBe(true)
  expect(claimAdmission(options, "m", host)).toBe(false)
  const db = new Database(join(options.stateDirectory, "codex-admission", "session.sqlite"))
  try {
    expect(db.query("SELECT pid, started FROM claims").get()).toEqual(host)
  } finally {
    db.close()
  }
})

test("a dead claimant permits readmission only without a native identity row; PID reuse is death", () => {
  const options = setup()
  expect(claimAdmission(options, "m", host)).toBe(true)
  const db = new Database(join(options.stateDirectory, "codex-admission", "session.sqlite"))
  try {
    db.exec("UPDATE claims SET started='an earlier process'")
  } finally {
    db.close()
  }
  expect(admissionHeld(options, "m")).toBe(false)
  expect(claimAdmission(options, "m", host)).toBe(true)
  writeFileSync(options.transcriptPath, userRow("m"))
  expect(nativeMessageRows(options.transcriptPath).get("m")).toBe("native-1")
  expect(claimAdmission(options, "m", host)).toBe(false)
})

test("corrupt state, an unreadable rollout and a failed process lookup never admit a duplicate", () => {
  const options = setup()
  expect(claimAdmission(options, "m", host)).toBe(true)
  writeFileSync(options.transcriptPath, "{broken}\n")
  expect(() => claimAdmission(options, "m", host)).toThrow()
  writeFileSync(options.transcriptPath, "")
  spyOn(process, "kill").mockImplementation(() => {
    throw Object.assign(new Error("denied"), { code: "EPERM" })
  })
  expect(() => claimantAlive(host)).toThrow("denied")
  mock.restore()
  writeFileSync(join(options.stateDirectory, "codex-admission", "session.sqlite"), "not SQLite")
  expect(() => claimAdmission(options, "m", host)).toThrow()
})

test("concurrent hook processes publish one complete durable claim", async () => {
  const options = setup()
  const script = join(options.stateDirectory, "claim.ts")
  writeFileSync(
    script,
    `import {claimAdmission} from ${JSON.stringify(join(import.meta.dir, "../src/codex/codex-admission.ts"))}; console.log(claimAdmission(${JSON.stringify(options)},"m",${JSON.stringify(host)}));`,
  )
  const children = Array.from({ length: 4 }, () =>
    Bun.spawn([process.execPath, script], { stdout: "pipe", stderr: "pipe" }),
  )
  const outputs = await Promise.all(
    children.map(async (child) => {
      const [out, error, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
      expect({ code, error }).toEqual({ code: 0, error: "" })
      return out.trim()
    }),
  )
  expect(outputs.sort()).toEqual(["false", "false", "false", "true"])
})

test("PostToolUse takes and queued prompts share one admission claim and native hook receipt", async () => {
  const options = setup()
  const inbox = codexInboxDirectory(options.stateDirectory, options.sessionId)
  await putInbox(inbox, { content: "words", dispatchMessageId: "m" })
  const admit = (item: { dispatchMessageId?: string | undefined }) =>
    claimAdmission(options, item.dispatchMessageId ?? "", host)
      ? ("take" as const)
      : ("skip" as const)
  const taken = await takeInbox(inbox, "hook", 8000, admit)
  expect(taken).toHaveLength(1)
  expect(claimAdmission(options, "m", host)).toBe(false)
  writeFileSync(
    options.transcriptPath,
    `${JSON.stringify({
      type: "response_item",
      payload: {
        type: "message",
        role: "developer",
        id: "hook-native",
        internal_chat_message_metadata_passthrough: {
          content_item_kinds: ["hooks.additional_context"],
        },
        content: [{ type: "input_text", text: inboxContext(taken.map(({ item }) => item)) }],
      },
    })}\n`,
  )
  expect(nativeMessageRows(options.transcriptPath).get("m")).toBe("hook-native")
  await putInbox(inbox, { content: "words", dispatchMessageId: "m" })
  expect(await takeInbox(inbox, "hook", 8000, admit)).toEqual([])
})

test("an undecided PostToolUse admission returns the line, in order, for a later taker", async () => {
  const options = setup()
  const inbox = codexInboxDirectory(options.stateDirectory, options.sessionId)
  await putInbox(inbox, { content: "first", dispatchMessageId: "m1" })
  await putInbox(inbox, { content: "second", dispatchMessageId: "m2" })
  expect(await takeInbox(inbox, "hook", 8000, () => "retry")).toEqual([])
  const later = await takeInbox(inbox, "server")
  expect(later.map(({ item }) => item.content)).toEqual(["first", "second"])
})

test("the shipped prompt hook stops only a marked prompt it cannot admit", async () => {
  const options = setup()
  const run = async (prompt: string) => {
    const child = Bun.spawn(
      [process.execPath, join(import.meta.dir, "..", "hooks", "codex-admission-hook.ts")],
      {
        env: {
          ...process.env,
          PLUGIN_DATA: options.stateDirectory,
          PLUGIN_ROOT: options.stateDirectory,
        },
        stdin: new TextEncoder().encode(
          JSON.stringify({
            prompt,
            session_id: "fork",
            transcript_path: null,
            cwd: options.stateDirectory,
          }),
        ),
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    const [stdout, , code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ])
    return { code, stdout }
  }
  expect(await run("ordinary words")).toEqual({ code: 0, stdout: "" })
  expect(await run(dispatchPrompt("m", "words"))).toEqual({
    code: 0,
    stdout: JSON.stringify({ continue: false, suppressOutput: true }),
  })
})

test("a declaration is not hook capability; native observation is bound to host and unchanged configuration", () => {
  const options = setup()
  const plugin = join(options.stateDirectory, "plugin")
  const cwd = join(options.stateDirectory, "work")
  mkdirSync(join(plugin, "hooks"), { recursive: true })
  mkdirSync(join(plugin, "dist"))
  mkdirSync(cwd)
  const config = join(options.stateDirectory, "config.toml")
  writeFileSync(config, "")
  process.env["CODEX_HOME"] = options.stateDirectory
  writeFileSync(join(plugin, "dist", "codex-admission-hook.js"), "hook")
  writeFileSync(join(plugin, "hooks", "hooks.json"), JSON.stringify(shippedHooks))
  expect(admissionHookReady(options, host, cwd, plugin, process.env)).toBe(false)
  observeAdmissionHook(options, host, cwd, plugin)
  expect(admissionHookReady(options, host, cwd, plugin, process.env)).toBe(true)
  expect(admissionHookReady(options, { ...host, started: "old" }, cwd, plugin, process.env)).toBe(
    false,
  )
  writeFileSync(config, "[features]\nhooks = false\n")
  expect(admissionHookReady(options, host, cwd, plugin, process.env)).toBe(false)
})

test("the hook Codex resolves for the session decides a host that has run no prompt", async () => {
  const options = setup()
  const plugin = join(options.stateDirectory, "plugin")
  const command = admissionHookCommand(plugin)
  const resolved = {
    key: "codex-envoy@native-proof:hooks/hooks.json:user_prompt_submit:0:0",
    currentHash: "sha256:one",
    eventName: "userPromptSubmit",
    handlerType: "command",
    command,
    async: false,
    enabled: true,
    trustStatus: "trusted",
  }
  expect(admissionHookResolved([resolved], plugin)).toBe(true)
  expect(admissionHookResolved([{ ...resolved, trustStatus: "managed" }], plugin)).toBe(true)
  // Absent, disabled, untrusted, modified, asynchronous, or another plugin's hook: never ready.
  expect(admissionHookResolved([], plugin)).toBe(false)
  expect(admissionHookResolved([{ ...resolved, enabled: false }], plugin)).toBe(false)
  expect(admissionHookResolved([{ ...resolved, trustStatus: "untrusted" }], plugin)).toBe(false)
  expect(admissionHookResolved([{ ...resolved, trustStatus: "modified" }], plugin)).toBe(false)
  expect(admissionHookResolved([{ ...resolved, async: true }], plugin)).toBe(false)
  expect(admissionHookResolved([{ ...resolved, command: "bun elsewhere.js" }], plugin)).toBe(false)
  expect(admissionHookResolved([{ ...resolved, eventName: "postToolUse" }], plugin)).toBe(false)
  // A host running without persisted hook trust runs its enabled hooks all the same.
  expect(admissionHookResolved([{ ...resolved, trustStatus: "untrusted" }], plugin, true)).toBe(
    true,
  )
  expect(admissionHookResolved([{ ...resolved, enabled: false }], plugin, true)).toBe(false)

  const host = { pid: process.pid, started: processStarted(process.pid) ?? "" }
  const ready = (argv: readonly string[], hooks: (typeof resolved)[] = [resolved]) =>
    nativeAdmissionReady(
      options,
      host,
      options.stateDirectory,
      plugin,
      process.env,
      argv,
      async () => hooks,
      async () => [],
    )
  expect(await ready(["codex", "resume", "s1"])).toBe(true)
  // The host's own feature and config arguments reach the listing, so hooks it turned off are
  // not listed; no readable arguments admit nothing.
  const args = (argv: readonly string[]) =>
    hookResolutionArguments(argv, process.env, async () => [])
  expect(await args(["codex", "--disable", "hooks", "resume", "s1"])).toEqual([
    "--disable",
    "hooks",
  ])
  expect(await args(["codex", "-c", "features.hooks=false"])).toEqual([
    "-c",
    "features.hooks=false",
  ])
  expect(await args(["codex", "--config=features.hooks=false"])).toEqual([
    "-c",
    "features.hooks=false",
  ])
  // A prompt's own text is no option of the host: Codex ends its options at `--`, and takes the
  // values of the options before it.
  expect(hostBypassesTrust(["codex", "--dangerously-bypass-hook-trust", "write it"])).toBe(true)
  expect(hostBypassesTrust(["codex", "--", "--dangerously-bypass-hook-trust"])).toBe(false)
  expect(hostBypassesTrust(["codex", "-m", "--dangerously-bypass-hook-trust"])).toBe(false)
  expect(hostBypassesTrust(["codex", "resume", "--last"])).toBe(false)
  expect(
    await nativeAdmissionReady(
      options,
      host,
      options.stateDirectory,
      plugin,
      process.env,
      undefined,
      async () => [resolved],
      async () => [],
    ),
  ).toBe(false)
})

test("a profile's features yield only to the native loader's active higher layers", async () => {
  const options = setup()
  const home = join(options.stateDirectory, "codex-home")
  const cwd = join(options.stateDirectory, "work")
  mkdirSync(join(cwd, ".codex"), { recursive: true })
  mkdirSync(home, { recursive: true })
  const env = { ...process.env, CODEX_HOME: home }
  let layers: NativeConfigLayer[] = []
  const readLayers = mock(async (_overrides: readonly string[]) => layers)
  const args = (argv: readonly string[]) => hookResolutionArguments(argv, env, readLayers)
  writeFileSync(join(home, "work.config.toml"), "[features]\nhooks = false\nplugins = true\n")
  expect(await args(["codex", "--profile", "work"])).toEqual([
    "-c",
    "features.hooks=false",
    "-c",
    "features.plugins=true",
  ])
  // A file's existence establishes no trust or discovery boundary. The native loader can
  // exclude it entirely, or include it with a disabledReason; neither overrides the profile.
  writeFileSync(join(cwd, ".codex", "config.toml"), "[features]\nhooks = true\n")
  expect(await args(["codex", "-p", "work"])).toEqual([
    "-c",
    "features.hooks=false",
    "-c",
    "features.plugins=true",
  ])
  layers = [
    {
      name: { type: "project" },
      config: { features: { hooks: true } },
      disabledReason: "project is untrusted",
    },
  ]
  expect(await args(["codex", "-p", "work"])).toEqual([
    "-c",
    "features.hooks=false",
    "-c",
    "features.plugins=true",
  ])
  // The same project setting overrides the profile once the native loader activates it.
  layers = [{ name: { type: "project" }, config: { features: { hooks: true } } }]
  expect(await args(["codex", "-p", "work"])).toEqual(["-c", "features.plugins=true"])
  expect(await args(["codex", "-pwork"])).toEqual(["-c", "features.plugins=true"])
  writeFileSync(join(home, "other.config.toml"), "[features]\nskills = false\n")
  expect(await args(["codex", "-p", "work", "-p", "other"])).toEqual([
    "-c",
    "features.skills=false",
  ])
  // Native session layers also cover table/quoted-key -c overrides; do not parse them again.
  layers.push({ name: { type: "sessionFlags" }, config: { features: { plugins: false } } })
  expect(await args(["codex", "-c", "features.plugins=false", "-p", "work"])).toEqual([
    "-c",
    "features.plugins=false",
  ])
  expect(readLayers.mock.calls.at(-1)?.[0]).toEqual(["-c", "features.plugins=false"])
  expect(await args(["codex", "--disable", "plugins", "-p", "work"])).toEqual([
    "--disable",
    "plugins",
  ])
  expect(readLayers.mock.calls.at(-1)?.[0]).toEqual(["--disable", "plugins"])
  // Codex layers nothing for an absent profile. Unreadable/unparseable files and a failed
  // native layer query leave admission unknown instead of assuming a project is active.
  expect(await args(["codex", "--profile", "absent"])).toEqual([])
  writeFileSync(join(home, "broken.config.toml"), "[features\n")
  expect(await args(["codex", "--profile", "broken"])).toBeUndefined()
  chmodSync(join(home, "other.config.toml"), 0o000)
  expect(await args(["codex", "--profile", "other"])).toBeUndefined()
  expect(await args(["codex", "--profile"])).toBeUndefined()
  await expect(
    hookResolutionArguments(["codex", "-pwork"], env, async () => {
      throw new Error("configuration is unreadable")
    }),
  ).rejects.toThrow("configuration is unreadable")
})

test("an app server that cannot list hooks leaves the capability unknown", async () => {
  const options = setup()
  await expect(
    nativeAdmissionReady(
      options,
      { pid: process.pid, started: processStarted(process.pid) ?? "" },
      options.stateDirectory,
      join(options.stateDirectory, "plugin"),
      process.env,
      ["codex", "resume", "s1"],
      async () => {
        throw new Error("app server exited 1")
      },
      async () => [],
    ),
  ).rejects.toThrow("app server exited 1")
})

test("Codex caches a false capability lookup until host, hook, trust or configuration changes", async () => {
  const options = setup()
  const plugin = join(options.stateDirectory, "plugin")
  const cwd = join(options.stateDirectory, "work")
  mkdirSync(join(plugin, "hooks"), { recursive: true })
  mkdirSync(join(plugin, "dist"))
  mkdirSync(cwd)
  const manifest = join(plugin, "hooks", "hooks.json")
  const bundle = join(plugin, "dist", "codex-admission-hook.js")
  writeFileSync(manifest, "{}")
  writeFileSync(bundle, "hook")
  const env = { ...process.env, CODEX_HOME: options.stateDirectory }
  const hooks = mock(async (_args: readonly string[]) => [])
  const layers = mock(async (_args: readonly string[]): Promise<NativeConfigLayer[]> => [])
  const ready = (argv: readonly string[] = ["codex"]) =>
    nativeAdmissionReady(options, host, cwd, plugin, env, argv, hooks, layers)
  expect(await Promise.all([ready(), ready()])).toEqual([false, false])
  expect(hooks).toHaveBeenCalledTimes(1)
  writeFileSync(join(options.stateDirectory, "config.toml"), "[hooks.state.test]\nenabled=false")
  expect(await ready()).toBe(false)
  expect(hooks).toHaveBeenCalledTimes(2)
  writeFileSync(manifest, '{"hooks":{}}')
  expect(await ready()).toBe(false)
  expect(hooks).toHaveBeenCalledTimes(3)
  writeFileSync(bundle, "changed hook")
  expect(await ready()).toBe(false)
  expect(hooks).toHaveBeenCalledTimes(4)
  expect(await ready(["codex", "--disable", "hooks"])).toBe(false)
  expect(hooks).toHaveBeenCalledTimes(5)
  // A genuine hook execution proves capability even after that cached false answer.
  writeFileSync(manifest, JSON.stringify(shippedHooks))
  observeAdmissionHook(options, host, cwd, plugin)
  expect(await ready()).toBe(true)
  expect(hooks).toHaveBeenCalledTimes(5)
})

// One `codex app-server` that timed out must not refuse every later Send of the host's run.
test("a failed capability lookup is not kept: a later check with nothing changed asks Codex again", async () => {
  const options = setup()
  const plugin = join(options.stateDirectory, "plugin")
  const cwd = join(options.stateDirectory, "work")
  mkdirSync(cwd)
  const env = { ...process.env, CODEX_HOME: options.stateDirectory }
  const resolved = {
    key: "codex-envoy@native-proof:hooks/hooks.json:user_prompt_submit:0:0",
    currentHash: "sha256:one",
    eventName: "userPromptSubmit",
    handlerType: "command",
    command: admissionHookCommand(plugin),
    async: false,
    enabled: true,
    trustStatus: "trusted",
  }
  let lookups = 0
  const ready = () =>
    nativeAdmissionReady(
      options,
      host,
      cwd,
      plugin,
      env,
      ["codex"],
      async () => {
        lookups++
        if (lookups === 1) throw new Error("codex app-server timed out")
        return [resolved]
      },
      async () => [],
    )
  await expect(ready()).rejects.toThrow("codex app-server timed out")
  expect(await ready()).toBe(true)
  expect(lookups).toBe(2)
})

test("Codex hook receipt framing survives prose changes and ignores equal unframed words", () => {
  const entry = hookContextEntry("m / 1", "ordinary words")
  expect(
    hookMessageIds(entry.replace("A person wrote to you from Dispatch:", "Changed prose:")),
  ).toEqual(["m / 1"])
  expect(hookMessageIds("ordinary words")).toEqual([])
  expect(hookMessageIds(dispatchPrompt("m / 1", "ordinary words"))).toEqual([])
  expect(
    hookMessageIds(
      `A person wrote to you from Dispatch:\n${dispatchPrompt("m / 1", "ordinary words")}`,
    ),
  ).toEqual([])
  expect(
    messageIdsOf({
      kind: "hook-context",
      id: "unframed",
      at: 0,
      text: `A person wrote to you from Dispatch:\n${dispatchPrompt("m / 1", "ordinary words")}`,
    }),
  ).toEqual([])
  expect(messageIdsOf({ kind: "user", id: "u", at: 0, text: "ordinary words" })).toEqual([])
  expect(messageIdsOf({ kind: "hook-context", id: "h", at: 0, text: entry })).toEqual(["m / 1"])
  expect(
    messageIdsOf({ kind: "native-user", id: "u", at: 0, text: dispatchPrompt("m", "words") }),
  ).toEqual(["m"])
})
