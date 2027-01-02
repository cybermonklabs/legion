import type { Socket, TCPSocketListener } from "bun"

interface Client {
  buffer: Buffer
  pending: { readonly subject: string; readonly size: number } | null
  readonly subscriptions: Map<string, string>
}

async function proofHolds(
  frame: Record<string, unknown>,
  nonce: string | undefined,
): Promise<boolean | undefined> {
  const signature = frame["sig"]
  if (typeof signature !== "string") return undefined
  try {
    const compact = Buffer.from(signature, "base64url").toString("utf8")
    const [head, body, mac] = compact.split(".")
    if (head === undefined || body === undefined || mac === undefined) return false
    const header = JSON.parse(Buffer.from(head, "base64url").toString("utf8")) as {
      typ?: string
      alg?: string
      jwk?: { kty?: string; crv?: string; x?: string; y?: string }
    }
    const payload = JSON.parse(Buffer.from(body, "base64url").toString("utf8")) as {
      htm?: string
      nonce?: string
      ath?: string
    }
    if (header.typ !== "dpop+jwt" || header.alg !== "ES256" || header.jwk === undefined)
      return false
    if (payload.htm !== "CONNECT" || payload.nonce !== nonce) return false
    const token = frame["auth_token"]
    if (typeof token !== "string") return false
    const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(token))
    if (payload.ath !== Buffer.from(digest).toString("base64url")) return false
    const key = await crypto.subtle.importKey(
      "jwk",
      { ...header.jwk, alg: "ES256", ext: true, key_ops: ["verify"] },
      { name: "ECDSA", namedCurve: "P-256" },
      false,
      ["verify"],
    )
    return await crypto.subtle.verify(
      { name: "ECDSA", hash: "SHA-256" },
      key,
      Buffer.from(mac, "base64url"),
      new TextEncoder().encode(`${head}.${body}`),
    )
  } catch {
    return false
  }
}

export interface PublishedFrame {
  readonly subject: string
  readonly payload: string
}

interface Waiter {
  readonly predicate: () => boolean
  readonly resolve: () => void
}

const SUB = /^SUB (\S+) (?:\S+ )?(\S+)$/
const UNSUB = /^UNSUB (\S+)(?: \d+)?$/
const PUB = /^PUB (\S+) (?:\S+ )?(\d+)$/

function matches(pattern: string, subject: string): boolean {
  if (pattern.endsWith(".>")) return subject.startsWith(pattern.slice(0, -1))
  return pattern === subject
}

export function fakeHost(literal: string): string {
  return process.platform === "linux" ? literal : "127.0.0.1"
}

let fakesMade = 0

function nextFakeHost(): string {
  const n = fakesMade++
  return `127.86.${2 + Math.floor(n / 254)}.${1 + (n % 254)}`
}

export class FakeNatsServer {
  readonly subscribed: string[] = []
  readonly subscribedAfter: number[] = []
  readonly unsubscribed: string[] = []
  readonly mostSubscribers = new Map<string, number>()
  readonly published: PublishedFrame[] = []
  readonly connects: Record<string, unknown>[] = []
  readonly signatures: Promise<boolean | undefined>[] = []
  readonly connectPorts: number[] = []
  connections = 0
  answerPings = true
  pings = 0
  nonce: string | undefined
  refuseConnects = false
  private readonly clients = new Set<Socket<Client>>()
  private waiters: Waiter[] = []
  private readonly listener: TCPSocketListener<Client>
  private held: Socket<Client>[] | null = null

  constructor(options: { readonly nonce?: string; readonly host?: string } = {}) {
    this.nonce = options.nonce
    this.listener = Bun.listen<Client>({
      hostname: fakeHost(options.host ?? nextFakeHost()),
      port: 0,
      socket: {
        open: (socket) => {
          socket.data = { buffer: Buffer.alloc(0), pending: null, subscriptions: new Map() }
          this.clients.add(socket)
          this.connections += 1
          if (this.held !== null) this.held.push(socket)
          else this.greet(socket)
          this.notify()
        },
        data: (socket, chunk) => this.receive(socket, chunk),
        close: (socket) => {
          this.clients.delete(socket)
          this.notify()
        },
        error: () => {},
      },
    })
  }

  get liveConnections(): number {
    return this.clients.size
  }

  get heldConnections(): number {
    return (this.held ?? []).filter((socket) => this.clients.has(socket)).length
  }

  openSubscribers(subject: string): Socket<Client>[] {
    return [...this.clients].flatMap((socket) =>
      [...socket.data.subscriptions.values()].filter((each) => each === subject).map(() => socket),
    )
  }

  get url(): string {
    return `nats://${this.listener.hostname}:${this.listener.port}`
  }

  deliver(subject: string, payload: string, reply?: string): void {
    const answerOn = reply === undefined ? "" : ` ${reply}`
    for (const socket of this.clients) {
      for (const [sid, pattern] of socket.data.subscriptions) {
        if (!matches(pattern, subject)) continue
        socket.write(
          `MSG ${subject} ${sid}${answerOn} ${Buffer.byteLength(payload)}\r\n${payload}\r\n`,
        )
      }
    }
  }

  deliverRelay(
    sessionID: string,
    frame: {
      readonly subject: string
      readonly seq: number
      readonly payload: string
      readonly reply: string
      readonly delivered?: number
      readonly storedAt?: string
      readonly streamID?: string
      readonly scopeSubject?: string
    },
  ): void {
    const subject = `notifications.envoy.deliver.${sessionID}`
    const headers = [
      "NATS/1.0",
      `Envoy-Subject: ${frame.subject}`,
      `Envoy-Stream-Seq: ${frame.seq}`,
      `Envoy-Stream-Id: ${frame.streamID ?? "stream-1"}`,
      `Envoy-Delivered: ${frame.delivered ?? 1}`,
      `Envoy-Stored-At: ${frame.storedAt ?? new Date().toISOString()}`,
      ...(frame.scopeSubject === undefined ? [] : [`Envoy-Scope-Subject: ${frame.scopeSubject}`]),
      "",
      "",
    ].join("\r\n")
    const total = Buffer.byteLength(headers) + Buffer.byteLength(frame.payload)
    for (const socket of this.clients) {
      for (const [sid, pattern] of socket.data.subscriptions) {
        if (!matches(pattern, subject)) continue
        socket.write(
          `HMSG ${subject} ${sid} ${frame.reply} ${Buffer.byteLength(headers)} ${total}\r\n${headers}${frame.payload}\r\n`,
        )
      }
    }
  }

  until(predicate: () => boolean): Promise<void> {
    if (predicate()) return Promise.resolve()
    const { promise, resolve } = Promise.withResolvers<void>()
    this.waiters.push({ predicate, resolve })
    return promise
  }

  holdNext(): void {
    this.held = []
  }

  release(): void {
    const held = this.held ?? []
    this.held = null
    for (const socket of held) this.greet(socket)
  }

  private greet(socket: Socket<Client>): void {
    const info = {
      server_id: "fake",
      server_name: "fake",
      version: "2.10.22",
      go: "go1.22",
      host: this.listener.hostname,
      port: this.listener.port,
      headers: true,
      max_payload: 1_048_576,
      proto: 1,
      client_id: this.connections,
      client_ip: this.listener.hostname,
      ...(this.nonce === undefined ? {} : { nonce: this.nonce }),
    }
    socket.write(`INFO ${JSON.stringify(info)}\r\n`)
  }

  closeClients(): Promise<void> {
    for (const socket of this.clients) {
      socket.write("-ERR 'Authorization Violation'\r\n-ERR 'Authorization Violation'\r\n")
    }
    return this.until(() => this.clients.size === 0)
  }

  dropClients(): Promise<void> {
    for (const socket of this.clients) socket.end()
    return this.until(() => this.clients.size === 0)
  }

  async stop(): Promise<void> {
    await this.closeClients()
    this.listener.stop(true)
  }

  stopNow(): void {
    for (const socket of this.clients) socket.terminate()
    this.listener.stop(true)
  }

  vanish(): void {
    this.listener.stop(true)
  }

  private receive(socket: Socket<Client>, chunk: Buffer): void {
    const client = socket.data
    client.buffer = Buffer.concat([client.buffer, chunk])
    for (;;) {
      if (client.pending) {
        const { subject, size } = client.pending
        if (client.buffer.length < size + 2) return
        const payload = client.buffer.subarray(0, size).toString()
        client.buffer = client.buffer.subarray(size + 2)
        client.pending = null
        this.published.push({ subject, payload })
        this.deliver(subject, payload)
        this.notify()
        continue
      }
      const end = client.buffer.indexOf("\r\n")
      if (end === -1) return
      const line = client.buffer.subarray(0, end).toString()
      client.buffer = client.buffer.subarray(end + 2)
      this.command(socket, line)
    }
  }

  private command(socket: Socket<Client>, line: string): void {
    if (line === "PING") {
      this.pings += 1
      this.notify()
      if (this.answerPings) socket.write("PONG\r\n")
      return
    }
    if (line === "PONG") return
    if (line.startsWith("CONNECT ")) {
      const frame = JSON.parse(line.slice("CONNECT ".length)) as Record<string, unknown>
      this.connects.push(frame)
      this.signatures.push(proofHolds(frame, this.nonce))
      this.connectPorts.push(socket.remotePort)
      if (this.refuseConnects) {
        socket.write("-ERR 'Authorization Violation'\r\n")
        socket.end()
      }
      this.notify()
      return
    }
    const sub = SUB.exec(line)
    if (sub?.[1] !== undefined && sub[2] !== undefined) {
      socket.data.subscriptions.set(sub[2], sub[1])
      this.mostSubscribers.set(
        sub[1],
        Math.max(this.mostSubscribers.get(sub[1]) ?? 0, this.openSubscribers(sub[1]).length),
      )
      this.subscribed.push(sub[1])
      this.subscribedAfter.push(this.connects.length)
      this.notify()
      return
    }
    const unsub = UNSUB.exec(line)
    if (unsub?.[1] !== undefined) {
      const subject = socket.data.subscriptions.get(unsub[1])
      if (subject !== undefined) {
        socket.data.subscriptions.delete(unsub[1])
        this.unsubscribed.push(subject)
      }
      this.notify()
      return
    }
    const pub = PUB.exec(line)
    if (pub?.[1] !== undefined && pub[2] !== undefined) {
      socket.data.pending = { subject: pub[1], size: Number(pub[2]) }
      return
    }
    throw new Error(`fake nats: unsupported command: ${line}`)
  }

  private notify(): void {
    const remaining: Waiter[] = []
    for (const waiter of this.waiters) {
      if (waiter.predicate()) waiter.resolve()
      else remaining.push(waiter)
    }
    this.waiters = remaining
  }
}
