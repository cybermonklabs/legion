import { describe, expect, jest, setDefaultTimeout, test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type DispatchConfigResolution } from "../dispatch-config";
import { type EnvoyConfig, readEnvoyConfig } from "../envoy-config";
import {
  type EnvoyEnvironment,
  type EnvoySettings,
  envoySettings,
  HEARTBEAT_RETRY_MAX_MS,
  HEARTBEAT_RETRY_MIN_MS,
  heartbeatRetryDelayMs,
  NO_NATIVE_SERVER,
} from "../envoy-settings";
import { shellQuote } from "../shell-quote";

setDefaultTimeout(HANG_GUARD_MS);

function envoyAsToken(settings: EnvoySettings) {
  if (!settings.enabled) return settings;
  const { credential, ...rest } = settings;
  return { ...rest, token: credential?.secret() };
}

function dispatchAsToken(resolution: DispatchConfigResolution) {
  if (!resolution.enabled) return resolution;
  const { credential, ...rest } = resolution;
  return { ...rest, token: credential.secret() };
}

function errorOf(config: EnvoyConfig): string {
  if (config.kind !== "failed") throw new Error(`read ${config.path} without an error`);
  return config.error;
}

const tempDir = temporaryDirectories("envoy-settings");

const ENVIRONMENT_TOKEN = fixtureSecret("envoy");
const FILE_TOKEN = fixtureSecret("file");
const POINTER_TOKEN = fixtureSecret("pointer");

async function onHeldClock<T>(read: () => Promise<T>): Promise<T> {
  jest.useFakeTimers();
  try {
    return await read();
  } finally {
    jest.useRealTimers();
  }
}

async function configFrom(contents: unknown) {
  const file = path.join(tempDir(), "envoy.json");
  writeFileSync(file, JSON.stringify(contents));
  return readEnvoyConfig(file, { HOME: tempDir() }, { cwd: tempDir() });
}

function secretFile(contents: string): string {
  const file = path.join(tempDir(), "secret");
  writeFileSync(file, contents, { mode: 0o600 });
  return file;
}

const listener = {
  enabled: true,
  url: "http://listener.internal.example:9020/",
  token: FILE_TOKEN,
};

describe("envoySettings", () => {
  test("takes url and token from the file", async () => {
    const config = await configFrom({ envoy: listener });
    expect(envoyAsToken(await envoySettings({}, config))).toEqual({
      enabled: true,
      url: "http://listener.internal.example:9020",
      token: FILE_TOKEN,
      inbound: { off: NO_NATIVE_SERVER },
      heartbeatMs: 90_000,
      tmuxPlaceCacheMs: 30_000,
      passDeadlineMs: 90_000,
      passDeadlineRaisedFrom: undefined,
    });
  });

  test("each variable overrides its own field", async () => {
    const config = await configFrom({ envoy: listener });
    expect(
      envoyAsToken(
        await envoySettings(
          {
            ENVOY_URL: "http://other-listener.internal.example:9020/",
            ENVOY_TOKEN: ENVIRONMENT_TOKEN,
            ENVOY_HEARTBEAT_MS: "10",
          },
          config
        )
      )
    ).toEqual({
      enabled: true,
      url: "http://other-listener.internal.example:9020",
      token: ENVIRONMENT_TOKEN,
      inbound: { off: NO_NATIVE_SERVER },
      heartbeatMs: 25,
      tmuxPlaceCacheMs: 30_000,
      passDeadlineMs: 30_000,
      passDeadlineRaisedFrom: undefined,
    });

    const tokenFile = secretFile(`  ${POINTER_TOKEN}\n`);
    const pointers = await envoySettings(
      {
        ENVOY_TOKEN: ENVIRONMENT_TOKEN,
        ENVOY_TOKEN_FILE: tokenFile,
      },
      config
    );
    expect(envoyAsToken(pointers)).toMatchObject({
      enabled: true,
      token: POINTER_TOKEN,
    });
  });

  test("an ENVOY_PASS_DEADLINE_MS below the heartbeat is raised to the heartbeat", async () => {
    const config = await configFrom({ envoy: listener });
    expect(await envoySettings({ ENVOY_PASS_DEADLINE_MS: "7500" }, config)).toMatchObject({
      heartbeatMs: 90_000,
      passDeadlineMs: 90_000,
    });
    expect(
      await envoySettings({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "10" }, config)
    ).toMatchObject({ heartbeatMs: 5000, passDeadlineMs: 5000 });
  });

  test("an ENVOY_PASS_DEADLINE_MS above the heartbeat is used as given", async () => {
    const config = await configFrom({ envoy: listener });
    expect(
      await envoySettings({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "7500" }, config)
    ).toMatchObject({ heartbeatMs: 5000, passDeadlineMs: 7500 });
    expect(await envoySettings({ ENVOY_PASS_DEADLINE_MS: "120000" }, config)).toMatchObject({
      heartbeatMs: 90_000,
      passDeadlineMs: 120_000,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("an unusable ENVOY_PASS_DEADLINE_MS falls back to the resolved heartbeat's deadline", async () => {
    const config = await configFrom({ envoy: listener });
    for (const value of ["soon", "0", "-5000"]) {
      expect(
        await envoySettings({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: value }, config)
      ).toMatchObject({ heartbeatMs: 5000, passDeadlineMs: 30_000 });
    }
    expect(await envoySettings({ ENVOY_HEARTBEAT_MS: "45000" }, config)).toMatchObject({
      heartbeatMs: 45_000,
      passDeadlineMs: 45_000,
    });
  });

  test("a raised ENVOY_PASS_DEADLINE_MS is reported, and nothing else is", async () => {
    const config = await configFrom({ envoy: listener });
    const raisedFrom = async (env: EnvoyEnvironment): Promise<number | undefined> => {
      const settings = await envoySettings(env, config);
      if (!settings.enabled) throw new Error(`Envoy is off: ${settings.notice ?? settings.error}`);
      return settings.passDeadlineRaisedFrom;
    };
    expect(await raisedFrom({ ENVOY_PASS_DEADLINE_MS: "7500" })).toBe(7500);
    expect(await raisedFrom({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "1500" })).toBe(
      1500
    );
    expect(
      await raisedFrom({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "5000" })
    ).toBeUndefined();
    expect(await raisedFrom({ ENVOY_PASS_DEADLINE_MS: "120000" })).toBeUndefined();
    for (const value of ["soon", "0", "-5000", ""]) {
      expect(
        await raisedFrom({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: value })
      ).toBeUndefined();
    }
    expect(await raisedFrom({})).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  test("a heartbeat or pass deadline past the timer's ceiling is clamped to it", async () => {
    const config = await configFrom({ envoy: listener });
    for (const value of ["2147483648", "99999999999"]) {
      expect(await envoySettings({ ENVOY_HEARTBEAT_MS: value }, config)).toMatchObject({
        heartbeatMs: 2_147_483_647,
        passDeadlineMs: 2_147_483_647,
      });
      expect(await envoySettings({ ENVOY_PASS_DEADLINE_MS: value }, config)).toMatchObject({
        heartbeatMs: 90_000,
        passDeadlineMs: 2_147_483_647,
      });
    }
  });

  test("a heartbeat or pass deadline just below the ceiling is used as given", async () => {
    const config = await configFrom({ envoy: listener });
    expect(await envoySettings({ ENVOY_HEARTBEAT_MS: "2147483646" }, config)).toMatchObject({
      heartbeatMs: 2_147_483_646,
      passDeadlineMs: 2_147_483_646,
    });
    expect(await envoySettings({ ENVOY_PASS_DEADLINE_MS: "2147483646" }, config)).toMatchObject({
      heartbeatMs: 90_000,
      passDeadlineMs: 2_147_483_646,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("ENVOY_TMUX_PLACE_CACHE_MS names the tmux place cache, inside the interval bounds", async () => {
    const config = await configFrom({ envoy: listener });
    expect(await envoySettings({}, config)).toMatchObject({ tmuxPlaceCacheMs: 30_000 });
    expect(await envoySettings({ ENVOY_TMUX_PLACE_CACHE_MS: "50" }, config)).toMatchObject({
      tmuxPlaceCacheMs: 50,
    });
    expect(await envoySettings({ ENVOY_TMUX_PLACE_CACHE_MS: "10" }, config)).toMatchObject({
      tmuxPlaceCacheMs: 25,
    });
    expect(await envoySettings({ ENVOY_TMUX_PLACE_CACHE_MS: "99999999999" }, config)).toMatchObject(
      {
        tmuxPlaceCacheMs: 2_147_483_647,
      }
    );
    for (const value of ["soon", "0", "-5000", ""]) {
      expect(await envoySettings({ ENVOY_TMUX_PLACE_CACHE_MS: value }, config)).toMatchObject({
        tmuxPlaceCacheMs: 30_000,
      });
    }
  });

  test("a section with enabled: false is off whatever the variables say, and the notice says so", async () => {
    const config = await configFrom({ envoy: { ...listener, enabled: false } });
    expect(
      await envoySettings(
        {
          ENVOY_URL: "http://listener.internal.example:9020",
          ENVOY_NATS_URL: "nats://nats.internal.example:4222",
          ENVOY_TOKEN: ENVIRONMENT_TOKEN,
        },
        config
      )
    ).toEqual({
      enabled: false,
      notice: `${config.path} sets envoy.enabled to false: Envoy is off`,
      error: null,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("no envoy section and no variables is off, as a missing ENVOY_NATS_URL is", async () => {
    const config = await configFrom({ dispatch: { enabled: false } });
    const settings = await envoySettings({}, config);
    expect(settings.enabled).toBe(false);
    expect(settings).toMatchObject({ error: null });

    expect(
      envoyAsToken(
        await envoySettings({ ENVOY_NATS_URL: "nats://nats.internal.example:4222" }, config)
      )
    ).toEqual({
      enabled: true,
      url: "http://127.0.0.1:9020",
      token: undefined,
      noCredential:
        "ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_URL names no secrets broker to trade it at",
      inbound: { off: NO_NATIVE_SERVER },
      heartbeatMs: 90_000,
      tmuxPlaceCacheMs: 30_000,
      passDeadlineMs: 90_000,
      passDeadlineRaisedFrom: undefined,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("a missing file is off with the file's notice", async () => {
    const home = tempDir();
    const file = path.join(home, ".config", "legion", "envoy.json");
    const config = await readEnvoyConfig(file, { HOME: home }, { cwd: tempDir() });
    expect(await envoySettings({}, config)).toEqual({
      enabled: false,
      notice: `no envoy.json at ${file}: Envoy is off`,
      error: null,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("an invalid file is off with its error", async () => {
    const config = await configFrom({ envoy: { enabled: true, bogus: 1 } });
    expect(await envoySettings({}, config)).toEqual({
      enabled: false,
      notice: null,
      error: errorOf(config),
    });
    expect(errorOf(config)).toContain("envoy.bogus");
  });

  // If this test fails because it is brittle, delete it.
  test("an empty ENVOY_* variable reads as unset", async () => {
    const config = await configFrom({ envoy: listener });
    const fromFile = envoyAsToken(await envoySettings({}, config));
    if (!fromFile.enabled) throw new Error(`the file's Envoy is off: ${fromFile.error}`);
    expect(
      envoyAsToken(
        await envoySettings(
          { ENVOY_URL: "", ENVOY_NATS_URL: "", ENVOY_TOKEN: "", ENVOY_TOKEN_FILE: "" },
          config
        )
      )
    ).toEqual(fromFile);
  });

  test("an empty envoy.token is refused, as an empty dispatch.token is", async () => {
    const config = await configFrom({ envoy: { enabled: true, token: "" } });
    expect(await envoySettings({}, config)).toEqual({
      enabled: false,
      notice: null,
      error: `envoy.token in ${config.path} must be a non-empty bearer token`,
    });
  });

  test("a plain ENVOY_TOKEN with whitespace inside is refused without echoing it", async () => {
    const config = await configFrom({ envoy: listener });
    const settings = await envoySettings(
      {
        ENVOY_TOKEN: "S3CRET\nnotes",
      },
      config
    );
    expect(settings).toEqual({
      enabled: false,
      notice: null,
      error: "ENVOY_TOKEN holds whitespace or a control character",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("an ENVOY_URL that is not an http or https URL is refused", async () => {
    const config = await configFrom({ envoy: { enabled: true } });
    for (const url of ["listener:9020", "nats://listener.internal.example:4222", "not a url"]) {
      expect(await envoySettings({ ENVOY_URL: url }, config)).toEqual({
        enabled: false,
        notice: null,
        error: "ENVOY_URL must be an http or https URL",
      });
    }
  });

  test("a section without enabled lends its values, and a seed with no server to use it is not run", async () => {
    const home = tempDir();
    const ran = path.join(home, "ran");
    const notEnabled = await configFrom({
      envoy: { url: "http://listener.internal.example:9020", token: FILE_TOKEN },
    });
    expect(
      envoyAsToken(
        await envoySettings({ ENVOY_NATS_URL: "nats://nats.internal.example:4222" }, notEnabled)
      )
    ).toMatchObject({
      enabled: true,
      url: "http://listener.internal.example:9020",
      token: FILE_TOKEN,
    });
    const noServers = await configFrom({
      envoy: { enabled: true, natsSeed: `!touch ${shellQuote(ran)}; echo SU` },
    });
    expect(await envoySettings({ PATH: process.env["PATH"] }, noServers)).toMatchObject({
      enabled: true,
      inbound: {
        off: `${NO_NATIVE_SERVER}; ${noServers.path}: envoy.natsSeed signs in to no server of that path, so it is not read`,
      },
    });
    expect(existsSync(ran)).toBe(false);
  });

  test("an unusable ENVOY_TOKEN_FILE is an error naming it, never a fallback", async () => {
    const config = await configFrom({ envoy: listener });
    const dir = tempDir();
    const missing = path.join(dir, "missing");
    const blank = secretFile(" \n");
    const plainToken = fixtureSecret("envoy");
    const cases: [Record<string, string>, string, string][] = [
      [
        { ENVOY_TOKEN_FILE: missing, ENVOY_TOKEN: plainToken },
        "ENVOY_TOKEN_FILE names a file that could not be read (ENOENT)",
        dir,
      ],
      [
        { ENVOY_TOKEN_FILE: blank },
        "ENVOY_TOKEN_FILE names a file that is empty",
        path.dirname(blank),
      ],
    ];
    for (const [env, message, pointerDir] of cases) {
      const settings = await envoySettings(env, config);
      expect(settings).toMatchObject({ enabled: false, notice: null });
      if (settings.enabled) throw new Error(`accepted ${JSON.stringify(env)}`);
      expect(settings.error).toContain(message);
      expect(settings.error).not.toContain(plainToken);
      expect(settings.error).not.toContain(pointerDir);
    }
  });

  test("refuses ENVOY_URL at another origin than the file's listener when the token is the file's", async () => {
    const config = await configFrom({ envoy: listener });
    expect(
      await envoySettings({ ENVOY_URL: "http://other.internal.example:9020" }, config)
    ).toEqual({
      enabled: false,
      notice: null,
      error: `ENVOY_URL names http://other.internal.example:9020, but ${config.path}'s envoy.token is for http://listener.internal.example:9020; set ENVOY_TOKEN or ENVOY_TOKEN_FILE for it`,
    });
    expect(
      envoyAsToken(
        await envoySettings({ ENVOY_URL: "http://listener.internal.example:9020/v1" }, config)
      )
    ).toMatchObject({
      enabled: true,
      url: "http://listener.internal.example:9020/v1",
      token: FILE_TOKEN,
    });
    for (const url of [
      "https://listener.internal.example:9020",
      "http://listener.internal.example:9021",
      "http://listener.internal.example",
    ]) {
      expect(await envoySettings({ ENVOY_URL: url }, config)).toMatchObject({ enabled: false });
    }
  });

  test("a file's token with no listener of its own goes only to the default listener", async () => {
    const bare = await configFrom({ envoy: { enabled: true, token: FILE_TOKEN } });
    expect(await envoySettings({ ENVOY_URL: "http://other.internal.example:9020" }, bare)).toEqual({
      enabled: false,
      notice: null,
      error: `ENVOY_URL names http://other.internal.example:9020, but ${bare.path}'s envoy.token is for http://127.0.0.1:9020; set ENVOY_TOKEN or ENVOY_TOKEN_FILE for it`,
    });
    expect(
      envoyAsToken(await envoySettings({ ENVOY_URL: "http://127.0.0.1:9020/v1" }, bare))
    ).toMatchObject({
      enabled: true,
      token: FILE_TOKEN,
    });
  });
});

describe("heartbeatRetryDelayMs", () => {
  // If this test fails because it is brittle, delete it.
  test("spans the retry window and never leaves it", () => {
    expect(heartbeatRetryDelayMs(() => 0)).toBe(HEARTBEAT_RETRY_MIN_MS);
    expect(heartbeatRetryDelayMs(() => 1)).toBe(HEARTBEAT_RETRY_MAX_MS);
    expect(heartbeatRetryDelayMs(() => 0.5)).toBe(
      (HEARTBEAT_RETRY_MIN_MS + HEARTBEAT_RETRY_MAX_MS) / 2
    );
  });

  // If this test fails because it is brittle, delete it.
  test("draws afresh each call, so failing sessions come back spread out", () => {
    const drawn = new Set(Array.from({ length: 50 }, () => heartbeatRetryDelayMs()));
    for (const delay of drawn) {
      expect(delay).toBeGreaterThanOrEqual(HEARTBEAT_RETRY_MIN_MS);
      expect(delay).toBeLessThanOrEqual(HEARTBEAT_RETRY_MAX_MS);
    }
    expect(drawn.size).toBeGreaterThan(1);
  });
});

describe("which inbound a session takes", () => {
  const pod = (): EnvoyEnvironment => {
    const dir = tempDir();
    const tokenFile = path.join(dir, "token");
    writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`);
    return {
      HOME: dir,
      ENVOY_URL: "https://envoy.example",
      AGENT_SECRETS_URL: "https://secrets.example",
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    };
  };

  const NATIVE = "nats://native.internal.example:4222";
  const inboundOf = async (env: EnvoyEnvironment, file: object = {}) => {
    const config = await configFrom({ envoy: file });
    const settings = await envoySettings({ ...pod(), ...env }, config, { session: "ses_a" });
    if (!settings.enabled) throw new Error(`Envoy is off: ${settings.error ?? settings.notice}`);
    return { inbound: settings.inbound, path: config.path };
  };

  test("the native path opens on the servers that the variable or the file names, and never on another list's", async () => {
    const broker = { NATS_AUTH: "broker" };
    expect((await inboundOf({ ...broker, ENVOY_NATIVE_NATS_URL: NATIVE })).inbound).toEqual({
      servers: { urls: [NATIVE], setting: "ENVOY_NATIVE_NATS_URL" },
    });
    const named = await inboundOf({}, { natsAuth: "broker", nativeNatsUrls: [NATIVE] });
    expect(named.inbound).toEqual({
      servers: { urls: [NATIVE], setting: `envoy.nativeNatsUrls in ${named.path}` },
    });
    expect((await inboundOf({ ...broker, ENVOY_NATS_URL: NATIVE })).inbound).toEqual({
      off: NO_NATIVE_SERVER,
    });
  });

  test("the native path is open only to a session that trades a broker token of its own", async () => {
    const offFor = async (env: EnvoyEnvironment) => {
      const { inbound } = await inboundOf({ ENVOY_NATIVE_NATS_URL: NATIVE, ...env });
      return "off" in inbound ? inbound.off : "open";
    };
    expect(await offFor({ NATS_AUTH: "broker" })).toBe("open");
    expect(await offFor({})).toContain("only a session that signs in through the broker");
    expect(await offFor({ NATS_AUTH: "none" })).toContain("NATS_AUTH is not broker");
    expect(await offFor({ NATS_AUTH: "broker", AGENT_SECRETS_URL: undefined })).toContain(
      "NATS_AUTH is broker, but"
    );
    expect(
      await offFor({
        NATS_AUTH: "broker",
        AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
        CIPHER_TOKEN_FILE: path.join(tempDir(), "session-token"),
      })
    ).toContain("comes from a file");
  });

  test("a file that asks for the broker's token gives it to no server that the file does not name", async () => {
    const file = { natsAuth: "broker", nativeNatsUrls: [NATIVE] };
    const other = "nats://other.internal.example:4222";
    const { inbound, path: config } = await inboundOf({ ENVOY_NATIVE_NATS_URL: other }, file);
    expect(inbound).toEqual({
      off: `ENVOY_NATIVE_NATS_URL names other servers than ${config}'s envoy.nativeNatsUrls; set NATS_AUTH=broker for them`,
    });
    expect((await inboundOf({ ENVOY_NATIVE_NATS_URL: NATIVE }, file)).inbound).toHaveProperty(
      "servers"
    );
  });

  test("off is a choice that wins over the servers, listener is no choice any more, and the variable wins over the file", async () => {
    const native = { NATS_AUTH: "broker", ENVOY_NATIVE_NATS_URL: NATIVE };
    expect((await inboundOf({ ...native, ENVOY_INBOUND: "off" })).inbound).toMatchObject({
      chosen: true,
    });
    expect((await inboundOf(native, { inbound: "off" })).inbound).toMatchObject({ chosen: true });
    expect(
      (await inboundOf({ ...native, ENVOY_INBOUND: "nats" }, { inbound: "off" })).inbound
    ).toHaveProperty("servers");
    for (const value of ["listener", "telepathy"]) {
      expect((await inboundOf({ ...native, ENVOY_INBOUND: value })).inbound).toEqual({
        off: "ENVOY_INBOUND is neither nats nor off",
      });
    }
  });

  test("a caller that names no session receives nothing, and is told that it names none", async () => {
    const config = await configFrom({ envoy: {} });
    const env = { ...pod(), NATS_AUTH: "broker", ENVOY_NATIVE_NATS_URL: NATIVE };
    expect(await envoySettings(env, config)).toMatchObject({
      enabled: true,
      inbound: { noSessionNamed: true },
    });
  });
});
