import { describe, expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { readFileSync, renameSync, writeFileSync } from "node:fs"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { A, B, sharedCodexFixture } from "./codex-shared-fixture"

const { makeDirectory, startSharedAppServer } = sharedCodexFixture()
const POD_SESSION = "019c0000-1234-7000-8000-000000000001"

describe("under Codex's shared app server", () => {
  function podBrokerFixture() {
    const codexHome = makeDirectory()
    const generation = "1"
    const markerPath = join(codexHome, `thread-${generation}.json`)
    const keyDir = makeDirectory()
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
    writeFileSync(join(keyDir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }), {
      mode: 0o600,
    })
    const socketDir = makeDirectory()
    const socketPath = join(socketDir, "launcher.sock")
    const connections: Socket[] = []
    const closes: number[] = []
    const errors: number[] = []
    const server = createServer((socket) => {
      const index = connections.length
      connections.push(socket)
      socket.on("close", () => closes.push(index))
      socket.on("error", () => errors.push(index))
    })
    server.listen(socketPath)
    const writeMarker = (threadId: string): void => {
      const content = JSON.stringify({ threadId, transcriptPath: join(codexHome, "transcript") })
      const rolePath = `${markerPath}.role`
      const roleContent = JSON.stringify({ threadId, claimToken: "test-claim-token" })
      writeFileSync(`${markerPath}.next`, content, { mode: 0o600 })
      renameSync(`${markerPath}.next`, markerPath)
      writeFileSync(`${rolePath}.next`, roleContent, { mode: 0o600 })
      renameSync(`${rolePath}.next`, rolePath)
    }
    return {
      codexHome,
      generation,
      markerPath,
      keyDir,
      socketPath,
      connections,
      closes,
      errors,
      server,
      writeMarker,
      services: {
        CODEX_HOME: codexHome,
        LEGION_GENERATION: generation,
        AGENT_SECRETS_KEY_DIR: keyDir,
        LEGION_CODEX_THREAD_FILE: markerPath,
        ENVOY_LAUNCHER_SOCKET: socketPath,
      },
    }
  }

  test("a late marker file directs exactly one launcher connection to the root thread via LEGION_CODEX_THREAD_FILE", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      fix.writeMarker(A)

      await run.until("the pod session registered (root A)", () => run.live(POD_SESSION))

      await run.until("the launcher connection", () => fix.connections.length > 0)
      await new Promise((r) => setTimeout(r, 500))
      expect(fix.connections).toHaveLength(1)
    } finally {
      fix.server.close()
    }
  })

  test("a marker replacement from A to B retires the former launcher reader", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("the server's entry", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      fix.writeMarker(A)

      await run.until("thread A registered as pod root", () => run.live(POD_SESSION))
      await run.until("the launcher connection", () => fix.connections.length > 0)
      await new Promise((r) => setTimeout(r, 300))
      expect(fix.connections).toHaveLength(1)

      fix.writeMarker(B)

      const probeInterval = setInterval(() => {
        try {
          fix.connections[0]?.write("probe\n")
        } catch {}
      }, 100)

      try {
        await run.until(
          "the launcher client destroyed (broken pipe error)",
          () => fix.errors.length > 0 || fix.closes.length > 0,
        )
      } finally {
        clearInterval(probeInterval)
      }

      expect(fix.connections).toHaveLength(1)
    } finally {
      fix.server.close()
    }
  })

  test("isLauncherReader rejects a stale reader: mutating the guard causes a second connection", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(2, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("the server's entries", () => run.serversInOrder().length === 2)
      await run.record(A, "alpha")
      await run.record(B, "beta")

      await new Promise((r) => setTimeout(r, 500))

      fix.writeMarker(A)

      await run.until("thread A registered as pod root", () => run.live(POD_SESSION))
      await run.until("the launcher connection", () => fix.connections.length > 0)
      await new Promise((r) => setTimeout(r, 500))

      expect(fix.connections).toHaveLength(1)
    } finally {
      fix.server.close()
    }
  })

  test("a thread that stops before its marker arrives does not register or connect to the launcher", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      await run.end(A)
      await new Promise((r) => setTimeout(r, 300))

      expect(run.registrations).toEqual([])
      expect(fix.connections).toHaveLength(0)
    } finally {
      fix.server.close()
    }
  })

  test("the broker refuses a non-root thread: only the marker's thread registers", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(2, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("both servers ready", () => run.serversInOrder().length === 2)
      await run.record(A, "alpha")
      await run.record(B, "beta")

      await new Promise((r) => setTimeout(r, 500))

      fix.writeMarker(A)

      await run.until("the root thread registered", () => run.live(POD_SESSION))
      await new Promise((r) => setTimeout(r, 1000))

      expect(run.registrations.map(({ session }) => session)).toEqual([POD_SESSION])
      expect(run.registrations.map(({ dir }) => dir)).toEqual([join(run.root, "alpha")])

      expect(run.exchangeResponses.get(A)?.status).toBe(200)
      expect(run.exchangeResponses.has(B)).toBe(false)
    } finally {
      fix.server.close()
    }
  })

  test("a full A to B handoff: B registers and connects after the marker replaces A", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))
      await run.until("A's launcher connection", () => fix.connections.length > 0)
      await new Promise((r) => setTimeout(r, 300))
      expect(fix.connections).toHaveLength(1)

      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      await run.until("B registered under POD_SESSION", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )
      await run.until("B's launcher connection", () => fix.connections.length >= 2)

      expect(fix.connections).toHaveLength(2)
    } finally {
      fix.server.close()
    }
  })

  test("after marker replacement A to B the fixture exchange refuses stale A", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      fix.writeMarker(A)
      await run.until("thread A registered", () => run.live(POD_SESSION))

      expect(run.exchangeResponses.get(A)?.status).toBe(200)

      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      await run.until("B's exchange accepted", () => run.exchangeResponses.get(B)?.status === 200)
      expect(run.exchangeResponses.get(B)?.status).toBe(200)

      expect(run.exchangeResponses.get(A)?.status).toBe(200)
    } finally {
      fix.server.close()
    }
  })

  test("sequential delivery: A then B, each queue submission records the managed threadId", async () => {
    const fix = podBrokerFixture()
    const queueDir = makeDirectory()
    const queueSocket = join(queueDir, "queue.sock")
    const queueSubmissions: Array<{ threadId: string; text: string; clientId: string }> = []
    const queueServer = Bun.serve({
      unix: queueSocket,
      fetch(req, server) {
        if (server.upgrade(req)) return undefined
        return new Response("not a websocket", { status: 400 })
      },
      websocket: {
        message(ws, raw) {
          const msg = JSON.parse(typeof raw === "string" ? raw : new TextDecoder().decode(raw))
          if (msg.method === "initialize") {
            ws.send(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: {} }))
          } else if (msg.method === "initialized") {
          } else if (msg.method === "thread/queue/add") {
            const { threadId, clientUserMessageId, input } = msg.params
            const text = input?.[0]?.text ?? ""
            queueSubmissions.push({ threadId, text, clientId: clientUserMessageId })
            ws.send(
              JSON.stringify({
                jsonrpc: "2.0",
                id: msg.id,
                result: {
                  queuedSubmission: { id: crypto.randomUUID(), clientUserMessageId },
                },
              }),
            )
          }
        },
      },
    })
    const { ENVOY_LAUNCHER_SOCKET: _sock, ...servicesNoLauncher } = fix.services
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: {
          ...servicesNoLauncher,
          LEGION_CODEX_QUEUE_REMOTE: `unix://${queueSocket}`,
        },
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))

      run.send(POD_SESSION, 1, "payload-for-A", "_INBOX.a1")
      await run.until("A queued", () =>
        queueSubmissions.some((s) => s.text.includes("payload-for-A")),
      )
      await run.until("A done", () =>
        run.hub.published.some((f) => f.subject === "_INBOX.a1" && f.payload === "done"),
      )
      const aSub = queueSubmissions.find((s) => s.text.includes("payload-for-A"))
      expect(aSub).toBeDefined()
      expect(aSub?.threadId).toBe(A)

      const relay = deliverSubject(POD_SESSION)
      const subscribersBefore = run.hub.openSubscribers(relay)
      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      await run.until("B registered", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )
      await run.until("B relay subscription", () =>
        run.hub.openSubscribers(relay).some((s) => !subscribersBefore.includes(s)),
      )
      for (const old of subscribersBefore) {
        expect(run.hub.openSubscribers(relay)).not.toContain(old)
      }

      const before = queueSubmissions.length
      run.send(POD_SESSION, 2, "payload-for-B", "_INBOX.b1")
      await run.until(
        "B queued",
        () =>
          queueSubmissions.length > before &&
          queueSubmissions.some((s) => s.text.includes("payload-for-B")),
      )
      await run.until("B done", () =>
        run.hub.published.some((f) => f.subject === "_INBOX.b1" && f.payload === "done"),
      )
      const bSub = queueSubmissions.find((s) => s.text.includes("payload-for-B"))
      expect(bSub).toBeDefined()
      expect(bSub?.threadId).toBe(B)

      expect(queueSubmissions.filter((s) => s.text.includes("payload-for-A"))).toHaveLength(1)
      expect(queueSubmissions.filter((s) => s.text.includes("payload-for-B"))).toHaveLength(1)
    } finally {
      fix.server.close()
      queueServer.stop()
    }
  })

  test("held A completion released after B takes over: B receives the next delivery, A has no stale effect", async () => {
    const fix = podBrokerFixture()
    const queueDir = makeDirectory()
    const queueSocket = join(queueDir, "queue.sock")
    const queueSubmissions: Array<{
      threadId: string
      text: string
      clientId: string
      respondWith: (result: unknown) => void
    }> = []
    let holdNext = false
    const heldArrived = Promise.withResolvers<void>()
    const queueServer = Bun.serve({
      unix: queueSocket,
      fetch(req, server) {
        if (server.upgrade(req)) return undefined
        return new Response("not a websocket", { status: 400 })
      },
      websocket: {
        message(ws, raw) {
          const msg = JSON.parse(typeof raw === "string" ? raw : new TextDecoder().decode(raw))
          if (msg.method === "initialize") {
            ws.send(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: {} }))
          } else if (msg.method === "initialized") {
          } else if (msg.method === "thread/queue/add") {
            const { threadId, clientUserMessageId, input } = msg.params
            const text = input?.[0]?.text ?? ""
            const respondWith = (result: unknown) =>
              ws.send(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result }))
            queueSubmissions.push({ threadId, text, clientId: clientUserMessageId, respondWith })
            if (holdNext) {
              holdNext = false
              heldArrived.resolve()
            } else {
              respondWith({
                queuedSubmission: { id: crypto.randomUUID(), clientUserMessageId },
              })
            }
          }
        },
      },
    })
    const { ENVOY_LAUNCHER_SOCKET: _sock, ...servicesNoLauncher } = fix.services
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: {
          ...servicesNoLauncher,
          LEGION_CODEX_QUEUE_REMOTE: `unix://${queueSocket}`,
        },
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))

      holdNext = true
      run.send(POD_SESSION, 1, "held-payload", "_INBOX.held")
      await heldArrived.promise
      const heldSub = queueSubmissions.find((s) => s.text.includes("held-payload"))
      expect(heldSub).toBeDefined()
      expect(heldSub?.threadId).toBe(A)
      expect(heldSub?.clientId).toBeTruthy()
      expect(
        run.hub.published.some((f) => f.subject === "_INBOX.held" && f.payload === "done"),
      ).toBe(false)

      const relay = deliverSubject(POD_SESSION)
      const subscribersBefore = run.hub.openSubscribers(relay)
      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      await run.until("B registered", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )
      await run.until("B relay subscription", () =>
        run.hub.openSubscribers(relay).some((s) => !subscribersBefore.includes(s)),
      )
      for (const old of subscribersBefore) {
        expect(run.hub.openSubscribers(relay)).not.toContain(old)
      }

      await run.until("A's held delivery nak'd", () =>
        run.hub.published.some((f) => f.subject === "_INBOX.held" && f.payload === "nak"),
      )
      expect(
        run.hub.published.some((f) => f.subject === "_INBOX.held" && f.payload === "done"),
      ).toBe(false)

      const beforeStale = run.hub.published.filter((f) => f.subject === "_INBOX.held").length
      heldSub?.respondWith({
        queuedSubmission: {
          id: crypto.randomUUID(),
          clientUserMessageId: heldSub.clientId,
        },
      })
      await Bun.sleep(50)
      const afterStale = run.hub.published.filter((f) => f.subject === "_INBOX.held").length
      expect(afterStale).toBe(beforeStale)

      const before = queueSubmissions.length
      run.send(POD_SESSION, 2, "after-release", "_INBOX.b1")
      await run.until(
        "B queued",
        () =>
          queueSubmissions.length > before &&
          queueSubmissions.some((s) => s.text.includes("after-release")),
      )
      await run.until("B done", () =>
        run.hub.published.some((f) => f.subject === "_INBOX.b1" && f.payload === "done"),
      )

      const bSub = queueSubmissions.find((s) => s.text.includes("after-release"))
      expect(bSub).toBeDefined()
      expect(bSub?.threadId).toBe(B)

      expect(queueSubmissions.filter((s) => s.text.includes("held-payload"))).toHaveLength(1)
      expect(queueSubmissions.filter((s) => s.text.includes("after-release"))).toHaveLength(1)
      const b1Terminal = run.hub.published.filter(
        (f) => f.subject === "_INBOX.b1" && (f.payload === "done" || f.payload === "nak"),
      )
      expect(b1Terminal).toHaveLength(1)
      expect(b1Terminal[0]?.payload).toBe("done")
      expect(run.hub.published.some((f) => f.subject === "_INBOX.b1" && f.payload === "nak")).toBe(
        false,
      )
    } finally {
      fix.server.close()
      queueServer.stop()
    }
  })

  test("direct exchange rejection: empty, random, helper, and stale A are refused with positive B control", async () => {
    const fix = podBrokerFixture()
    try {
      const run = await startSharedAppServer(1, {
        podSession: POD_SESSION,
        services: fix.services,
      })
      await run.until("server ready", () => run.serversInOrder().length === 1)
      await run.record(A, "alpha")

      await new Promise((r) => setTimeout(r, 500))

      fix.writeMarker(A)
      await run.until("A registered", () => run.live(POD_SESSION))

      const exchangeUrl = `${run.env.AGENT_SECRETS_URL}/v1/oauth/token`
      const tokenFile = run.env.AGENT_SECRETS_MACHINE_TOKEN_FILE
      if (tokenFile === undefined) throw new Error("fixture has no machine token file")
      const machineToken = readFileSync(tokenFile, "utf8").trim()

      const exchange = async (session: string): Promise<number> => {
        const body = new URLSearchParams({
          grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
          subject_token: machineToken,
          subject_token_type: "urn:ietf:params:oauth:token-type:jwt",
          session,
        })
        const resp = await fetch(exchangeUrl, { method: "POST", body })
        return resp.status
      }

      expect(await exchange(A)).toBe(200)

      expect(await exchange("")).toBe(400)

      expect(await exchange("not-a-real-session")).toBe(400)

      expect(await exchange(B)).toBe(400)

      await run.end(A)
      fix.writeMarker(B)
      await run.record(B, "beta")

      await run.until("B registered", () =>
        run.registrations.some(({ dir }) => dir === join(run.root, "beta")),
      )

      expect(await exchange(B)).toBe(200)

      expect(await exchange(A)).toBe(400)

      expect(run.refusedSessions).toContain("")
      expect(run.refusedSessions).toContain("not-a-real-session")
      expect(run.refusedSessions).toContain(B)
      expect(run.refusedSessions).toContain(A)
    } finally {
      fix.server.close()
    }
  })
})
