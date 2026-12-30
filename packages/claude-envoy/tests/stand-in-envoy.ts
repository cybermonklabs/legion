import type {
  HostWord,
  NativePath,
  RelayStart,
  RoleName,
  SessionMail,
  SessionMailOpening,
  SessionNews,
  TakeOrder,
  TokenPathRequest,
  TopicChange,
} from "@legion/envoy-client/host/session-transport"
import type { DeliveryModes } from "@legion/envoy-client/host/transport-path"
import { systemClock } from "@legion/envoy-client/native/clock"
import type { NatsToken } from "@legion/envoy-client/nats-credential"
import { pathToken } from "@legion/envoy-client/test/path-token"
import type { NatsConnection } from "@nats-io/nats-core"
import type { ChannelConnection } from "../src/channel-topics"
import type { NativeSessionOptions } from "../src/native-channel"
import { NO_CONNECTION } from "../src/native-stream"
import { FakeNats } from "./channel-session-harness"

type Host = SessionMailOpening["host"]
type GivenMessage = Extract<Parameters<Host["give"]>[0], { readonly kind: "message" }>
type RoleAnswer = Parameters<Host["tell"]>[1]

const NOTHING_NEW: SessionNews = { answered: [], refused: [], takenOff: [], takenOn: [] }

function openConnection(): NatsConnection {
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
  readonly #life = new AbortController()
  readonly #connections: NatsConnection[] = []

  constructor(
    readonly options: SessionMailOpening,
    readonly roleAnswer: () => RoleAnswer,
  ) {
    void this.signIn()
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

  want(role: RoleName, previous?: string): void {
    this.wanted.push({ role: role.role, previous })
    this.options.host.tell(role, this.roleAnswer())
  }

  take(role: RoleName): void {
    this.taken.push(role.role)
    this.options.host.tell(role, this.roleAnswer())
  }

  async release({ role }: RoleName): Promise<"taken"> {
    this.released.push(role)
    return "taken"
  }

  async holder(): Promise<"not-known"> {
    return "not-known"
  }

  async close(): Promise<void> {
    this.isClosed = true
    this.#life.abort()
    await Promise.all(this.#connections.splice(0).map((connection) => connection.close()))
  }

  async end() {
    this.hasEnded = true
    await this.close()
    return { handled: [] }
  }

  give(id: string, raw: string): Promise<HostWord> {
    const answered = Promise.withResolvers<HostWord>()
    const envelope = JSON.parse(raw)
    void this.options.host.give({
      kind: "message",
      mail: {
        message_id: id,
        first_at: Date.now(),
        publication_digest: `digest-${id}`,
        origin_subject: envelope.topic,
        origin_project: "project-a",
        body: raw,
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

export class StandInEnvoy {
  readonly libraries: StandInLibrary[] = []
  readonly requests: TokenPathRequest[] = []
  readonly relays: FakeNats[] = []
  roleAnswer: RoleAnswer = { kind: "held" }
  modes: DeliveryModes = { kind: "known", takes: ["aside", "btw", "steer"] }
  stream: ChannelConnection = NO_CONNECTION
  #path: "native" | "legacy"
  #held: NatsToken | undefined
  #relay: RelayStart | undefined
  #tokens = 0

  constructor(path: "native" | "legacy" = "native") {
    this.#path = path
  }

  readonly nativePath: NativePath = {
    openSessionMail: (options) => {
      const library = new StandInLibrary(options, () => this.roleAnswer)
      this.libraries.push(library)
      return library
    },
    broker: (request) => {
      this.requests.push(request)
      return {
        trade: async () => {
          this.#tokens += 1
          this.#held ??= pathToken(`token-${this.#tokens}`, this.#path)
          return this.#held
        },
        held: () => this.#held,
        drop: () => {
          this.#held = undefined
        },
        admitted: () => undefined,
      }
    },
  }

  readonly options = (mod: NativeSessionOptions["mod"]): NativeSessionOptions => ({
    ...this.nativePath,
    mod,
    clock: systemClock,
    removalRequestsAndReports: true,
    takesBackQueued: true,
    deliveryModes: () => this.modes,
    useStream: (connection) => {
      this.stream = connection
    },
    signIn: (_session, tokens) => async () => {
      await tokens?.trade()
      return { connection: openConnection(), rights: undefined, current: () => true }
    },
    dialRelay: async (_session, given) => {
      await given.tokens?.trade()
      this.#relay = given
      const dial = (): FakeNats => {
        const connection = new FakeNats()
        this.relays.push(connection)
        return connection
      }
      return {
        connection: dial(),
        stop: () => undefined,
        reopen: async () => ({ connection: dial() }),
      }
    },
  })

  get library(): StandInLibrary {
    const library = this.libraries.at(-1)
    if (library === undefined) throw new Error("no library runs")
    return library
  }

  get relay(): FakeNats {
    const relay = this.relays.at(-1)
    if (relay === undefined) throw new Error("no relay runs")
    return relay
  }

  order(data: string, answers?: string[]): void {
    this.library.order(
      new TextEncoder().encode(data),
      answers === undefined
        ? undefined
        : (answer) => {
            answers.push(new TextDecoder().decode(answer))
            return true
          },
    )
  }

  async moveToRelay(): Promise<void> {
    this.#path = "legacy"
    this.#held = undefined
    await this.library.signIn()
  }

  async moveToNative(): Promise<void> {
    this.#path = "native"
    this.#held = undefined
    await this.#relay?.tokens?.trade().catch(() => undefined)
  }
}
