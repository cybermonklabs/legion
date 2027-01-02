import { describe, expect, jest, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type DispatchConfigResolution, dispatchSettings } from "../dispatch-config";
import { type EnvoyConfig, readEnvoyConfig } from "../envoy-config";
import {
  type EnvoyEnvironment,
  type EnvoySettings,
  envoySettings,
  HEARTBEAT_RETRY_MAX_MS,
  HEARTBEAT_RETRY_MIN_MS,
  heartbeatRetryDelayMs,
  pathServers,
  unreachedRetryDelayMs,
} from "../envoy-settings";
import { sessionSettings } from "../session-settings";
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
  natsUrls: ["nats://nats.internal.example:4222"],
  token: FILE_TOKEN,
  natsSeed: "SUFILESEED",
};

describe("envoySettings", () => {
  test("takes url, natsUrls, token and natsSeed from the file", async () => {
    const config = await configFrom({ envoy: listener });
    expect(envoyAsToken(await envoySettings({}, config))).toEqual({
      enabled: true,
      url: "http://listener.internal.example:9020",
      token: FILE_TOKEN,
      inbound: {
        natsUrls: ["nats://nats.internal.example:4222"],
        natsServersSetting: `envoy.natsUrls in ${config.path}`,
        natsCredential: {
          kind: "seed",
          seed: { value: "SUFILESEED", source: `envoy.natsSeed in ${config.path}` },
        },
      },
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
            ENVOY_NATS_URL: "nats://one.internal.example:4222, nats://two.internal.example:4222",
            ENVOY_TOKEN: ENVIRONMENT_TOKEN,
            NATS_NKEY_SEED: " SUENVSEED ",
            ENVOY_HEARTBEAT_MS: "10",
          },
          config
        )
      )
    ).toEqual({
      enabled: true,
      url: "http://other-listener.internal.example:9020",
      token: ENVIRONMENT_TOKEN,
      inbound: {
        natsUrls: ["nats://one.internal.example:4222", "nats://two.internal.example:4222"],
        natsServersSetting: "ENVOY_NATS_URL",
        natsCredential: { kind: "seed", seed: { value: "SUENVSEED", source: "NATS_NKEY_SEED" } },
      },
      heartbeatMs: 25,
      tmuxPlaceCacheMs: 30_000,
      passDeadlineMs: 30_000,
      passDeadlineRaisedFrom: undefined,
    });

    const tokenFile = secretFile(`  ${POINTER_TOKEN}\n`);
    const seedFile = secretFile("\nSUPOINTERSEED\n");
    const pointers = await envoySettings(
      {
        ENVOY_TOKEN: ENVIRONMENT_TOKEN,
        ENVOY_TOKEN_FILE: tokenFile,
        NATS_NKEY_SEED: "SUENVSEED",
        NATS_NKEY_SEED_FILE: seedFile,
      },
      config
    );
    expect(envoyAsToken(pointers)).toMatchObject({
      enabled: true,
      token: POINTER_TOKEN,
      inbound: {
        natsCredential: {
          kind: "seed",
          seed: { value: "SUPOINTERSEED", source: "the file NATS_NKEY_SEED_FILE names" },
        },
      },
    });
  });

  test("the native path has servers of its own, in the form of the relay's, and takes none of the relay's", async () => {
    const relay = ["nats://relay.internal.example:4222"];
    const serversIn = async (file: object, env: EnvoyEnvironment) => {
      const config = await configFrom({ envoy: file });
      const settings = await envoySettings(env, config);
      const inbound = settings.enabled ? settings.inbound : undefined;
      if (inbound === undefined || !("natsUrls" in inbound)) throw new Error("no relay server");
      const { natsUrls, nativeServers } = inbound;
      const source = nativeServers?.setting.replace(config.path, "the file");
      return { relay: natsUrls, native: nativeServers?.urls, source };
    };
    const both = { natsUrls: relay, nativeNatsUrls: [" wss://native.internal.example "] };
    const fromFile = {
      relay,
      native: ["wss://native.internal.example"],
      source: "envoy.nativeNatsUrls in the file",
    };
    expect(await serversIn(both, {})).toEqual(fromFile);
    expect(await serversIn(both, { ENVOY_NATIVE_NATS_URL: " , " })).toEqual(fromFile);
    expect(await serversIn(both, { ENVOY_NATS_URL: "nats://other.internal.example" })).toEqual({
      ...fromFile,
      relay: ["nats://other.internal.example"],
    });
    const ENVOY_NATIVE_NATS_URL = " wss://one.internal.example, ,wss://two.internal.example:8443";
    expect(await serversIn(both, { ENVOY_NATIVE_NATS_URL })).toEqual({
      relay,
      native: ["wss://one.internal.example", "wss://two.internal.example:8443"],
      source: "ENVOY_NATIVE_NATS_URL",
    });
    expect((await serversIn({ natsUrls: relay }, {})).native).toBeUndefined();
  });

  test("a server for the native path alone turns Envoy on, and gives the relay none", async () => {
    const config = await configFrom({ envoy: {} });
    expect((await envoySettings({}, config)).enabled).toBe(false);
    const env = { ENVOY_NATIVE_NATS_URL: "wss://native.internal.example" };
    expect(await envoySettings(env, config)).toMatchObject({
      enabled: true,
      inbound: { off: expect.stringContaining("ENVOY_NATS_URL") },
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
      inbound: {
        natsUrls: ["nats://nats.internal.example:4222"],
        natsServersSetting: "ENVOY_NATS_URL",
        natsCredential: { kind: "none" },
      },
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
  test("an empty ENVOY_* variable reads as unset; an empty seed variable is refused, inbound alone", async () => {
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
    for (const [env, refusal] of [
      [{ NATS_NKEY_SEED_FILE: "" }, "NATS_NKEY_SEED_FILE is set but empty"],
      [{ NATS_NKEY_SEED: "" }, "NATS_NKEY_SEED is set but empty"],
    ] as const) {
      expect(envoyAsToken(await envoySettings(env, config))).toEqual({
        ...fromFile,
        inbound: { off: refusal },
      });
    }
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
      inbound: { off: "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)" },
    });
    expect(existsSync(ran)).toBe(false);
  });

  test("nats: false resolves no NATS server and no seed", async () => {
    const home = tempDir();
    const ran = path.join(home, "ran");
    const config = await configFrom({
      envoy: { ...listener, natsSeed: `!touch ${shellQuote(ran)}; exit 1` },
    });
    for (const env of [
      { PATH: process.env["PATH"] },
      { PATH: process.env["PATH"], NATS_NKEY_SEED_FILE: path.join(home, "missing") },
      { PATH: process.env["PATH"], ENVOY_NATS_URL: "nats://elsewhere.internal.example:4222" },
    ]) {
      expect(envoyAsToken(await envoySettings(env, config, { nats: false }))).toEqual({
        enabled: true,
        url: "http://listener.internal.example:9020",
        token: FILE_TOKEN,
        inbound: { off: "this session opens no NATS connection" },
        heartbeatMs: 90_000,
        tmuxPlaceCacheMs: 30_000,
        passDeadlineMs: 90_000,
        passDeadlineRaisedFrom: undefined,
      });
    }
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

  test("an unusable seed pointer turns off inbound messages alone, naming it, never a fallback", async () => {
    const config = await configFrom({ envoy: listener });
    const missing = path.join(tempDir(), "missing");
    for (const [env, message] of [
      [
        { NATS_NKEY_SEED_FILE: missing, NATS_NKEY_SEED: "SUENVSEED" },
        "NATS_NKEY_SEED_FILE names a file that could not be read (ENOENT)",
      ],
      [{ NATS_NKEY_SEED: "  " }, "NATS_NKEY_SEED is set but empty"],
    ] as const) {
      const settings = await envoySettings(env, config);
      expect(envoyAsToken(settings)).toMatchObject({
        enabled: true,
        url: "http://listener.internal.example:9020",
        token: FILE_TOKEN,
      });
      if (!settings.enabled || !("off" in settings.inbound)) {
        throw new Error(`refused ${JSON.stringify(env)}, or took its seed`);
      }
      expect(settings.inbound.off).toContain(message);
      expect(settings.inbound.off).not.toContain("SUENVSEED");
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

describe("the NATS seed in envoy.json", () => {
  const fileServers = ["nats://one.internal.example:4222", "nats://two.internal.example:4222"];

  test("a lone file's seed goes with its own servers, trimmed as read", async () => {
    const config = await configFrom({
      envoy: {
        enabled: true,
        natsUrls: ["nats://one.internal.example:4222 "],
        natsSeed: "SUFILESEED",
      },
    });
    expect(await envoySettings({}, config)).toMatchObject({
      enabled: true,
      inbound: {
        natsUrls: ["nats://one.internal.example:4222"],
        natsServersSetting: `envoy.natsUrls in ${config.path}`,
        natsCredential: {
          kind: "seed",
          seed: { value: "SUFILESEED", source: `envoy.natsSeed in ${config.path}` },
        },
      },
    });
  });

  test("goes with ENVOY_NATS_URL only when it names the file's servers, and its command does not run otherwise", async () => {
    const home = tempDir();
    const runs = path.join(home, "runs");
    const config = await configFrom({
      envoy: {
        enabled: true,
        url: "http://listener.internal.example:9020",
        token: FILE_TOKEN,
        natsUrls: fileServers,
        natsSeed: `!echo run >> ${shellQuote(runs)}; echo SUSEED`,
      },
    });
    const other = {
      PATH: process.env["PATH"],
      ENVOY_NATS_URL: "nats://elsewhere.internal.example:4222",
    };
    expect(envoyAsToken(await envoySettings(other, config))).toEqual({
      enabled: true,
      url: "http://listener.internal.example:9020",
      token: FILE_TOKEN,
      inbound: {
        off: `ENVOY_NATS_URL names other servers than ${config.path}'s envoy.natsUrls; set NATS_NKEY_SEED_FILE for them`,
      },
      heartbeatMs: 90_000,
      tmuxPlaceCacheMs: 30_000,
      passDeadlineMs: 90_000,
      passDeadlineRaisedFrom: undefined,
    });
    expect(existsSync(runs)).toBe(false);
    for (const mixed of [
      "nats://one.internal.example:4222,nats://elsewhere.internal.example:4222",
      "nats://one.internal.example:4222,nats://two.internal.example:4222,nats://elsewhere.internal.example:4222",
    ]) {
      expect(
        await envoySettings({ PATH: process.env["PATH"], ENVOY_NATS_URL: mixed }, config)
      ).toMatchObject({ enabled: true, inbound: { off: expect.any(String) } });
    }
    expect(existsSync(runs)).toBe(false);

    const same = {
      PATH: process.env["PATH"],
      ENVOY_NATS_URL:
        " nats://two.internal.example:4222,nats://one.internal.example:4222, nats://two.internal.example:4222",
    };
    expect(await onHeldClock(() => envoySettings(same, config))).toMatchObject({
      enabled: true,
      inbound: {
        natsCredential: {
          kind: "seed",
          seed: { value: "SUSEED", source: `envoy.natsSeed in ${config.path}` },
        },
      },
    });
    expect(existsSync(runs)).toBe(true);
  });

  test("compares ENVOY_NATS_URL with the file's servers normalised", async () => {
    const config = await configFrom({
      envoy: { natsUrls: ["nats://one.internal.example:4222"], natsSeed: "SUFILESEED" },
    });
    for (const named of [
      "nats://one.internal.example:4222/",
      "NATS://One.Internal.Example:4222",
      "nats://one.internal.example",
    ]) {
      expect(await envoySettings({ ENVOY_NATS_URL: named }, config)).toMatchObject({
        enabled: true,
        inbound: { natsUrls: [named], natsCredential: { seed: { value: "SUFILESEED" } } },
      });
    }
    for (const other of ["nats://one.internal.example:4223", "tls://one.internal.example:4222"]) {
      expect(await envoySettings({ ENVOY_NATS_URL: other }, config)).toMatchObject({
        enabled: true,
        inbound: { off: expect.stringContaining("ENVOY_NATS_URL names other servers") },
      });
    }
  });

  test("binds a file seed to the WSS default port 443, not port 4222", async () => {
    const config = await configFrom({
      envoy: { natsUrls: ["wss://hub.internal.example"], natsSeed: "SUFILESEED" },
    });
    expect(
      await envoySettings({ ENVOY_NATS_URL: "wss://hub.internal.example:443/" }, config)
    ).toMatchObject({
      enabled: true,
      inbound: { natsCredential: { seed: { value: "SUFILESEED" } } },
    });
    expect(
      await envoySettings({ ENVOY_NATS_URL: "wss://hub.internal.example:4222" }, config)
    ).toMatchObject({
      enabled: true,
      inbound: { off: expect.stringContaining("ENVOY_NATS_URL names other servers") },
    });
  });

  test("a seed from the variables goes with whatever servers ENVOY_NATS_URL names", async () => {
    const config = await configFrom({
      envoy: { enabled: true, natsUrls: fileServers, natsSeed: "SUFILESEED" },
    });
    const seedFile = secretFile("SUPOINTERSEED\n");
    expect(
      await envoySettings(
        {
          ENVOY_NATS_URL: "nats://elsewhere.internal.example:4222",
          NATS_NKEY_SEED_FILE: seedFile,
        },
        config
      )
    ).toMatchObject({
      enabled: true,
      inbound: {
        natsUrls: ["nats://elsewhere.internal.example:4222"],
        natsServersSetting: "ENVOY_NATS_URL",
        natsCredential: {
          kind: "seed",
          seed: { value: "SUPOINTERSEED", source: "the file NATS_NKEY_SEED_FILE names" },
        },
      },
    });
  });

  test("a checkout's servers are not read, and a seed in the variables goes with the pane's servers", async () => {
    const userToken = fixtureSecret("user");
    const user = path.join(tempDir(), "envoy.json");
    writeFileSync(
      user,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: "https://dispatch.example", token: userToken },
        envoy: { enabled: true, natsUrls: fileServers },
      })
    );
    const cwd = tempDir();
    mkdirSync(path.join(cwd, ".envoy"));
    writeFileSync(
      path.join(cwd, ".envoy", "envoy.json"),
      JSON.stringify({ envoy: { natsUrls: ["nats://repo.internal.example:4222"] } })
    );
    const env = { HOME: tempDir(), NATS_NKEY_SEED: "SUENVSEED" };
    const config = await readEnvoyConfig(user, env, { cwd });
    expect(await envoySettings(env, config)).toMatchObject({
      enabled: true,
      inbound: {
        natsUrls: fileServers,
        natsCredential: { kind: "seed", seed: { value: "SUENVSEED", source: "NATS_NKEY_SEED" } },
      },
    });
    expect(dispatchAsToken(await dispatchSettings(env, config))).toEqual({
      enabled: true,
      url: "https://dispatch.example",
      token: userToken,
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

describe("unreachedRetryDelayMs", () => {
  test("waits from half to all of 1 s, doubling at each retry, and never past 15 s", () => {
    const waits = (draw: number) =>
      [0, 1, 2, 3, 4, 5, 40].map((retries) => unreachedRetryDelayMs(retries, () => draw));
    expect(waits(0)).toEqual([500, 1_000, 2_000, 4_000, 7_500, 7_500, 7_500]);
    expect(waits(1)).toEqual([1_000, 2_000, 4_000, 8_000, 15_000, 15_000, 15_000]);
    expect(waits(0.5)).toEqual([750, 1_500, 3_000, 6_000, 11_250, 11_250, 11_250]);
  });
});

async function settings(
  env: EnvoyEnvironment,
  file?: unknown,
  caller: { readonly session?: string } = { session: "ses_a" }
) {
  const configPath = path.join(tempDir(), "envoy.json");
  if (file !== undefined) writeFileSync(configPath, JSON.stringify(file));
  const resolved = await envoySettings(
    env,
    await readEnvoyConfig(configPath, env, { cwd: tempDir() }),
    caller
  );
  if (!resolved.enabled) throw new Error(`Envoy is off: ${resolved.error ?? resolved.notice}`);
  return { configPath, resolved };
}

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

  const resolve = async (env: EnvoyEnvironment, caller: { readonly nats?: boolean } = {}) =>
    envoySettings(
      env,
      await readEnvoyConfig(path.join(tempDir(), "envoy.json"), env, { cwd: tempDir() }),
      { ...caller, session: "ses_a" }
    );

  test("ENVOY_INBOUND=listener takes it through the relay socket on the broker credential", async () => {
    const { inbound } = (await settings({ ...pod(), ENVOY_INBOUND: "listener" })).resolved;
    if (!("relaySetting" in inbound))
      throw new Error(`no relay socket: ${JSON.stringify(inbound)}`);
    expect(inbound.relaySetting).toBe("ENVOY_INBOUND");
    expect(inbound.relayCredential.scheme).toBe("DPoP");
  });

  test("the native path is open only to a session that trades a broker token of its own", async () => {
    const env = { ...pod(), ENVOY_NATS_URL: "nats://nats.example:4222" };
    const serversFor = async (more: Readonly<Record<string, string>>) =>
      pathServers((await settings({ ...env, ...more })).resolved.inbound)?.relay.urls;
    expect(await serversFor({ NATS_AUTH: "broker" })).toEqual(["nats://nats.example:4222"]);
    expect(
      await serversFor({
        NATS_AUTH: "broker",
        AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
        CIPHER_TOKEN_FILE: path.join(tempDir(), "session-token"),
      })
    ).toBeUndefined();
    expect(await serversFor({})).toEqual(["nats://nats.example:4222"]);
    expect(await serversFor({ NATS_AUTH: "none" })).toBeUndefined();
    expect(await serversFor({ ENVOY_NATS_URL: "", ENVOY_INBOUND: "listener" })).toBeUndefined();
    expect(await serversFor({ ENVOY_NATS_URL: "" })).toBeUndefined();
  });

  test("a file that asks for the broker's token gives it to no other native server: that list alone is left out, and the start notice shows no address", async () => {
    const relay = ["nats://relay.internal.example:4222"];
    const native = ["wss://native.internal.example"];
    const startWith = async (named: string, nativeNatsUrls?: readonly string[]) => {
      const file = path.join(tempDir(), "envoy.json");
      const envoySection = { natsAuth: "broker", natsUrls: relay, nativeNatsUrls };
      writeFileSync(file, JSON.stringify({ envoy: envoySection }));
      const env = { ...pod(), ENVOY_NATIVE_NATS_URL: named };
      const options = { cwd: tempDir(), session: "ses_a" };
      const { envoy, notice } = await sessionSettings({ path: file, error: null }, env, options);
      const servers = envoy.enabled ? pathServers(envoy.inbound) : undefined;
      return { relay: servers?.relay.urls, native: servers?.native?.urls, notice: notice ?? "" };
    };
    const same = "wss://native.internal.example:443/";
    const alike = await startWith(same, native);
    expect(alike).toMatchObject({ relay, native: [same] });
    expect(alike.notice).not.toContain("ENVOY_NATIVE_NATS_URL");
    const secret = fixtureSecret("nats");
    for (const inFile of [native, undefined]) {
      const other = await startWith(`nats://${secret}@other.internal.example:4222`, inFile);
      expect(other).toMatchObject({ relay, native: undefined });
      expect(other.notice).toContain("ENVOY_NATIVE_NATS_URL");
      expect(other.notice).toContain("envoy.nativeNatsUrls");
      expect(other.notice).not.toContain(secret);
      expect(other.notice).not.toContain("other.internal.example");
    }
  });

  test("ENVOY_INBOUND=listener beside a server for the native path is refused naming both settings", async () => {
    const env = {
      ...pod(),
      ENVOY_INBOUND: "listener",
      ENVOY_NATIVE_NATS_URL: "wss://native.internal.example",
    };
    const { inbound } = (await settings(env)).resolved;
    const refusal = "off" in inbound ? inbound.off : "";
    for (const setting of ["ENVOY_INBOUND", "ENVOY_NATIVE_NATS_URL"]) {
      expect(refusal).toContain(setting);
    }
  });

  test("envoy.inbound listener in the file does too, and ENVOY_INBOUND=nats overrides it", async () => {
    const { configPath, resolved } = await settings(pod(), { envoy: { inbound: "listener" } });
    const fromFile = resolved.inbound;
    expect("relaySetting" in fromFile && fromFile.relaySetting).toBe(
      `envoy.inbound in ${configPath}`
    );
    expect(
      (await settings({ ...pod(), ENVOY_INBOUND: "nats" }, { envoy: { inbound: "listener" } }))
        .resolved.inbound
    ).toEqual({
      off: "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("ENVOY_INBOUND=listener beside ENVOY_NATS_URL is refused naming both", async () => {
    const env = {
      ...pod(),
      ENVOY_INBOUND: "listener",
      ENVOY_NATS_URL: "nats://nats.internal.example:4222",
    };
    expect((await settings(env)).resolved.inbound).toEqual({
      off: "ENVOY_INBOUND is listener, and ENVOY_NATS_URL names NATS servers: set one of the two",
    });
    const { configPath, resolved } = await settings(pod(), {
      envoy: { inbound: "listener", natsUrls: ["nats://nats.internal.example:4222"] },
    });
    const fromFile = resolved.inbound;
    expect("off" in fromFile && fromFile.off).toBe(
      `envoy.inbound in ${configPath} is listener, and envoy.natsUrls in ${configPath} names NATS servers: set one of the two`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("ENVOY_INBOUND=listener with a bearer or no broker route is refused naming why", async () => {
    const bearer = await settings({ ...pod(), ENVOY_INBOUND: "listener", ENVOY_TOKEN: "bearer-1" });
    expect(bearer.resolved.inbound).toEqual({
      off: "ENVOY_INBOUND is listener, but the listener's credential is a bearer (ENVOY_TOKEN, ENVOY_TOKEN_FILE or envoy.token), and the relay socket admits only the session's broker token",
    });
    const noRoute = await settings({ ...pod(), ENVOY_INBOUND: "listener", AGENT_SECRETS_URL: "" });
    expect(noRoute.resolved.inbound).toEqual({
      off: "ENVOY_INBOUND is listener, but AGENT_SECRETS_URL names no secrets broker to trade it at",
    });
  });

  test("ENVOY_INBOUND=listener for a caller that names no session is refused naming it", async () => {
    expect(
      (await settings({ ...pod(), ENVOY_INBOUND: "listener" }, undefined, {})).resolved.inbound
    ).toEqual({
      off: "ENVOY_INBOUND is listener, but this process names no session for its relay socket's token",
      noSessionNamed: true,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("ENVOY_INBOUND=listener with a plain http listener off this machine turns Envoy off, its tools too; on this machine it is taken, and a session not set to listener keeps it", async () => {
    expect(
      await resolve({ ...pod(), ENVOY_INBOUND: "listener", ENVOY_URL: "http://envoy.example:9020" })
    ).toEqual({
      enabled: false,
      notice: null,
      error:
        "ENVOY_INBOUND is listener, but the listener's address is plain http to envoy.example, which is not this machine, so the session's token would cross the network unencrypted; use an https address",
    });
    for (const url of ["http://127.0.0.1:9020", "http://localhost:9020", "http://[::1]:9020"]) {
      const { resolved } = await settings({ ...pod(), ENVOY_INBOUND: "listener", ENVOY_URL: url });
      expect({ url, relay: "relaySetting" in resolved.inbound }).toEqual({ url, relay: true });
    }
    const nats = await resolve({
      ...pod(),
      ENVOY_URL: "http://envoy-listener.example:9020",
      ENVOY_NATS_URL: "nats://nats.internal.example:4222",
    });
    expect({
      enabled: nats.enabled,
      credential: nats.enabled ? nats.credential?.scheme : undefined,
    }).toEqual({ enabled: true, credential: "DPoP" });
  });

  test("ENVOY_INBOUND=listener beside a NATS server, with a plain http listener off this machine, turns Envoy off naming the conflict first, for every caller, before any token command", async () => {
    const env = {
      ...pod(),
      ENVOY_INBOUND: "listener",
      ENVOY_NATS_URL: "nats://nats.internal.example:4222",
      ENVOY_URL: "http://envoy.example:9020",
    };
    const off = {
      enabled: false as const,
      notice: null,
      error:
        "ENVOY_INBOUND is listener, and ENVOY_NATS_URL names NATS servers: set one of the two. And the listener's address is plain http to envoy.example, which is not this machine, so the session's token would cross the network unencrypted; use an https address",
    };
    expect(await resolve(env)).toEqual(off);
    expect(await resolve(env, { nats: false })).toEqual(off);
    const { ENVOY_INBOUND: _listener, ...notListener } = env;
    expect((await resolve(notListener)).enabled).toBe(true);

    const runs = path.join(tempDir(), "runs");
    const config = await configFrom({
      envoy: {
        enabled: true,
        url: "http://envoy.example:9020",
        inbound: "listener",
        natsUrls: ["nats://nats.internal.example:4222"],
        token: `!echo run >> ${shellQuote(runs)}; echo ${FILE_TOKEN}`,
      },
    });
    const fromFile = await envoySettings({ PATH: process.env["PATH"] }, config, {
      nats: false,
      session: "ses_a",
    });
    expect(fromFile.enabled).toBe(false);
    expect("error" in fromFile ? fromFile.error : undefined).toStartWith(
      `envoy.inbound in ${config.path} is listener, and envoy.natsUrls in ${config.path} names NATS servers: set one of the two. And the listener's address is plain http to envoy.example`
    );
    expect(existsSync(runs)).toBe(false);
  });

  test("ENVOY_INBOUND=listener with a plain http listener off this machine turns Envoy off for a caller that opens no inbound connection too", async () => {
    expect(
      await resolve(
        { ...pod(), ENVOY_INBOUND: "listener", ENVOY_URL: "http://envoy.example:9020" },
        { nats: false }
      )
    ).toEqual({
      enabled: false,
      notice: null,
      error:
        "ENVOY_INBOUND is listener, but the listener's address is plain http to envoy.example, which is not this machine, so the session's token would cross the network unencrypted; use an https address",
    });
    const local = await resolve(
      { ...pod(), ENVOY_INBOUND: "listener", ENVOY_URL: "http://127.0.0.1:9020" },
      { nats: false }
    );
    expect({
      enabled: local.enabled,
      credential: local.enabled ? local.credential?.scheme : undefined,
    }).toEqual({ enabled: true, credential: "DPoP" });
  });

  test("ENVOY_INBOUND=listener with a plain http listener off this machine runs no token command of the file's", async () => {
    const home = tempDir();
    const runs = path.join(home, "runs");
    const withListener = async (url: string) =>
      configFrom({
        envoy: {
          enabled: true,
          url,
          inbound: "listener",
          token: `!echo run >> ${shellQuote(runs)}; echo ${FILE_TOKEN}`,
        },
      });
    expect(
      await envoySettings(
        { PATH: process.env["PATH"] },
        await withListener("http://envoy.example:9020"),
        {
          nats: false,
          session: "ses_a",
        }
      )
    ).toMatchObject({ enabled: false });
    expect(existsSync(runs)).toBe(false);
    const local = await withListener("http://127.0.0.1:9020");
    await onHeldClock(() =>
      envoySettings({ PATH: process.env["PATH"] }, local, { nats: false, session: "ses_a" })
    );
    expect(existsSync(runs)).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("another value is refused naming the setting and its three values, not the value", async () => {
    expect((await settings({ ...pod(), ENVOY_INBOUND: "Listener" })).resolved.inbound).toEqual({
      off: "ENVOY_INBOUND is none of nats, listener and off",
    });
  });

  test("ENVOY_INBOUND=off is a choice that wins over the servers and the file, and keeps the servers for the live view", async () => {
    const { inbound } = (
      await settings(
        { ...pod(), ENVOY_INBOUND: "off", ENVOY_NATS_URL: "nats://nats.internal.example:4222" },
        { envoy: { inbound: "nats" } }
      )
    ).resolved;
    expect(inbound).toMatchObject({
      off: "ENVOY_INBOUND is off: Envoy's program beside the agent receives them",
      chosen: true,
      view: {
        natsUrls: ["nats://nats.internal.example:4222"],
        natsServersSetting: "ENVOY_NATS_URL",
      },
    });
  });

  test("envoy.inbound off in the file is a choice too, also without a NATS server", async () => {
    const { inbound } = (await settings(pod(), { envoy: { inbound: "off" } })).resolved;
    expect(inbound).toMatchObject({
      off: expect.stringMatching(/^envoy\.inbound in .* is off: /),
      chosen: true,
      view: { off: "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)" },
    });
  });

  test("ENVOY_INBOUND=nats is what an unset one is", async () => {
    const env = { ...pod(), ENVOY_NATS_URL: "nats://nats.internal.example:4222" };
    for (const choice of [undefined, "", "nats"]) {
      const { inbound } = (await settings({ ...env, ENVOY_INBOUND: choice })).resolved;
      expect(inbound).toMatchObject({
        natsUrls: [env.ENVOY_NATS_URL],
        natsServersSetting: "ENVOY_NATS_URL",
        natsCredential: { kind: "broker" },
      });
    }
  });

  test("the start notice says the relay socket carries no live view", async () => {
    const env = { ...pod(), ENVOY_INBOUND: "listener" };
    const file = path.join(tempDir(), "envoy.json");
    const { notice } = await sessionSettings({ path: file, error: null }, env, {
      cwd: tempDir(),
      session: "ses_a",
    });
    expect(notice).toContain(
      "Envoy's inbound messages come through the listener's relay socket (ENVOY_INBOUND is listener), which carries no live view: the Agents page shows nothing of this session"
    );
  });
});
