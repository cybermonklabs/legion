import { describe, expect, onTestFinished, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { DEVICE_LOGIN_FILE_NAMED } from "@legion/cipher-client/device-login-file";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { brokerTokenClient } from "@legion/cipher-client/environment";
import { KNOWN_BROKER_REFUSALS } from "@legion/cipher-client/refusal-text";
import { SettingsFileError } from "@legion/cipher-client/settings-file";
import { NoSignInClientError, SignInClientError } from "@legion/cipher-client/signins";
import { signedIn, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import {
  BrokerRefusedError,
  DEVICE_LOGIN_COMMAND,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  deviceLoginCommand,
  TokenClientClosedError,
} from "@legion/cipher-client/token-errors";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { brokerTokenFor } from "../broker-credential";
import { tradeFailureReason } from "../nats-credential";

const makeDirectory = temporaryDirectories("trade-reason");

describe("tradeFailureReason", () => {
  const token = () =>
    `eyJ${randomBytes(18).toString("base64url")}.${randomBytes(24).toString("base64url")}`;

  // If this test fails because it is brittle, delete it.
  test("a refusal whose text is not a known refusal prints its status and code, its text withheld", () => {
    const echoed = token();
    const refusal = new BrokerRefusedError(400, "invalid_grant", `refused ${echoed}`, "probe");
    const reasons = [tradeFailureReason(refusal), refusal.message, Bun.inspect(refusal)];
    expect(reasons[0]).toBe(
      "the secrets broker refused the identity traded: HTTP 400 invalid_grant: (its text is withheld)"
    );
    expect(reasons[1]).toBe(
      "the secrets broker refused probe: HTTP 400 invalid_grant: (its text is withheld)"
    );
    for (const reason of reasons) expect(reason).not.toContain(echoed);
  });

  test("a code the clients do not handle prints as its length alone", () => {
    const echoed = token();
    expect(tradeFailureReason(new BrokerRefusedError(400, echoed, "", "probe"))).toBe(
      `the secrets broker refused the identity traded: HTTP 400 unrecognised error code (${echoed.length} chars)`
    );
  });

  test.each([...KNOWN_BROKER_REFUSALS])(
    "the known refusal %p prints as the broker wrote it",
    (text) => {
      expect(tradeFailureReason(new BrokerRefusedError(403, "invalid_grant", text, "probe"))).toBe(
        `the secrets broker refused the identity traded: HTTP 403 invalid_grant: ${text}`
      );
    }
  );

  test("a broker sentence naming a person prints, and the same sentence with a token in it does not", () => {
    const sentence = (person: string) =>
      `${person} revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with \`agent-secrets login\`.`;
    const named = new BrokerRefusedError(
      400,
      "invalid_grant",
      sentence("ada@example.com"),
      "probe"
    );
    expect(tradeFailureReason(named)).toBe(
      `the secrets broker refused the identity traded: HTTP 400 invalid_grant: ${sentence("ada@example.com")}`
    );
    const echoed = token();
    const refusal = new BrokerRefusedError(400, "invalid_grant", sentence(echoed), "probe");
    expect(tradeFailureReason(refusal)).toBe(
      "the secrets broker refused the identity traded: HTTP 400 invalid_grant: (its text is withheld)"
    );
    expect(Bun.inspect(refusal)).not.toContain(echoed);
  });

  test("a trade that got no answer keeps the failure's class", async () => {
    const client = new BrokerTokenClient({
      brokerUrl: "http://127.0.0.1:1",
      key: await newDpopKey(),
      subject: {
        read: async () => ({ token: token(), tokenType: "urn:ietf:params:oauth:token-type:jwt" }),
        describe: () => "probe",
      },
      log: () => {},
    });
    const failure = await client.token(AbortSignal.timeout(1_000)).then(
      () => undefined,
      (error: unknown) => error
    );
    client.close();
    expect(tradeFailureReason(failure)).toBe(
      "trade probe at http://127.0.0.1:1/v1/oauth/token: ECONNREFUSED, and the trade is being retried in the background"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("this code's own failures print whole, not as an error whose message is withheld", async () => {
    const client = new BrokerTokenClient({
      brokerUrl: "http://127.0.0.1:1",
      key: await newDpopKey(),
      subject: {
        read: async () => ({ token: token(), tokenType: "jwt" }),
        describe: () => "probe",
      },
      log: () => {},
    });
    client.close();
    const closed = await client.token().then(
      () => undefined,
      (error: unknown) => error
    );
    expect(closed).toBeInstanceOf(TokenClientClosedError);
    expect(tradeFailureReason(closed)).toBe(
      "the secrets broker client was closed, and trades no more"
    );
    const gone = await brokerTokenFor({ HOME: "/nonexistent-home" }, "ses_a")().then(
      () => undefined,
      (error: unknown) => error
    );
    expect(tradeFailureReason(gone)).toBe(
      "AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY no longer name a broker and an identity to trade"
    );
  });

  test("an ended or a replaced device login prints its cure, not a withheld message", () => {
    for (const [error, cure] of [
      [
        new DeviceLoginEndedError(
          `this machine's device login (${DEVICE_LOGIN_FILE_NAMED})`,
          deviceLoginCommand(["person"])
        ),
        `run: ${DEVICE_LOGIN_COMMAND} --scope person`,
      ],
      [
        new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND),
        "start a new session to trade the new one",
      ],
    ] as const) {
      const reason = tradeFailureReason(error);
      expect(reason, error.name).toContain(cure);
      expect(reason, error.name).not.toContain("message withheld");
    }
  });

  test("a sign-in with no usable client, or a refused settings file, prints whole and holds no value it read", async () => {
    const canary = `canary${randomBytes(9).toString("hex")}`;
    const home = join(makeDirectory(), canary);
    const signins = join(home, "signins");
    const broker = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: () => Response.json({ enrollment_id: "enr-live" }),
    });
    onTestFinished(() => broker.stop(true));
    await writeSignIn(
      signins,
      await signedIn(`${canary}@example.com`, { enrollment_id: "enr-live" })
    );
    const settings = join(home, ".config", "agent-secrets", "config");
    mkdirSync(join(home, ".config", "agent-secrets"), { recursive: true });
    writeFileSync(join(home, "token"), `${canary}\n`, { mode: 0o600 });
    const refusalWith = async (file: string): Promise<unknown> => {
      writeFileSync(settings, file, { mode: 0o600 });
      return await brokerTokenClient({
        HOME: home,
        AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: join(home, "token"),
        AGENT_SECRETS_SIGNIN_DIR: signins,
      }).then(
        () => undefined,
        (error: unknown) => error
      );
    };
    const refused: [unknown, new (...args: never[]) => Error][] = [
      [await refusalWith("AGENT_SECRETS_URL=http://127.0.0.1:1\n"), NoSignInClientError],
      [await refusalWith(`AGENT_SECRETS_SIGNIN_CLIENT_ID=${canary}\n`), SignInClientError],
      [
        await refusalWith(
          `AGENT_SECRETS_SIGNIN_CLIENT_ID=${canary}\nAGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=${join(home, canary)}\n`
        ),
        SignInClientError,
      ],
      [
        await refusalWith(
          `AGENT_SECRETS_SIGNIN_CLIENT_ID=${canary}\nAGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=${join(home, "token")}\nAGENT_SECRETS_SIGNIN_ISSUER=${canary}\n`
        ),
        SignInClientError,
      ],
      [await refusalWith(`${canary}\n`), SettingsFileError],
    ];
    for (const [error, kind] of refused) {
      expect(error).toBeInstanceOf(kind);
      const reason = tradeFailureReason(error);
      expect(reason, kind.name).toBe((error as Error).message);
      expect(reason, kind.name).not.toContain(canary);
    }
  });
});
