import { describe, expect, test } from "bun:test"
import { settled, until } from "@legion/test-fixtures/wait"
import { FakeNatsServer } from "./fake-nats-server"

describe("FakeNatsServer.stopNow", () => {
  test("closes a client that ignores the hub's error, and stops listening", async () => {
    const hub = new FakeNatsServer()
    const { hostname, port } = new URL(hub.url)
    const closed = Promise.withResolvers<void>()
    // A client that reads nothing it is sent and never closes its socket itself.
    const client = await Bun.connect({
      hostname,
      port: Number(port),
      socket: {
        data: () => undefined,
        close: () => closed.resolve(),
      },
    })
    client.write("CONNECT {}\r\n")
    await until("the hub to read the client's CONNECT", () => hub.connects.length === 1)
    hub.stopNow()
    await settled("the client's socket to close", closed.promise)
    const refused = await Bun.connect({
      hostname,
      port: Number(port),
      socket: { data: () => undefined },
    }).then(
      (socket) => {
        socket.end()
        return false
      },
      () => true,
    )
    expect(refused).toBe(true)
  })
})
