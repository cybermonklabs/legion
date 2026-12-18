import { spawn } from "node:child_process"
import { createHash, randomBytes } from "node:crypto"
import { connect, type Socket } from "node:net"
import { join } from "node:path"

/**
 * A JSON-RPC conversation with a Codex app server, reached either of the two ways `codex queue`
 * reaches one (tui/src/session_queue_commands.rs at rust-v0.171.0): the control socket of the local
 * app-server daemon, a WebSocket carrying one JSON-RPC message in each text frame
 * (app-server-transport/src/transport/unix_socket.rs), or a `codex app-server` of the caller's own,
 * one JSON-RPC message a line on its stdio. A message from the server that answers no request of
 * the caller's, a notification or a request of the server's own, is not read.
 */
export interface AppServerConnection {
  /** Sends the request `method` and resolves with its result, or rejects naming `method` and why. */
  request(method: string, params: unknown): Promise<Record<string, unknown>>
  notify(method: string): void
  close(): void
}

interface RpcAnswer {
  readonly id?: unknown
  readonly method?: unknown
  readonly result?: unknown
  readonly error?: { readonly message?: unknown } | null
}

interface RpcPeer extends AppServerConnection {
  receive(text: string): void
  fail(error: Error): void
}

function rpcPeer(write: (text: string) => void, end: () => void): RpcPeer {
  let next = 1
  let failure: Error | undefined
  const pending = new Map<
    number,
    {
      readonly method: string
      readonly resolve: (result: Record<string, unknown>) => void
      readonly reject: (error: Error) => void
    }
  >()
  return {
    request(method, params) {
      if (failure !== undefined) return Promise.reject(failure)
      const id = next++
      const { promise, resolve, reject } = Promise.withResolvers<Record<string, unknown>>()
      pending.set(id, { method, reject, resolve })
      write(JSON.stringify({ id, jsonrpc: "2.0", method, params }))
      return promise
    },
    notify(method) {
      if (failure === undefined) write(JSON.stringify({ jsonrpc: "2.0", method }))
    },
    receive(text) {
      let message: RpcAnswer
      try {
        message = JSON.parse(text) as RpcAnswer
      } catch {
        return
      }
      if (typeof message !== "object" || message === null || message.method !== undefined) return
      const waiter = typeof message.id === "number" ? pending.get(message.id) : undefined
      if (waiter === undefined || typeof message.id !== "number") return
      pending.delete(message.id)
      if (message.error !== undefined && message.error !== null) {
        const reason = message.error.message
        waiter.reject(
          new Error(`${waiter.method}: ${typeof reason === "string" ? reason : "refused"}`),
        )
        return
      }
      const result = message.result
      waiter.resolve(
        typeof result === "object" && result !== null && !Array.isArray(result)
          ? (result as Record<string, unknown>)
          : {},
      )
    },
    fail(error) {
      failure ??= error
      for (const waiter of pending.values()) waiter.reject(failure)
      pending.clear()
    },
    close: end,
  }
}

/** Where the local app-server daemon of the Codex home `codexHome` listens
 *  (`app_server_control_socket_path`, app-server-transport/src/transport/mod.rs:67). */
export function appServerControlSocket(codexHome: string): string {
  return join(codexHome, "app-server-control", "app-server-control.sock")
}

/** How long a look for the daemon waits for its socket to take a connection. */
const DAEMON_PROBE_MS = 1_000

/** Whether a local app-server daemon takes connections at `socket` now, as `codex queue` asks
 *  (`maybe_probe_default_daemon_socket`, tui/src/lib.rs:466). */
export function daemonAnswers(socket: string): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>()
  const probe = connect(socket)
  const answer = (answered: boolean): void => {
    clearTimeout(timer)
    probe.destroy()
    resolve(answered)
  }
  const timer = setTimeout(() => answer(false), DAEMON_PROBE_MS)
  probe.once("connect", () => answer(true))
  probe.once("error", () => answer(false))
  return promise
}

/** The GUID RFC 6455 section 1.3 has a server append to the client's key. */
const WEBSOCKET_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const TEXT = 0x1
const CONTINUATION = 0x0
const CLOSE = 0x8
const PING = 0x9
const PONG = 0xa

/** The longest message this client reads from an app server: Codex's own bound on one WebSocket
 *  message (`MAX_DECOMPRESSED_MESSAGE_SIZE`, app-server-transport/src/transport/websocket.rs:58 at
 *  rust-v0.171.0). A frame or a message that says it is longer ends the connection, rather than
 *  have it wait for bytes that never come. */
const MESSAGE_MAX_BYTES = 64 << 20

/** One frame from this client: final, masked, as RFC 6455 section 5.3 requires of a client. */
function clientFrame(opcode: number, payload: Buffer): Buffer {
  const length = payload.length
  const header =
    length < 126
      ? Buffer.from([0x80 | opcode, 0x80 | length])
      : length < 0x10000
        ? Buffer.from([0x80 | opcode, 0x80 | 126, length >> 8, length & 0xff])
        : Buffer.concat([Buffer.from([0x80 | opcode, 0x80 | 127]), Buffer.alloc(8)])
  if (length >= 0x10000) header.writeBigUInt64BE(BigInt(length), 2)
  const mask = randomBytes(4)
  const masked = Buffer.allocUnsafe(length)
  for (let index = 0; index < length; index++) {
    masked[index] = (payload[index] ?? 0) ^ (mask[index % 4] ?? 0)
  }
  return Buffer.concat([header, mask, masked])
}

/**
 * Opens the daemon's control socket at `socket` as a WebSocket client and resolves once the server
 * accepted the upgrade. Bun's own WebSocket client takes a socket only by a URL, which cannot name
 * a path holding a space, `?` or `#`, so the upgrade and the frames are this module's.
 */
export function connectAppServerDaemon(socket: string): Promise<AppServerConnection> {
  const { promise, resolve, reject } = Promise.withResolvers<AppServerConnection>()
  const stream: Socket = connect(socket)
  const key = randomBytes(16).toString("base64")
  const accept = createHash("sha1").update(`${key}${WEBSOCKET_GUID}`).digest("base64")
  const peer = rpcPeer(
    (text) => {
      stream.write(clientFrame(TEXT, Buffer.from(text)))
    },
    () => {
      if (!stream.destroyed) stream.end(clientFrame(CLOSE, Buffer.from([0x03, 0xe8])))
    },
  )
  let upgraded = false
  let buffered = Buffer.alloc(0)
  let message: Buffer[] | undefined
  let messageBytes = 0
  const refuse = (): void => {
    peer.fail(
      new Error(`the app-server daemon sent a message longer than ${MESSAGE_MAX_BYTES} bytes`),
    )
    stream.destroy()
  }
  const readFrames = (): void => {
    for (;;) {
      if (buffered.length < 2) return
      const first = buffered[0] ?? 0
      const second = buffered[1] ?? 0
      let length = second & 0x7f
      let offset = 2
      if (length === 126) {
        if (buffered.length < 4) return
        length = buffered.readUInt16BE(2)
        offset = 4
      } else if (length === 127) {
        if (buffered.length < 10) return
        const declared = buffered.readBigUInt64BE(2)
        if (declared > BigInt(MESSAGE_MAX_BYTES)) {
          refuse()
          return
        }
        length = Number(declared)
        offset = 10
      }
      if ((message === undefined ? 0 : messageBytes) + length > MESSAGE_MAX_BYTES) {
        refuse()
        return
      }
      const mask = (second & 0x80) === 0 ? undefined : buffered.subarray(offset, offset + 4)
      const start = offset + (mask === undefined ? 0 : 4)
      if (buffered.length < start + length) return
      const payload = Buffer.from(buffered.subarray(start, start + length))
      if (mask !== undefined) {
        for (let index = 0; index < payload.length; index++) {
          payload[index] = (payload[index] ?? 0) ^ (mask[index % 4] ?? 0)
        }
      }
      buffered = buffered.subarray(start + length)
      const opcode = first & 0x0f
      if (opcode === TEXT || (opcode === CONTINUATION && message !== undefined)) {
        messageBytes = (opcode === TEXT ? 0 : messageBytes) + payload.length
        message = [...(opcode === TEXT ? [] : (message ?? [])), payload]
        if ((first & 0x80) !== 0) {
          peer.receive(Buffer.concat(message).toString("utf8"))
          message = undefined
        }
      } else if (opcode === PING) {
        stream.write(clientFrame(PONG, payload))
      } else if (opcode === CLOSE) {
        stream.end()
      }
    }
  }
  stream.on("data", (chunk: Buffer) => {
    buffered = Buffer.concat([buffered, chunk])
    if (!upgraded) {
      const end = buffered.indexOf("\r\n\r\n")
      if (end < 0) return
      const head = buffered.subarray(0, end).toString("latin1").split("\r\n")
      buffered = buffered.subarray(end + 4)
      const accepted = head.some((line) => {
        const colon = line.indexOf(":")
        return (
          colon > 0 &&
          line.slice(0, colon).trim().toLowerCase() === "sec-websocket-accept" &&
          line.slice(colon + 1).trim() === accept
        )
      })
      if (!/^HTTP\/1\.1 101\b/.test(head[0] ?? "") || !accepted) {
        stream.destroy()
        reject(new Error(`the app-server daemon refused the connection: ${head[0] ?? ""}`))
        return
      }
      upgraded = true
      resolve(peer)
    }
    readFrames()
  })
  stream.on("error", (error) => {
    const failure = new Error(`could not reach the app-server daemon: ${error.message}`)
    peer.fail(failure)
    reject(failure)
  })
  stream.on("close", () => {
    const failure = new Error("the app-server daemon closed the connection")
    peer.fail(failure)
    reject(failure)
  })
  stream.write(
    [
      "GET / HTTP/1.1",
      "Host: localhost",
      "Upgrade: websocket",
      "Connection: Upgrade",
      `Sec-WebSocket-Key: ${key}`,
      "Sec-WebSocket-Version: 13",
      "",
      "",
    ].join("\r\n"),
  )
  return promise
}

/** Starts `executable app-server` in the environment `env`, an app server of the caller's own,
 *  which ends when the connection closes. */
export function startAppServer(
  executable: string,
  env: Readonly<Record<string, string>>,
): AppServerConnection {
  const child = spawn(executable, ["app-server"], { env, stdio: ["pipe", "pipe", "pipe"] })
  const peer = rpcPeer(
    (text) => {
      child.stdin.write(`${text}\n`)
    },
    () => {
      child.kill("SIGTERM")
    },
  )
  let stderr = ""
  let buffer = ""
  child.stdout.setEncoding("utf8")
  child.stdout.on("data", (chunk: string) => {
    buffer += chunk
    for (let newline = buffer.indexOf("\n"); newline >= 0; newline = buffer.indexOf("\n")) {
      const line = buffer.slice(0, newline)
      buffer = buffer.slice(newline + 1)
      peer.receive(line)
    }
    if (buffer.length > MESSAGE_MAX_BYTES) {
      buffer = ""
      peer.fail(
        new Error(`${executable} app-server sent a line longer than ${MESSAGE_MAX_BYTES} bytes`),
      )
      child.kill("SIGTERM")
    }
  })
  child.stderr.on("data", (chunk: Buffer) => {
    stderr = (stderr + chunk.toString()).slice(-2000)
  })
  // A write to an app server that has died raises EPIPE here; its `close` says why it ended.
  child.stdin.on("error", () => undefined)
  child.on("error", (error) => {
    peer.fail(new Error(`could not run ${executable} app-server: ${error.message}`))
  })
  child.on("close", (code, signal) => {
    peer.fail(new Error(`${executable} app-server exited ${signal ?? code}: ${stderr.trim()}`))
  })
  return peer
}
