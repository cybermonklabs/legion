import { expect, setDefaultTimeout, spyOn, test } from "bun:test";
import {
  chmodSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import * as fsp from "node:fs/promises";
import * as path from "node:path";
import { sentAs } from "@legion/cipher-client/test/refusal-corpus";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import { DEVICE_LOGIN_COMMAND } from "@legion/cipher-client/token-errors";
import { BROKER_REQUEST_REASON_MAX, DISPATCH_SIGN_IN_SCOPES } from "@legion/contracts";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { runDispatchCli } from "../dispatch-cli";
import { dispatchSettings } from "../dispatch-config";
import { loginHelp } from "../dispatch-login-command";
import { readEnvoyConfig } from "../envoy-config";
import { deviceLoginStandIns } from "./broker-stand-ins";

setDefaultTimeout(HANG_GUARD_MS);

const { broker, laptopEnvironment, loginFile, tempDir } = deviceLoginStandIns("device-login");
const moduleDirectory = temporaryDirectories("device-login-trade", { root: bunModuleRoot() });

const PERSON = "ada@example.com";

async function dispatch(
  argv: readonly string[],
  env: Record<string, string>,
  sleep: (ms: number) => Promise<void> = async () => {}
) {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      stdout += text;
    },
    stderr: (text) => {
      stderr += text;
    },
    readText: () => "",
    cwd: tempDir(),
    sleep,
  });
  return { code, stdout, stderr };
}

test("dispatch login --device prints the code and where to type it, and keeps the login", async () => {
  const stub = broker({ polls: ["pending", "approve"] });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const env = {
    HOME: tempDir(),
    AGENT_SECRETS_URL: stub.url,
    AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
  };
  const { code, stdout } = await dispatch(["login", "--device", "--person", PERSON], env);
  expect(code, stdout).toBe(0);
  expect(stdout).toContain(`${stub.url}/credentials/machine`);
  expect(stdout).toContain("WDJB-MJHT");
  expect(stdout).toContain(PERSON);
  expect(stdout).toContain("AGENT_SECRETS_DEVICE_LOGIN_FILE");
  expect(stdout).toContain("AGENT_SECRETS_MACHINE_IDENTITY=device-login");
  expect(stub.authorizations[0]?.form.get("dpop_jkt")).toBeTruthy();
  expect(stub.polls).toHaveLength(2);
  expect(statSync(file).mode & 0o777).toBe(0o600);
});

test("dispatch login --device --scope person requests a Dispatch sign-in and prints its approved scopes", async () => {
  const stub = broker({ dispatchScopes: ["person"], scope: "dispatch" });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const { code, stdout } = await dispatch(
    ["login", "--device", "--person", PERSON, "--scope", "person"],
    {
      HOME: tempDir(),
      AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
      AGENT_SECRETS_URL: stub.url,
    }
  );

  expect(code, stdout).toBe(0);
  expect(stub.authorizations[0]?.form.get("scope")).toBe("dispatch");
  expect(stdout).toContain("approved Dispatch scopes: person");
});

test("dispatch login --device --scope person,p0 asks for both and keeps the scopes its person approved", async () => {
  for (const approved of [["p0", "person"], ["person"]]) {
    const stub = broker({ dispatchScopes: approved, scope: "dispatch" });
    const file = path.join(tempDir(), "legion", "device-login.json");
    const { code, stdout } = await dispatch(
      ["login", "--device", "--person", PERSON, "--scope", "person,p0"],
      { HOME: tempDir(), AGENT_SECRETS_DEVICE_LOGIN_FILE: file, AGENT_SECRETS_URL: stub.url }
    );

    expect(code, stdout).toBe(0);
    const request = stub.authorizations[0]?.form;
    expect(request?.get("scope")).toBe("dispatch");
    const payload = (request?.get("request") ?? "").split(".")[1] ?? "";
    const claims = JSON.parse(Buffer.from(payload, "base64url").toString("utf8")) as {
      authorization_details: { actions?: string[] }[];
    };
    expect(claims.authorization_details.map((detail) => detail.actions)).toEqual([
      ["p0", "person"],
    ]);
    expect(stdout).toContain(`approved Dispatch scopes: ${approved.join(", ")}.`);
    expect(JSON.parse(readFileSync(file, "utf8")).dispatch_scopes).toEqual(approved);
  }
});

// If this test fails because it is brittle, delete it.
test("dispatch login --device --scope says it signs a session or tool in to Dispatch, and its denial is the sign-in's", async () => {
  const approving = broker({ dispatchScopes: ["person"], scope: "dispatch" });
  const signIn = [
    "login",
    "--device",
    "--person",
    PERSON,
    "--scope",
    "person",
    "--reason",
    "the release tool",
  ];
  const approved = await dispatch(signIn, {
    HOME: tempDir(),
    AGENT_SECRETS_DEVICE_LOGIN_FILE: path.join(tempDir(), "legion", "device-login.json"),
    AGENT_SECRETS_URL: approving.url,
  });
  expect(approved.code, approved.stdout).toBe(0);
  expect(approved.stdout).toContain(
    `for ${PERSON} to approve this Dispatch sign-in ("the release tool" on `
  );
  expect(approved.stdout).toContain(") through the secrets broker at ");
  expect(approved.stdout).toContain("dispatch login: approved. This Dispatch sign-in is kept in ");
  expect(approved.stdout).not.toContain("this machine's device login");

  const denying = broker({ polls: ["deny"], scope: "dispatch" });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const denied = await dispatch(signIn, {
    HOME: tempDir(),
    AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
    AGENT_SECRETS_URL: denying.url,
  });
  expect(denied.code).toBe(1);
  expect(denied.stdout).toContain("this Dispatch sign-in was denied");
  expect(denied.stdout).toContain(`ask again with: ${DEVICE_LOGIN_COMMAND} --scope person`);
  expect(() => statSync(file)).toThrow();
});

test("a second dispatch login --device names the earlier login's credential, which stays live", async () => {
  const stub = broker();
  const earlier = await loginFile(stub.url, { credential_id: "cred-earlier-1" });
  const env = {
    HOME: tempDir(),
    AGENT_SECRETS_URL: stub.url,
    AGENT_SECRETS_DEVICE_LOGIN_FILE: earlier.path,
  };
  const { code, stdout } = await dispatch(["login", "--device", "--person", PERSON], env);
  expect(code, stdout).toBe(0);
  expect(stdout).toContain("cred-earlier-1");
  expect(stdout).toContain(`Machine logins on ${stub.url}/credentials/machine`);
  const first = await dispatch(["login", "--device", "--person", PERSON], {
    ...env,
    AGENT_SECRETS_DEVICE_LOGIN_FILE: path.join(tempDir(), "legion", "device-login.json"),
  });
  expect(first.code, first.stdout).toBe(0);
  expect(first.stdout).not.toContain("Machine logins on");
});

test("of two dispatch login --device at once, the one kept second names the other's credential", async () => {
  useRowGuard(HANG_GUARD_MS);
  const first = broker({ credentialId: "cred-first-1" });
  const second = broker({ credentialId: "cred-second-1" });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const env = (url: string) => ({
    HOME: tempDir(),
    AGENT_SECRETS_URL: url,
    AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
  });
  const argv = ["login", "--device", "--person", PERSON];
  const secondWaits = Promise.withResolvers<void>();
  const one = dispatch(argv, env(first.url), async () => {
    await settled("second dispatch login to reach its approval wait", secondWaits.promise);
  });
  const two = dispatch(argv, env(second.url), async () => {
    secondWaits.resolve();
    await one;
  });
  const [kept1, kept2] = await Promise.all([one, two]);
  expect(kept1.code, kept1.stdout).toBe(0);
  expect(kept2.code, kept2.stdout).toBe(0);
  expect(kept1.stdout).not.toContain("Machine logins on");
  expect(kept2.stdout).toContain(
    "the earlier login of this machine, launcher credential cred-first-1"
  );
  expect(JSON.parse(readFileSync(file, "utf8")).credential_id).toBe("cred-second-1");
});

test("dispatch login refuses a file setting that names no regular file, before any code is asked for", async () => {
  for (const [name, make, says] of [
    ["directory", (file: string) => mkdirSync(file), "is a directory, not a regular file"],
    [
      "named pipe",
      (file: string) => expect(Bun.spawnSync(["mkfifo", file]).exitCode).toBe(0),
      "is a named pipe, not a regular file",
    ],
    [
      "link to a named pipe",
      (file: string) => {
        expect(Bun.spawnSync(["mkfifo", `${file}.pipe`]).exitCode).toBe(0);
        symlinkSync(`${file}.pipe`, file);
      },
      "is a named pipe, not a regular file",
    ],
    [
      "link that loops",
      (file: string) => symlinkSync(file, file),
      "is a loop of links, not a regular file",
    ],
  ] as const) {
    const stub = broker();
    const file = path.join(tempDir(), "legion", "device-login.json");
    mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
    chmodSync(path.dirname(file), 0o700);
    make(file);
    const { code, stdout } = await dispatch(["login", "--device", "--person", PERSON], {
      HOME: tempDir(),
      AGENT_SECRETS_URL: stub.url,
      AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
    });
    expect(code, `${name}: ${stdout}`).toBe(2);
    expect(stdout, name).toContain("AGENT_SECRETS_DEVICE_LOGIN_FILE");
    expect(stdout, name).toContain(says);
    expect(stdout, name).not.toContain(file);
    expect(stub.authorizations, name).toHaveLength(0);
  }
});

test("dispatch login --device refuses a code no poll could reach before it prints the code", async () => {
  const stub = broker({ interval: 1_800 });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const { code, stdout } = await dispatch(["login", "--device", "--person", PERSON], {
    HOME: tempDir(),
    AGENT_SECRETS_URL: stub.url,
    AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
  });
  expect(code, stdout).toBe(1);
  expect(stdout).not.toContain("WDJB-MJHT");
  expect(stdout).not.toContain("enter the code");
  expect(stdout).toContain(
    "answered a device code that lives 600 s, with a poll interval of 1800 s"
  );
  expect(stdout).not.toContain("ask again");
  expect(stub.authorizations).toHaveLength(1);
  expect(stub.polls).toHaveLength(0);
});

test("a login approved and then not kept names its credential and where to revoke it", async () => {
  const stub = broker({ credentialId: "cred-unkept-1" });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const { code, stdout } = await dispatch(
    ["login", "--device", "--person", PERSON],
    { HOME: tempDir(), AGENT_SECRETS_URL: stub.url, AGENT_SECRETS_DEVICE_LOGIN_FILE: file },
    async () => {
      mkdirSync(file, { recursive: true });
    }
  );
  expect(code, stdout).toBe(1);
  expect(stdout).toContain("cred-unkept-1");
  expect(stdout).toContain("is a directory");
  expect(stdout).toContain(`revoke it in Machine logins on ${stub.url}/credentials/machine`);
  expect(stdout).not.toContain(file);
  expect(readdirSync(path.dirname(file))).toEqual(["device-login.json"]);
});

test("a login kept whose lock is not let go says so, and asks for no revoke", async () => {
  const stub = broker({ credentialId: "cred-kept-1" });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const real = fsp.rename;
  const renames = spyOn(fsp, "rename").mockImplementation((async (
    from: Parameters<typeof fsp.rename>[0],
    to: Parameters<typeof fsp.rename>[1]
  ) => {
    if (String(from) === `${file}.lock`) {
      throw Object.assign(new Error("refused"), { code: "EIO" });
    }
    return await real(from, to);
  }) as typeof fsp.rename);
  let ran = { code: -1, stdout: "", stderr: "" };
  try {
    ran = await dispatch(["login", "--device", "--person", PERSON], {
      HOME: tempDir(),
      AGENT_SECRETS_URL: stub.url,
      AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
    });
  } finally {
    renames.mockRestore();
  }
  expect(ran.code, ran.stdout).toBe(0);
  expect(ran.stdout).toContain("launcher credential cred-kept-1");
  expect(ran.stdout).toContain("the login is kept, but this process could not let go of the lock");
  expect(ran.stdout).toContain("EIO");
  expect(ran.stdout).not.toContain("revoke it");
  expect(JSON.parse(readFileSync(file, "utf8")).credential_id).toBe("cred-kept-1");
});

// If this test fails because it is brittle, delete it.
test("dispatch login --device refuses a scope a Dispatch sign-in cannot hold, and a reason too long", async () => {
  const stub = broker();
  for (const [name, flags, says] of [
    [
      "approve",
      ["--scope", "approve"],
      `a Dispatch sign-in may ask only for these scopes: ${DISPATCH_SIGN_IN_SCOPES.join(", ")}`,
    ],
    [
      "settings",
      ["--scope", "person,settings"],
      `a Dispatch sign-in may ask only for these scopes: ${DISPATCH_SIGN_IN_SCOPES.join(", ")}`,
    ],
    ["an empty word", ["--scope", "person,"], "a Dispatch sign-in may ask only for these scopes"],
    [
      "a long reason",
      ["--scope", "person", "--reason", "r".repeat(BROKER_REQUEST_REASON_MAX + 1)],
      `a device login's reason has at most ${BROKER_REQUEST_REASON_MAX} characters`,
    ],
  ] as const) {
    const { code, stdout } = await dispatch(["login", "--device", "--person", PERSON, ...flags], {
      HOME: tempDir(),
      AGENT_SECRETS_DEVICE_LOGIN_FILE: path.join(tempDir(), "legion", "device-login.json"),
      AGENT_SECRETS_URL: stub.url,
    });
    expect(code, name).toBe(2);
    expect(stdout, name).toContain(`dispatch login was not called: ${says}`);
  }
  expect(stub.authorizations).toHaveLength(0);
  expect(DISPATCH_SIGN_IN_SCOPES).not.toContain("settings");
  const scopeHelp = loginHelp().split("  --scope <list>\n")[1]?.split("\n  --reason")[0] ?? "";
  const listedScopes = [...scopeHelp.matchAll(/^ {8}([a-z0-9-]+) {2,}/gm)].map((match) => match[1]);
  expect(listedScopes).toEqual([...DISPATCH_SIGN_IN_SCOPES]);
});

test("dispatch login --device --scope says when the broker serves no Dispatch sign-in", async () => {
  const stub = broker({ refuseAuthorization: "invalid_scope" });
  const { code, stdout } = await dispatch(
    ["login", "--device", "--person", PERSON, "--scope", "person"],
    {
      HOME: tempDir(),
      AGENT_SECRETS_DEVICE_LOGIN_FILE: path.join(tempDir(), "legion", "device-login.json"),
      AGENT_SECRETS_URL: stub.url,
    }
  );
  expect(code, stdout).toBe(1);
  expect(stdout).toContain(
    "this broker serves no Dispatch sign-in: it predates them, or BROKER_DISPATCH_SIGNIN is off"
  );

  const off = broker({
    refuseAuthorization: "invalid_scope",
    refuseAuthorizationDescription: sentAs(
      "DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off"
    ),
  });
  const refused = await dispatch(["login", "--device", "--person", PERSON, "--scope", "person"], {
    HOME: tempDir(),
    AGENT_SECRETS_DEVICE_LOGIN_FILE: path.join(tempDir(), "legion", "device-login.json"),
    AGENT_SECRETS_URL: off.url,
  });
  expect(refused.code, refused.stdout).toBe(1);
  expect(refused.stdout).toContain(
    "DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off"
  );
  expect(refused.stdout).not.toContain("it predates them");
});

test("dispatch login --device keeps no Dispatch sign-in from an older broker", async () => {
  const stub = broker({ scope: "dispatch" });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const { code, stdout } = await dispatch(
    ["login", "--device", "--person", PERSON, "--scope", "person"],
    { HOME: tempDir(), AGENT_SECRETS_DEVICE_LOGIN_FILE: file, AGENT_SECRETS_URL: stub.url }
  );

  expect(code).toBe(1);
  expect(stdout).toContain("too old");
  expect(() => statSync(file)).toThrow();
});

// If this test fails because it is brittle, delete it.
test("dispatch login refuses a call it cannot make, and says why", async () => {
  const stub = broker({ polls: ["deny"] });
  const file = path.join(tempDir(), "legion", "device-login.json");
  const env = {
    HOME: tempDir(),
    AGENT_SECRETS_URL: stub.url,
    AGENT_SECRETS_DEVICE_LOGIN_FILE: file,
  };
  const noDevice = await dispatch(["login", "--person", PERSON], env);
  expect(noDevice.code).toBe(2);
  expect(noDevice.stdout).toContain("--device");
  const noPerson = await dispatch(["login", "--device"], env);
  expect(noPerson.code).toBe(2);
  expect(noPerson.stdout).toContain("--person");
  expect(noPerson.stdout).toContain("AGENT_SECRETS_PERSON");
  const noBroker = await dispatch(["login", "--device", "--person", PERSON], { HOME: tempDir() });
  expect(noBroker.code).toBe(2);
  expect(noBroker.stdout).toContain("AGENT_SECRETS_URL");
  expect(stub.authorizations).toHaveLength(0);
  const offMachine = await dispatch(["login", "--device", "--person", PERSON], {
    ...env,
    AGENT_SECRETS_URL: "http://broker.test",
  });
  expect(offMachine.code, offMachine.stdout).toBe(2);
  expect(offMachine.stdout).toContain("loopback");
  const open = path.join(tempDir(), "open", "device-login.json");
  mkdirSync(path.dirname(open));
  chmodSync(path.dirname(open), 0o775);
  const openDirectory = await dispatch(["login", "--device", "--person", PERSON], {
    ...env,
    AGENT_SECRETS_DEVICE_LOGIN_FILE: open,
  });
  expect(openDirectory.code, openDirectory.stdout).toBe(2);
  expect(openDirectory.stdout).toContain("chmod 700");
  expect(stub.authorizations).toHaveLength(0);
  const asRoot = process.getuid?.() === 0;
  for (const [name, mode] of [
    ["unentered", 0o600],
    ["closed", 0o555],
  ] as const) {
    const approving = broker();
    const closed = path.join(tempDir(), name, "device-login.json");
    mkdirSync(path.dirname(closed));
    chmodSync(path.dirname(closed), mode);
    const closedDirectory = await dispatch(["login", "--device", "--person", PERSON], {
      ...env,
      AGENT_SECRETS_URL: approving.url,
      AGENT_SECRETS_DEVICE_LOGIN_FILE: closed,
    });
    chmodSync(path.dirname(closed), 0o700);
    if (asRoot) {
      expect(closedDirectory.code, `${name}: ${closedDirectory.stdout}`).toBe(0);
      expect(closedDirectory.stdout, name).not.toContain("cannot enter and write");
      expect(approving.authorizations, name).toHaveLength(1);
    } else {
      expect(closedDirectory.code, `${name}: ${closedDirectory.stdout}`).toBe(2);
      expect(closedDirectory.stdout, name).toContain("cannot enter and write");
      expect(closedDirectory.stdout, name).toContain("EACCES; run chmod 700");
      expect(approving.authorizations, name).toHaveLength(0);
    }
  }
  expect(stub.authorizations).toHaveLength(0);

  const denied = await dispatch(["login", "--device", "--person", PERSON], env);
  expect(denied.code).toBe(1);
  expect(denied.stdout).toContain("denied");
  expect(denied.stdout).toContain(DEVICE_LOGIN_COMMAND);
  expect(() => statSync(file)).toThrow();

  const named = broker();
  const byVariable = await dispatch(["login", "--device"], {
    ...env,
    AGENT_SECRETS_URL: named.url,
    AGENT_SECRETS_PERSON: PERSON,
  });
  expect(byVariable.code, byVariable.stdout).toBe(0);
});

test("a laptop session's Dispatch credential is its device login's trade, naming the session", async () => {
  const stub = broker();
  const cached = fixtureSecret("access");
  const written = await loginFile(stub.url, {
    access_token: cached,
    access_expires_at: new Date(Date.now() + 600_000).toISOString(),
  });
  const env = laptopEnvironment(stub.url, "http://dispatch.test", written.path);
  const config = await readEnvoyConfig(path.join(tempDir(), "envoy.json"), env, {
    cwd: tempDir(),
  });
  const resolution = await dispatchSettings(env, config, { session: "ses-laptop-1" });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  expect(resolution.credential.scheme).toBe("DPoP");
  const headers = await resolution.credential.headers("GET", "http://dispatch.test/api/v1/whoami");
  expect(headers.Authorization).toBe(`DPoP ${stub.tradeTokens[0]}`);
  const proof = JSON.parse(
    Buffer.from((headers.DPoP ?? "").split(".")[0] ?? "", "base64url").toString("utf8")
  ) as { jwk: JsonWebKey };
  expect(await thumbprintOf(proof.jwk)).toBe(written.thumbprint);
  const trade = stub.trades[0];
  expect(trade?.form.get("subject_token")).toBe(cached);
  expect(trade?.form.get("subject_token_type")).toBe(
    "urn:ietf:params:oauth:token-type:access_token"
  );
  expect(trade?.form.get("session")).toBe("ses-laptop-1");
  expect(trade?.form.has("actor_token")).toBe(false);
  expect(trade?.proofThumbprint).toBe(written.thumbprint);
});

const DEVICE_LOGIN_MODULE = Bun.resolveSync("@legion/cipher-client/device-login", import.meta.dir);
const DEVICE_LOGIN_FILE_MODULE = Bun.resolveSync(
  "@legion/cipher-client/device-login-file",
  import.meta.dir
);
const TOKEN_CLIENT_MODULE = Bun.resolveSync("@legion/cipher-client/token-client", import.meta.dir);

async function tradeTwiceAtOnce(brokerUrl: string, file: string, lock: "file" | "refresh-only") {
  const child = path.join(moduleDirectory(), "trade.ts");
  writeFileSync(
    child,
    `import { DeviceLoginIdentity, refreshDeviceLogin, withDeviceLoginLock } from ${JSON.stringify(DEVICE_LOGIN_MODULE)};
import { readDeviceLogin } from ${JSON.stringify(DEVICE_LOGIN_FILE_MODULE)};
import { BrokerTokenClient } from ${JSON.stringify(TOKEN_CLIENT_MODULE)};
const [file, brokerUrl, session, lock] = process.argv.slice(2);
const identity = new DeviceLoginIdentity({ path: file, brokerUrl });
const readOrRefresh = async (held) => {
  const kept = await readDeviceLogin(file);
  const left = (kept.accessExpiresAt?.getTime() ?? 0) - Date.now();
  if (kept.accessToken !== "" && left >= 60_000) return kept;
  return await refreshDeviceLogin(file, kept, { describe: "the control's login", held });
};
const control = (describe, read) => ({
  describe: () => describe,
  async read() {
    const login = await read();
    return { token: login.accessToken, tokenType: "urn:ietf:params:oauth:token-type:access_token" };
  },
});
const subjects = {
  file: identity,
  "refresh-only": control("a device login whose lock covers its refresh alone", () =>
    withDeviceLoginLock(file, readOrRefresh)
  ),
};
const subject = subjects[lock];
const client = new BrokerTokenClient({ brokerUrl, key: await identity.key(), subject, session, log: () => {} });
const stdin = Bun.stdin.stream().getReader();
console.log("ready");
await stdin.read();
try {
  const token = await client.token();
  console.log(JSON.stringify({ traded: token.accessToken }));
} catch (error) {
  console.log(JSON.stringify({ error: String(error) }));
}
client.close();
`
  );
  const children = ["ses-one", "ses-two"].map((session) =>
    Bun.spawn([process.execPath, child, file, brokerUrl, session, lock], {
      stdin: "pipe",
      stdout: "pipe",
      stderr: "inherit",
    })
  );
  const readers = children.map((spawned) => spawned.stdout.getReader());
  let buffers = children.map(() => "");
  const nextLine = async (at: number): Promise<string> => {
    const reader = readers[at] as (typeof readers)[number];
    while (!(buffers[at] ?? "").includes("\n")) {
      const { value, done } = await settled(
        `child ${at} to send its ready or result line`,
        reader.read()
      );
      if (done) throw new Error(`child ${at} exited before its line: ${buffers[at]}`);
      buffers = buffers.map((text, index) =>
        index === at ? text + new TextDecoder().decode(value) : text
      );
    }
    const text = buffers[at] as string;
    const end = text.indexOf("\n");
    buffers[at] = text.slice(end + 1);
    return text.slice(0, end);
  };
  expect(await Promise.all([nextLine(0), nextLine(1)])).toEqual(["ready", "ready"]);
  for (const spawned of children) {
    spawned.stdin.write("go\n");
    spawned.stdin.flush();
  }
  const lines = await Promise.all([nextLine(0), nextLine(1)]);
  for (const spawned of children) spawned.stdin.end();
  await Promise.all(children.map((spawned) => spawned.exited));
  expect(
    children.map((spawned) => ({ exitCode: spawned.exitCode, signalCode: spawned.signalCode }))
  ).toEqual([
    { exitCode: 0, signalCode: null },
    { exitCode: 0, signalCode: null },
  ]);
  return lines.map((line) => JSON.parse(line) as { traded?: string; error?: string });
}

function presented(refreshes: readonly { form: URLSearchParams }[]): Map<string, number> {
  const counts = new Map<string, number>();
  for (const { form } of refreshes) {
    const token = form.get("refresh_token") ?? "";
    counts.set(token, (counts.get(token) ?? 0) + 1);
  }
  return counts;
}

test("two processes trading at once spend the device login's refresh token once", async () => {
  useRowGuard(HANG_GUARD_MS);
  const stub = broker({ refreshOverlapMs: 2_000 });
  const written = await loginFile(stub.url);
  const outcomes = await tradeTwiceAtOnce(stub.url, written.path, "file");
  expect(outcomes.map((outcome) => outcome.error)).toEqual([undefined, undefined]);
  expect(new Set(outcomes.map((outcome) => outcome.traded)).size).toBe(2);
  expect([...presented(stub.refreshes)]).toEqual([[written.refreshToken, 1]]);
  expect(stub.trades.map((trade) => trade.form.get("subject_token"))).toEqual([
    stub.loginTokens[0],
    stub.loginTokens[0],
  ]);
});

test("a process refreshes the login only once another's trade of it is answered", async () => {
  useRowGuard(HANG_GUARD_MS);
  const stub = broker({ accessSeconds: 30, tradeHoldMs: 2_000 });
  const written = await loginFile(stub.url);
  const outcomes = await tradeTwiceAtOnce(stub.url, written.path, "file");
  expect(outcomes.map((outcome) => outcome.error)).toEqual([undefined, undefined]);
  expect(stub.revokedTrades).toHaveLength(0);
  expect(stub.refreshes).toHaveLength(2);
  expect([...presented(stub.refreshes).values()]).toEqual([1, 1]);
});

test("control: with a lock around the refresh alone, the second refresh revokes the first trade's token", async () => {
  useRowGuard(HANG_GUARD_MS);
  const stub = broker({ accessSeconds: 30, refreshesBeforeTrade: 2 });
  const written = await loginFile(stub.url);
  const outcomes = await tradeTwiceAtOnce(stub.url, written.path, "refresh-only");
  expect(stub.revokedTrades).toHaveLength(1);
  expect(outcomes.filter((outcome) => outcome.error?.includes("invalid_request"))).toHaveLength(1);
});
