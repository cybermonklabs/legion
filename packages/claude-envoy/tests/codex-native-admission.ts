// Run after building --codex-out. This replaces only the model, never the native Codex host.
// A wrapper around the shipped hook records its actual control output and can hold that output
// after the durable claim, so SIGKILL hits the pre-rollout boundary without a timing guess.

import { Database } from "bun:sqlite"
import assert from "node:assert/strict"
import {
  appendFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import type { RenderInboundResult } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import type { Subprocess } from "bun"
import { z } from "zod"
import {
  admissionHeld,
  admissionHookReady,
  admissionHookResolved,
  hookResolutionArguments,
  nativeAdmissionReady,
  nativeMessageRows,
} from "../src/codex/codex-admission"
import { listNativeHooks, queueMessage, readNativeConfigLayers } from "../src/codex/codex-cli"
import { dispatchPrompt } from "../src/codex/codex-message-id"
import {
  codexArguments,
  codexSessionRecordFile,
  readCodexSessionRecord,
  resumedSessionRecord,
} from "../src/codex/codex-session-record"
import { CODEX_ADMISSION_REFUSAL, createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { processStarted } from "../src/session-identity"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"

const codex = z.string().min(1).parse(process.env["LEGION_TEST_CODEX"])
const built = z.string().min(1).parse(process.env["LEGION_TEST_CODEX_PLUGIN"])
const [mode, capability, ...extra] = process.argv.slice(2)
const served = mode === "--served"
const servedCapability = served
  ? z.enum(["missing", "disabled", "untrusted"]).parse(capability)
  : undefined
if ((!served && mode !== undefined) || extra.length > 0)
  throw new Error("usage: codex-native-admission.ts [--served missing|disabled|untrusted]")
const servedConfig = served
  ? z.string().min(1).parse(process.env["LEGION_TEST_ENVOY_CONFIG"])
  : undefined
const root = mkdtempSync(join(tmpdir(), "codex-native-admission-"))
const version = Bun.spawnSync([codex, "--version"]).stdout.toString().trim()
assert.equal(version, "codex-cli 0.154.0")
let posts = 0
const requests: { thread_id: string; turn_id: string; thread_source: string }[] = []
const model = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    if (request.method !== "POST") return Response.json({ data: [] })
    await request.json()
    const metadata = z
      .object({
        thread_id: z.string().min(1),
        turn_id: z.string().min(1),
        thread_source: z.string(),
      })
      .parse(JSON.parse(request.headers.get("x-codex-turn-metadata") ?? "{}"))
    requests.push(metadata)
    appendFileSync(join(root, "model-request-identities.jsonl"), `${JSON.stringify(metadata)}\n`)
    posts++
    const id = `response_${posts}`
    const events = [
      { type: "response.created", response: { id } },
      {
        type: "response.output_item.done",
        item: {
          type: "message",
          id: `msg_${posts}`,
          role: "assistant",
          status: "completed",
          content: [{ type: "output_text", text: "complete", annotations: [] }],
        },
      },
      {
        type: "response.completed",
        response: {
          id,
          usage: {
            input_tokens: 1,
            output_tokens: 1,
            total_tokens: 2,
            input_tokens_details: { cached_tokens: 0 },
            output_tokens_details: { reasoning_tokens: 0 },
          },
        },
      },
    ]
    return new Response(
      events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
      { headers: { "content-type": "text/event-stream" } },
    )
  },
})
const children: Subprocess[] = []
const terminals: Bun.Terminal[] = []

async function until<T>(
  read: () => T | undefined | Promise<T | undefined>,
  description: string,
): Promise<T> {
  const end = Date.now() + 60_000
  while (Date.now() < end) {
    const value = await read()
    if (value !== undefined) return value
    await Bun.sleep(25)
  }
  throw new Error(`native proof timed out: ${description}; evidence ${root}`)
}

interface Rig {
  work: string
  cwd: string
  env: NodeJS.ProcessEnv
  codexHome: string
  stateDirectory: string
  installed: string
  decisions: string
  gate: string
  held: string
}
async function prepare(
  name: string,
  missing = false,
  trust = true,
  projectTrusted = true,
): Promise<Rig> {
  const work = join(root, name)
  const home = join(work, "home")
  const codexHome = join(work, "codex")
  const market = join(work, "market")
  const plugin = join(market, "plugins", "codex-envoy")
  const cwd = join(work, "cwd")
  for (const directory of [home, codexHome, cwd, join(market, ".agents", "plugins")])
    mkdirSync(directory, { recursive: true })
  cpSync(resolve(built), plugin, { recursive: true })
  const decisions = join(work, "decisions.jsonl")
  const gate = join(work, "hold")
  const held = join(work, "held.json")
  const hook = join(plugin, "dist", "codex-admission-hook.js")
  renameSync(hook, `${hook}.real.js`)
  writeFileSync(
    hook,
    `import {appendFileSync,existsSync,writeFileSync} from 'node:fs';
const input=await Bun.stdin.text();const value=JSON.parse(input);
const child=Bun.spawn([process.execPath,${JSON.stringify(`${hook}.real.js`)}],{stdin:new TextEncoder().encode(input),stdout:'pipe',stderr:'pipe'});
const [output,error,code]=await Promise.all([new Response(child.stdout).text(),new Response(child.stderr).text(),child.exited]);
if(error)process.stderr.write(error);if(code!==0)throw new Error('shipped hook failed');
const blocked=output ? JSON.parse(output).continue===false : false;
const marked=value.prompt.startsWith('[[dispatch-message:');
appendFileSync(${JSON.stringify(decisions)},JSON.stringify({marked,blocked,session:value.session_id})+'\\n');
if(marked&&!blocked&&existsSync(${JSON.stringify(gate)})){writeFileSync(${JSON.stringify(held)},JSON.stringify({pid:process.pid}));await Bun.sleep(60_000);}
process.stdout.write(output);`,
  )
  if (missing) {
    const file = join(plugin, "hooks", "hooks.json")
    const manifest = JSON.parse(readFileSync(file, "utf8"))
    delete manifest.hooks.UserPromptSubmit
    writeFileSync(file, JSON.stringify(manifest))
  }
  writeFileSync(
    join(market, ".agents", "plugins", "marketplace.json"),
    JSON.stringify({
      name: "native-proof",
      plugins: [
        {
          name: "codex-envoy",
          category: "Productivity",
          policy: { authentication: "ON_INSTALL", installation: "AVAILABLE" },
          source: { source: "local", path: "./plugins/codex-envoy" },
        },
      ],
    }),
  )
  writeFileSync(
    join(codexHome, "config.toml"),
    `model="standin-model"\nmodel_provider="fixture"\napproval_policy="never"\nsandbox_mode="read-only"\n[model_providers.fixture]\nname="local model fixture"\nbase_url="${model.url.origin}/v1"\nwire_api="responses"\nrequires_openai_auth=false\n[projects.${JSON.stringify(cwd)}]\ntrust_level="${projectTrusted ? "trusted" : "untrusted"}"\n`,
  )
  const env = {
    HOME: home,
    CODEX_HOME: codexHome,
    PATH: process.env["PATH"] ?? "",
    TMPDIR: work,
    TERM: "xterm-256color",
    LANG: "C.UTF-8",
    XDG_CONFIG_HOME: join(home, ".config"),
    ...(servedConfig === undefined ? {} : { ENVOY_CONFIG_FILE: servedConfig }),
    XDG_STATE_HOME: join(home, ".local", "state"),
  }
  for (const args of [
    ["plugin", "marketplace", "add", market],
    ["plugin", "add", "codex-envoy@native-proof"],
  ]) {
    const result = Bun.spawnSync([codex, ...args], { env, cwd, stderr: "pipe" })
    assert.equal(result.exitCode, 0, result.stderr.toString())
  }
  const stateDirectory = join(codexHome, "plugins", "data", "codex-envoy-native-proof")
  // Native installation copies the package; its hook wrapper must run the installed real bundle.
  const installed = join(codexHome, "plugins", "cache", "native-proof", "codex-envoy", "1.0.0")
  const rig = { work, cwd, env, codexHome, stateDirectory, installed, decisions, gate, held }
  // What the person's own hook review writes: the hash Codex resolved for each installed hook,
  // so the host runs them without `--dangerously-bypass-hook-trust`, as a reviewed install does.
  if (trust) {
    for (const hook of await listNativeHooks(codexCommand(rig), cwd)) {
      appendFileSync(
        join(codexHome, "config.toml"),
        `\n[hooks.state.${JSON.stringify(hook.key)}]\ntrusted_hash = ${JSON.stringify(hook.currentHash)}\n`,
      )
    }
  }
  return rig
}

function codexCommand(rig: Rig) {
  return { codexHome: rig.codexHome, env: rig.env, executable: codex }
}

/** Starts a host in a terminal of its own. `args` are the host's own arguments; no
 *  `--dangerously-bypass-hook-trust` is ever passed, so each rig's own trust state decides
 *  whether its hooks run, as it does for a person. */
function spawnHost(rig: Rig, args: readonly string[]) {
  const terminal = new Bun.Terminal({
    cols: 120,
    rows: 40,
    data(term, bytes) {
      const text = new TextDecoder().decode(bytes)
      appendFileSync(join(rig.work, "terminal.log"), bytes)
      if (text.includes("\x1b[6n")) term.write("\x1b[1;1R")
      if (text.includes("\x1b[c")) term.write("\x1b[?1;2c")
      if (text.includes("]10;?")) term.write("\x1b]10;rgb:ffff/ffff/ffff\x1b\\")
      if (text.includes("]11;?")) term.write("\x1b]11;rgb:0000/0000/0000\x1b\\")
    },
  })
  terminals.push(terminal)
  const child = Bun.spawn([codex, ...args, "--no-alt-screen"], {
    env: rig.env,
    cwd: rig.cwd,
    terminal,
  })
  children.push(child)
  if (served) {
    const started = processStarted(child.pid)
    assert.ok(started, "the served native host exited before its identity was recorded")
    console.log(
      JSON.stringify({
        kind: "served-codex-started",
        capability: servedCapability,
        pid: child.pid,
        start: started,
        evidence: root,
      }),
    )
  }
  return { child, terminal }
}

/** What the host has drawn so far, without the escape sequences that place it on the screen. */
const ESCAPE = String.fromCharCode(27)
function terminalText(rig: Rig): string {
  const log = join(rig.work, "terminal.log")
  return existsSync(log)
    ? readFileSync(log, "utf8").replaceAll(new RegExp(`${ESCAPE}\\[[\\d;?]*[a-zA-Z]`, "g"), "")
    : ""
}

/** A host that runs one control prompt, so its session is recorded and its first turn is done. */
async function start(rig: Rig, sessionId?: string) {
  const beforeStart = posts
  let completedBefore = 0
  if (sessionId !== undefined) {
    for (const file of new Bun.Glob(`**/*${sessionId}.jsonl`).scanSync(
      join(rig.codexHome, "sessions"),
    )) {
      completedBefore += readFileSync(join(rig.codexHome, "sessions", file), "utf8")
        .split("\n")
        .filter((line) => {
          if (!line) return false
          return JSON.parse(line).payload?.type === "task_complete"
        }).length
    }
  }
  const { child } = spawnHost(rig, [...(sessionId ? ["resume", sessionId] : []), "native-control"])
  const record = await until(async () => {
    const found = await readCodexSessionRecord(
      codexSessionRecordFile(rig.stateDirectory, child.pid),
    )
    return found?.transcript_path ? found : undefined
  }, "native SessionStart record")
  const options = {
    stateDirectory: rig.stateDirectory,
    sessionId: record.session_id,
    transcriptPath: record.transcript_path ?? "",
  }
  await until(() => {
    const completed = readFileSync(options.transcriptPath, "utf8")
      .split("\n")
      .filter((line) => line && JSON.parse(line).payload?.type === "task_complete").length
    return posts > beforeStart && completed > completedBefore ? true : undefined
  }, "native control turn completion")
  return { child, record, options }
}

async function queue(rig: Rig, session: string, message: string): Promise<void> {
  await queueMessage(
    { executable: codex, codexHome: rig.codexHome, env: rig.env },
    session,
    message,
  )
}
function decisions(rig: Rig): { marked: boolean; blocked: boolean }[] {
  return existsSync(rig.decisions)
    ? readFileSync(rig.decisions, "utf8")
        .trim()
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line))
    : []
}
function userCopies(path: string, messageId: string): number {
  return readFileSync(path, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line))
    .filter(
      (row) =>
        row.type === "response_item" &&
        row.payload?.role === "user" &&
        row.payload?.content?.some((part: { text?: string }) =>
          part.text?.startsWith(dispatchPrompt(messageId, "")),
        ),
    ).length
}

/** The router the plugin's MCP server builds, with the server's own admission decision for the
 *  live host `child`: its persisted hook observation, else the hooks Codex resolves for it. */
function nativeRouter(options: {
  rig: Rig
  admission: { stateDirectory: string; sessionId: string; transcriptPath: string }
  child: Subprocess
  state: ReturnType<typeof userTurnState>
  messageId: string
  onAccept?: () => void
  reply?: (result: { readonly body?: string; readonly error?: string }) => Promise<void>
  onReceipt: () => void
  deliver: (text: string) => Promise<void>
  warn: (text: string) => void
}) {
  const { rig, admission, child, state, messageId } = options
  return createCodexUserTurnRouter({
    taken: () => undefined,
    sessionId: () => admission.sessionId,
    state,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => {
          options.onAccept?.()
          return {
            message_id: messageId,
            body: "native-proof",
            delivery: "steer",
            write_receipt: "pending",
          }
        },
        recoverMessageDelivery: async () => ({
          message_id: messageId,
          body: "native-proof",
          delivery: "steer",
          write_receipt: "pending",
        }),
        confirmMessageDeliveryWritten: async () => {
          options.onReceipt()
          return {
            message_id: messageId,
            body: "native-proof",
            delivery: "steer",
            write_receipt: "written",
          }
        },
      }) as unknown as DispatchClient,
    nativeAdmission: {
      ready: () =>
        nativeAdmissionReady(
          admission,
          { pid: child.pid, started: processStarted(child.pid) ?? "" },
          rig.cwd,
          rig.installed,
          rig.env,
          codexArguments(child.pid),
          (overrides) => listNativeHooks(codexCommand(rig), rig.cwd, overrides),
          (overrides) => readNativeConfigLayers(codexCommand(rig), rig.cwd, overrides),
        ),
      held: (id) => admissionHeld(admission, id),
    },
    deliver: (item) => options.deliver(dispatchPrompt(item.dispatchMessageId ?? "", item.content)),
    wasWritten: (id) => nativeMessageRows(admission.transcriptPath).has(id),
    expect: () => undefined,
    ask: async () => {
      throw new Error("no side question")
    },
    reply: async (_delivery, result) => {
      if (options.reply === undefined) throw new Error("no refusal")
      await options.reply(result)
    },
    warn: options.warn,
  })
}

// Shared native capability setup: the served mode changes neither the resolver nor the router.
async function startCapability(rig: Rig, capability: string, profiled = false) {
  const rollouts = (): string[] => {
    const directory = join(rig.codexHome, "sessions")
    if (!existsSync(directory)) return []
    return [...new Bun.Glob("**/rollout-*.jsonl").scanSync({ absolute: true, cwd: directory })]
  }
  const before = new Set(rollouts())
  const { child, terminal } = spawnHost(rig, [
    ...(capability === "disabled" ? ["--disable", "hooks"] : []),
    ...(profiled ? ["--profile", "off"] : []),
    "native-control",
  ])
  if (capability === "untrusted") {
    // Continue without trusting at Codex's own review, as the person does in this control: `3`
    // chooses it, and no Enter follows, since Enter on the default option opens Review hooks.
    // The first `3` waits until the terminal has drawn no byte for 300 ms, so the key reaches
    // Codex's input loop, and a `3` after which Codex draws nothing for 2 s is written again.
    // The review is left once the session's initial prompt is drawn after the menu's last
    // footer; no key is written after that. This one `until` bounds the menu and every press.
    const footer = "Press enter to confirm or esc to go back"
    const log = join(rig.work, "terminal.log")
    let drawn = 0
    let drawnAt = Date.now()
    let pressedAt: number | undefined
    let presses = 0
    await until(() => {
      const now = Date.now()
      const size = existsSync(log) ? readFileSync(log).byteLength : 0
      if (size !== drawn) {
        drawn = size
        drawnAt = now
      }
      const text = terminalText(rig)
      const menu = text.lastIndexOf(footer)
      if (!text.includes("Hooks need review") || menu < 0) return undefined
      if (text.slice(menu + footer.length).includes("native-control")) return true
      const due =
        pressedAt === undefined
          ? now - drawnAt >= 300
          : drawnAt <= pressedAt && now - pressedAt >= 2_000
      if (due) {
        terminal.write("3")
        presses++
        pressedAt = now
      }
      return undefined
    }, "the untrusted host to leave its hook review")
    if (served)
      console.log(JSON.stringify({ kind: "served-codex-hook-review", capability, presses }))
  }
  const transcript = await until(
    () => rollouts().find((path) => !before.has(path)),
    `the ${capability} control host's own transcript`,
  )
  const sessionId = z.string().parse(/rollout-.*-([0-9a-f-]{36})\.jsonl$/.exec(transcript)?.[1])
  await until(
    () =>
      readFileSync(transcript, "utf8")
        .split("\n")
        .some((line) => line && JSON.parse(line).payload?.type === "task_complete")
        ? true
        : undefined,
    `the ${capability} control host's first turn`,
  )
  return { child, transcript, sessionId }
}

async function nativeProof(): Promise<void> {
  const duplicate = await prepare("duplicate")
  const first = await start(duplicate)
  const before = requests.filter((request) => request.thread_id === first.record.session_id).length
  const id = "11111111-1111-4111-8111-111111111111"
  await queue(duplicate, first.record.session_id, dispatchPrompt(id, "native-proof"))
  await queue(duplicate, first.record.session_id, dispatchPrompt(id, "native-proof"))
  await until(
    () => (decisions(duplicate).filter((row) => row.marked).length === 2 ? true : undefined),
    "both queued copies reach the real hook",
  )
  await until(
    () =>
      nativeMessageRows(first.options.transcriptPath).has(id) &&
      requests.filter((request) => request.thread_id === first.record.session_id).length ===
        before + 1
        ? true
        : undefined,
    "one native write and one model request",
  )
  assert.equal(userCopies(first.options.transcriptPath, id), 1)
  assert.deepEqual(
    decisions(duplicate)
      .filter((row) => row.marked)
      .map((row) => row.blocked)
      .sort(),
    [false, true],
  )
  console.log(
    JSON.stringify({
      case: "duplicate-native-queue",
      version,
      nativeUserRows: 1,
      modelPosts:
        requests.filter((request) => request.thread_id === first.record.session_id).length - before,
      blocked: 1,
      // Codex also makes independent system-thread title requests. They are not user turns.
      auxiliarySystemModelPosts: requests.filter((request) => request.thread_source === "system")
        .length,
    }),
  )
  first.child.kill("SIGKILL")
  await first.child.exited

  // Remove only admission, not queueing or the native host. Without the hook both copies
  // must reach the rollout, so the one-row case above cannot pass through native queue dedupe.
  const withoutHook = await prepare("duplicate-without-hook", true)
  const unguarded = await start(withoutHook)
  const unguardedId = "44444444-4444-4444-8444-444444444444"
  const beforeUnguarded = requests.filter(
    (request) => request.thread_id === unguarded.record.session_id,
  ).length
  await queue(withoutHook, unguarded.record.session_id, dispatchPrompt(unguardedId, "native-proof"))
  await queue(withoutHook, unguarded.record.session_id, dispatchPrompt(unguardedId, "native-proof"))
  await until(
    () => (userCopies(unguarded.options.transcriptPath, unguardedId) === 2 ? true : undefined),
    "both queued copies become native user rows without admission",
  )
  assert.equal(userCopies(unguarded.options.transcriptPath, unguardedId), 2)
  assert.deepEqual(decisions(withoutHook), [])
  console.log(
    JSON.stringify({
      case: "duplicate-native-queue-without-hook",
      version,
      nativeUserRows: userCopies(unguarded.options.transcriptPath, unguardedId),
      modelPosts:
        requests.filter((request) => request.thread_id === unguarded.record.session_id).length -
        beforeUnguarded,
      hookExecutions: decisions(withoutHook).length,
    }),
  )
  unguarded.child.kill("SIGKILL")
  await unguarded.child.exited

  const killed = await prepare("killed")
  const original = await start(killed)
  const messageId = "22222222-2222-4222-8222-222222222222"
  writeFileSync(killed.gate, "")
  const file = userTurnStateFile(killed.stateDirectory, original.record.session_id)
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(`${messageId}#1`)
  await queue(killed, original.record.session_id, dispatchPrompt(messageId, "native-proof"))
  await state.queuedAtHost(`${messageId}#1`)
  const held = await until(
    () => (existsSync(killed.held) ? JSON.parse(readFileSync(killed.held, "utf8")) : undefined),
    "shipped hook's durable claim before returning",
  )
  const db = new Database(
    join(killed.stateDirectory, "codex-admission", `${original.record.session_id}.sqlite`),
  )
  try {
    assert.equal(
      db
        .query<{ pid: number }, [string]>("SELECT pid FROM claims WHERE message_id=?")
        .get(messageId)?.pid,
      original.child.pid,
    )
  } finally {
    db.close()
  }
  assert.equal(userCopies(original.options.transcriptPath, messageId), 0)
  original.child.kill("SIGKILL")
  await original.child.exited
  try {
    process.kill(held.pid, "SIGKILL")
  } catch (error) {
    if (!(error instanceof Error && "code" in error && error.code === "ESRCH")) throw error
  }
  rmSync(killed.gate)
  // The person types nothing after the stop: the host is resumed idle, so no `SessionStart` hook
  // runs and no prompt reaches it. Everything below is the plugin's own recovery.
  const decisionsBeforeResume = decisions(killed).length
  // `resume --last` names no session in its own arguments, so the plugin can only bind the
  // session by the transcript the host holds open.
  const { child: resumedChild } = spawnHost(killed, ["resume", "--last"])
  const resumedRecord = await until(
    () => resumedSessionRecord(resumedChild.pid, killed.env),
    "the resumed host's own session record, before any prompt",
  )
  assert.equal(resumedRecord.session_id, original.record.session_id)
  assert.equal(
    codexArguments(resumedChild.pid)?.includes(original.record.session_id),
    false,
    "the resumed host's arguments name no session",
  )
  assert.equal(
    existsSync(codexSessionRecordFile(killed.stateDirectory, resumedChild.pid)),
    false,
    "a resumed idle host writes no SessionStart record",
  )
  const resumedOptions = {
    stateDirectory: killed.stateDirectory,
    sessionId: resumedRecord.session_id,
    transcriptPath: resumedRecord.transcript_path ?? "",
  }
  const resumedHost = { pid: resumedChild.pid, started: processStarted(resumedChild.pid) ?? "" }
  // The resumed host ran no hook of its own, so its capability can only come from the hooks
  // Codex resolves for it.
  assert.equal(
    admissionHookReady(resumedOptions, resumedHost, killed.cwd, killed.installed, killed.env),
    false,
  )
  assert.equal(
    await nativeAdmissionReady(
      resumedOptions,
      resumedHost,
      killed.cwd,
      killed.installed,
      killed.env,
      codexArguments(resumedChild.pid),
      (overrides) => listNativeHooks(codexCommand(killed), killed.cwd, overrides),
      (overrides) => readNativeConfigLayers(codexCommand(killed), killed.cwd, overrides),
    ),
    true,
  )
  const resumeBefore = requests.filter(
    (request) => request.thread_id === resumedRecord.session_id,
  ).length
  let receipts = 0
  const restored = userTurnState(file, await readUserTurnState(file))
  const router = nativeRouter({
    rig: killed,
    admission: resumedOptions,
    child: resumedChild,
    state: restored,
    messageId,
    onReceipt: () => {
      receipts++
    },
    deliver: (text) => queue(killed, resumedRecord.session_id, text),
    warn: (text) => {
      throw new Error(text)
    },
  })
  assert.equal(decisions(killed).length, decisionsBeforeResume, "no hook ran on the resumed host")
  await router.recover?.()
  await until(
    () =>
      nativeMessageRows(resumedOptions.transcriptPath).has(messageId) &&
      requests.filter((request) => request.thread_id === resumedRecord.session_id).length ===
        resumeBefore + 1
        ? true
        : undefined,
    "resumed reservation's one native write",
  )
  await router.recover?.()
  assert.equal(receipts, 1)
  assert.equal(userCopies(resumedOptions.transcriptPath, messageId), 1)
  console.log(
    JSON.stringify({
      case: "killed-after-claim-before-row",
      version,
      nativeUserRowsBeforeKill: 0,
      promptsAfterResume: 0,
      nativeUserRowsAfterResume: 1,
      modelPostsAfterRecovery:
        requests.filter((request) => request.thread_id === resumedRecord.session_id).length -
        resumeBefore,
      positiveReceipts: receipts,
    }),
  )
  resumedChild.kill("SIGKILL")
  await resumedChild.exited
  for (const capability of [
    "missing",
    "disabled",
    "untrusted",
    "profile-disabled",
    "untrusted-project-profile-disabled",
  ] as const) {
    // Hook trust and project trust are different. The collision install trusts its hook but
    // its project does not load: that project's hooks=true must not erase the profile's false.
    const collision = capability === "untrusted-project-profile-disabled"
    const profiled = capability === "profile-disabled" || collision
    const rig = await prepare(
      `hook-${capability}`,
      capability === "missing",
      capability !== "untrusted",
      !collision,
    )
    if (profiled)
      writeFileSync(join(rig.codexHome, "off.config.toml"), "[features]\nhooks = false\n")
    if (collision) {
      mkdirSync(join(rig.cwd, ".codex"))
      writeFileSync(join(rig.cwd, ".codex", "config.toml"), "[features]\nhooks = true\n")
      // Without the profile the native query must find the enabled, trusted admission hook.
      // This ensures a config/RPC error cannot make the negative control pass vacuously.
      assert.equal(
        admissionHookResolved(await listNativeHooks(codexCommand(rig), rig.cwd), rig.installed),
        true,
      )
      const layers = await readNativeConfigLayers(codexCommand(rig), rig.cwd, [])
      assert.equal(
        layers.some(
          (layer) =>
            layer.name.type === "project" &&
            layer.disabledReason == null &&
            layer.config.features?.["hooks"] !== undefined,
        ),
        false,
        "the native loader ignores this untrusted project setting",
      )
      const overrides = await hookResolutionArguments(
        ["codex", "--profile", "off"],
        rig.env,
        (args) => readNativeConfigLayers(codexCommand(rig), rig.cwd, args),
      )
      assert.ok(overrides)
      assert.ok(overrides.includes("features.hooks=false"), "the disabling profile is replayed")
      assert.equal(
        admissionHookResolved(
          await listNativeHooks(codexCommand(rig), rig.cwd, overrides),
          rig.installed,
        ),
        false,
      )
    }
    const { child, transcript, sessionId } = await startCapability(rig, capability, profiled)
    // The host ran a prompt and this plugin's admission hook did not run for it.
    assert.equal(decisions(rig).length, 0)
    let enqueued = 0
    let accepts = 0
    const replies: { readonly body?: string; readonly error?: string }[] = []
    const file = userTurnStateFile(rig.stateDirectory, sessionId)
    const state = userTurnState(file, await readUserTurnState(file))
    const options = {
      stateDirectory: rig.stateDirectory,
      sessionId,
      transcriptPath: transcript,
    }
    const router = nativeRouter({
      rig,
      admission: options,
      child,
      state,
      messageId,
      onAccept: () => {
        accepts++
      },
      onReceipt: () => {
        throw new Error(`the ${capability} control must confirm no receipt`)
      },
      deliver: async () => {
        enqueued++
      },
      reply: async (result) => {
        replies.push(result)
      },
      warn: (text) => {
        throw new Error(text)
      },
    })
    const prepared = await router.prepare(
      {
        content: "native-proof",
        delivery: {
          id: messageId,
          attempt: 1,
          resource: "message",
          issueKey: null,
          mode: "steer",
          body: "native-proof",
        },
        dispatchActor: { kind: "user", id: "native-proof" },
        envelope: { source: "dispatch", event_id: `hook-${capability}` },
      } as unknown as RenderInboundResult,
      () => undefined,
      () => undefined,
    )
    assert.ok(prepared, "the refusal must consume the Send rather than deliver a hidden card")
    assert.equal(prepared.acceptedKind, undefined)
    await prepared.handoff()
    await router.recover?.()
    await router.recover?.()
    assert.equal(child.exitCode, null, "the host stays live when its hook cannot admit a Send")
    assert.equal(accepts, 0, "readiness must be checked before the first accept")
    assert.equal(enqueued, 0)
    assert.deepEqual(replies, [{ error: CODEX_ADMISSION_REFUSAL }])
    assert.equal(userCopies(transcript, messageId), 0)
    assert.deepEqual(state.receiptAttempts(), [])
    // Reservations left by an older plugin settle visibly too, without another native handoff.
    await state.handle(`${messageId}#2`)
    await state.queuedAtHost(`${messageId}#2`)
    await router.recover?.()
    await router.recover?.()
    assert.equal(accepts, 0)
    assert.equal(enqueued, 0)
    assert.deepEqual(replies, [
      { error: CODEX_ADMISSION_REFUSAL },
      { error: CODEX_ADMISSION_REFUSAL },
    ])
    assert.deepEqual(state.receiptAttempts(), [])
    console.log(
      JSON.stringify({
        case: `native-hook-${capability}`,
        version,
        hostAlive: child.exitCode === null,
        hookExecutions: 0,
        accepts,
        explicitRefusals: replies.length,
        refusal: replies[0]?.error,
        repeatEnqueues: enqueued,
        positiveReceipts: 0,
      }),
    )
    child.kill("SIGKILL")
    await child.exited
  }
  for (const precedence of ["trusted-project", "argument"] as const) {
    const rig = await prepare(`profile-${precedence}`)
    writeFileSync(join(rig.codexHome, "off.config.toml"), "[features]\nhooks = false\n")
    mkdirSync(join(rig.cwd, ".codex"))
    writeFileSync(
      join(rig.cwd, ".codex", "config.toml"),
      `[features]\nhooks = ${precedence === "trusted-project"}\n`,
    )
    // Only the argument enables hooks in the second case. A project=true there would make
    // argument-over-profile precedence pass without exercising the native session layer.
    const flags = precedence === "argument" ? ["-c", "features={hooks=true}"] : []
    const overrides = await hookResolutionArguments(
      ["codex", ...flags, "--profile", "off"],
      rig.env,
      (args) => readNativeConfigLayers(codexCommand(rig), rig.cwd, args),
    )
    assert.deepEqual(overrides, flags)
    assert.equal(
      admissionHookResolved(
        await listNativeHooks(codexCommand(rig), rig.cwd, overrides),
        rig.installed,
      ),
      true,
      `${precedence} overrides the disabling profile`,
    )
    const { child } = spawnHost(rig, [...flags, "--profile", "off", "native-control"])
    await until(
      () => (decisions(rig).length === 1 ? true : undefined),
      `the ${precedence} host executes its admission hook`,
    )
    assert.equal(child.exitCode, null)
    console.log(
      JSON.stringify({
        case: `native-profile-${precedence}-override`,
        version,
        hostAlive: child.exitCode === null,
        hookExecutions: decisions(rig).length,
        resolvedAdmission: true,
      }),
    )
    child.kill("SIGKILL")
    await child.exited
  }

  // A host that runs with `--dangerously-bypass-hook-trust` runs its enabled hooks without the
  // trust a person's review writes, so the same untrusted install that queues nothing above
  // admits a Send here. Only the host's own arguments say so, never a prompt's text.
  const bypassed = await prepare("hook-bypassed", false, false)
  const bypassId = "33333333-3333-4333-8333-333333333333"
  const hooks = await listNativeHooks(codexCommand(bypassed), bypassed.cwd)
  assert.equal(admissionHookResolved(hooks, bypassed.installed), false, "the install is untrusted")
  assert.equal(admissionHookResolved(hooks, bypassed.installed, true), true)
  const { child: bypassChild, terminal: bypassTerminal } = spawnHost(bypassed, [
    "--dangerously-bypass-hook-trust",
    dispatchPrompt(bypassId, "native-proof"),
  ])
  const bypassTranscript = await until(async () => {
    // A review screen is never expected here; answering it would hide a bypass that did not work.
    if (terminalText(bypassed).includes("Hooks need review"))
      throw new Error("the bypassed host asked for a hook review")
    const found = await readCodexSessionRecord(
      codexSessionRecordFile(bypassed.stateDirectory, bypassChild.pid),
    )
    return found?.transcript_path ?? undefined
  }, "the bypassed host's own session record")
  await until(
    () => (decisions(bypassed).some((row) => row.marked) ? true : undefined),
    "the untrusted hook runs on the bypassed host",
  )
  await until(
    () => (nativeMessageRows(bypassTranscript).has(bypassId) ? true : undefined),
    "the bypassed host's native user row",
  )
  const bypassHost = {
    pid: bypassChild.pid,
    started: processStarted(bypassChild.pid) ?? "",
  }
  assert.equal(
    await nativeAdmissionReady(
      { stateDirectory: bypassed.stateDirectory, sessionId: "", transcriptPath: bypassTranscript },
      bypassHost,
      bypassed.cwd,
      bypassed.installed,
      bypassed.env,
      codexArguments(bypassChild.pid),
      (overrides) => listNativeHooks(codexCommand(bypassed), bypassed.cwd, overrides),
      (overrides) => readNativeConfigLayers(codexCommand(bypassed), bypassed.cwd, overrides),
    ),
    true,
  )
  console.log(
    JSON.stringify({
      case: "native-hook-untrusted-bypassed",
      version,
      hostAlive: bypassChild.exitCode === null,
      hookExecutions: decisions(bypassed).filter((row) => row.marked).length,
      resolvedWithoutBypass: false,
      nativeUserRows: userCopies(bypassTranscript, bypassId),
    }),
  )
  bypassChild.kill("SIGKILL")
  await bypassChild.exited
  bypassTerminal.close()
}

try {
  if (servedCapability !== undefined) {
    // The browser uses the installed MCP server, listener relay and real DispatchClient, not
    // nativeRouter's isolated fake client. The configuration belongs to the parent's served stack.
    const rig = await prepare(
      `served-hook-${servedCapability}`,
      servedCapability === "missing",
      servedCapability !== "untrusted",
    )
    const live = await startCapability(rig, servedCapability)
    const started = processStarted(live.child.pid)
    assert.ok(started, "the served native host needs its process start identity")
    console.log(
      JSON.stringify({
        kind: "served-codex-ready",
        capability: servedCapability,
        version,
        sessionId: live.sessionId,
        pid: live.child.pid,
        start: started,
        transcriptPath: live.transcript,
        codexHome: rig.codexHome,
        stateDirectory: rig.stateDirectory,
        installed: rig.installed,
        decisions: rig.decisions,
        modelRequests: join(root, "model-request-identities.jsonl"),
        evidence: root,
      }),
    )
    // The parent holds stdin open until it captures the browser and HTTP evidence.
    await Bun.stdin.text()
    assert.equal(live.child.exitCode, null, "the published host must stay live during the proof")
  } else await nativeProof()
  console.log(JSON.stringify({ evidence: root, result: "passed" }))
} finally {
  for (const child of children)
    if (child.exitCode === null && child.signalCode === null) {
      child.kill("SIGKILL")
      await child.exited
    }
  for (const terminal of terminals) terminal.close()
  await model.stop(true)
}
