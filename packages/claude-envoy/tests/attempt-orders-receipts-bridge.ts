/**
 * `legion claude-bridge`'s inbox as the Claude Code order driver's receipts host reaches it: the
 * plugin's real inbox notifier (`createInboxNotifier`, ../src/legion-inbox.ts) on a Unix socket
 * this bridge serves. It answers each line other than a person's Send taken at once. It holds a
 * person's line, as the bridge keeps it queued whatever becomes of the connection it came on, until
 * the driver answers it: taken, with the `settled` receipt once its row is durable, or withdrawn
 * by a Stop. Each receipts line goes on the latest receipts connection, and again on each later
 * one, until the plugin acknowledges it (`Journal.Receipts`).
 */
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"

/** One line the plugin wrote, as the bridge reads it. */
export interface BridgeLine {
  readonly id: string
  readonly uuid: string
  readonly kind?: string
  readonly message?: string
  readonly content?: string
  readonly of?: string
  /** The client recorded Claude Code's own row of the line while no take of it reached the client;
   *  the bridge never hands such a line to Claude Code. */
  readonly row_seen?: boolean
}

/** A person's line the bridge holds, the connection it came on, and whether it is out of a Stop's
 *  reach (`ClaudeOrderDriver.lineUnreached`). */
export interface HeldLine {
  readonly line: BridgeLine
  readonly socket: Socket
  answered: boolean
  unreached: boolean
}

/** The line's attempt, as the bridge's journal keys it: its id and uuid. */
const lineKey = (line: BridgeLine): string => `${line.id}\n${line.uuid}`

export class ReceiptsBridge {
  readonly held: HeldLine[] = []
  readonly #server: Server
  readonly #person: (content: string) => void
  readonly #sockets = new Set<Socket>()
  /** The ids of the lines the plugin wrote that the bridge has not read yet (`expect`). */
  readonly #coming = new Set<string>()
  /** The receipts lines no acknowledgement has reached yet. */
  readonly #owed: Record<string, unknown>[] = []
  /** The lines Claude Code took (`take`), by `lineKey`. */
  readonly #taken = new Set<string>()
  #receipts: Socket | undefined

  private constructor(server: Server, person: (content: string) => void) {
    this.#server = server
    this.#person = person
  }

  /** Serves `path`; `person` hears the words of each person's line the bridge reads. */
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

  /** The plugin writes the line `id` names: the bridge is settled only once it has read it. */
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
    if (line.row_seen === true) {
      this.#answerSeen(socket, line)
      return
    }
    if (line.message === undefined) {
      socket.write(`${JSON.stringify({ id: line.id, ok: true })}\n`)
      return
    }
    this.#person(line.content ?? "")
    this.held.push({ line, socket, answered: false, unreached: false })
  }

  /** Writes `receipt` about `line` on the latest receipts connection, and on each later one until
   *  the plugin acknowledges it. */
  #receipt(line: BridgeLine, receipt: Record<string, unknown>): void {
    const owed = { ...receipt, id: line.id, uuid: line.uuid }
    this.#owed.push(owed)
    const socket = this.#receipts
    if (socket !== undefined && !socket.destroyed) socket.write(`${JSON.stringify(owed)}\n`)
  }

  /** As the bridge's `answerSeen` (../../daemon/internal/claudebridge/receipts.go) for a line whose
   *  take it holds: answered taken. Its other cases, an owed mark or a refusal, no order reaches. */
  #answerSeen(socket: Socket, line: BridgeLine): void {
    if (!this.#taken.has(lineKey(line))) {
      throw new Error(`the bridge took no line ${line.id} that its client marked row_seen`)
    }
    socket.write(`${JSON.stringify({ id: line.id, ok: true })}\n`)
  }

  /** Claude Code took the line, and a sync covered its row: the line's taken answer, where its
   *  connection still stands, and the `settled` receipt, each naming the row `row` where Claude
   *  Code wrote the line under a row id of its own. */
  take(held: HeldLine, row?: string): void {
    held.answered = true
    this.#taken.add(lineKey(held.line))
    const named = row === undefined ? {} : { row_uuid: row }
    if (!held.socket.destroyed) {
      held.socket.write(`${JSON.stringify({ id: held.line.id, ok: true, ...named })}\n`)
    }
    this.#receipt(held.line, { kind: "settled", ...named })
  }

  /** A Stop withdrew the line untaken: its withdrawn answer, or, where its connection ended, the
   *  refused receipt that says a Stop withdrew it. */
  withdraw(held: HeldLine, reason: string): void {
    held.answered = true
    if (!held.socket.destroyed) {
      const answer = { id: held.line.id, ok: false, code: "withdrawn", error: reason }
      held.socket.write(`${JSON.stringify(answer)}\n`)
    } else this.#receipt(held.line, { kind: "refused", count: 1, error: reason, withdrawn: true })
  }

  /** Ends the connection `held` came on before the bridge answers it, leaving the line queued. */
  hangUp(held: HeldLine): void {
    held.socket.destroy()
  }

  /** Ends every connection a process that died held open; the bridge keeps the lines queued. */
  dropConnections(): void {
    for (const socket of this.#sockets) socket.destroy()
    this.#receipts = undefined
    this.#coming.clear()
  }

  /** Whether the bridge read every line the plugin wrote it, and the plugin acknowledged every
   *  receipts line the bridge could write it: a line owed while no receipts connection stands
   *  waits for the next one. */
  settled(): boolean {
    return (
      this.#coming.size === 0 &&
      (this.#owed.length === 0 || this.#receipts === undefined || this.#receipts.destroyed)
    )
  }

  /** The person's lines the bridge holds unanswered. */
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
