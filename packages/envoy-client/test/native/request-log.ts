import {
  decodeCatchup,
  ENVOY_CATCHUP_PREFIX,
  type PredecessorSeq,
} from "@legion/contracts/envoy-native";
import type { NatsConnection, Subscription } from "@nats-io/nats-core";
import type { NativeCluster, NativeSessionUser } from "./cluster";

/**
 * Every catch-up request of one context in the order its session sent them, across its verbs, as
 * the store account sees each cross the session account's import: the order a row reads where
 * the service's observer keeps each verb apart. A session sends each request on its one
 * connection, and NATS keeps one publisher's order on every route to a subscriber.
 */

/** A request of the context: its verb, and its body as text, which a row decodes as that verb's
 *  request (`CATCHUP_VERB_TYPES`). */
export interface LoggedRequest {
  readonly verb: string;
  readonly data: string;
}

export interface RequestLog {
  readonly requests: readonly LoggedRequest[];
  /** The verbs of the requests, in order. */
  verbs(): string[];
  stop(): void;
}

/** Logs `user`'s catch-up requests through `connection`, a store-account connection, from the
 *  return on: every member of `cluster` routes the subscription's interest first. */
export async function requestLog(
  cluster: NativeCluster,
  connection: NatsConnection,
  user: NativeSessionUser
): Promise<RequestLog> {
  const subject = `${ENVOY_CATCHUP_PREFIX}*.session.${user.sid}.${user.ctx}`;
  const requests: LoggedRequest[] = [];
  const subscription: Subscription = connection.subscribe(subject, {
    callback: (error, message) => {
      if (error !== null) return;
      const verb = message.subject.slice(ENVOY_CATCHUP_PREFIX.length).split(".")[0] ?? "";
      requests.push({ verb, data: message.string() });
    },
  });
  await connection.flush();
  await cluster.storeInterestRouted(connection, subject);
  return {
    requests,
    verbs: () => requests.map((request) => request.verb),
    stop: () => subscription.unsubscribe(),
  };
}

/** The progress reports `log`'s tail checks and inherited reads carried, in the order the session
 *  sent them, the empty ones left out. */
export function progressReports(log: RequestLog): (readonly PredecessorSeq[])[] {
  return log.requests.flatMap(({ verb, data }) => {
    const report =
      verb === "tail"
        ? decodeCatchup("CatchupTailRequest", data).progress
        : verb === "inherited"
          ? decodeCatchup("CatchupInheritedRequest", data).progress
          : undefined;
    return report === undefined || report.length === 0 ? [] : [report];
  });
}
