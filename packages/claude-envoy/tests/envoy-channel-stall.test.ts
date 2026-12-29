import { caseHookTimeout } from "../../../bazel/bun/case-hook"

const stallHookTimeout = caseHookTimeout({
  "//packages/claude-envoy:bun_test_stall": 300_000,
})

import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test"
import { mkdir, rm, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { natsRecoveryBoundMs } from "@legion/envoy-client/nats-connection"
import {
  type EnvoyStack,
  envoyStackEnabled,
  readInRow,
  releaseAll,
  STOP_GRACE_MS,
  startStoppableEnvoyStack,
  useEnvoyStackDirectory,
} from "@legion/envoy-client/test/envoy-stack"
import { type StallProxy, startStallProxy } from "@legion/envoy-client/test/stall-proxy"
import {
  FREEZE_HEARTBEAT_MS,
  FREEZE_NATS_ENVIRONMENT,
  FREEZE_NATS_TIMING,
  runFreezeScenario,
} from "@legion/envoy-client/test/stall-scenario"
import { settled, until } from "@legion/test-fixtures/wait"
import type { Subprocess } from "bun"
import type { ModCallArguments } from "../hooks/mod-protocol"
import { startFakeMod } from "./fake-mod"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const dialTimer = Bun.resolveSync("@legion/envoy-client/test/dial-timer", import.meta.dir)
const DIAL_TIMED = /^envoy-dial-timer: (connected|failed) (\d+) ms port (\d+|-)$/gm

function timedDials(
  stderr: string,
): { readonly failed: boolean; readonly ms: number; readonly port: number | undefined }[] {
  return [...stderr.matchAll(DIAL_TIMED)].map(([, outcome, ms, port]) => ({
    failed: outcome === "failed",
    ms: Number(ms),
    port: port === "-" ? undefined : Number(port),
  }))
}

function shownText(args: ModCallArguments["session.message"]): string {
  return args.message.text
}

interface ChannelServer {
  readonly server: Subprocess<"pipe", "pipe", "pipe">
  readonly proxy: StallProxy
  readonly sessionID: string
  readonly home: string
  readonly channel: readonly string[]
  readonly stderr: () => string
  readonly ended: AbortSignal
  waitFor(
    condition: () => boolean | Promise<boolean>,
    deadline: number | undefined,
    what: string,
  ): Promise<void>
  stop(): Promise<void>
}

const openHosts = new Set<() => Promise<void>>()

async function startChannelServer(
  stack: EnvoyStack,
  sessionPrefix: string,
): Promise<ChannelServer> {
  const ended = new AbortController()
  const releases: (() => Promise<void>)[] = []
  let stopping = Promise.resolve()
  const stop = (): Promise<void> => {
    ended.abort(new Error("the row ended"))
    stopping = stopping
      .catch(() => undefined)
      .then(async () => {
        try {
          await releaseAll(releases, "the host's releases")
        } finally {
          openHosts.delete(stop)
        }
      })
    return stopping
  }
  openHosts.add(stop)
  try {
    const proxy = await startStallProxy(stack.natsHostPort)
    releases.push(() => proxy.close())
    const home = await modSocketScratch("claude-envoy-stall-")
    releases.push(() => rm(home, { recursive: true, force: true }))
    const configDirectory = join(home, "claude-config")
    await mkdir(configDirectory)
    await writeFile(
      join(configDirectory, "envoy.json"),
      JSON.stringify({ envoy: { enabled: true, url: stack.envoyUrl, natsUrls: [proxy.url] } }),
    )
    const sessionID = `${sessionPrefix}_${crypto.randomUUID().replaceAll("-", "")}`
    ended.signal.throwIfAborted()
    const server = Bun.spawn([process.execPath, "--preload", dialTimer, channelEntry], {
      cwd: home,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: home,
        CLAUDE_CONFIG_DIR: configDirectory,
        CLAUDE_CODE_SESSION_ID: sessionID,
        CLAUDE_PLUGIN_DATA: home,
        XDG_RUNTIME_DIR: home,
        ENVOY_HEARTBEAT_MS: FREEZE_HEARTBEAT_MS,
        ...FREEZE_NATS_ENVIRONMENT,
        ...NO_TRANSPILER_CACHE,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    releases.push(async () => {
      server.kill("SIGTERM")
      const killed = Promise.withResolvers<void>()
      const killer = setTimeout(() => {
        server.kill("SIGKILL")
        killed.resolve()
      }, STOP_GRACE_MS)
      await Promise.race([server.exited, killed.promise])
      clearTimeout(killer)
    })
    const socketPath = sessionModSocket(sessionID, { XDG_RUNTIME_DIR: home })
    const stderr = collected(server.stderr)
    const channel: string[] = []
    const mod = await startFakeMod(socketPath, {
      sessionId: sessionID,
      exited: server.exited,
      wrote: stderr.text,
      signal: ended.signal,
      answers: {
        "session.message": (args) => {
          channel.push(shownText(args))
          return { as: "prompt" }
        },
      },
    })
    releases.push(() => mod.stop())
    server.stdin.write(
      `${JSON.stringify({
        jsonrpc: "2.0",
        id: 1,
        method: "initialize",
        params: {
          protocolVersion: "2025-06-18",
          capabilities: {},
          clientInfo: { name: "test", version: "0" },
        },
      })}\n`,
    )
    server.stdin.write(
      `${JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" })}\n`,
    )
    const exit = (): string | undefined =>
      server.exitCode !== null || server.signalCode !== null
        ? `the channel server exited (${server.exitCode ?? server.signalCode}): ${stderr.text()}`
        : stack.exited()
    return {
      server,
      proxy,
      sessionID,
      home,
      channel,
      stderr: stderr.text,
      ended: ended.signal,
      async waitFor(condition, deadline, what) {
        const doing = `waiting for ${what}`
        await until(what, async () => {
          if (await readInRow(ended.signal, doing, exit, condition)) return true
          const exited = exit()
          if (exited !== undefined) throw new Error(`${doing}: ${exited}`)
          if (deadline !== undefined && Date.now() > deadline) {
            throw new Error(`timed out waiting for ${what}: ${stderr.text()}`)
          }
          return false
        })
      },
      stop,
    }
  } catch (error) {
    await stop()
    throw error
  }
}

const stackDirectory = useEnvoyStackDirectory()

describe.skipIf(!envoyStackEnabled)(
  "the channel server against a real natsd and Envoy listener",
  () => {
    let stack: EnvoyStack | undefined
    let stopStack: (() => Promise<void>) | undefined
    beforeAll(async () => {
      const start = startStoppableEnvoyStack({ work: stackDirectory })
      stopStack = start.stop
      stack = await settled("the Envoy stack's start", start.started)
    }, stallHookTimeout)
    afterAll(async () => {
      if (stopStack !== undefined) await settled("the Envoy stack's stop", stopStack())
    }, stallHookTimeout)
    afterEach(async () => {
      for (const stop of [...openHosts]) {
        openHosts.delete(stop)
        await settled("the stop of a host its row left open", stop())
      }
    }, stallHookTimeout)

    async function recoversDelivery(stack: EnvoyStack): Promise<void> {
      const { envoyUrl } = stack
      const { channel, proxy, sessionID, stop, waitFor } = await startChannelServer(
        stack,
        "ses_stall",
      )
      try {
        let registered: unknown
        await waitFor(
          async () => {
            const answer = await fetch(`${envoyUrl}/v1/registry/${sessionID}`)
            if (!answer.ok) return false
            registered = await answer.json()
            return true
          },
          undefined,
          "the session's registration",
        )
        const registration = {
          session_id: sessionID,
          plugin: "@sjawhar/claude-envoy",
          plugin_version: "source",
        }
        expect(registered).toMatchObject(registration)
        expect(await (await fetch(`${envoyUrl}/v1/sessions`)).json()).toContainEqual(
          expect.objectContaining(registration),
        )
        await runFreezeScenario({
          label: "claude-envoy stall",
          stack,
          sessionID,
          proxy,
          recoveryBoundMs: natsRecoveryBoundMs(FREEZE_NATS_TIMING),
          shown: (marker) => channel.filter((content) => content.includes(marker)),
          waitFor,
        })
      } finally {
        await stop()
      }
    }

    async function shutsDownAfterHungRedial(stack: EnvoyStack): Promise<void> {
      const { envoyUrl } = stack
      const { server, proxy, sessionID, ended, waitFor, stop, stderr } = await startChannelServer(
        stack,
        "ses_stall_exit",
      )
      try {
        await waitFor(
          async () =>
            proxy.connections[0]?.subscribedAt !== undefined &&
            timedDials(stderr()).some((dial) => !dial.failed) &&
            (await fetch(`${envoyUrl}/v1/registry/${sessionID}`)).ok,
          undefined,
          "the session's registration, first subscription and first timed dial",
        )
        const firstRedial = proxy.connections.length
        proxy.stallNext(1)
        const frozenAt = proxy.freeze()
        const afterHungRedial = () =>
          proxy.connections
            .slice(firstRedial + 1)
            .find((opened) => opened.subscribedAt !== undefined)
        await waitFor(
          () =>
            proxy.connections[firstRedial]?.closedAt !== undefined &&
            afterHungRedial() !== undefined,
          frozenAt + natsRecoveryBoundMs(FREEZE_NATS_TIMING),
          "the hung redial's close and the session's next subscription",
        )
        const resubscribed = afterHungRedial()
        expect(
          (resubscribed?.subscribedAt ?? Number.POSITIVE_INFINITY) - frozenAt,
          "the session subscribed again within the recovery bound",
        ).toBeLessThan(natsRecoveryBoundMs(FREEZE_NATS_TIMING))
        const hung = proxy.connections[firstRedial]
        const hungPort = hung?.peerPort
        expect(hungPort, "the proxy read the hung redial's client port").toBeDefined()
        // The session prints a dial's report after it closes the dial's socket, so the report can
        // reach this process after the proxy saw the close. The time it reports is the session's own.
        await waitFor(
          () => timedDials(stderr()).some((dial) => dial.port === hungPort),
          undefined,
          "the session timer's report of the hung redial's socket",
        )
        const dials = timedDials(stderr())
        const hungDials = dials.filter((dial) => dial.port === hungPort)
        const hungDial = hungDials[0]
        const seconds = (ms: number | undefined) => `${((ms ?? Number.NaN) / 1000).toFixed(1)} s`
        const timed = dials.map(
          (dial) =>
            `${dial.failed ? "failed" : "connected"} ${seconds(dial.ms)} port ${dial.port ?? "-"}`,
        )
        console.log(
          `claude-envoy hung redial: the session's own clock timed it at ${seconds(hungDial?.ms)} (port ${hungPort ?? "-"}), its dials [${timed.join(", ")}]; the socket closed ${seconds((hung?.closedAt ?? Number.NaN) - frozenAt)} after the freeze, and the session subscribed again ${seconds((resubscribed?.subscribedAt ?? Number.NaN) - frozenAt)} after it`,
        )
        expect(
          hung?.closedAt,
          "the hung redial's socket closed before the session subscribed again",
        ).toBeDefined()
        expect(
          hungDials.length,
          "the session's timer reported one dial on the hung redial's socket",
        ).toBe(1)
        expect(hungDial?.failed, "the hung redial's dial failed").toBe(true)
        expect(
          hungDial?.ms ?? Number.POSITIVE_INFINITY,
          "the hung redial gave up at its dial timeout, timed by the session's own clock",
        ).toBeLessThan(FREEZE_NATS_TIMING.dialTimeoutMs + 3_000)
        server.kill("SIGTERM")
        await settled("the channel server's exit on SIGTERM", server.exited)
        ended.throwIfAborted()
        expect(proxy.connections[firstRedial]?.closedAt).toBeDefined()
        expect(proxy.connections[firstRedial]?.subscribedAt).toBeUndefined()
        expect(server.signalCode).toBeNull()
      } finally {
        await stop()
      }
    }

    test("a frozen NATS path recovers delivery and a hung redial permits shutdown on resubscription", async () => {
      if (stack === undefined) throw new Error("the Envoy stack did not start")
      const outcomes = await Promise.allSettled([
        recoversDelivery(stack),
        shutsDownAfterHungRedial(stack),
      ])
      const failures = outcomes.flatMap((outcome) =>
        outcome.status === "rejected" ? [outcome.reason] : [],
      )
      if (failures.length > 0) throw new AggregateError(failures, "channel stall scenarios failed")
    })
  },
)
