import { afterEach, expect, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { newDpopKey } from "../dpop";
import { tokenFileClient } from "../environment";
import type { SubjectToken, TokenSource } from "../source";
import { BrokerTokenClient, type BrokerTokenClientOptions } from "../token-client";
import {
  ACTOR_TOKEN_TYPE_MACHINE,
  POD_SESSION_NOT_REGISTERED,
  SUBJECT_TOKEN_TYPE_GOOGLE,
  SUBJECT_TOKEN_TYPE_KUBERNETES,
} from "../wire";
import {
  accepted,
  asking,
  keySetOutage,
  refusalOf,
  type StubAnswer,
  type StubTrade,
  stubBroker,
} from "./stub";

const makeDirectory = temporaryDirectories("mail-path");

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

function source(token: string, tokenType: string): TokenSource {
  return {
    read: async (): Promise<SubjectToken> => ({ token, tokenType }),
    describe: () => "a scripted identity",
  };
}

const POD = source("projected.service.account.token", SUBJECT_TOKEN_TYPE_KUBERNETES);

interface Rig {
  readonly client: BrokerTokenClient;
  readonly clock: { now: number };
  readonly waits: number[];
  readonly trades: readonly StubTrade[];
}

async function rig(
  answer: (count: number) => StubAnswer,
  options: Partial<BrokerTokenClientOptions>
): Promise<Rig> {
  const broker = stubBroker((_trade, count) => answer(count));
  const clock = { now: Date.now() };
  const waits: number[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: broker.url,
    key: await newDpopKey(),
    subject: POD,
    session: "ses_new",
    now: () => clock.now,
    random: () => 1,
    sleep: async (ms: number) => {
      waits.push(ms);
      clock.now += ms;
    },
    log: () => {},
    ...options,
  });
  stops.push(
    () => client.close(),
    () => broker.stop()
  );
  return { client, clock, waits, trades: broker.trades };
}

const granted = (count: number, extra: Record<string, unknown> = {}): StubAnswer => ({
  body: { ...accepted(`token-${count}`, 900), ...extra },
});

const CLIENT_HEADERS = ["content-length", "dpop", "dpop-holder"];

test("a trade without the path options sends the body and the client headers of before", async () => {
  let got = "";
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const headers = CLIENT_HEADERS.filter((name) => request.headers.has(name)).map(
        (name) => `${name}: ${name === "dpop" ? "<proof>" : request.headers.get(name)}`
      );
      const { pathname, search } = new URL(request.url);
      got = [`${request.method} ${pathname}${search}`, ...headers, "", await request.text()].join(
        "\n"
      );
      return Response.json(accepted("token-1", 900));
    },
  });
  stops.push(() => void server.stop(true));
  const client = new BrokerTokenClient({
    brokerUrl: server.url.origin,
    key: await newDpopKey(),
    subject: POD,
    actor: source("machine.identity.token", SUBJECT_TOKEN_TYPE_GOOGLE),
    session: "ses_new",
    projects: ["PRIV", "PUB"],
    launcherCredential: false,
    scope: "read",
    asOf: "2026-11-19T08:30:00Z",
    approveRequest: true,
    log: () => {},
  });
  stops.push(() => client.close());
  const token = await client.token();
  const body = new URLSearchParams([
    ["approve", "true"],
    ["subject_token", "projected.service.account.token"],
    ["subject_token_type", SUBJECT_TOKEN_TYPE_KUBERNETES],
    ["session", "ses_new"],
    ["projects", "PRIV PUB"],
    ["scope", "read"],
    ["as_of", "2026-11-19T08:30:00Z"],
    ["launcher_credential", "false"],
    ["actor_token", "machine.identity.token"],
    ["actor_token_type", ACTOR_TOKEN_TYPE_MACHINE],
    ["grant_type", "urn:ietf:params:oauth:grant-type:token-exchange"],
    ["client_id", "dispatch-token-exchange"],
  ]).toString();
  expect(got).toBe(
    ["POST /v1/oauth/token", `content-length: ${body.length}`, "dpop: <proof>", "", body].join("\n")
  );
  expect([token.path, token.pathPlace, token.pathProblem, token.listDiffers]).toEqual([
    "",
    null,
    "",
    "",
  ]);
});

test("replaced sessions go with each trade until an admission", async () => {
  const { client, clock, trades } = await rig(granted, {
    paths: ["legacy", "native"],
    replaces: ["ses_2", "ses_1"],
  });
  const trade = async () => {
    await client.token();
    clock.now += 600_000;
    const form = trades.at(-1)?.form;
    return [form?.getAll("envoy_paths"), form?.getAll("envoy_replaces")];
  };
  expect(await trade()).toEqual([["legacy native"], ["ses_2 ses_1"]]);
  expect(await trade()).toEqual([["legacy native"], ["ses_2 ses_1"]]);
  client.admitted();
  expect(await trade()).toEqual([["legacy native"], []]);
  expect(trades.length).toBe(3);
});

test("a program that names its paths asks for the word member", async () => {
  const words = ["full", "limited"] as const;
  const { client, clock, trades } = await rig(
    (count) =>
      granted(count, {
        envoy_path: "native",
        authority: {
          scope: "projects",
          read_only: false,
          approve_only: false,
          projects: ["INFRA"],
          binding_generation: 0,
          on_behalf_of: "person:ada@example.com",
          member: words[count - 1],
        },
      }),
    { paths: ["native"] }
  );
  for (const word of words) {
    const { authority } = await client.token();
    expect(trades.at(-1)?.form.getAll("envoy_member")).toEqual(["true"]);
    expect(authority?.member).toBe(word);
    clock.now += 600_000;
  }
  expect(trades.length).toBe(2);
});

test("only the newest sixteen replaced sessions are named", async () => {
  const names = Array.from({ length: 17 }, (_, i) => `ses_${17 - i}`);
  const { client, trades } = await rig(granted, { replaces: names });
  await client.token();
  expect(trades[0]?.form.get("envoy_replaces")?.split(" ")).toEqual(names.slice(0, 16));
});

test("a placeholder trade names no path and no replaced session", async () => {
  const { client, trades } = await rig(() => ({ status: 400, body: { error: "invalid_grant" } }), {
    paths: ["native"],
    replaces: ["ses_1"],
  });
  expect(await refusalOf(() => client.proxyPlaceholder())).not.toBeNull();
  expect(trades.length).toBe(1);
  expect([...(trades[0]?.form.keys() ?? [])].filter((name) => name.startsWith("envoy_"))).toEqual(
    []
  );
});

const TRY_AGAIN = { envoy_path_problem: "try_again" };
const PATHS = ["legacy", "native"] as const;

test("a token to try again is asked for at a drawn time until the problem is gone", async () => {
  const numbers = [0, 0.5, 1];
  const { client, clock, trades } = await rig(
    (count) => granted(count, count < 4 ? TRY_AGAIN : { envoy_path: "native" }),
    { paths: PATHS, random: () => numbers.shift() ?? 1 }
  );
  const start = clock.now;
  const due = [0, 20, 50, 90, 540, 990];
  const asked: number[] = [];
  for (; clock.now < start + 600_000; clock.now += 1_000) {
    const before = trades.length;
    const token = await client.token();
    if (trades.length > before) asked.push((clock.now - start) / 1_000);
    expect([token.path, token.pathProblem]).toEqual(
      trades.length < 4 ? ["", "try_again"] : ["native", ""]
    );
    expect(client.renewalOf(token)).toBe(start + (due[trades.length] ?? 0) * 1_000);
  }
  expect(asked).toEqual(due.slice(0, 5));
});

test.each([
  [0, 20_000, [7_500, 15_000, 20_000, 20_000]],
  [1, 40_000, [15_000, 30_000, 40_000, 40_000]],
])(
  "a failed trade for a token to try again is made again sooner: the number %d",
  async (number, asksAfterMs, afterFailures) => {
    const outage = await keySetOutage();
    const failed = { status: 500, body: { error: "server_error" } };
    const { client, clock, waits } = await rig(
      (count) => {
        if (count === 1 || count === 6) return granted(count, TRY_AGAIN);
        if (count === 8) return asking(outage, "60");
        return count < 8 ? failed : granted(count);
      },
      { paths: PATHS, random: () => number }
    );
    for (const next of ["token-6", "token-9"]) {
      const token = await client.token();
      const renewsAt = client.renewalOf(token);
      expect(renewsAt).toBe(clock.now + asksAfterMs);
      clock.now += asksAfterMs;
      expect(await client.token()).toBe(token);
      await until("the token of the trade after the failed ones", () =>
        client.inHand()?.accessToken === next ? true : undefined
      );
    }
    expect(waits).toEqual([...afterFailures, ...afterFailures.slice(0, 1), 60_000]);
  }
);

test("a failed trade for a token to try again is made again at the token's end at the latest", async () => {
  const { client, clock, waits } = await rig(
    (count) => {
      if (count === 1) return { body: { ...accepted("token-1", 50), ...TRY_AGAIN } };
      return count < 4 ? { status: 500, body: { error: "server_error" } } : granted(count);
    },
    { paths: PATHS }
  );
  const { expiresAt } = await client.token();
  clock.now += 25_000;
  expect((await client.token()).accessToken).toBe("token-1");
  await until("the token of the trade at the other one's end", () =>
    client.inHand()?.accessToken === "token-4" ? true : undefined
  );
  expect(waits).toEqual([15_000, 10_000]);
  expect(clock.now).toBe(expiresAt.getTime());
});

test("a session that is not registered yet waits no longer for its token to try again", async () => {
  const pending = {
    status: 400,
    body: {
      error: "invalid_grant",
      error_description: `${POD_SESSION_NOT_REGISTERED}: no pod session ses_new is registered`,
    },
  };
  const { client, clock, waits } = await rig(
    (count) => {
      if (count === 1) return granted(count, TRY_AGAIN);
      return count < 5 ? pending : granted(count);
    },
    { paths: PATHS }
  );
  await client.token();
  clock.now += 40_000;
  expect((await client.token()).accessToken).toBe("token-1");
  await until("the token of the registered session", () =>
    client.inHand()?.accessToken === "token-5" ? true : undefined
  );
  expect(waits).toEqual([2_000, 4_000, 8_000]);
});

test.each([
  ["access projects", "projects access"],
  ["projects words\nof a newer broker", "projects"],
  ["words\nof a newer broker", ""],
])("a token of another list whose answer says %j names %j", async (said, want) => {
  const { client } = await rig(
    (count) => granted(count, { envoy_path_problem: "another_list", envoy_list_differs: said }),
    { paths: ["legacy", "native"] }
  );
  expect((await client.token()).listDiffers).toBe(want);
});

test("a token of another list names what differs, and is traded again at its half-life alone", async () => {
  const { client, clock } = await rig(
    (count) =>
      granted(count, {
        envoy_path: "native",
        envoy_path_problem: "another_list",
        envoy_list_differs: "projects access",
      }),
    { paths: ["legacy", "native"] }
  );
  const token = await client.token();
  expect([token.path, token.pathProblem, token.listDiffers]).toEqual([
    "native",
    "another_list",
    "projects access",
  ]);
  expect(client.renewalOf(token)).toBe(clock.now + 450_000);
});

test.each([
  ["envoy_path", 7, "a envoy_path that is no text"],
  ["envoy_path_problem", 7, "a envoy_path_problem that is no text"],
  ["envoy_list_differs", 7, "a envoy_list_differs that is no text"],
  ["envoy_path_place", "1", "an envoy_path_place that is no count"],
  ["envoy_path_place", -1, "an envoy_path_place that is no count"],
])("an answer whose %s is malformed is no token: %p", async (name, value, said) => {
  const { client } = await rig((count) => granted(count, { [name]: value }), {
    sleep: (_ms, closed) => {
      const { promise, resolve } = Promise.withResolvers<void>();
      closed?.addEventListener("abort", () => resolve(), { once: true });
      return promise;
    },
  });
  const refusal = await refusalOf(() => client.token());
  expect(refusal?.message).toContain(`answered ${said}`);
});

const TOKEN_FILES: readonly [
  string,
  Record<string, unknown>,
  readonly string[] | undefined,
  number?,
][] = [
  ["an older file", {}, ["", "", ""]],
  ["a path", { envoy_path: "native" }, ["native", "", ""]],
  [
    "the path of a session that never moved",
    { envoy_path: "legacy", envoy_path_place: 0 },
    ["legacy", "", ""],
    0,
  ],
  [
    "the path of a session that moved there and back",
    { envoy_path: "legacy", envoy_path_place: 2 },
    ["legacy", "", ""],
    2,
  ],
  [
    "a path and a problem",
    { envoy_path: "native", envoy_path_problem: "program_too_old" },
    ["native", "program_too_old", ""],
  ],
  [
    "another list",
    {
      envoy_path: "native",
      envoy_path_problem: "another_list",
      envoy_list_differs: "projects identity",
    },
    ["native", "another_list", "projects identity"],
  ],
  [
    "another list in words that are not known",
    { envoy_path_problem: "another_list", envoy_list_differs: "words\nof a newer broker" },
    ["", "another_list", ""],
  ],
  ["a problem alone", { envoy_path_problem: "try_again" }, ["", "try_again", ""]],
  ["a path that is no text", { envoy_path: 1 }, undefined],
  ["a problem that is no text", { envoy_path_problem: ["try_again"] }, undefined],
  ["differences that are no text", { envoy_list_differs: ["projects"] }, undefined],
  ["a place that is no count", { envoy_path: "native", envoy_path_place: "1" }, undefined],
  ["a place below 0", { envoy_path: "native", envoy_path_place: -1 }, undefined],
];

test.each(
  TOKEN_FILES.map(([name, extra, want, place = null]) => [name, { extra, want, place }] as const)
)("a token file hands on the path and its problem: %s", async (_name, { extra, want, place }) => {
  const dir = makeDirectory();
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  await writeFile(join(dir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }));
  const path = join(dir, "token");
  const accessToken = fixtureSecret("file");
  await writeFile(
    path,
    JSON.stringify({
      access_token: accessToken,
      token_type: "DPoP",
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
      session: "ses_new",
      ...extra,
    })
  );
  const client = await tokenFileClient(
    {
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      AGENT_SECRETS_KEY_DIR: dir,
      AGENT_SECRETS_SESSION: "ses_new",
      CIPHER_TOKEN_FILE: path,
    },
    "ses_new"
  );
  if (want === undefined) {
    expect(() => client.tokenSync()).toThrow(/does not hold a DPoP access token/);
    return;
  }
  const token = client.tokenSync();
  expect([token.accessToken, token.path, token.pathProblem, token.listDiffers]).toEqual([
    accessToken,
    ...want,
  ]);
  expect(token.pathPlace).toBe(place);
});
