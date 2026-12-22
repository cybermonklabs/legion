import type { Socket } from "bun"

export interface GateLeg {
  readonly clientPort: number
  upstreamPort: number | undefined
}

export interface NatsGate {
  readonly url: string
  /** Connections the gate has accepted, shut or open: one per dial the client made. */
  readonly attempts: number
  readonly legs: readonly GateLeg[]
  open(): void
  shut(): void
  stop(): void
}

/**
 * A TCP gate in front of the broker at `brokerUrl`, a FakeNatsServer's url: while shut, it closes
 * each connection at once, which fails a NATS dial at once; once opened, it carries each new
 * connection to the broker. It starts shut. `carried` is told each connection it carries, as it
 * opens. It listens on the broker's own address, at a port of its own, so a client dialing
 * 127.0.0.1 never reaches it and never counts among its `attempts`
 * (fake-nats-server.ts's fakeHost).
 */
export function natsGate(brokerUrl: string, carried?: (leg: GateLeg) => void): NatsGate {
  interface Leg {
    peer?: Socket<Leg>
    queued: Uint8Array[]
    leg?: GateLeg
  }
  const broker = new URL(brokerUrl)
  let open = false
  const legs: GateLeg[] = []
  const listener = Bun.listen<Leg>({
    hostname: broker.hostname,
    port: 0,
    socket: {
      open(client) {
        const leg: GateLeg = { clientPort: client.remotePort, upstreamPort: undefined }
        legs.push(leg)
        client.data = { queued: [], leg }
        if (!open) {
          client.end()
          return
        }
        carried?.(leg)
        void Bun.connect<Leg>({
          hostname: broker.hostname,
          port: Number(broker.port),
          socket: {
            open(upstream) {
              leg.upstreamPort = upstream.localPort
              upstream.data = { peer: client, queued: [] }
              client.data.peer = upstream
              for (const chunk of client.data.queued) upstream.write(chunk)
              client.data.queued = []
            },
            data(upstream, chunk) {
              upstream.data.peer?.write(chunk)
            },
            close(upstream) {
              upstream.data.peer?.end()
            },
          },
        })
      },
      data(client, chunk) {
        if (client.data.peer === undefined) client.data.queued.push(new Uint8Array(chunk))
        else client.data.peer.write(chunk)
      },
      close(client) {
        client.data.peer?.end()
      },
    },
  })
  return {
    url: `nats://${broker.hostname}:${listener.port}`,
    get attempts() {
      return legs.length
    },
    legs,
    open: () => {
      open = true
    },
    shut: () => {
      open = false
    },
    stop: () => listener.stop(true),
  }
}
