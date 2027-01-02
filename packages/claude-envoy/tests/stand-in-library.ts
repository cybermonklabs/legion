import type { RoleReleaseMode } from "@legion/contracts/envoy-native"
import type {
  RoleName,
  SessionMail,
  SessionMailOpening,
} from "@legion/envoy-client/host/session-transport"
import { openRoleSeat } from "@legion/envoy-client/test/role-seat"
import type { CaseService } from "@legion/envoy-client/test/role-service"
import {
  type RoleAnswer,
  StandInLibrary as SharedLibrary,
} from "@legion/envoy-client/test/stand-in-library"
import type { Timeline } from "@legion/envoy-client/test/timeline"
import type { NatsConnection } from "@nats-io/nats-core"

export interface RoleDesk {
  readonly service: CaseService
  readonly clock: Timeline
}

export function openConnection(): NatsConnection {
  const ended = Promise.withResolvers<undefined>()
  const connection = {
    closed: () => ended.promise,
    close: async () => ended.resolve(undefined),
    async *status() {},
  }
  return connection as unknown as NatsConnection
}

export class StandInLibrary extends SharedLibrary {
  closesAfter: Promise<void> | undefined
  readonly #seat: ReturnType<typeof openRoleSeat> | undefined

  constructor(
    options: SessionMailOpening,
    roleAnswer: () => RoleAnswer | undefined,
    desk: RoleDesk | undefined,
  ) {
    super(options, roleAnswer)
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
    void this.signedIn.then(() => {
      if (!this.isClosed) this.#seat?.up()
    })
  }

  override want(role: RoleName, previous?: string): void {
    if (this.#seat === undefined) super.want(role, previous)
    else {
      this.wanted.push({ role: role.role, previous })
      this.#seat.want(role, previous)
    }
  }

  override take(role: RoleName, seen?: bigint): void {
    if (this.#seat === undefined) super.take(role, seen)
    else {
      this.taken.push(role.role)
      this.#seat.take(role, seen)
    }
  }

  override async release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    const word = await super.release(role, mode)
    return (await this.#seat?.release(role, mode)) ?? word
  }

  override async holder(role: RoleName): ReturnType<SessionMail["holder"]> {
    return (await this.#seat?.holder(role)) ?? super.holder(role)
  }

  override async close(): Promise<void> {
    this.isClosed = true
    this.life.abort()
    await this.closesAfter
    await this.#seat?.close()
    await super.close()
  }
}
