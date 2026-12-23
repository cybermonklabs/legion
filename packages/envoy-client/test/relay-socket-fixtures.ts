import { afterEach } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { brokerCredential, forgetBrokerClients } from "../src/broker-credential";
import type { EnvoyEnvironment } from "../src/envoy-settings";
import type { InboundUnavailable } from "../src/inbound-outage";
import { connectListenerRelay, type ListenerRelay, type RelayOutage } from "../src/listener-relay";
import { registerWithRelay } from "../src/relay-registration";
import { EnvoyApiError } from "../src/transport";
import {
  type RelaySocketStandIn,
  type StandInFrame,
  type StandInUpgrade,
  startRelaySocketStandIn,
} from "./relay-socket-stand-in";

export interface Heard {
  readonly logs?: string[];
  readonly asks?: { count: number };
  readonly answers?: { count: number };
  readonly stales?: { count: number };
  readonly outage?: RelayOutage;
  readonly boundMs?: number;
  readonly tradeFails?: { count: number };
}

export function relaySocketFixtures(prefix: string) {
  const tempDir = temporaryDirectories(prefix);
  const started: (() => unknown)[] = [];
  afterEach(async () => {
    for (const stop of started.splice(0).reverse()) await stop();
  });
  afterEach(forgetBrokerClients);

  function standIn(): RelaySocketStandIn {
    const server = startRelaySocketStandIn();
    started.push(() => server.stop());
    return server;
  }

  function podEnvironment(server: RelaySocketStandIn): EnvoyEnvironment {
    const dir = tempDir();
    const tokenFile = path.join(dir, "token");
    writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
    return {
      HOME: dir,
      ENVOY_URL: server.url,
      AGENT_SECRETS_URL: server.url,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    };
  }

  async function opened(
    server: RelaySocketStandIn,
    session: string | (() => string),
    heard: Heard = {}
  ): Promise<ListenerRelay> {
    const credential = brokerCredential(podEnvironment(server), session);
    const relay = await connectListenerRelay(
      {
        url: server.url,
        session,
        credential: {
          ...credential,
          headers: (...args) => {
            if (heard.asks !== undefined) heard.asks.count += 1;
            let answer: Promise<Readonly<Record<string, string>>>;
            if (heard.tradeFails !== undefined && heard.tradeFails.count > 0) {
              heard.tradeFails.count -= 1;
              answer = Promise.reject(new Error("the secrets broker refused the trade (fixture)"));
            } else {
              answer = Promise.resolve(credential.headers(...args));
            }
            const answers = heard.answers;
            if (answers !== undefined) {
              const count = () => {
                answers.count += 1;
              };
              answer.then(count, count);
            }
            return answer;
          },
          stale: (...args) => {
            if (heard.stales !== undefined) heard.stales.count += 1;
            credential.stale?.(...args);
          },
        },
        outage: {
          refused: (reason) => {
            heard.outage?.refused(reason);
            server.events.dispatchEvent(new Event("change"));
          },
        },
        log: (line) => {
          heard.logs?.push(line);
          server.events.dispatchEvent(new Event("change"));
        },
      },
      AbortSignal.timeout(heard.boundMs ?? 20_000)
    );
    started.push(() => relay.close());
    return relay;
  }

  return { tempDir, started, standIn, podEnvironment, opened };
}

export async function registerOnce(
  outage: InboundUnavailable,
  refuse: () => boolean
): Promise<void> {
  await registerWithRelay({
    relay: {
      setFollowed: () => undefined,
      unfollow: () => undefined,
      registration: () => ({ consumer: true, epoch: "epoch-1" }) as const,
    },
    ownAgentSubject: "notifications.agent.ses_a",
    followed: () => [],
    outage,
    send: () =>
      refuse()
        ? Promise.reject(
            new EnvoyApiError({
              method: "POST",
              url: "http://listener.example/v1/interests/subscribe",
              status: 503,
              responseBody: JSON.stringify({
                error: "the session consumer of ses_a could not be read or created",
                reason: "consumer_error",
              }),
            })
          )
        : Promise.resolve("registered"),
    answered: () => undefined,
    drop: () => undefined,
    log: () => undefined,
  }).catch(() => undefined);
}

export async function until(
  server: RelaySocketStandIn,
  check: () => boolean,
  ms: number,
  what: () => string
): Promise<void> {
  const ready = Promise.withResolvers<void>();
  const changed = () => {
    try {
      if (check()) ready.resolve();
    } catch (error) {
      ready.reject(error);
    }
  };
  const timer = setTimeout(() => ready.reject(new Error(what())), ms);
  server.events.addEventListener("change", changed);
  try {
    changed();
    await ready.promise;
  } finally {
    clearTimeout(timer);
    server.events.removeEventListener("change", changed);
  }
}

export function frame(
  session: string,
  seq: number,
  extra: Readonly<Record<string, readonly string[]>> = {}
): StandInFrame {
  return {
    headers: {
      "Envoy-Subject": [`notifications.agent.${session}`],
      "Envoy-Stream-Seq": [String(seq)],
      "Envoy-Stream-Id": ["stream-1"],
      "Envoy-Delivered": ["1"],
      "Envoy-Stored-At": [new Date().toISOString()],
      ...extra,
    },
    data: JSON.stringify({ event_id: `evt-${seq}`, source: "agent" }),
  };
}

export function opens(server: RelaySocketStandIn): StandInUpgrade[] {
  return server.upgrades.filter((upgrade) => upgrade.status === 101);
}
