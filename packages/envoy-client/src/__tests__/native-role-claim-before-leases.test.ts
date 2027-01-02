import { expect, test } from "bun:test";
import { ENVOY_ROLE_SERVICE_PREFIX } from "@legion/contracts/envoy-native";
import type { NatsConnection, SubscriptionOptions } from "@nats-io/nats-core";
import { Bench } from "../../test/native/hub-bench";

const MINUTE_MS = 60_000;
const PUT_OFF = JSON.stringify({ protocol: 1, result: "unavailable", retry_after_ms: MINUTE_MS });

function claims(bench: Bench): { readonly at: number; readonly body: string }[] {
  return bench.hub.published
    .filter(({ subject }) => subject.startsWith(`${ENVOY_ROLE_SERVICE_PREFIX}claim.`))
    .map(({ at, data }) => ({ at, body: new TextDecoder().decode(data) }));
}

function expectPutOff(bench: Bench): void {
  const sent = claims(bench);
  expect(sent.length).toBeGreaterThanOrEqual(8);
  const gaps = sent.slice(1).map(({ at }, i) => at - (sent[i]?.at ?? at));
  expect(Math.min(...gaps)).toBeGreaterThanOrEqual(MINUTE_MS);
  expect(new Set(sent.map(({ body }) => body)).size).toBe(1);
  expect(bench.said).toEqual(["reviewer silent"]);
}

test("a claim that the service puts off a minute goes again unchanged a minute later, and the host hears of no grant until one comes", async () => {
  const bench = new Bench();
  bench.service.instead = (verb) => (verb === "claim" ? PUT_OFF : undefined);
  const program = bench.start();
  await bench.run(600);
  expectPutOff(bench);
  bench.service.instead = undefined;
  await bench.run(80);
  expect(bench.said).toEqual(["reviewer silent", "reviewer held", "reviewer answers"]);
  program.crash();
});

test("a claim that no service takes is put off a minute, goes again unchanged, and the host hears of no grant until a service takes it", async () => {
  const withheld: [string, SubscriptionOptions][] = [];
  let calls: NatsConnection | undefined;
  const bench = new Bench((connection) => {
    calls = connection;
    return {
      subscribe: (subject: string, options: SubscriptionOptions) => {
        withheld.push([subject, options]);
        return { unsubscribe: () => {} };
      },
    } as unknown as NatsConnection;
  });
  bench.hub.answersNoResponders = true;
  const program = bench.start();
  await bench.run(600);
  expect(bench.service.asked.filter(({ verb }) => verb !== "heartbeat")).toEqual([]);
  expectPutOff(bench);
  for (const [subject, options] of withheld) calls?.subscribe(subject, options);
  await bench.run(80);
  expect(bench.said).toEqual(["reviewer silent", "reviewer held", "reviewer answers"]);
  program.crash();
});
