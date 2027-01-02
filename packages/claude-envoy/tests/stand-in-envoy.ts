import type { NativePath, TokenPathRequest } from "@legion/envoy-client/host/session-transport"
import type { DeliveryModes } from "@legion/envoy-client/host/transport-path"
import { type NativeClock, systemClock } from "@legion/envoy-client/native/clock"
import type { NatsServers } from "@legion/envoy-client/nats-connection"
import type { NatsToken } from "@legion/envoy-client/nats-credential"
import { NATIVE_SERVERS, pathToken } from "@legion/envoy-client/test/path-token"
import type { RoleAnswer } from "@legion/envoy-client/test/stand-in-library"
import type { ChannelConnection } from "../src/channel-topics"
import type { NativeSessionOptions } from "../src/native-channel"
import type { nativeDial } from "../src/native-dial"
import { NO_CONNECTION } from "../src/native-stream"
import { openConnection, type RoleDesk, StandInLibrary } from "./stand-in-library"

export class StandInEnvoy {
  readonly libraries: StandInLibrary[] = []
  readonly requests: TokenPathRequest[] = []
  roleAnswer: RoleAnswer | undefined = { kind: "held" }
  modes: DeliveryModes = { kind: "known", takes: ["aside", "btw", "steer"] }
  stream: ChannelConnection = NO_CONNECTION
  servers: NatsServers = NATIVE_SERVERS
  dial: ReturnType<typeof nativeDial> | undefined
  clock: NativeClock | undefined
  #path: "native" | "legacy" = "native"
  #held: NatsToken | undefined
  #tokens = 0

  constructor(readonly desk?: RoleDesk) {}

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
          this.#held ??= { ...pathToken(`token-${this.#tokens}`, this.#path), session }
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
    removalRequestsAndReports: true,
    servers: this.servers,
    harness,
    clock: this.clock ?? this.desk?.clock ?? systemClock,
    deliveryModes: () => this.modes,
    useStream: (connection) => {
      this.stream = connection
    },
    signIn: (_session, tokens) => async () => {
      await tokens?.trade()
      return { connection: openConnection(), rights: undefined, current: () => true }
    },
    ...this.dial,
  })

  get library(): StandInLibrary {
    const library = this.libraries.at(-1)
    if (library === undefined) throw new Error("no library runs")
    return library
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

  async moveToOldPath(): Promise<void> {
    this.#path = "legacy"
    this.#held = undefined
    await this.library.signIn()
  }
}
