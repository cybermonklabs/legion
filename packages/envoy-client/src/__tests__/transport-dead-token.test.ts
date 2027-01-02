import { afterEach, describe, expect, mock, spyOn, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import { TradeUnansweredError } from "@legion/cipher-client/token-errors";
import { settled } from "@legion/test-fixtures/wait";
import { delivered } from "../../test/delivered";
import { consumerDelivery } from "../../test/subscribe-answer";
import type { RequestCredential } from "../bearer";
import { brokerCredential } from "../broker-credential";
import { bindCodexCredential } from "../codex-pane";
import {
  createEnvoyClient,
  EnvoyApiError,
  type EnvoyClient,
  type EnvoyClientConfig,
  EnvoyNoAnswerError,
  EnvoySendUnconfirmedError,
  EnvoyStoppingError,
  type SubscribeInput,
} from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers, stubBroker, tempDir } = brokerStandIns("transport-dead-token");

afterEach(() => {
  mock.restore();
});

const SESSION = "ses-one";
const ROLE = "reviewer";

const REGISTRATION: SubscribeInput = {
  sessionID: SESSION,
  directory: "/work",
  topics: ["notifications.dispatch.issue.DSP-1.>"],
  port: 0,
  title: "a session that keeps access",
  driving: false,
  plugin: { name: "@sjawhar/pi-envoy", version: "11.0.0" },
  transcriptSources: { kind: "none" },
  delivery: { consumer: true, epoch: "epoch-1" },
};

const INTEREST = {
  session_id: SESSION,
  machine_id: "host-a",
  dir: "/work",
  topics: [`notifications.role.${ROLE}`],
};

const ENVELOPE = {
  event_id: "event-1",
  source: "agent",
  source_session: SESSION,
  source_event_id: "agent.event-1",
  topic: "notifications.agent.ses_peer",
  dedupe_key: "agent.ses_peer.event-1",
  issued_at: 1,
  payload_summary: "hello",
  trace_id: "trace-1",
};

type Answer = () => Response;

const refused =
  (status: number, code: string): Answer =>
  () =>
    Response.json({ code, error: "unauthorized" }, { status });
const dead = refused(401, "BROKER_TOKEN_NOT_ACTIVE");
const busy: Answer = () => Response.json({ error: "the listener failed" }, { status: 503 });

const SERVED: Readonly<Record<string, object>> = {
  "/v1/interests/subscribe": { ...INTEREST, delivery: consumerDelivery(SESSION) },
  "/v1/roles/set": INTEREST,
  "/v1/messages/send": { ...ENVELOPE, recipient: "ses_peer" },
  "/v1/messages/publish": ENVELOPE,
};

function listener(...first: readonly Answer[]) {
  const answers = [...first];
  const asked: { readonly token: string; readonly request: string }[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const { pathname } = new URL(request.url);
      asked.push({
        token: (request.headers.get("Authorization") ?? "").replace(/^\S+ /, ""),
        request: `${request.method} ${pathname} ${await request.text()}`,
      });
      return answers.shift()?.() ?? Response.json(SERVED[pathname] ?? {});
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, asked };
}

function numbered(
  over: Partial<RequestCredential> = {}
): RequestCredential & { readonly told: (readonly [string | undefined, string])[] } {
  let token = 1;
  const told: (readonly [string | undefined, string])[] = [];
  return {
    scheme: "DPoP",
    headers: () => ({ Authorization: `DPoP token-${token}` }),
    stale: (session, presented) => {
      told.push([session, presented?.["Authorization"] ?? ""]);
      token += 1;
    },
    secret: () => `token-${token}`,
    told,
    ...over,
  };
}

function clientOf(url: string, credential: RequestCredential, over = {}): EnvoyClient {
  const config: EnvoyClientConfig = { baseUrl: url, fetch, credential, retryDelayMs: 1, ...over };
  return createEnvoyClient(config);
}

const claim = (client: EnvoyClient) => client.setRole({ sessionID: SESSION, role: ROLE });

async function refusalOf(call: Promise<unknown>): Promise<Error> {
  return settled(
    "the call that is refused",
    call.then(
      () => {
        throw new Error("the call was answered");
      },
      (error: Error) => error
    )
  );
}

const CALLS: readonly (readonly [string, (client: EnvoyClient) => Promise<unknown>])[] = [
  ["a registration", (client) => client.subscribe(REGISTRATION)],
  [
    "a send",
    async (client) =>
      delivered(
        await client.send({
          sourceSessionID: SESSION,
          targetSessionID: "ses_peer",
          message: "hello",
        })
      ),
  ],
  [
    "a publish",
    async (client) =>
      delivered(
        await client.publish({
          sourceSessionID: SESSION,
          topic: "notifications.team.releases",
          message: "hello",
        })
      ),
  ],
  [
    "a role claim",
    async (client) => {
      expect(await claim(client)).toMatchObject({ claimed: true });
    },
  ],
  [
    "a role claim in rounds without retries",
    async (client) => {
      const input = { sessionID: SESSION, role: ROLE, retryUnansweredConditionally: true };
      expect(await client.setRole(input)).toMatchObject({ claimed: true });
    },
  ],
  [
    "a bounded deregistration",
    (client) => client.unregisterSession({ sessionID: SESSION, timeoutMs: 5_000 }),
  ],
];

describe("a token that the broker ended", () => {
  test.each(CALLS)("%s goes once more, as it was, with a new token", async (_, call) => {
    const broker = stubBroker(900);
    const { url, asked } = listener(dead);

    await settled<unknown>(
      "the call whose first token is dead",
      call(clientOf(url, brokerCredential(podEnvironment(broker.url, url), SESSION)))
    );

    expect(asked.map(({ token }) => token)).toEqual(broker.trades.map(({ token }) => token));
    expect(asked).toHaveLength(2);
    expect(asked[1]?.request).toBe(asked[0]?.request as string);
  });

  test("is dropped for the session that presented it alone", async () => {
    const broker = stubBroker(900);
    const { url, asked } = listener();
    const credential = brokerCredential(podEnvironment(broker.url, url), "ses-host");
    const held = async (session: string) =>
      (await credential.headers("GET", url, session))["Authorization"];
    const host = await held("ses-host");
    const { url: switched } = listener(dead);

    await settled("the claim", claim(clientOf(switched, credential)));

    expect(asked).toEqual([]);
    expect(await held("ses-host")).toBe(host);
    expect(await held(SESSION)).toBe(`DPoP ${broker.trades[2]?.token}`);
    expect(broker.trades.map(({ form }) => form.get("session"))).toEqual([
      "ses-host",
      SESSION,
      SESSION,
    ]);
  });

  test("is dropped for the thread of a Codex pane", async () => {
    const broker = stubBroker(900);
    const { url, asked } = listener(dead);
    const pane = brokerCredential(podEnvironment(broker.url, url), "ses-host");

    await settled("the claim", claim(clientOf(url, bindCodexCredential(pane, SESSION))));

    expect(asked.map(({ token }) => token)).toEqual(broker.trades.map(({ token }) => token));
    expect(broker.trades.map(({ form }) => form.get("session"))).toEqual([SESSION, SESSION]);
  });

  test("takes one repeat for each call: a second refusal is the call's answer", async () => {
    const { url, asked } = listener(dead, dead);
    const credential = numbered();

    const error = await refusalOf(claim(clientOf(url, credential)));

    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(error).toMatchObject({ code: "BROKER_TOKEN_NOT_ACTIVE", details: { status: 401 } });
    expect(asked.map(({ token }) => token)).toEqual(["token-1", "token-2"]);
    expect(credential.told).toEqual([[SESSION, "DPoP token-1"]]);
  });

  test.each([
    ["when a retry", {}],
    ["when a later round of a role claim", { retryUnansweredConditionally: true }],
  ])("takes one repeat for each call, also %s meets another dead token", async (_, rounds) => {
    const { url, asked } = listener(dead, busy, dead);

    const error = await refusalOf(
      clientOf(url, numbered()).setRole({ sessionID: SESSION, role: ROLE, ...rounds })
    );

    expect(error).toMatchObject({ code: "BROKER_TOKEN_NOT_ACTIVE" });
    expect(asked.map(({ token }) => token)).toEqual(["token-1", "token-2", "token-2"]);
  });

  test.each([
    ["before", [dead, busy]],
    ["after", [busy, dead]],
  ] as const)("uses up no attempt of a call that fails %s it", async (_, answers) => {
    const { url, asked } = listener(...answers);

    expect(await claim(clientOf(url, numbered()))).toMatchObject({ claimed: true });
    expect(asked).toHaveLength(3);
  });

  test("is no attempt of a send that stays unconfirmed", async () => {
    const { url } = listener(dead, busy, busy);
    const error = await refusalOf(
      clientOf(url, numbered()).send({
        sourceSessionID: SESSION,
        targetSessionID: "ses_peer",
        message: "hello",
      })
    );
    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
    expect((error as EnvoySendUnconfirmedError).attempts).toBe(2);
  });

  test("a listener that is gone at the repeat was reached by the call", async () => {
    const { url } = listener(dead);
    let sent = 0;
    const gone = Object.assign(new Error("refused"), { code: "ConnectionRefused" });
    const error = await refusalOf(
      claim(
        clientOf(url, numbered(), {
          retry: false,
          fetch: async (input: string | URL | Request, init?: RequestInit) => {
            sent += 1;
            if (sent > 1) throw gone;
            return fetch(input, init);
          },
        })
      )
    );
    expect(error).toBeInstanceOf(EnvoyNoAnswerError);
  });

  test("the repeat has what is left of its attempt's time", async () => {
    const { url } = listener(dead);
    const delays: number[] = [];
    const real = AbortSignal.timeout.bind(AbortSignal);
    spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
      delays.push(ms);
      return real(ms);
    });
    let now = 0;
    spyOn(performance, "now").mockImplementation(() => now);

    await claim(
      clientOf(url, numbered(), {
        retry: false,
        timeoutMs: 60_000,
        fetch: async (input: string | URL | Request, init?: RequestInit) => {
          const answer = await fetch(input, init);
          now += 45_000;
          return answer;
        },
      })
    );

    expect(delays).toEqual([60_000, 59_000, 15_000, 14_000]);
  });
});

describe("no second request goes out", () => {
  test.each([
    ["another code", refused(401, "MEMBERSHIP_HELD")],
    ["no code", () => Response.json({ error: "unauthorized" }, { status: 401 })],
    [
      "the code twice",
      () =>
        new Response('{"code":"OTHER","code":"BROKER_TOKEN_NOT_ACTIVE"}', {
          status: 401,
          headers: { "Content-Type": "application/json" },
        }),
    ],
    ["the code beside another status", refused(403, "BROKER_TOKEN_NOT_ACTIVE")],
  ])("after a refusal with %s", async (_, answer) => {
    const { url, asked } = listener(answer);
    const credential = numbered();

    expect(await refusalOf(claim(clientOf(url, credential)))).toBeInstanceOf(EnvoyApiError);
    expect(asked).toHaveLength(1);
    expect(credential.told).toEqual([]);
  });

  test("with a credential that cannot drop its token", async () => {
    const { url, asked } = listener(dead);
    const { stale: _, ...credential } = numbered();

    const error = await refusalOf(claim(clientOf(url, credential)));

    expect(error).toMatchObject({ code: "BROKER_TOKEN_NOT_ACTIVE" });
    expect(asked).toHaveLength(1);
  });

  test("with a token file that holds the same token", async () => {
    const dir = tempDir();
    const file = path.join(dir, "token");
    writeFileSync(
      file,
      JSON.stringify({
        access_token: "file-token",
        token_type: "DPoP",
        expires_at: new Date(Date.now() + 60_000).toISOString(),
        session: SESSION,
      })
    );
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
    writeFileSync(path.join(dir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }));
    const { url, asked } = listener(dead);
    const credential = brokerCredential({
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      AGENT_SECRETS_KEY_DIR: dir,
      AGENT_SECRETS_SESSION: SESSION,
      CIPHER_TOKEN_FILE: file,
    });

    const error = await refusalOf(claim(clientOf(url, credential)));

    expect(error).toMatchObject({ code: "BROKER_TOKEN_NOT_ACTIVE" });
    expect(asked.map(({ token }) => token)).toEqual(["file-token"]);
  });

  const onlyOnce = (later: (trades: number) => Readonly<Record<string, string>>) => {
    let trades = 0;
    return numbered({
      headers: () => {
        trades += 1;
        return trades === 1 ? { Authorization: "DPoP token-1" } : later(trades);
      },
    });
  };
  const noEntry = () => {
    throw new Error("no entry lists this account");
  };
  const silence = () => {
    throw new TradeUnansweredError("the broker did not answer");
  };

  test.each([
    ["the new trade is refused, at the only try", noEntry, false, /^no entry lists/],
    ["the new trade is refused, at any try", noEntry, true, /^no entry lists/],
    ["the broker does not answer, at any try", silence, true, /^the broker did not answer/],
    ["the credential gives nothing, at any try", () => ({}), true, /BROKER_TOKEN_NOT_ACTIVE/],
  ])("without a credential where %s", async (_, later, retry, said) => {
    const { url, asked } = listener(dead);

    const error = await refusalOf(claim(clientOf(url, onlyOnce(later), { retry })));

    expect(error.message).toMatch(said);
    expect(asked.map(({ token }) => token)).toEqual(["token-1"]);
  });

  test("without a credential in a later round of a role claim", async () => {
    const { url, asked } = listener(dead);
    const ended = new AbortController();
    const credential = onlyOnce((trades) => {
      if (trades > 3) ended.abort();
      return noEntry();
    });

    await refusalOf(
      clientOf(url, credential).setRole({
        sessionID: SESSION,
        role: ROLE,
        retryUnansweredConditionally: true,
        signal: ended.signal,
      })
    );

    expect(asked.map(({ token }) => token)).toEqual(["token-1"]);
  });

  const closing = (close: () => void): Answer => {
    return () => {
      close();
      return dead();
    };
  };

  test("once the stop has begun", async () => {
    let stopping = false;
    const { url, asked } = listener(
      closing(() => {
        stopping = true;
      })
    );
    const error = await refusalOf(claim(clientOf(url, numbered(), { stopping: () => stopping })));
    expect(error).toBeInstanceOf(EnvoyStoppingError);
    expect(asked).toHaveLength(1);
  });

  test("once a registration is fenced", async () => {
    let fenced = false;
    const { url, asked } = listener(
      closing(() => {
        fenced = true;
      })
    );
    const error = await refusalOf(
      clientOf(url, numbered()).subscribe({ ...REGISTRATION, fenced: () => fenced })
    );
    expect(error).toBeInstanceOf(EnvoyStoppingError);
    expect(asked).toHaveLength(1);
  });

  test("once the claim's signal is aborted", async () => {
    const cancelled = new AbortController();
    const { url, asked } = listener(dead);
    const credential = numbered();
    const error = await refusalOf(
      clientOf(url, {
        ...credential,
        stale: (session, presented) => {
          credential.stale?.(session, presented);
          cancelled.abort();
        },
      }).setRole({ sessionID: SESSION, role: ROLE, signal: cancelled.signal })
    );
    expect(error).toBeInstanceOf(EnvoyStoppingError);
    expect(asked).toHaveLength(1);
  });
});
