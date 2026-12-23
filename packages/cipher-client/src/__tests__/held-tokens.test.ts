import { afterEach, expect, setSystemTime, test } from "bun:test";
import {
  forgetHeldSecrets,
  HELD_PAST_LAPSE_MS,
  holdSecret,
  WITHHELD,
} from "@legion/contracts/held-secrets";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { newDpopKey } from "../dpop";
import type { SubjectToken, TokenSource } from "../source";
import { BrokerTokenClient } from "../token-client";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted, stubBroker } from "./stub";

afterEach(() => {
  forgetHeldSecrets();
  setSystemTime();
});

function forgetsAt(value: string): number | undefined | null {
  const registry = (globalThis as Record<symbol, unknown>)[
    Symbol.for("@legion/contracts/held-secrets")
  ] as { values: Set<string>; forgets: Map<string, number> };
  if (!registry.values.has(value)) return null;
  return registry.forgets.get(value);
}

function sourceOf(token: string): TokenSource {
  return {
    read: async (): Promise<SubjectToken> => ({ token, tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES }),
    describe: () => "a scripted identity",
  };
}

function jwtLapsingAt(exp: number): string {
  const part = (value: unknown) => Buffer.from(JSON.stringify(value)).toString("base64url");
  return `${part({ alg: "RS256" })}.${part({ exp, sub: "system:serviceaccount:legion:pod" })}.${fixtureSecret("sig")}`;
}

const TRADED_AT = new Date("2026-03-04T05:06:07.000Z").getTime();

// If this test fails because it is brittle, delete it.
test("a trade holds its tokens an hour past their lapse, not for the process's life", async () => {
  const minted = fixtureSecret("access");
  const broker = stubBroker(() => ({ body: accepted(minted, 600) }));
  const exp = Math.floor(TRADED_AT / 1000) + 300;
  const subject = jwtLapsingAt(exp);
  const opaque = fixtureSecret("opaque");
  try {
    for (const [i, read] of [subject, opaque].entries()) {
      const at = TRADED_AT + i * 1_000;
      setSystemTime(at);
      const client = new BrokerTokenClient({
        brokerUrl: broker.url,
        key: await newDpopKey(),
        subject: sourceOf(read),
        log: () => {},
      });
      await client.token();
      expect(forgetsAt(minted)).toBe(at + 600_000 + HELD_PAST_LAPSE_MS);
      client.close();
    }
    expect(forgetsAt(subject)).toBe(exp * 1000 + HELD_PAST_LAPSE_MS);
    expect(forgetsAt(opaque)).toBe(TRADED_AT + 1_000 + HELD_PAST_LAPSE_MS);
  } finally {
    broker.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("the retry loop's own log goes through the scrub where no caller replaces it", async () => {
  let answers = 0;
  const broker = stubBroker(() => {
    answers += 1;
    return answers === 1
      ? { status: 503, body: { error: "temporarily_unavailable" } }
      : { body: accepted(fixtureSecret("access"), 600) };
  });
  const planted = holdSecret(broker.url.replace("http://", ""));
  const printed: string[] = [];
  const warn = console.warn;
  console.warn = (...args: unknown[]) => {
    printed.push(args.map(String).join(" "));
  };
  const client = new BrokerTokenClient({
    brokerUrl: broker.url,
    key: await newDpopKey(),
    subject: sourceOf(fixtureSecret("subject")),
    sleep: async () => {},
    random: () => 0,
  });
  try {
    await client.token(undefined, { waitForReady: true });
  } finally {
    console.warn = warn;
    client.close();
    broker.stop();
  }
  expect(printed.length).toBeGreaterThan(0);
  expect(printed.join("\n")).toContain(WITHHELD);
  expect(printed.join("\n")).not.toContain(planted);
});
