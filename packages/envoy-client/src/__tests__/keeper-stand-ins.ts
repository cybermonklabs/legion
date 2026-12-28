import type { Status } from "@nats-io/nats-core";
import { ProtocolHandler } from "@nats-io/nats-core/internal";
import {
  type BrokerNatsCredential,
  brokerTokenRefusals,
  type NatsAdmissions,
  type RefusalCountedToken,
} from "../nats-credential";

export function fakeConnection(onConnect: () => void) {
  let closed = false;
  const ended = Promise.withResolvers<undefined>();
  const reconnects: number[] = [];
  const queued: Status[] = [];
  let wake: (() => void) | undefined;
  let readerStopped = false;
  let waiting = false;
  const statuses = {
    stop: () => {
      readerStopped = true;
      wake?.();
    },
    async *[Symbol.asyncIterator](): AsyncGenerator<Status> {
      for (;;) {
        const next = queued.shift();
        if (next !== undefined) {
          yield next;
          continue;
        }
        if (readerStopped) return;
        waiting = true;
        await new Promise<void>((resolve) => {
          wake = resolve;
        });
        waiting = false;
        wake = undefined;
      }
    },
  };
  return {
    reconnects,
    readerStopped: () => readerStopped,
    drained: () => queued.length === 0 && (waiting || readerStopped),
    push: (type: Status["type"], text = "") => {
      queued.push(
        (type === "error"
          ? { type, error: ProtocolHandler.toError(text) }
          : { type, server: "fake" }) as Status
      );
      wake?.();
    },
    connection: {
      reconnect: async () => {
        reconnects.push(Date.now());
        onConnect();
      },
      isClosed: () => closed,
      closed: () => ended.promise,
      status: () => statuses,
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

export function standIn(
  parts: Omit<BrokerNatsCredential, "refused" | "admitted" | "admissions"> & RefusalCountedToken
): BrokerNatsCredential {
  const count = brokerTokenRefusals(parts);
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  return {
    ...parts,
    refused: count.refused,
    admitted: (dialedAt) => {
      admissions = { count: admissions.count + 1, dialedAt };
      count.reset();
    },
    admissions: () => admissions,
  };
}

export const quiet = () => {};
