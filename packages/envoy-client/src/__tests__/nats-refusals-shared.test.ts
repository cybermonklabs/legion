import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { projectedToken } from "@legion/cipher-client/projected-token";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { z } from "zod";
import { LoggableError } from "../errors";
import { brokerNatsCredential, keepNatsCredential } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import { fakeConnection, readerAtRest, tokenFunctionsOf, VIOLATION } from "./nats-keeper-stand-ins";

const REFUSAL_CASES = new URL("../../../envoy/natscred/testdata/refusals.json", import.meta.url);

const PRESENTS_NOTHING = "nothing";

const HUB_STATUSES = {
  refuses: ["error", VIOLATION],
  admits: ["reconnect", ""],
  silent: ["disconnect", ""],
} as const;

const tradeSchema = z
  .strictObject({
    status: z.literal(503).optional(),
    problem: z.enum(["try_again", "another_list"]).optional(),
    differs: z.string().min(1).optional(),
  })
  .refine(({ problem, differs }) => (problem === "another_list") === (differs !== undefined))
  .refine(({ status, problem }) => status === undefined || problem === undefined);

const dialSchema = z
  .strictObject({
    after: z.int().nonnegative(),
    presents: z.union([z.string().regex(/^tok-\d+$/), z.literal(PRESENTS_NOTHING)]),
    hub: z.enum(["refuses", "admits", "silent"]),
  })
  .refine(({ presents, hub }) => presents !== PRESENTS_NOTHING || hub === "silent");

const { cases } = z
  .strictObject({
    cases: z
      .array(
        z.strictObject({
          name: z.string().min(1),
          trades: z.array(tradeSchema),
          dials: z.array(dialSchema).min(1),
        })
      )
      .min(1),
  })
  .parse(await Bun.file(REFUSAL_CASES).json());

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-refusals-shared");

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  jest.useRealTimers();
});

test.each(cases.map((row) => [row.name, row] as const))(
  "a refusal case of both clients: %s",
  async (_, { trades, dials }) => {
    const { url, state } = stubBroker(900);
    const { AGENT_SECRETS_MACHINE_TOKEN_FILE: identityFile = "" } = podEnvironment(url);
    const identity = projectedToken(identityFile, "identityFile");
    let begun = 0;
    let failed = 0;
    let dropped: string | undefined;
    const client = new BrokerTokenClient({
      brokerUrl: url,
      key: await newDpopKey(),
      session: "ses_a",
      subject: {
        describe: () => identity.describe(),
        read: (signal) => {
          begun += 1;
          return identity.read(signal);
        },
      },
      log: () => {
        failed += 1;
      },
    });
    const tokens = tokenFunctionsOf(client, "ses_a");
    const credential = brokerNatsCredential({}, "ses_a", undefined, undefined, {
      ...tokens,
      drop: (traded) => {
        dropped = traded.token.accessToken;
        tokens.drop(traded);
      },
    });
    const names = new Map<string | undefined, string>([[undefined, PRESENTS_NOTHING]]);
    const scriptNextTrade = () => {
      const { status, problem = "", differs = "" } = trades[state.trades] ?? {};
      Object.assign(state, {
        down: status !== undefined,
        pathProblem: problem,
        listDiffers: differs,
      });
    };
    const tradesSettled = async () => {
      await turn();
      await turnsUntil("no trade in flight", () => {
        const newest = state.minted.at(-1)?.value;
        const landed = client.inHand()?.accessToken ?? dropped;
        return begun === failed + state.minted.length && landed === newest;
      });
      await turn();
      const newest = state.minted.at(-1)?.value;
      if (!names.has(newest)) names.set(newest, `tok-${state.trades}`);
      scriptNextTrade();
    };
    const fake = fakeConnection(() => {});
    scriptNextTrade();
    await credential.ready();
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      await tradesSettled();
      const presented: (string | undefined)[] = [];
      for (const { after, hub } of dials) {
        for (let second = 0; second < after; second += 1) {
          jest.advanceTimersByTime(1_000);
          await tradesSettled();
        }
        let auth: { auth_token: string } | undefined;
        try {
          auth = credential.authenticator("nonce") as { auth_token: string };
        } catch (error) {
          if (!(error instanceof LoggableError)) throw error;
        }
        presented.push(names.get(auth?.auth_token));
        const [type, data] = HUB_STATUSES[hub];
        fake.push(type, data);
        await readerAtRest(fake);
        jest.advanceTimersByTime(1);
        await tradesSettled();
      }
      expect(presented).toEqual(dials.map(({ presents }) => presents));
    } finally {
      stop();
      client.close();
    }
  }
);
