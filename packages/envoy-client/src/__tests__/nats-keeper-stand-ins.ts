import { afterEach, beforeEach, jest, spyOn } from "bun:test";
import type { BrokerToken, BrokerTokenClient } from "@legion/cipher-client/token-client";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import type { Status } from "@nats-io/nats-core";
import { ProtocolHandler } from "@nats-io/nats-core/internal";
import { hasErrnoCode } from "../errors";
import {
  type BrokerNatsCredential,
  brokerTokenRefusals,
  type NatsAdmissions,
  type NatsToken,
  type NatsTokenFunctions,
  type RefusalCountedToken,
} from "../nats-credential";

export const VIOLATION = "Authorization Violation";
export const EXPIRED = "User Authentication Expired";

export function fakeClockAndNumber(number: number): void {
  let drawn: ReturnType<typeof spyOn<Math, "random">>;
  beforeEach(() => {
    jest.useFakeTimers();
    drawn = spyOn(Math, "random").mockImplementation(() => number);
  });
  afterEach(() => {
    drawn.mockRestore();
    jest.useRealTimers();
  });
}

class StatusReader {
  stopped = false;
  readonly #queued: Status[] = [];
  #pushed = Promise.withResolvers<void>();
  #waiting = false;

  drained(): boolean {
    return this.#queued.length === 0 && (this.#waiting || this.stopped);
  }

  push(status: Status): void {
    this.#queued.push(status);
    this.#pushed.resolve();
  }

  stop(): void {
    this.stopped = true;
    this.#pushed.resolve();
  }

  async *[Symbol.asyncIterator](): AsyncGenerator<Status> {
    for (;;) {
      const next = this.#queued.shift();
      if (next !== undefined) {
        yield next;
        continue;
      }
      if (this.stopped) return;
      this.#pushed = Promise.withResolvers<void>();
      this.#waiting = true;
      await this.#pushed.promise;
      this.#waiting = false;
    }
  }
}

export function fakeConnection(onConnect: () => unknown) {
  let closed = false;
  const ended = Promise.withResolvers<undefined>();
  const reconnects: number[] = [];
  const readers: StatusReader[] = [];
  return {
    reconnects,
    readerStopped: () => readers.every((reader) => reader.stopped),
    drained: () => readers.every((reader) => reader.drained()),
    push: (type: Status["type"], text = "") => {
      const status = (
        type === "error" ? { type, error: ProtocolHandler.toError(text) } : { type, server: "fake" }
      ) as Status;
      for (const reader of readers) reader.push(status);
    },
    connection: {
      reconnect: async () => {
        reconnects.push(Date.now());
        await onConnect();
      },
      isClosed: () => closed,
      closed: () => ended.promise,
      status: () => {
        const reader = new StatusReader();
        readers.push(reader);
        return reader;
      },
      flush: async () => {},
      stats: () => ({ inBytes: 0, outBytes: 0, inMsgs: 0, outMsgs: 0 }),
    },
    close: () => {
      closed = true;
      ended.resolve(undefined);
    },
    closeQuietly: () => {
      closed = true;
    },
  };
}

export function ending(following: Promise<void>): { readonly outcome: () => unknown } {
  let outcome: unknown;
  following.then(
    () => {
      outcome = "followed";
    },
    (error: unknown) => {
      outcome = error;
    }
  );
  return { outcome: () => outcome };
}

export function readerAtRest(fake: { readonly drained: () => boolean }): Promise<void> {
  return turnsUntil("the keeper's reader at rest", fake.drained);
}

export function tokenFunctionsOf(client: BrokerTokenClient, session: string): NatsTokenFunctions {
  const given = (token: BrokerToken): NatsToken => ({
    token,
    key: client.key,
    session,
    renewsAt: client.renewalOf(token),
  });
  return {
    trade: async (signal, waitForReady) => given(await client.token(signal, { waitForReady })),
    held: () => {
      const token = client.inHand();
      return token === undefined ? undefined : given(token);
    },
    drop: ({ token }) => client.drop(token.accessToken),
  };
}

export function endsBeforeConnect(dial: () => unknown): boolean {
  try {
    dial();
  } catch (error) {
    return hasErrnoCode(error, "NATS_TOKEN_FILE_UNAVAILABLE");
  }
  return false;
}

export function askedOf(credential: BrokerNatsCredential): {
  readonly credential: BrokerNatsCredential;
  readonly asked: number[];
  readonly dropped: number[];
} {
  const asked: number[] = [];
  const dropped: number[] = [];
  return {
    asked,
    dropped,
    credential: {
      ...credential,
      renew: (signal, waitForReady) => {
        asked.push(Date.now());
        return credential.renew(signal, waitForReady);
      },
      refused: (error) => {
        const refusal = credential.refused(error);
        if (refusal?.dropped === true) dropped.push(Date.now());
        return refusal;
      },
    },
  };
}

export function standIn(
  parts: Partial<BrokerNatsCredential & Pick<RefusalCountedToken, "drop">> = {}
): BrokerNatsCredential {
  const token = {
    ready: async () => {},
    renew: async () => {},
    authenticator: () => ({ auth_token: "token" }),
    expiresAt: () => new Date(Date.now() + 3_600_000),
    needsReconnect: () => false,
    tokenGeneration: () => 1,
    tokenSession: () => "ses_a",
    refusedNow: () => false,
    asksAgain: () => false,
    listDiffers: () => undefined,
    awaitsAdmission: () => false,
    drop: () => {},
    ...parts,
  };
  const count = brokerTokenRefusals(token);
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  return {
    refused: count.refused,
    admitted: (dialedAt) => {
      admissions = { count: admissions.count + 1, dialedAt };
      count.reset();
    },
    admissions: () => admissions,
    ...token,
  };
}
