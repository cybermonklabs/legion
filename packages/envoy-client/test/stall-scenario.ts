import { expect } from "bun:test";
import { settled, timeLeft } from "@legion/test-fixtures/wait";
import { connect, KvWatchInclude } from "nats";
import { z } from "zod";
import { deliverSubject } from "../src/consumer-delivery";
import { STORED_WHILE_AWAY_SUFFIX } from "../src/delivery-ledger";
import type { EnvoyStack } from "./envoy-stack";
import type { StallProxy } from "./stall-proxy";

export const RECOVERY_BOUND_MS = 60_000;

export const FREEZE_HEARTBEAT_MS = "3600000";

export interface FreezeScenarioHost {
  readonly label: string;
  readonly stack: EnvoyStack;
  readonly sessionID: string;
  readonly proxy: StallProxy;
  readonly exited?: Promise<string>;
  readonly registrationDeadline?: number;
  shown(marker: string): readonly string[];
  onMessage(listener: () => void): () => void;
  registered(): Promise<void>;
}

const SessionEntrySchema = z.object({
  delivery: z.string().optional(),
  epoch: z.string().optional(),
});

const ConnzSchema = z.object({
  connections: z
    .array(
      z.object({
        start: z.string(),
        subscriptions_list: z.array(z.string()).optional(),
      })
    )
    .optional(),
});

async function subscribedSince(monitorUrl: string, subject: string, since: number) {
  const response = await fetch(`${monitorUrl}/connz?subs=1`);
  if (!response.ok) return false;
  const connz = ConnzSchema.parse(await response.json());
  return (connz.connections ?? []).some(
    (connection) =>
      Date.parse(connection.start) >= since &&
      (connection.subscriptions_list ?? []).includes(subject)
  );
}

async function waitBy<T>(what: string, work: Promise<T>, deadline?: number): Promise<T> {
  if (deadline === undefined) return settled(what, work);
  const expired = Promise.withResolvers<never>();
  const timer = setTimeout(
    () => expired.reject(new Error(`timed out waiting for ${what}`)),
    Math.max(0, deadline - Date.now())
  );
  try {
    return await settled(what, Promise.race([work, expired.promise]));
  } finally {
    clearTimeout(timer);
  }
}

export async function runFreezeScenario(host: FreezeScenarioHost): Promise<void> {
  const { label, stack, sessionID, proxy, shown } = host;
  const hostExit = host.exited?.then((reason) => {
    throw new Error(reason);
  });
  hostExit?.catch(() => undefined);
  const observe = <T>(what: string, work: Promise<T>, deadline?: number): Promise<T> =>
    waitBy(what, hostExit === undefined ? work : Promise.race([work, hostExit]), deadline);
  const sessionSubject = deliverSubject(sessionID);
  const send = async (marker: string) => {
    const answer = await fetch(`${stack.envoyUrl}/v1/messages/send`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ target_session: sessionID, source: "agent", message: marker }),
    });
    expect(answer.status).toBe(200);
  };
  const sendAndSee = async (marker: string, what: string, deadline?: number): Promise<void> => {
    const delivered = Promise.withResolvers<void>();
    const unsubscribe = host.onMessage(() => {
      if (shown(marker).length > 0) delivered.resolve();
    });
    try {
      await observe(what, Promise.all([send(marker), delivered.promise]), deadline);
    } finally {
      unsubscribe();
    }
  };
  const run = crypto.randomUUID();
  const observer = await connect({
    servers: [stack.natsUrl],
    name: `stall-observer-${run}`,
    timeout: timeLeft(),
  });
  try {
    const sessions = await observer
      .jetstream({ timeout: timeLeft() })
      .views.kv("envoy_sessions", { bindOnly: true });
    const changes = await sessions.watch({ key: sessionID, include: KvWatchInclude.LastValue });
    const entries = changes[Symbol.asyncIterator]();
    const nextEntry = async (matches: (entry: z.infer<typeof SessionEntrySchema>) => boolean) => {
      for (;;) {
        const { value: update, done } = await entries.next();
        if (done) throw new Error(`the JetStream watch for ${sessionID} ended`);
        if (update.operation !== "PUT") continue;
        const entry = SessionEntrySchema.parse(update.json());
        if (matches(entry)) return entry;
      }
    };
    const registration = await observe(
      "the session's registration",
      nextEntry(() => true),
      host.registrationDeadline
    );
    await host.registered();
    const first =
      registration.delivery === "consumer" && registration.epoch !== undefined
        ? registration
        : await observe(
            "the session's registration as a relay consumer",
            nextEntry((entry) => entry.delivery === "consumer" && entry.epoch !== undefined)
          );
    expect(await subscribedSince(stack.monitorUrl, sessionSubject, 0)).toBe(true);

    const live = `stall-live-before-${run}`;
    await sendAndSee(live, "the live message");

    const frozenAt = proxy.freeze();
    const missed = `stall-missed-${run}`;
    await sendAndSee(
      missed,
      "the message sent while the path was frozen",
      frozenAt + RECOVERY_BOUND_MS
    );
    const shownAt = Date.now();
    const resubscribed = proxy.connections.find(
      (opened) => opened.acceptedAt >= frozenAt && opened.subscribedAt !== undefined
    );
    console.log(
      `${label}: resubscribed ${(((resubscribed?.subscribedAt ?? Number.NaN) - frozenAt) / 1000).toFixed(1)} s, missed message shown ${((shownAt - frozenAt) / 1000).toFixed(1)} s after the freeze`
    );
    expect(resubscribed?.subscribedAt).toBeDefined();
    expect((resubscribed?.subscribedAt ?? Number.POSITIVE_INFINITY) - frozenAt).toBeLessThan(
      RECOVERY_BOUND_MS
    );
    expect(shownAt - frozenAt).toBeLessThan(RECOVERY_BOUND_MS);
    expect(await subscribedSince(stack.monitorUrl, sessionSubject, frozenAt)).toBe(true);
    const renewed = await observe(
      "the session's registration of a new epoch",
      nextEntry((entry) => entry.delivery === "consumer" && entry.epoch !== first.epoch)
    );
    expect(renewed?.delivery).toBe("consumer");
    expect(renewed?.epoch).toBeDefined();
    expect(renewed?.epoch).not.toBe(first.epoch);

    const after = `stall-live-after-${run}`;
    await sendAndSee(after, "the message after the reconnect");

    for (const marker of [live, missed, after]) {
      const messages = shown(marker);
      expect(messages).toHaveLength(1);
      expect(messages[0]?.includes(STORED_WHILE_AWAY_SUFFIX)).toBe(false);
    }
  } finally {
    await observer.close();
  }
}
