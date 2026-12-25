import { afterEach, beforeEach, setDefaultTimeout } from "bun:test"
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { cipherTokenResponse, unregisteredPodResponse } from "@legion/test-fixtures/cipher-exchange"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { mcpServers } from "../codex/.codex-plugin/plugin.json" with { type: "json" }
import { processStarted } from "../src/codex/codex-process-reads"
import {
  codexSessionRecordFile,
  markSharedCodexThreadEnded,
  recordSharedCodexRegistration,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { waitFor } from "./channel-session-harness"
import { FakeNatsServer } from "./fake-nats-server"
import { ROW_TIMEOUT_MS } from "./reopen-server"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")

export const A = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
export const B = "019b7e21-6c2f-7e3b-8d5a-1c2e3f4a5b6c"

export function sharedCodexFixture() {
  setDefaultTimeout(ROW_TIMEOUT_MS)
  beforeEach(() => useRowGuard(ROW_TIMEOUT_MS))
  const stops: (() => Promise<void>)[] = []
  afterEach(async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const failures: unknown[] = []
    for (const stop of stops.splice(0).reverse()) {
      await stop().catch((error: unknown) => {
        failures.push(error)
      })
    }
    if (failures.length === 1) throw failures[0]
    if (failures.length > 1)
      throw new AggregateError(failures, "stopping the row's processes failed")
  })
  const makeDirectory = temporaryDirectories("codex-shared")
  return {
    makeDirectory,
    stops,
    startSharedAppServer: startSharedAppServer.bind(null, { makeDirectory, stops }),
  }
}

const ServerEntry = z.object({ pid: z.number() })

interface Registration {
  readonly session: string
  readonly title: string
  readonly dir: string
  readonly plugin: string
  readonly instance: string | undefined
}

interface Deregistration {
  readonly session: string
  readonly instance: string | null
}

function childrenOf(parent: number): number[] {
  return readdirSync("/proc").flatMap((name) => {
    if (!/^\d+$/.test(name)) return []
    try {
      const stat = readFileSync(`/proc/${name}/stat`, "utf8")
      const ppid = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1])
      return ppid === parent ? [Number(name)] : []
    } catch {
      return []
    }
  })
}

function standbysOf(pid: number, started: string): number[] {
  return readdirSync("/proc").flatMap((name) => {
    if (!/^\d+$/.test(name)) return []
    try {
      const args = readFileSync(`/proc/${name}/cmdline`, "utf8").split("\0")
      const at = args.indexOf("--codex-standby")
      return at >= 0 && args[at + 1] === String(pid) && args[at + 2] === started
        ? [Number(name)]
        : []
    } catch {
      return []
    }
  })
}

interface CodexServices {
  readonly ENVOY_NATS_URL: string
  readonly ENVOY_URL: string
  readonly [name: string]: string
}

async function startSharedAppServer(
  {
    makeDirectory,
    stops,
  }: {
    makeDirectory: TemporaryDirectoryMaker
    stops: (() => Promise<void>)[]
  },
  servers: number,
  options: {
    readonly standby?: boolean
    readonly legacy?: boolean
    readonly keepAppRunning?: boolean
    readonly beforeDeregister?: (session: string) => Promise<void>
    readonly preload?: string
    readonly podSession?: string
    readonly requestedSession?: string
  } = {},
) {
  const root = makeDirectory()
  const podSession = options.podSession
  const hub = new FakeNatsServer(podSession === undefined ? {} : { nonce: "pod-nonce" })
  const machineToken = podSession === undefined ? undefined : fixtureSecret("pod")
  const accessToken = podSession === undefined ? undefined : fixtureSecret("cipher")
  let tradedSession: string | null = null
  const refusedSessions: (string | null)[] = []
  const lookups: string[] = []
  const tokenFile = join(root, "projected-token")
  if (machineToken !== undefined) writeFileSync(tokenFile, `${machineToken}\n`)
  const registrations: Registration[] = []
  const deregistrations: Deregistration[] = []
  const listener = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async (request) => {
      const url = new URL(request.url)
      const proved =
        tradedSession !== null &&
        request.headers.get("authorization") === `DPoP ${accessToken}` &&
        request.headers.has("dpop")
      if (
        podSession !== undefined &&
        request.method === "POST" &&
        url.pathname === "/v1/oauth/token"
      ) {
        const form = new URLSearchParams(await request.text())
        if (form.get("subject_token") !== machineToken) {
          return Response.json({ error: "invalid_grant" }, { status: 400 })
        }
        const session = form.get("session")
        if (session !== podSession) {
          refusedSessions.push(session)
          return unregisteredPodResponse(session ?? "")
        }
        tradedSession = session
        if (accessToken === undefined) throw new Error("pod exchange has no access token")
        return cipherTokenResponse(accessToken, 900, "pod-credential")
      }
      if (
        podSession !== undefined &&
        request.method === "GET" &&
        url.pathname === "/api/v1/whoami"
      ) {
        return proved
          ? Response.json({
              kind: "agent",
              owner: "ada@example.com",
              service: null,
              session: tradedSession,
            })
          : Response.json({ error: "unauthorized" }, { status: 401 })
      }
      if (podSession !== undefined && proved && request.method === "GET") {
        const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname)
        if (
          answers?.[1] === podSession ||
          (url.pathname === "/api/v1/asks/open" &&
            url.searchParams.get("author_session") === podSession)
        ) {
          lookups.push(url.pathname)
          return Response.json({ items: [], total: 0 })
        }
      }
      if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
        const body = (await request.json()) as {
          session_id: string
          topics: string[]
          title: string
          dir: string
          plugin: string
          client_instance_id?: string
        }
        if (podSession !== undefined && (!proved || body.session_id !== tradedSession)) {
          return Response.json(
            { error: "the access token does not authorize this session" },
            { status: 403 },
          )
        }
        registrations.push({
          dir: body.dir,
          instance: body.client_instance_id,
          plugin: body.plugin,
          session: body.session_id,
          title: body.title,
        })
        return Response.json({
          session_id: body.session_id,
          machine_id: "test",
          dir: body.dir,
          topics: body.topics,
          delivery: consumerDelivery(body.session_id),
        })
      }
      if (request.method === "DELETE" && url.pathname.startsWith("/v1/sessions/")) {
        const session = decodeURIComponent(url.pathname.slice("/v1/sessions/".length))
        if (podSession !== undefined && (!proved || session !== tradedSession)) {
          return Response.json(
            { error: "the access token does not authorize this session" },
            { status: 403 },
          )
        }
        deregistrations.push({
          instance: url.searchParams.get("client_instance_id"),
          session,
        })
        await options.beforeDeregister?.(session)
        return new Response(null, { status: 200 })
      }
      return Response.json({ error: "not found" }, { status: 404 })
    },
  })
  stops.push(async () => {
    listener.stop(true)
    await hub.stop()
  })
  const podEnv =
    podSession === undefined
      ? {}
      : {
          AGENT_SESSION_OMP_ID: options.requestedSession ?? podSession,
          CODEX_ENVOY_POD_REGISTRATION_PID: "self",
          AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
          AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
          AGENT_SECRETS_URL: listener.url.origin,
          DISPATCH_STATE_DIR: join(root, "dispatch-state"),
          DISPATCH_TOKEN_BROKER: "1",
          DISPATCH_URL: listener.url.origin,
          NATS_AUTH: "broker",
        }
  const services: CodexServices = {
    ENVOY_NATS_URL: hub.url,
    ENVOY_URL: listener.url.origin,
    ...podEnv,
  }
  const describeServices = (): string =>
    `registrations ${JSON.stringify(registrations)}; deregistrations ${JSON.stringify(deregistrations)}`
  const codex = await startCodex(stops, root, servers, services, describeServices, options)
  const send = (thread: string, seq: number, text: string, reply: string): void => {
    hub.deliverRelay(thread, {
      subject: legacyAgentSubject(thread),
      seq,
      payload: JSON.stringify({
        event_id: `evt-${reply}`,
        source: "agent",
        source_session: "ses_peer",
        topic: legacyAgentSubject(thread),
        dedupe_key: `delivery-${reply}`,
        issued_at: 1_760_000_000_000,
        payload_summary: text,
      }),
      reply,
    })
  }
  const relaySubscribed = (thread: string): boolean =>
    hub.subscribed.includes(deliverSubject(thread))
  const live = (thread: string): boolean =>
    relaySubscribed(thread) && registrations.some((each) => each.session === thread)
  return {
    ...codex,
    deregistrations,
    lookups,
    env: { ...codex.env, ...podEnv },
    hub,
    live,
    registrations,
    refusedSessions,
    accessToken,
    relaySubscribed,
    send,
    startSecondCodex: (second: { readonly legacy?: boolean } = {}) =>
      startCodex(
        stops,
        makeDirectory(),
        1,
        { ...services, CODEX_ENVOY_POD_REGISTRATION_PID: String(codex.app.pid) },
        describeServices,
        second,
      ),
  }
}

async function startCodex(
  stops: (() => Promise<void>)[],
  root: string,
  servers: number,
  services: CodexServices,
  describeServices: () => string,
  options: {
    readonly standby?: boolean
    readonly legacy?: boolean
    readonly keepAppRunning?: boolean
    readonly preload?: string
  },
) {
  const state = join(root, "state")
  mkdirSync(state, { recursive: true })
  const queuedDirectory = join(root, "queued")
  mkdirSync(queuedDirectory)
  const codex = join(root, "codex")
  writeFileSync(
    codex,
    [
      "#!/bin/sh",
      `call=$(mktemp -d '${queuedDirectory}/XXXXXX') || exit 1`,
      `for arg in "$@"; do printf '%s\\0' "$arg"; done > "$call/args.part" || exit 1`,
      `mv "$call/args.part" "$call/args"`,
      "",
    ].join("\n"),
  )
  chmodSync(codex, 0o755)
  const env = {
    PATH: process.env["PATH"] ?? "",
    HOME: root,
    ENVOY_NATS_URL: services.ENVOY_NATS_URL,
    ENVOY_URL: services.ENVOY_URL,
    PLUGIN_DATA: state,
    XDG_RUNTIME_DIR: root,
    ENVOY_SESSION_TITLE: "the shared app server's own title",
    TMUX: "/tmp/tmux-test/default,1,0",
    TMUX_PANE: "%999",
    ...NO_TRANSPILER_CACHE,
  }
  const mcpEnv: Record<string, string | undefined> = {
    ...env,
    ...Object.fromEntries(
      Object.entries(services).filter(([name]) => mcpServers.envoy.env_vars.includes(name)),
    ),
  }
  const bindAppPid =
    'if [ "$CODEX_ENVOY_POD_REGISTRATION_PID" = self ]; then export CODEX_ENVOY_POD_REGISTRATION_PID=$$; fi; '
  const app = Bun.spawn(
    [
      "sh",
      "-c",
      bindAppPid +
        (options.standby === true
          ? 'read -r started; "$2" "$3" --codex-standby "$$" "$started" & read -r _; wait'
          : // biome-ignore lint/suspicious/noTemplateCurlyInString: `${4:+…}` is the shell's parameter expansion, not a template.
            'exec 3<&0; i=0; while [ "$i" -lt "$1" ]; do "$2" ${4:+--preload "$4"} "$3" --host codex <&3 & i=$((i + 1)); done; wait' +
            (options.keepAppRunning === true ? "; read -r _" : "")),
      options.legacy === true ? "codex-exec" : "app-server",
      String(servers),
      process.execPath,
      channelEntry,
      options.preload ?? "",
    ],
    {
      cwd: state,
      env: mcpEnv,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  let stderr = ""
  void (async () => {
    for await (const chunk of app.stderr.pipeThrough(new TextDecoderStream())) stderr += chunk
  })()
  const replies = new Map<number, unknown>()
  let unreadReply: Error | undefined
  void (async () => {
    let pending = ""
    for await (const chunk of app.stdout.pipeThrough(new TextDecoderStream())) {
      pending += chunk
      for (let end = pending.indexOf("\n"); end !== -1; end = pending.indexOf("\n")) {
        const line = pending.slice(0, end)
        pending = pending.slice(end + 1)
        try {
          const reply = JSON.parse(line) as { id?: unknown }
          if (typeof reply.id === "number") replies.set(reply.id, reply)
        } catch (error) {
          unreadReply ??= new Error(
            `a plugin server wrote a line that is no JSON-RPC message: ${line}`,
            {
              cause: error,
            },
          )
        }
      }
    }
  })()
  const started = processStarted(app.pid)
  if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
  const threads = join(state, "codex-sessions", String(app.pid))
  const serversDirectory = join(state, "codex-servers", String(app.pid))
  stops.push(async () => {
    app.stdin.end()
    const exited = await settled("the stand-in app server's exit", app.exited).then(
      () => true,
      () => false,
    )
    if (exited !== true) {
      for (const child of childrenOf(app.pid)) process.kill(child, "SIGKILL")
      app.kill("SIGKILL")
      await app.exited
    }
    const standbys = standbysOf(app.pid, started)
    const running = (): number[] =>
      standbys.filter((pid) => {
        try {
          const args = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0")
          return args.includes("--codex-standby") && args.includes(started)
        } catch {
          return false
        }
      })
    try {
      await waitFor(
        async () => running().length === 0,
        "the standbys of the stand-in app server to end",
      )
    } finally {
      for (const standby of running()) {
        try {
          process.kill(standby, "SIGKILL")
        } catch {}
      }
    }
  })

  const generations = new Map<string, string>()
  const record = async (
    thread: string,
    directory: string,
    source = "startup",
    transcriptPath: string | null = null,
    executable = codex,
  ): Promise<void> => {
    const cwd = join(root, directory)
    mkdirSync(cwd, { recursive: true })
    const generation = crypto.randomUUID()
    generations.set(thread, generation)
    const value = {
      codex_executable: executable,
      codex_home: join(root, "codex-home"),
      codex_started: started,
      cwd,
      session_id: thread,
      source,
      transcript_path: transcriptPath,
    }
    if (options.legacy === true) {
      await writeCodexSessionRecord(codexSessionRecordFile(state, app.pid), value)
    } else {
      await writeSharedCodexRecord(join(threads, `${thread}.json`), { ...value, generation })
    }
  }
  const end = (thread: string): Promise<void> =>
    markSharedCodexThreadEnded(join(threads, `${thread}.json`), generations.get(thread) ?? "")
  const load = (thread: string, directory: string): Promise<void> =>
    record(thread, directory, "resume")
  const leaveRegistration = (thread: string, instance: string): Promise<void> =>
    recordSharedCodexRegistration(
      join(threads, `${thread}.json`),
      generations.get(thread) ?? "",
      instance,
    )
  const queued = (): string[][] =>
    readdirSync(queuedDirectory)
      .sort()
      .flatMap((call) => {
        let args: string
        try {
          args = readFileSync(join(queuedDirectory, call, "args"), "utf8")
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code === "ENOENT") return []
          throw error
        }
        return [args.split("\0").slice(0, -1)]
      })
  const serversInOrder = (): number[] => {
    let names: string[] = []
    try {
      names = readdirSync(serversDirectory).filter((name) => /^\d+\.json$/.test(name))
    } catch {
      return []
    }
    return names
      .sort((a, b) => Number.parseInt(a, 10) - Number.parseInt(b, 10))
      .flatMap((name) => {
        try {
          return [
            ServerEntry.parse(JSON.parse(readFileSync(join(serversDirectory, name), "utf8"))).pid,
          ]
        } catch {
          return []
        }
      })
  }
  const describeState = (): string =>
    `${describeServices()}; queued ${JSON.stringify(queued())}; stderr:\n${stderr}`
  let requests = 0
  const request = async (method: string, params: unknown): Promise<unknown> => {
    requests += 1
    const id = requests
    app.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`)
    await app.stdin.flush()
    await waitFor(
      async () => {
        if (unreadReply !== undefined) throw unreadReply
        return replies.has(id)
      },
      `the plugin server's answer to ${method}`,
      describeState,
    )
    return replies.get(id)
  }
  let initialized: Promise<void> | undefined
  const callTool = async (name: string, thread: string): Promise<unknown> => {
    if (servers !== 1 || options.standby === true) {
      throw new Error("a tool call needs the one plugin server that reads the app server's input")
    }
    initialized ??= request("initialize", {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "codex-shared-fixture", version: "0" },
    }).then(() => {
      app.stdin.write('{"jsonrpc":"2.0","method":"notifications/initialized"}\n')
    })
    await initialized
    return request("tools/call", { name, arguments: {}, _meta: { threadId: thread } })
  }
  const spawnStandby = (preload?: string) => {
    const standby = Bun.spawn(
      [
        process.execPath,
        ...(preload === undefined ? [] : ["--preload", preload]),
        channelEntry,
        "--codex-standby",
        String(app.pid),
        started,
      ],
      {
        cwd: state,
        env: {
          ...mcpEnv,
          ...(mcpEnv["CODEX_ENVOY_POD_REGISTRATION_PID"] === "self"
            ? { CODEX_ENVOY_POD_REGISTRATION_PID: String(app.pid) }
            : {}),
        },
        stdin: "ignore",
        stdout: "ignore",
        stderr: "pipe",
      },
    )
    void (async () => {
      for await (const chunk of standby.stderr.pipeThrough(new TextDecoderStream())) stderr += chunk
    })()
    stops.push(async () => {
      if (standby.exitCode === null && standby.signalCode === null) standby.kill("SIGKILL")
      await standby.exited
    })
    return standby
  }
  return {
    app,
    callTool,
    describeState,
    end,
    env,
    leaveRegistration,
    load,
    queued,
    record,
    root,
    serversDirectory,
    serversInOrder,
    spawnStandby,
    startStandby: () => app.stdin.write(`${started}\n`),
    stderr: () => stderr,
  }
}

export function until(
  run: { readonly describeState: () => string },
  condition: () => boolean,
  what: string,
): Promise<void> {
  return waitFor(async () => condition(), what, run.describeState)
}
