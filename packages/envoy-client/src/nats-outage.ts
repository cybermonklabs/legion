import type { NatsConnection, Status } from "@nats-io/nats-core";
import { natsFailureReason } from "./errors";
import { type NatsDialClock, onFailedRedial } from "./nats-connection";

export const NATS_OUTAGE_TOLD_AFTER_MS = 60_000;
export const NATS_OUTAGE_TOLD_EVERY_MS = 600_000;

export interface NatsOutageOptions {
  readonly session: () => string;
  readonly log: (text: string) => void;
  readonly clock?: Pick<NatsDialClock, "now" | "arm">;
}

interface Outage {
  readonly since: number;
  dials: number;
  dialBegan: number | undefined;
  isDialing: boolean;
  failure: string | undefined;
  isTold: boolean;
  disarm: () => void;
}

const PROCESS_CLOCK: Pick<NatsDialClock, "now" | "arm"> = {
  now: () => performance.now(),
  arm: (ms, expire) => {
    const timer = setTimeout(expire, ms);
    timer.unref();
    return () => clearTimeout(timer);
  },
};

const seconds = (ms: number): string => `${Math.round(ms / 1_000)} s`;

export function logNatsOutages(
  connection: Pick<NatsConnection, "status">,
  { session, log, clock = PROCESS_CLOCK }: NatsOutageOptions
): () => void {
  if (process.env.MEASURE_LINES === "off") return () => {};
  let outage: Outage | undefined;
  const end = (): void => {
    outage?.disarm();
    outage = undefined;
  };
  const tell = (of: Outage): void => {
    const now = clock.now();
    const facts = [
      `dials: ${of.dials}`,
      ...(of.dialBegan === undefined
        ? []
        : [`the last one began ${seconds(now - of.dialBegan)} ago`]),
      ...(of.failure === undefined ? [] : [`last failure: ${of.failure}`]),
    ];
    log(
      `the session ${session()} has had no NATS connection for ${seconds(now - of.since)} (${facts.join("; ")})`
    );
    of.isTold = true;
    of.disarm = clock.arm(NATS_OUTAGE_TOLD_EVERY_MS, () => tell(of));
  };
  const begin = (): Outage => {
    const begun: Outage = {
      since: clock.now(),
      dials: 0,
      dialBegan: undefined,
      isDialing: false,
      failure: undefined,
      isTold: false,
      disarm: clock.arm(NATS_OUTAGE_TOLD_AFTER_MS, () => tell(begun)),
    };
    return begun;
  };
  const dialed = (of: Outage): void => {
    of.dials += 1;
    of.dialBegan = clock.now();
  };
  onFailedRedial(connection, (error) => {
    if (outage === undefined) return;
    if (!outage.isDialing) dialed(outage);
    outage.isDialing = false;
    outage.failure = natsFailureReason(error);
  });
  const take = ({ type }: Status): void => {
    if (type === "disconnect") outage ??= begin();
    if (outage === undefined) return;
    if (type === "reconnecting") {
      dialed(outage);
      outage.isDialing = true;
    }
    if (type !== "reconnect") return;
    const { since, dials, isTold } = outage;
    end();
    if (!isTold) return;
    log(
      `the session ${session()} has a NATS connection again, after ${seconds(clock.now() - since)} without one (dials: ${dials})`
    );
  };
  const statuses: AsyncIterable<Status> & { stop?: () => void } = connection.status();
  void (async () => {
    for await (const status of statuses) take(status);
    end();
  })().catch((error: unknown) => {
    end();
    log(`the NATS connection's status reader failed: ${natsFailureReason(error)}`);
  });
  return () => {
    end();
    statuses.stop?.();
  };
}
