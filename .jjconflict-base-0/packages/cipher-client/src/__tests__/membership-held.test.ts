import { expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { newDpopKey } from "../dpop";
import { REFUSAL_TEXT_WITHHELD } from "../refusal-text";
import { BrokerTokenClient } from "../token-client";
import { BrokerRefusedError, isFinalRefusal, TradeRetryingError } from "../token-errors";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted, refusalOf, stubBroker } from "./stub";

const HELD =
  "ada@example.com's credentials are held by Dispatch; they work again when ada@example.com signs in to Dispatch, or when Dispatch can confirm ada@example.com with Google again";

const DIRECTORY_HELD =
  "Google's Workspace Directory no longer confirms ada@example.com; their credentials work again once it does";

function gatedSleep() {
  const waiting = Promise.withResolvers<() => void>();
  return {
    sleep: (_ms: number, signal?: AbortSignal): Promise<void> => {
      const { promise, resolve } = Promise.withResolvers<void>();
      signal?.addEventListener("abort", () => resolve(), { once: true });
      waiting.resolve(resolve);
      return promise;
    },
    async wake(): Promise<void> {
      const resume = await settled("the wait before the next broker trade", waiting.promise);
      resume();
    },
  };
}

async function clientOf(
  url: string,
  sleep: (ms: number, signal?: AbortSignal) => Promise<void>,
  clock?: { now: number }
): Promise<BrokerTokenClient> {
  return new BrokerTokenClient({
    brokerUrl: url,
    key: await newDpopKey(),
    subject: {
      read: async () => ({ token: "subject", tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES }),
      describe: () => "a scripted identity",
    },
    log: () => {},
    sleep,
    ...(clock === undefined ? {} : { now: () => clock.now }),
  });
}

test("membership_held is not a final refusal", async () => {
  const refused = new BrokerRefusedError(400, "membership_held", HELD, "ada@example.com's sign-in");
  expect(
    refused.permanent,
    "membership_held read as permanent: Dispatch releases the hold at the person's next sign-in, and the identity in hand is served again then"
  ).toBe(false);
  expect(isFinalRefusal(refused), "membership_held read as a final refusal").toBe(false);
  expect(refused.code).toBe("membership_held");

  let held = true;
  const broker = stubBroker((_trade, count) =>
    held
      ? { status: 400, body: { error: "membership_held", error_description: HELD } }
      : { body: accepted(`token-${count}`, 600) }
  );
  const gate = gatedSleep();
  const client = await clientOf(broker.url, gate.sleep);
  try {
    const during = await refusalOf(() => client.token());
    expect(during).toBeInstanceOf(TradeRetryingError);
    expect((during as Error).message).toContain("HTTP 400 membership_held");
    expect(isFinalRefusal(during), "the trade's membership_held read as a final refusal").toBe(
      false
    );

    held = false;
    const released = client.token(undefined, { waitForReady: true });
    await gate.wake();
    expect((await released).accessToken).toBe("token-2");
    expect(broker.trades.length).toBe(2);
  } finally {
    client.close();
    broker.stop();
  }
});

test("membership_held answers the token in hand while it is live", async () => {
  let held = false;
  const broker = stubBroker((_trade, count) =>
    held
      ? { status: 400, body: { error: "membership_held", error_description: HELD } }
      : { body: accepted(`token-${count}`, 600) }
  );
  const clock = { now: Date.now() };
  const gate = gatedSleep();
  const client = await clientOf(broker.url, gate.sleep, clock);
  try {
    expect((await client.token()).accessToken).toBe("token-1");

    held = true;
    clock.now += 560_000;
    expect(
      (await client.token()).accessToken,
      "the hold dropped a live token in hand; it is the token the broker serves again after the release"
    ).toBe("token-1");
    expect(broker.trades.length).toBe(2);

    clock.now += 60_000;
    const lapsed = await refusalOf(() => client.token());
    expect(lapsed).toBeInstanceOf(TradeRetryingError);
    expect((lapsed as Error).message).toContain("HTTP 400 membership_held");
    expect(isFinalRefusal(lapsed), "the lapsed token's membership_held read as final").toBe(false);

    held = false;
    clock.now += 300_000;
    const released = client.token(undefined, { waitForReady: true });
    await gate.wake();
    expect((await released).accessToken).toBe("token-3");
  } finally {
    client.close();
    broker.stop();
  }
});

test("each wording of membership_held prints whole for the person the trade names", () => {
  for (const description of [HELD, DIRECTORY_HELD]) {
    const refused = new BrokerRefusedError(
      400,
      "membership_held",
      description,
      "ada@example.com's sign-in",
      {
        person: "ada@example.com",
      }
    );
    expect(refused.said, "a known wording of membership_held was withheld").toBe(description);
    expect(refused.message).toContain(`HTTP 400 membership_held: ${description}`);
    expect(refused.permanent).toBe(false);
  }
  const other = new BrokerRefusedError(
    400,
    "membership_held",
    DIRECTORY_HELD,
    "bob@example.com's sign-in",
    {
      person: "bob@example.com",
    }
  );
  expect(other.said).toBe(REFUSAL_TEXT_WITHHELD);
});
