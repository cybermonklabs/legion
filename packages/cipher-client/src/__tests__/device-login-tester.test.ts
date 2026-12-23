import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { stubDeviceLoginBroker, writeDeviceLoginFile } from "../../test/device-logins";
import { DeviceLoginIdentity, withDeviceLoginLock } from "../device-login";
import { DEVICE_LOGIN_FILE_VAR } from "../device-login-file";
import {
  BROKER_URL_VAR,
  brokerTokenClient,
  IDENTITY_DEVICE_LOGIN,
  IDENTITY_VAR,
} from "../environment";
import { BrokerTokenClient } from "../token-client";
import { DEVICE_LOGIN_COMMAND } from "../token-errors";

const makeDirectory = temporaryDirectories("device-login-tester");

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

test("a trade given up while another live holder keeps the login's lock names the lock, not the broker", async () => {
  const stub = stubDeviceLoginBroker();
  stops.push(stub.stop);
  const path = join(makeDirectory(), "legion", "device-login.json");
  await writeDeviceLoginFile(path, stub.url, {
    access_token: fixtureSecret("access"),
    access_expires_at: new Date(Date.now() + 600_000).toISOString(),
  });
  const holding = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const holder = withDeviceLoginLock(path, async () => {
    holding.resolve();
    await release.promise;
  });
  await holding.promise;
  const identity = new DeviceLoginIdentity({ path, brokerUrl: stub.url });
  const client = new BrokerTokenClient({
    brokerUrl: stub.url,
    key: await identity.key(),
    subject: identity,
    session: "ses-waiting",
    attemptMs: 300,
    log: () => {},
  });
  const refusal = await client.token().then(
    () => null,
    (error: unknown) => error as Error
  );
  client.close();
  release.resolve();
  await holder;
  expect(stub.trades).toHaveLength(0);
  expect(stub.refreshes).toHaveLength(0);
  expect(refusal).not.toBeNull();
  expect(refusal?.message).not.toContain("had no answer");
  expect(refusal?.message).toContain("lock");
});

test("a trade of a revoked login's kept access token names dispatch login --device", async () => {
  const asked: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const form = new URLSearchParams(await request.text());
      const grant = form.get("grant_type") ?? "";
      asked.push(grant);
      if (grant === "refresh_token") {
        return Response.json(
          {
            error: "invalid_grant",
            error_description:
              "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client.",
          },
          { status: 400 }
        );
      }
      return Response.json(
        {
          error: "invalid_request",
          error_description:
            "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. Token is not valid or has expired.",
        },
        { status: 400 }
      );
    },
  });
  stops.push(() => server.stop(true));
  const url = `http://127.0.0.1:${server.port}`;
  const path = join(makeDirectory(), "legion", "device-login.json");
  await writeDeviceLoginFile(path, url, {
    access_token: fixtureSecret("access"),
    access_expires_at: new Date(Date.now() + 600_000).toISOString(),
  });
  const made = await brokerTokenClient(
    {
      [BROKER_URL_VAR]: url,
      [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN,
      [DEVICE_LOGIN_FILE_VAR]: path,
    },
    "ses-laptop-1"
  );
  if (made === undefined) throw new Error("the factory made no client for a device login");
  const refusal = await made.client.token().then(
    () => null,
    (error: unknown) => error as Error
  );
  made.client.close();
  expect(asked).toContain("urn:ietf:params:oauth:grant-type:token-exchange");
  expect(refusal?.message).toContain(DEVICE_LOGIN_COMMAND);
});
