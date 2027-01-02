import type { PathServers } from "@legion/envoy-client/envoy-settings"
import type {
  NativePath,
  RelayStart,
  TokenPathRequest,
} from "@legion/envoy-client/host/session-transport"
import type { DeliveryModes } from "@legion/envoy-client/host/transport-path"
import { systemClock } from "@legion/envoy-client/native/clock"
import type { NatsToken } from "@legion/envoy-client/nats-credential"
import { PATH_SERVERS, pathToken } from "@legion/envoy-client/test/path-token"
import type { RoleAnswer } from "@legion/envoy-client/test/stand-in-library"
import type { ChannelConnection } from "../src/channel-topics"
import type { NativeSessionOptions } from "../src/native-channel"
import type { nativeDial } from "../src/native-dial"
import { NO_CONNECTION } from "../src/native-stream"
import { FakeNats } from "./channel-session-harness"
import { openConnection, type RoleDesk, StandInLibrary } from "./stand-in-library"

export class StandInEnvoy {
  readonly libraries: StandInLibrary[] = []
  readonly requests: TokenPathRequest[] = []
  readonly relays: FakeNats[] = []
  roleAnswer: RoleAnswer | undefined = { kind: "held" }
  modes: DeliveryModes = { kind: "known", takes: ["aside", "btw", "steer"] }
  stream: ChannelConnection = NO_CONNECTION
  servers: PathServers = PATH_SERVERS
  place: number | null = null
  dial: ReturnType<typeof nativeDial> | undefined
  #path: "native" | "legacy"
  #held: NatsToken | undefined
  #relay: RelayStart | undefined
  #tokens = 0

  constructor(
    path: "native" | "legacy" = "native",
    readonly desk?: RoleDesk,
  ) {
    this.#path = path
  }

  readonly nativePath: NativePath = {
    openSessionMail: (options) => {
      const library = new StandInLibrary(options, () => this.roleAnswer, this.desk)
      this.libraries.push(library)
      return library
    },
    broker: (request, session) => {
      this.requests.push(request)
      return {
        trade: async () => {
          this.#tokens += 1
          const token = pathToken(`token-${this.#tokens}`, this.#path, "", this.place)
          this.#held ??= { ...token, session }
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

  readonly options = (harness: NativeSessionOptions["harness"]): NativeSessionOptions => ({
    ...this.nativePath,
    servers: this.servers,
    harness,
    clock: this.desk?.clock ?? systemClock,
    removalRequestsAndReports: true,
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
    ...this.dial,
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
