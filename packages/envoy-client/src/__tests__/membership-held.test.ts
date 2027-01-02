import { afterEach, expect, jest, setDefaultTimeout, spyOn, test } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import { signedIn, stubIssuer, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { RETRY_FIRST_WAIT_MS } from "@legion/cipher-client/token-client";
import { isFinalRefusal, TradeRetryingError } from "@legion/cipher-client/token-errors";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { brokerCredential, forgetBrokerClients } from "../broker-credential";
import { type DispatchEnvironment, dispatchSettings } from "../dispatch-config";
import { DispatchClient } from "../dispatch-http";
import { readEnvoyConfig } from "../envoy-config";

setDefaultTimeout(HANG_GUARD_MS);

afterEach(forgetBrokerClients);

afterEach(() => {
  jest.useRealTimers();
});

const servers: { stop: (closeActive?: boolean) => void }[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

const tempDir = temporaryDirectories("membership-held");

const PERSON = "ada@example.com";
const CLIENT_ID = "example-device-client";

const HELD = `${PERSON}'s credentials are held by Dispatch; they work again when ${PERSON} signs in to Dispatch, or when Dispatch can confirm ${PERSON} with Google again`;
const BROKER_HELD =
  "Your credentials are held by the sign-in service. Sign in to Dispatch again to end the hold. Nothing needs to be issued again.";

function holdingBroker(held: { now: boolean }): {
  url: string;
  trades: URLSearchParams[];
  minted: string[];
} {
  const trades: URLSearchParams[] = [];
  const minted: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      trades.push(new URLSearchParams(await request.text()));
      if (held.now) {
        return Response.json(
          { error: "membership_held", error_description: BROKER_HELD },
          { status: 400 }
        );
      }
      const token = fixtureSecret("access");
      minted.push(token);
      return Response.json({
        access_token: token,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
      });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, trades, minted };
}

function stubDispatch(answer: () => Response): { url: string; asked: string[] } {
  const asked: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      asked.push(request.headers.get("Authorization") ?? "");
      return answer();
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, asked };
}

function podEnvironment(brokerUrl: string, dispatchUrl: string): DispatchEnvironment {
  const tokenFile = path.join(tempDir(), "token");
  writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
  return {
    HOME: tempDir(),
    DISPATCH_URL: dispatchUrl,
    ENVOY_URL: dispatchUrl,
    AGENT_SECRETS_URL: brokerUrl,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  };
}

async function dispatchOf(env: DispatchEnvironment, session: string): Promise<DispatchClient> {
  const config = await readEnvoyConfig(path.join(tempDir(), "envoy.json"), env, {
    cwd: tempDir(),
  });
  const resolution = await dispatchSettings(env, config, { session });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  return new DispatchClient(resolution.url, resolution.credential);
}

async function failureOf(call: Promise<unknown>): Promise<unknown> {
  return await call.then(
    () => null,
    (error: unknown) => error
  );
}

test("membership_held keeps a sign-in broker credential", async () => {
  jest.useFakeTimers();
  const held = { now: true };
  const broker = holdingBroker(held);
  const dispatch = stubDispatch(() => Response.json([]));
  const issuer = await stubIssuer({ clientId: CLIENT_ID, person: PERSON });
  servers.push(issuer);
  const signins = path.join(tempDir(), "signins");
  await writeSignIn(signins, await signedIn(PERSON, { client_id: CLIENT_ID }));
  const secret = path.join(tempDir(), "client-secret");
  writeFileSync(secret, `${fixtureSecret("client")}\n`, { mode: 0o600 });
  const env: DispatchEnvironment = {
    ...podEnvironment(broker.url, dispatch.url),
    AGENT_SECRETS_SIGNIN_DIR: signins,
    AGENT_SECRETS_SIGNIN_ISSUER: issuer.url,
    AGENT_SECRETS_SIGNIN_CLIENT_ID: CLIENT_ID,
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secret,
  };

  const during = await failureOf((await dispatchOf(env, "ses_01a9")).listAllIssues({}));
  expect(during).toBeInstanceOf(TradeRetryingError);
  expect(String(during)).toContain(`HTTP 400 membership_held: ${BROKER_HELD}`);
  expect(
    isFinalRefusal(during),
    "membership_held read as a final refusal of the sign-in (isFinalRefusal)"
  ).toBe(false);
  expect(dispatch.asked).toHaveLength(0);

  held.now = false;
  const state = () =>
    `${broker.trades.length} trades, ${broker.minted.length} minted, ${jest.getTimerCount()} timers`;
  await turnsUntil("the retry loop's wait to be set", () => jest.getTimerCount() > 0, { state });
  const waited = Date.now();
  jest.advanceTimersToNextTimer();
  expect(Date.now() - waited).toBeLessThanOrEqual(RETRY_FIRST_WAIT_MS);
  await turnsUntil("the release's token", () => broker.minted.length > 0, { state });
  expect(broker.minted.length).toBe(1);
  let after: unknown;
  let calling: Promise<void> | undefined;
  let settled = false;
  await turnsUntil("a call after the release to go through", () => settled, {
    state,
    each: () => {
      if (calling !== undefined) return;
      calling = failureOf(
        dispatchOf(env, "ses_01a9").then((client) => client.listAllIssues({}))
      ).then((failure) => {
        after = failure;
        settled = failure === null || !(failure instanceof TradeRetryingError);
        calling = undefined;
      });
    },
  });
  expect(
    after,
    "after the release the call failed with no new trade: broker-credential.ts remembered membership_held as a final refusal of the sign-in (isFinalRefusal)"
  ).toBeNull();
  expect(broker.trades.map((form) => form.get("subject_token_type"))).toEqual([
    "urn:envoy:params:oauth:token-type:person-google-identity",
    "urn:envoy:params:oauth:token-type:person-google-identity",
  ]);
  expect(dispatch.asked).toEqual([`DPoP ${broker.minted[0]}`]);
});

test("membership_held marks no credential stale", async () => {
  const broker = holdingBroker({ now: false });
  const dispatch = stubDispatch(() =>
    Response.json(
      {
        code: "MEMBERSHIP_HELD",
        error: HELD,
      },
      { status: 401 }
    )
  );
  const credential = brokerCredential(podEnvironment(broker.url, dispatch.url), "session-one");
  const stale = spyOn(credential, "stale");
  const client = new DispatchClient(dispatch.url, credential);

  for (let call = 0; call < 2; call++) {
    await expect(client.listAllIssues({})).rejects.toMatchObject({
      status: 401,
      code: "MEMBERSHIP_HELD",
    });
  }
  expect(stale, "401 MEMBERSHIP_HELD marked the broker credential stale").not.toHaveBeenCalled();
  expect(dispatch.asked).toEqual([`DPoP ${broker.minted[0]}`, `DPoP ${broker.minted[0]}`]);
  expect(broker.trades).toHaveLength(1);
});
