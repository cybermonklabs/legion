import { describe, expect, test } from "bun:test";
import { generateKeyPairSync, randomBytes } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { chmod, mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  DEVICE_LOGIN_FILE_NAMED,
  DEVICE_LOGIN_FILE_VAR,
} from "@legion/cipher-client/device-login-file";
import { newDpopKey } from "@legion/cipher-client/dpop";
import {
  BROKER_URL_VAR,
  type BrokerEnvironment,
  brokerTokenClient,
  IDENTITY_DEVICE_LOGIN,
  IDENTITY_KUBERNETES,
  IDENTITY_VAR,
  KEY_DIR_VAR,
  MACHINE_AUDIENCE_VAR,
  MACHINE_TOKEN_FILE_VAR,
  MAX_PROJECTS,
  PROJECTS_VAR,
} from "@legion/cipher-client/environment";
import { SettingError } from "@legion/cipher-client/error-text";
import { KNOWN_BROKER_REFUSALS } from "@legion/cipher-client/refusal-text";
import { SettingsFileError } from "@legion/cipher-client/settings-file";
import {
  NoSignInClientError,
  PERSON_TRADE_VAR,
  PERSON_VAR,
  SIGNIN_CLIENT_ID_VAR,
  SIGNIN_CLIENT_SECRET_FILE_VAR,
  SIGNIN_COMMAND,
  SIGNIN_DIR_VAR,
  SIGNIN_ISSUER_VAR,
  SignInClientError,
} from "@legion/cipher-client/signins";
import { boxes, signedIn, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import {
  BrokerRefusedError,
  DEVICE_LOGIN_COMMAND,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  deviceLoginCommand,
  TokenClientClosedError,
} from "@legion/cipher-client/token-errors";
import { holdSecret } from "@legion/contracts/held-secrets";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { brokerTokenFor, forgetBrokerSession } from "../broker-credential";
import { tradeFailureReason } from "../trade-failure";

/** Directories this file's rows make, each removed after its row, so the run leaves none in
 *  TMPDIR. */
const makeDirectory = temporaryDirectories("trade-reason");

// What the NATS line prints of a failed trade for the session's token (`tradeFailureReason`). A
// peer at AGENT_SECRETS_URL can put the subject token it was sent in its refusal's text, so the
// broker's text prints only where it is one of its known refusals (#4140, S1); a trade that got
// no answer keeps its class, which cipher-client's own text already holds (#4140, S2).
describe("tradeFailureReason", () => {
  const token = () =>
    `eyJ${randomBytes(18).toString("base64url")}.${randomBytes(24).toString("base64url")}`;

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

  // A code the clients do not handle is a peer's choice of characters, which can be the token
  // lowercased past the case-sensitive scrub: it prints as its length alone (#4140, AcceptE2-2's
  // x-code-lowercased-token).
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

  // The broker's sentences that carry a remedy print, with only a person or a project in their
  // slots; the same sentence with a token in the slot is withheld.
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
    // The refused connection fails this call at once, since it fails fast, while the retry loop
    // trades again.
    const failure = await client.token(AbortSignal.timeout(1_000)).then(
      () => undefined,
      (error: unknown) => error
    );
    client.close();
    expect(tradeFailureReason(failure)).toBe(
      "trade probe at http://127.0.0.1:1/v1/oauth/token: ECONNREFUSED, and the trade is being retried in the background"
    );
  });

  test("this code's own failures print whole, not as an error whose message is withheld", async () => {
    // The review of 2fa6fbf7cf, m8: a closed client, and a machine whose broker route went away
    // between two trades, printed as "Error (message withheld)".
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

  // A device login's two final refusals carry the cure the person at the session must act on: the
  // command that makes the login again, or the new session to start. Each names its login and its
  // file as fixed text and a command, so it prints whole, where a class the allowlist does not
  // know prints as "(message withheld)" and leaves a running session told nothing it can do.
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

  // A person signed in with no sign-in client to renew the sign-in with, a sign-in client that
  // cannot be used, and a settings file its rules refuse, name what to set and where, which the
  // person at the session acts on. The NATS line printed each as "Error (message withheld)". Each
  // prints whole because its words are fixed: none names the person a sign-in record holds, the
  // HOME the file is under, or a value the file holds, any of which a secret pasted into it would
  // be.
  test("a sign-in with no usable client, or a refused settings file, prints whole and holds no value it read", async () => {
    const canary = `canary${randomBytes(9).toString("hex")}`;
    const home = join(makeDirectory(), canary);
    const signins = join(home, "signins");
    await writeSignIn(signins, await signedIn(`${canary}@example.com`));
    const settings = join(home, ".config", "agent-secrets", "config");
    mkdirSync(join(home, ".config", "agent-secrets"), { recursive: true });
    // A readable secret file, for the row whose issuer is the refusal.
    writeFileSync(join(home, "token"), `${canary}\n`, { mode: 0o600 });
    const refusalWith = async (file: string): Promise<unknown> => {
      writeFileSync(settings, file, { mode: 0o600 });
      return await brokerTokenClient({
        HOME: home,
        AGENT_SECRETS_URL: "http://127.0.0.1:1",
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
      // A file that names the client by half, a secret file that cannot be read, and an issuer
      // that is no URL.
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

// cipher-client's own words for a setting this machine lacks or holds at odds with another, or a
// file a setting names that is missing, open to others or not whole, name each setting by its
// name and quote no value, so they print whole (`SettingError`). A failure that quotes a
// setting's value or a file's content, or a path a setting names, is still withheld: a secret
// pasted into the wrong setting would be printed.
describe("a trade this machine's settings stop before anything is sent", () => {
  const makeDirectory = temporaryDirectories("trade-failure-settings");
  const box = boxes(makeDirectory);
  // Nothing listens at either: every row fails before a request would be sent.
  const BROKER = "http://127.0.0.1:1";
  const ISSUER = "http://127.0.0.1:2";
  let sessions = 0;
  const reasonOf = async (env: BrokerEnvironment): Promise<string> => {
    sessions += 1;
    const session = `ses_settings_${sessions}`;
    const failure = await brokerTokenFor(env, session)().then(
      () => undefined,
      (error: unknown) => error
    );
    forgetBrokerSession(session);
    return tradeFailureReason(failure);
  };
  const pasted = () =>
    `eyJ${randomBytes(18).toString("base64url")}.${randomBytes(24).toString("base64url")}`;
  /** A role's key directory whose key.pem holds `pem`, in an environment that trades it. */
  const roleKey = async (pem: string): Promise<BrokerEnvironment> => {
    const dir = makeDirectory();
    await writeFile(join(dir, "key.pem"), pem, { mode: 0o600 });
    return {
      [BROKER_URL_VAR]: BROKER,
      [IDENTITY_VAR]: IDENTITY_KUBERNETES,
      [MACHINE_TOKEN_FILE_VAR]: join(makeDirectory(), "token"),
      [KEY_DIR_VAR]: dir,
      [PERSON_TRADE_VAR]: "off",
    };
  };
  const ROLE_KEY = `this role's agent-secrets key in the directory ${KEY_DIR_VAR} names`;
  /** An environment that trades the device login in a file holding `content` at `mode`. */
  const deviceLogin = async (content: string, mode: number): Promise<BrokerEnvironment> => {
    const file = join(makeDirectory(), "device-login.json");
    await writeFile(file, content, { mode });
    await chmod(file, mode);
    return {
      [BROKER_URL_VAR]: BROKER,
      [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN,
      [DEVICE_LOGIN_FILE_VAR]: file,
    };
  };

  test("prints the setting to change, not a withheld message", async () => {
    const ada = await box(BROKER, ISSUER, [await signedIn("ada@example.com")]);
    const both = await box(BROKER, ISSUER, [
      await signedIn("ada@example.com"),
      await signedIn("grace@example.com"),
    ]);
    const tooMany = Array.from({ length: MAX_PROJECTS + 1 }, (_, at) => `ACME${at}`).join(" ");
    const ed25519 = generateKeyPairSync("ed25519")
      .privateKey.export({ format: "pem", type: "pkcs8" })
      .toString();
    const rows: [string, BrokerEnvironment, string][] = [
      [
        "a person signed in, and no sign-in client",
        { ...ada, [SIGNIN_CLIENT_ID_VAR]: undefined, [SIGNIN_CLIENT_SECRET_FILE_VAR]: undefined },
        `a person is signed in on this machine, and this process's environment names no sign-in client to renew that sign-in with, and names no HOME to read the settings file under: set ${SIGNIN_CLIENT_ID_VAR} and ${SIGNIN_CLIENT_SECRET_FILE_VAR} in one of them`,
      ],
      [
        "half a sign-in client",
        { ...ada, [SIGNIN_CLIENT_SECRET_FILE_VAR]: undefined },
        `a person's sign-in needs both ${SIGNIN_CLIENT_ID_VAR} and ${SIGNIN_CLIENT_SECRET_FILE_VAR}; this machine has one of them`,
      ],
      [
        "a client secret that cannot be read",
        { ...ada, [SIGNIN_CLIENT_SECRET_FILE_VAR]: join(makeDirectory(), "absent") },
        `read the sign-in client's secret: ${SIGNIN_CLIENT_SECRET_FILE_VAR} names a file that could not be read (ENOENT)`,
      ],
      [
        "an issuer that is no URL",
        { ...ada, [SIGNIN_ISSUER_VAR]: "accounts" },
        `${SIGNIN_ISSUER_VAR} is not an http or https URL`,
      ],
      [
        "two people signed in, and none chosen",
        both,
        `2 people are signed in on this machine (ada@example.com, grace@example.com), so this session must say which one it acts for: set ${PERSON_VAR} to one of them`,
      ],
      [
        "more projects than a token names",
        { ...ada, [PROJECTS_VAR]: tooMany },
        `${PROJECTS_VAR}: ${MAX_PROJECTS + 1} projects are named, and a token names at most ${MAX_PROJECTS}`,
      ],
      [
        "a project named twice",
        { ...ada, [PROJECTS_VAR]: "ACME ACME" },
        `${PROJECTS_VAR} names a project twice, and a list names each project once`,
      ],
      [
        "an identity without its audience",
        { ...ada, [MACHINE_AUDIENCE_VAR]: undefined },
        `${MACHINE_AUDIENCE_VAR} is required by ${IDENTITY_VAR}=metadata`,
      ],
      [
        "an identity kind there is none of",
        { ...ada, [IDENTITY_VAR]: "telepathy" },
        `${IDENTITY_VAR} names no identity this machine can prove; it takes kubernetes, metadata, pool, github-actions or device-login`,
      ],
      [
        "a broker that is no URL",
        { ...ada, [BROKER_URL_VAR]: "broker.example" },
        `${BROKER_URL_VAR} is not an http or https URL`,
      ],
      [
        "the person trade off beside a device login",
        {
          HOME: makeDirectory(),
          [BROKER_URL_VAR]: BROKER,
          [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN,
          [PERSON_TRADE_VAR]: "off",
        },
        `${PERSON_TRADE_VAR}=off turns off every trade made as a person, and ${IDENTITY_VAR}=${IDENTITY_DEVICE_LOGIN} trades this machine's device login as the person who approved it; unset one of them`,
      ],
      [
        "a device login with nowhere to be kept",
        { [BROKER_URL_VAR]: BROKER, [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN },
        `${DEVICE_LOGIN_FILE_VAR} names no file and HOME names no home directory, so this machine has nowhere to keep its device login`,
      ],
      [
        "a device login not made yet",
        { HOME: makeDirectory(), [BROKER_URL_VAR]: BROKER, [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN },
        `this machine has no device login: ${DEVICE_LOGIN_FILE_NAMED} is not there; log this machine in with: ${DEVICE_LOGIN_COMMAND}`,
      ],
      [
        "a device login at a broker off the loopback over http",
        {
          HOME: makeDirectory(),
          [BROKER_URL_VAR]: "http://192.0.2.1",
          [IDENTITY_VAR]: IDENTITY_DEVICE_LOGIN,
        },
        `${BROKER_URL_VAR} is an http URL of a host off this machine's loopback: a device login sends its refresh token and access tokens to the broker, so it takes https, or http to 127.0.0.1, ::1 or localhost`,
      ],
      [
        "a device login open to others",
        await deviceLogin("{}", 0o644),
        `${DEVICE_LOGIN_FILE_NAMED} is mode 0644, which lets others read the login's key; run chmod 600 on it`,
      ],
      [
        "a device login that is not whole",
        await deviceLogin("{", 0o600),
        `${DEVICE_LOGIN_FILE_NAMED} is not a device login: it does not read as one JSON object of the login's fields`,
      ],
      [
        "a role key directory with no key",
        {
          [BROKER_URL_VAR]: BROKER,
          [IDENTITY_VAR]: IDENTITY_KUBERNETES,
          [MACHINE_TOKEN_FILE_VAR]: join(makeDirectory(), "token"),
          [KEY_DIR_VAR]: makeDirectory(),
          [PERSON_TRADE_VAR]: "off",
        },
        `read ${ROLE_KEY}: ENOENT`,
      ],
      [
        "a role key that does not parse",
        await roleKey(fixtureSecret("rolekey")),
        `read ${ROLE_KEY}: it does not parse as a PKCS#8 PEM private key`,
      ],
      [
        "a role key that is not P-256",
        await roleKey(ed25519),
        `${ROLE_KEY} is not a P-256 key (OKP Ed25519), and a DPoP proof is signed ES256`,
      ],
    ];
    for (const [row, env, reason] of rows) expect(await reasonOf(env), row).toBe(reason);
  });

  test("a failure that quotes a setting's value or a file's content, or a path a setting names, is still withheld", async () => {
    const secret = pasted();
    const ada = await box(BROKER, ISSUER, [await signedIn("ada@example.com")]);
    const named = join(makeDirectory(), secret);
    await mkdir(named, { mode: 0o700 });
    await writeFile(join(named, "broken.json"), fixtureSecret("signin"), { mode: 0o600 });
    const rows: [string, BrokerEnvironment][] = [
      ["a project key", { ...ada, [PROJECTS_VAR]: secret }],
      ["a sign-in in the directory a setting names", { ...ada, [SIGNIN_DIR_VAR]: named }],
    ];
    for (const [row, env] of rows)
      expect(await reasonOf(env), row).toBe("Error (message withheld)");
    // An error a library or the runtime threw, whose message carries what it was handed.
    expect(tradeFailureReason(new Error(`Authorization: Bearer ${secret}`))).toBe(
      "Error (message withheld)"
    );
  });

  test("a person setting a secret was pasted into names the variable and its cure, and quotes nothing of the value", async () => {
    const secret = pasted();
    const ada = await box(BROKER, ISSUER, [await signedIn("ada@example.com")]);
    const rows: [string, BrokerEnvironment, string][] = [
      [
        "the person trade setting",
        { ...ada, [PERSON_TRADE_VAR]: secret },
        `${PERSON_TRADE_VAR} holds a value other than off: it takes off or nothing; set it to off where this process's own credentials trade this machine and never a person signed in on it, and leave it unset where they trade the person signed in here`,
      ],
      [
        "the person setting",
        { ...ada, [PERSON_VAR]: secret },
        `${PERSON_VAR} names someone who is not signed in on this machine; set it to one of the people signed in here (ada@example.com), or sign that person in with: ${SIGNIN_COMMAND}`,
      ],
    ];
    for (const [row, env, reason] of rows) {
      const printed = await reasonOf(env);
      expect(printed.toLowerCase(), `${row} quotes the value`).not.toContain(secret.toLowerCase());
      expect(printed, row).toBe(reason);
    }
  });

  test("a trade of a sign-in whose person is no address names the sign-in without it", async () => {
    // The trade's own words name the sign-in it trades (`describe`), and the token client prints
    // them whole while it retries (`TradeRetryingError`): a person field of any shape may be a
    // secret written there. Nothing answers at ISSUER, so the trade fails while it is made.
    const person = pasted();
    const printed = await reasonOf(await box(BROKER, ISSUER, [await signedIn(person)]));
    expect(printed.toLowerCase(), "the trade's words quote the person").not.toContain(
      person.toLowerCase()
    );
    expect(printed).toStartWith(
      "the trade of a sign-in that names no email address on this machine could not be made: "
    );
  });

  test("a printed setting error quotes no project key and no sign-in's person that is no address", async () => {
    // A key of the project shape, and a person field of any shape, may be a secret written there.
    const key = `Q${randomBytes(6).toString("hex").toUpperCase().slice(0, 9)}`;
    const person = pasted();
    const ada = await box(BROKER, ISSUER, [await signedIn("ada@example.com")]);
    const odd = await box(BROKER, ISSUER, [await signedIn(person)]);
    const both = await box(BROKER, ISSUER, [
      await signedIn("ada@example.com"),
      await signedIn(person),
    ]);
    const rows: [string, BrokerEnvironment, string][] = [
      [
        "a project key named twice",
        { ...ada, [PROJECTS_VAR]: `${key} ${key}` },
        `${PROJECTS_VAR} names a project twice, and a list names each project once`,
      ],
      [
        "a person that is no address, and no sign-in client",
        { ...odd, [SIGNIN_CLIENT_ID_VAR]: undefined, [SIGNIN_CLIENT_SECRET_FILE_VAR]: undefined },
        `a person is signed in on this machine, and this process's environment names no sign-in client to renew that sign-in with, and names no HOME to read the settings file under: set ${SIGNIN_CLIENT_ID_VAR} and ${SIGNIN_CLIENT_SECRET_FILE_VAR} in one of them`,
      ],
      [
        "a person that is no address beside one that is",
        both,
        `2 people are signed in on this machine (ada@example.com, a person whose sign-in names no email address), so this session must say which one it acts for: set ${PERSON_VAR} to one of them`,
      ],
    ];
    for (const [row, env, reason] of rows) {
      const printed = await reasonOf(env);
      expect(printed, row).toBe(reason);
      expect(printed, row).not.toContain(key);
      expect(printed, row).not.toContain(person);
    }
  });

  test("a printed setting error is scrubbed of every secret the process holds", () => {
    const secret = holdSecret(pasted());
    const printed = tradeFailureReason(new SettingError(`a setting beside ${secret} is missing`));
    expect(printed).not.toContain(secret);
    expect(printed).toBe("a setting beside <withheld> is missing");
  });
});
