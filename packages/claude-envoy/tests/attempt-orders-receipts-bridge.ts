import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"

export interface BridgeLine {
  readonly id: string
  readonly uuid: string
  readonly kind?: string
  readonly message?: string
  readonly content?: string
  readonly of?: string
}

export interface HeldLine {
  readonly line: BridgeLine
  readonly socket: Socket
  answered: boolean
  unreached: boolean
}

export class ReceiptsBridge {
  readonly held: HeldLine[] = []
  readonly #server: Server
  readonly #person: (content: string) => void
  readonly #sockets = new Set<Socket>()
  readonly #coming = new Set<string>()
  readonly #owed: Record<string, unknown>[] = []
  #receipts: Socket | undefined

  private constructor(server: Server, person: (content: string) => void) {
    this.#server = server
    this.#person = person
  }

  static async start(path: string, person: (content: string) => void): Promise<ReceiptsBridge> {
    let bridge: ReceiptsBridge | undefined
    const server = createServer((socket) => {
      if (bridge !== undefined) bridge.#connected(socket)
    })
    bridge = new ReceiptsBridge(server, person)
    server.listen(path)
    await once(server, "listening")
    return bridge
  }

  #connected(socket: Socket): void {
    this.#sockets.add(socket)
    socket.on("close", () => this.#sockets.delete(socket))
    socket.on("error", () => undefined)
    socket.setEncoding("utf8")
    let buffered = ""
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as BridgeLine
        buffered = buffered.slice(end + 1)
        this.#read(socket, line)
      }
    })
  }

  expect(id: string): void {
    this.#coming.add(id)
  }

  #read(socket: Socket, line: BridgeLine): void {
    this.#coming.delete(line.id)
    if (line.kind === "receipts") {
      this.#receipts = socket
      for (const receipt of this.#owed) socket.write(`${JSON.stringify(receipt)}\n`)
      return
    }
    if (line.kind === "ack") {
      const at = this.#owed.findIndex(
        (receipt) =>
          receipt["id"] === line.id && receipt["uuid"] === line.uuid && receipt["kind"] === line.of,
      )
      if (at >= 0) this.#owed.splice(at, 1)
      return
    }
    if (line.kind !== undefined) return
    if (line.message === undefined) {
      socket.write(`${JSON.stringify({ id: line.id, ok: true })}\n`)
      return
    }
    this.#person(line.content ?? "")
    this.held.push({ line, socket, answered: false, unreached: false })
  }

  #receipt(line: BridgeLine, receipt: Record<string, unknown>): void {
    const owed = { ...receipt, id: line.id, uuid: line.uuid }
    this.#owed.push(owed)
    const socket = this.#receipts
    if (socket !== undefined && !socket.destroyed) socket.write(`${JSON.stringify(owed)}\n`)
  }

  take(held: HeldLine, row?: string): void {
    held.answered = true
    const named = row === undefined ? {} : { row_uuid: row }
    if (!held.socket.destroyed) {
      held.socket.write(`${JSON.stringify({ id: held.line.id, ok: true, ...named })}\n`)
    }
    this.#receipt(held.line, { kind: "settled", ...named })
  }

  withdraw(held: HeldLine, reason: string): void {
    held.answered = true
    if (!held.socket.destroyed) {
      const answer = { id: held.line.id, ok: false, code: "withdrawn", error: reason }
      held.socket.write(`${JSON.stringify(answer)}\n`)
    } else this.#receipt(held.line, { kind: "refused", count: 1, error: reason, withdrawn: true })
  }

  hangUp(held: HeldLine): void {
    held.socket.destroy()
  }

  dropConnections(): void {
    for (const socket of this.#sockets) socket.destroy()
    this.#receipts = undefined
    this.#coming.clear()
  }

  settled(): boolean {
    return (
      this.#coming.size === 0 &&
      (this.#owed.length === 0 || this.#receipts === undefined || this.#receipts.destroyed)
    )
  }

  unanswered(): HeldLine[] {
    return this.held.filter((each) => !each.answered)
  }

  async close(): Promise<void> {
    for (const socket of this.#sockets) socket.destroy()
    const closed = once(this.#server, "close")
    this.#server.close()
    await closed
  }
}
