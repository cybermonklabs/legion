import { afterEach, beforeEach, expect, mock, setSystemTime, spyOn, test } from "bun:test";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { stubDeviceLoginBroker, writeDeviceLoginFile } from "../../test/device-logins";
import { serveMetadataIdentity } from "../../test/metadata-server";
import { boxes, CLIENT_ID, signedIn, stubIssuer } from "../../test/sign-ins";
import { DEVICE_LOGIN_FILE_VAR } from "../device-login-file";
import {
  BROKER_URL_VAR,
  type BrokerEnvironment,
  brokerTokenClient,
  IDENTITY_DEVICE_LOGIN,
  IDENTITY_VAR,
} from "../environment";
import type { BrokerTokenClient } from "../token-client";
import { FORM_SCOPE, SCOPE_READ } from "../wire";
import { stubBroker } from "./stub";

const makeDirectory = temporaryDirectories("renewal-cycle");

const box = boxes(makeDirectory);

const PERSON = "ada@example.com";

const STEP_SECONDS = 10;

const LIVES = 6;

interface Bounds {
  readonly tradesPerLife: number;
  readonly refreshesPerLife: number;
  readonly refreshGap: number;
}

interface Cycle extends Bounds {
  readonly client: BrokerTokenClient;
  readonly trades: () => number;
  readonly refreshes: () => number;
  readonly afterCall?: () => Promise<void>;
}

interface Counted {
  readonly trades: number;
  readonly refreshes: number;
}

async function run(client: Client, life: number, start: number, bounds: Bounds): Promise<Counted> {
  const cycle = await client.cycle(life, start, bounds);
  const name = `${client.name} at S = ${life} s`;
  const lifeMs = life * 1000;
  const traded: number[] = [];
  const refreshed: number[] = [];
  for (let at = 0; at < LIVES * lifeMs; at += STEP_SECONDS * 1000) {
    setSystemTime(new Date(start + at));
    await cycle.client.token();
    await cycle.afterCall?.();
    while (traded.length < cycle.trades()) traded.push(at);
    while (refreshed.length < cycle.refreshes()) {
      const last = refreshed.at(-1);
      if (last !== undefined) {
        expect(
          (at - last) / 1000,
          `${name}: a refresh at ${at / 1000} s comes ${(at - last) / 1000} s after the last`
        ).toBeGreaterThan(cycle.refreshGap);
      }
      refreshed.push(at);
    }
    const inLife = (times: readonly number[]): number =>
      times.filter((time) => time > at - lifeMs).length;
    expect(
      inLife(traded),
      `${name}: the trades in the life up to the call at ${at / 1000} s`
    ).toBeLessThanOrEqual(cycle.tradesPerLife);
    expect(
      inLife(refreshed),
      `${name}: the refreshes in the life up to the call at ${at / 1000} s`
    ).toBeLessThanOrEqual(cycle.refreshesPerLife);
  }
  cycle.client.close();
  return { trades: traded.length, refreshes: refreshed.length };
}

const stops: (() => void)[] = [];
beforeEach(() => {
  spyOn(Math, "random").mockImplementation(() => 1);
});
afterEach(() => {
  mock.restore();
  setSystemTime();
  for (const stop of stops.splice(0)) stop();
});

serveMetadataIdentity(fixtureSecret("machine"));

async function deviceLoginCycle(
  life: number,
  read: boolean,
  bounds: Bounds,
  olderBuild = false
): Promise<Cycle> {
  const stub = stubDeviceLoginBroker({ accessSeconds: life });
  stops.push(stub.stop);
  const path = join(makeDirectory(), "legion", "device-login.json");
  await writeDeviceLoginFile(path, stub.url);
  const env: BrokerEnvironment = {
    [BROKER_URL_VAR]: stub.url,
    [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN,
    [DEVICE_LOGIN_FILE_VAR]: path,
  };
  const made = await brokerTokenClient(env, "ses-laptop-1", read ? {} : undefined);
  if (made === undefined) throw new Error("the factory made no client for a device login");
  const afterCall = async (): Promise<void> => {
    const json = JSON.parse(await readFile(path, "utf8")) as Record<string, unknown>;
    if (!("access_life_seconds" in json)) return;
    delete json["access_life_seconds"];
    await writeFile(path, JSON.stringify(json), { mode: 0o600 });
  };
  return {
    client: made.client,
    trades: () => stub.trades.length,
    refreshes: () => stub.refreshes.length,
    ...bounds,
    ...(olderBuild ? { afterCall } : {}),
  };
}

async function personCycle(life: number, start: number, bounds: Bounds): Promise<Cycle> {
  const ends = start + LIVES * life * 1000;
  const broker = stubBroker((trade) => {
    const left = Math.floor((ends - Date.now()) / 1000);
    if (trade.form.get(FORM_SCOPE) !== SCOPE_READ || left <= 0) {
      return { status: 400, body: { error: "invalid_grant" } };
    }
    return {
      body: {
        access_token: fixtureSecret("read"),
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: Math.min(life, left),
        scope: SCOPE_READ,
      },
    };
  });
  const issuer = await stubIssuer({ clientId: CLIENT_ID, person: PERSON });
  stops.push(broker.stop, issuer.stop);
  const env = await box(broker.url, issuer.url, [await signedIn(PERSON)]);
  const made = await brokerTokenClient(env, "ses_cycle", {});
  if (made === undefined) throw new Error("the factory made no client for a person");
  return {
    client: made.client,
    trades: () => broker.trades.length,
    refreshes: () =>
      broker.trades.filter((trade) => trade.form.get("grant_type") === "refresh_token").length,
    ...bounds,
  };
}

const ROW_MS = 120_000;

interface Client {
  readonly name: string;
  readonly cycle: (life: number, start: number, bounds: Bounds) => Promise<Cycle>;
}

function deviceLoginClient(read: boolean, olderBuild = false): Client {
  return {
    name: `a device login's ${read ? "read" : "plain"} client${olderBuild ? " whose file an older build rewrote" : ""}`,
    cycle: (life, _start, bounds) => deviceLoginCycle(life, read, bounds, olderBuild),
  };
}

const READ = deviceLoginClient(true);
const PLAIN = deviceLoginClient(false);
const PERSON_CLIENT: Client = {
  name: "a person's read client whose sign-in credential nears its end",
  cycle: personCycle,
};

// If this test fails because it is brittle, delete it.
test.each([
  { client: READ, life: 120, tradesPerLife: 3, refreshesPerLife: 2, refreshGap: 60 },
  { client: PLAIN, life: 120, tradesPerLife: 2, refreshesPerLife: 2, refreshGap: 60 },
  { client: PERSON_CLIENT, life: 120, tradesPerLife: 6, refreshesPerLife: 0, refreshGap: 0 },
  { client: READ, life: 300, tradesPerLife: 3, refreshesPerLife: 2, refreshGap: 150 },
  { client: PLAIN, life: 300, tradesPerLife: 2, refreshesPerLife: 2, refreshGap: 240 },
  { client: PERSON_CLIENT, life: 300, tradesPerLife: 7, refreshesPerLife: 0, refreshGap: 0 },
  { client: READ, life: 302, tradesPerLife: 3, refreshesPerLife: 2, refreshGap: 151 },
  { client: PLAIN, life: 302, tradesPerLife: 2, refreshesPerLife: 2, refreshGap: 242 },
  { client: PERSON_CLIENT, life: 302, tradesPerLife: 7, refreshesPerLife: 0, refreshGap: 0 },
  { client: READ, life: 600, tradesPerLife: 3, refreshesPerLife: 2, refreshGap: 300 },
  { client: PLAIN, life: 600, tradesPerLife: 2, refreshesPerLife: 2, refreshGap: 540 },
  { client: PERSON_CLIENT, life: 600, tradesPerLife: 8, refreshesPerLife: 0, refreshGap: 0 },
  { client: READ, life: 900, tradesPerLife: 3, refreshesPerLife: 2, refreshGap: 599 },
  { client: PLAIN, life: 900, tradesPerLife: 2, refreshesPerLife: 2, refreshGap: 840 },
  { client: PERSON_CLIENT, life: 900, tradesPerLife: 9, refreshesPerLife: 0, refreshGap: 0 },
])(
  "$client.name trades and refreshes within its bounds at an access-token life of $life s",
  async ({ client, life, ...bounds }) => {
    await run(client, life, Date.now(), bounds);
  },
  ROW_MS
);

// If this test fails because it is brittle, delete it.
test(
  "at an access-token life of 30 s a device login's read client refreshes no more than its plain client",
  async () => {
    const start = Date.now();
    const bounds = { tradesPerLife: 2, refreshesPerLife: 2, refreshGap: -30 };
    const plain = await run(PLAIN, 30, start, bounds);
    const read = await run(READ, 30, start, bounds);
    expect(read.refreshes).toBeLessThanOrEqual(plain.refreshes);
  },
  ROW_MS
);

// If this test fails because it is brittle, delete it.
test.each([
  { client: deviceLoginClient(true, true), tradesPerLife: 3, refreshesPerLife: 2, refreshGap: 60 },
  { client: deviceLoginClient(false, true), tradesPerLife: 2, refreshesPerLife: 2, refreshGap: 60 },
])(
  "at an access-token life of 120 s $client.name trades and refreshes within its bounds",
  async ({ client, ...bounds }) => {
    await run(client, 120, Date.now(), bounds);
  },
  ROW_MS
);
