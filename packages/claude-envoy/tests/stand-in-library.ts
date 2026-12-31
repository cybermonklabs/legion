import type { RoleReleaseMode } from "@legion/contracts/envoy-native"
import type {
  HostWord,
  RoleName,
  SessionMail,
  SessionMailOpening,
  SessionNews,
  TakeOrder,
  TopicChange,
} from "@legion/envoy-client/host/session-transport"
import { openRoleSeat } from "@legion/envoy-client/test/role-seat"
import type { CaseService } from "@legion/envoy-client/test/role-service"
import type { Timeline } from "@legion/envoy-client/test/timeline"
import type { NatsConnection } from "@nats-io/nats-core"

type Host = SessionMailOpening["host"]
type GivenMessage = Extract<Parameters<Host["give"]>[0], { readonly kind: "message" }>
export type RoleAnswer = Parameters<Host["tell"]>[1]
type RoleSeat = ReturnType<typeof openRoleSeat>
type GivenItem = Partial<Pick<GivenMessage, "ciWithoutText" | "from">> & {
  readonly mail?: Partial<GivenMessage["mail"]>
}

export interface RoleDesk {
  readonly service: CaseService
  readonly clock: Timeline
}

const NOTHING_NEW: SessionNews = { answered: [], refused: [], takenOff: [], takenOn: [] }

export function openConnection(): NatsConnection {
  const ended = Promise.withResolvers<undefined>()
  const connection = {
    closed: () => ended.promise,
    close: async () => ended.resolve(undefined),
    async *status() {},
  }
  return connection as unknown as NatsConnection
}

export class StandInLibrary implements SessionMail {
  readonly changes: TopicChange[] = []
  readonly frames: string[] = []
  readonly wanted: { readonly role: string; readonly previous: string | undefined }[] = []
  readonly taken: string[] = []
  readonly released: string[] = []
  isClosed = false
  hasEnded = false
  order: TakeOrder = () => undefined
  #claimed: RoleName | undefined
  readonly ready = Promise.withResolvers<void>().promise
  readonly #life = new AbortController()
  readonly #connections: NatsConnection[] = []
  readonly #seat: RoleSeat | undefined

  constructor(
    readonly options: SessionMailOpening,
    readonly roleAnswer: () => RoleAnswer | undefined,
    desk: RoleDesk | undefined,
  ) {
    const { session, process, host, presence } = options
    this.#seat =
      desk === undefined
        ? undefined
        : openRoleSeat(desk.service, {
            session,
            process,
            host,
            clock: desk.clock,
            capabilities: () => presence().capabilities,
          })
    void this.signIn().then(() => {
      if (!this.isClosed) this.#seat?.up()
    })
  }

  async signIn(): Promise<void> {
    const signedIn = await this.options.signIn(this.#life.signal).catch(() => undefined)
    if (signedIn === undefined) return
    if (this.isClosed) await signedIn.connection.close()
    else this.#connections.push(signedIn.connection)
  }

  change(changes: readonly TopicChange[]): void {
    this.changes.push(...changes)
  }

  status() {
    return { nothingMissingAt: new Map<string, number>() }
  }

  sendFrame(frame: Uint8Array): boolean {
    this.frames.push(new TextDecoder().decode(frame))
    return true
  }

  onOrder(take: TakeOrder): void {
    this.order = take
  }

  answerClaim(answer: RoleAnswer): void {
    if (this.#claimed === undefined) throw new Error("the session has claimed no role")
    this.options.host.tell(this.#claimed, answer)
  }

  #answerRole(role: RoleName): void {
    this.#claimed = role
    const answer = this.roleAnswer()
    if (answer !== undefined) this.answerClaim(answer)
  }

  want(role: RoleName, previous?: string): void {
    this.wanted.push({ role: role.role, previous })
    if (this.#seat === undefined) this.#answerRole(role)
    else this.#seat.want(role, previous)
  }

  take(role: RoleName, seen?: bigint): void {
    this.taken.push(role.role)
    if (this.#seat === undefined) this.#answerRole(role)
    else this.#seat.take(role, seen)
  }

  async release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    this.released.push(role.role)
    return (await this.#seat?.release(role, mode)) ?? "taken"
  }

  async holder(role: RoleName): ReturnType<SessionMail["holder"]> {
    return (await this.#seat?.holder(role)) ?? "not-known"
  }

  async close(): Promise<void> {
    this.isClosed = true
    this.#life.abort()
    await this.#seat?.close()
    await Promise.all(this.#connections.splice(0).map((connection) => connection.close()))
  }

  async end() {
    this.hasEnded = true
    await this.close()
    return { handled: [] }
  }

  give(id: string, raw: string, { mail, ...item }: GivenItem = {}): Promise<HostWord> {
    const answered = Promise.withResolvers<HostWord>()
    const envelope = JSON.parse(raw)
    void this.options.host.give({
      ...item,
      kind: "message",
      mail: {
        session: this.options.session,
        seq: 1n,
        before: 0n,
        log_id: "log-a",
        log_seq: 1n,
        list_seq: 0n,
        message_id: id,
        kind: "message",
        first_at: Date.now(),
        publication_digest: `digest-${id}`,
        publisher: "publisher-a",
        mention_dedupe_keys: new Map(),
        origin_subject: envelope.topic,
        origin_project: "project-a",
        body: raw,
        ...mail,
      },
      envelope,
      answer: answered.resolve,
    } satisfies GivenMessage)
    return answered.promise
  }

  save(news: Partial<SessionNews>): Promise<void> {
    return this.options.host.save({ ...NOTHING_NEW, ...news })
  }
}
