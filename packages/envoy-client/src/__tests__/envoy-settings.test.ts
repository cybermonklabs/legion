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
} from "../envoy-settings";
import { sessionSettings } from "../session-settings";

// The rows wait on files, processes or local servers, which a loaded machine slows. Their bound
// is a hang guard, not a verdict, for every row of this file that states none of its own.
setDefaultTimeout(HANG_GUARD_MS);

/** Envoy as these tests compare it: an enabled resolution's credential flattened to the bearer
 * it presents, so a comparison names the token a request would carry rather than the object that
 * carries it. */
function envoyAsToken(settings: EnvoySettings) {
  if (!settings.enabled) return settings;
  const { credential, ...rest } = settings;
  return { ...rest, token: credential?.secret() };
}

/** Dispatch the same way (`envoyAsToken`). */
function dispatchAsToken(resolution: DispatchConfigResolution) {
  if (!resolution.enabled) return resolution;
  const { credential, ...rest } = resolution;
  return { ...rest, token: credential.secret() };
}

/** The error a read failed with, or a test failure naming what it read instead. */
function errorOf(config: EnvoyConfig): string {
  if (config.kind !== "failed") throw new Error(`read ${config.path} without an error`);
  return config.error;
}

const tempDir = temporaryDirectories("envoy-settings");

const AGENT_TOKEN = `dsp_${"a".repeat(43)}`;

/** The listener's bearer ENVOY_TOKEN hands a session. */
const ENVIRONMENT_TOKEN = fixtureSecret("envoy");
/** The listener's bearer an envoy.json's `envoy.token` names. */
const FILE_TOKEN = fixtureSecret("file");
/** The listener's bearer an ENVOY_TOKEN_FILE holds. */
const POINTER_TOKEN = fixtureSecret("pointer");
function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/** What `read` resolves to on a held clock, for a read that must run a `!` command to its end: the
 * command runs in real time, and its 10 s bound is a timer the held clock never reaches, so a
 * loaded machine cannot end the command before it runs. The file's guard still ends a hang. */
async function onHeldClock<T>(read: () => Promise<T>): Promise<T> {
  jest.useFakeTimers();
  try {
    return await read();
  } finally {
    jest.useRealTimers();
  }
}

/** The configuration read from a file holding `contents`, with no checkout file beside it. */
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

  // A deadline shorter than the refresh interval abandons every pass before the next tick, so the
  // heartbeat's `healing` latch is false at every tick and the registration backstop that runs
  // under it never fires: a pane wedged before `registerSession` would never register at all.
  test("an ENVOY_PASS_DEADLINE_MS below the heartbeat is raised to the heartbeat", async () => {
    const config = await configFrom({ envoy: listener });
    expect(await envoySettings({ ENVOY_PASS_DEADLINE_MS: "7500" }, config)).toMatchObject({
      heartbeatMs: 90_000,
      passDeadlineMs: 90_000,
    });
    // The 25 ms interval floor cannot shorten it below the heartbeat either.
    expect(
      await envoySettings({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "10" }, config)
    ).toMatchObject({ heartbeatMs: 5000, passDeadlineMs: 5000 });
  });

  // A deadline longer than the heartbeat is the caller's to name: a pass that legitimately takes
  // longer than one refresh interval — a slow listener, a NATS dial — must not be abandoned at the
  // interval, or no pass ever finishes.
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

  test("an unusable ENVOY_PASS_DEADLINE_MS falls back to the resolved heartbeat's deadline", async () => {
    const config = await configFrom({ envoy: listener });
    for (const value of ["soon", "0", "-5000"]) {
      expect(
        await envoySettings({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: value }, config)
      ).toMatchObject({ heartbeatMs: 5000, passDeadlineMs: 30_000 });
    }
    // A pane given a long heartbeat gets a deadline at least that long.
    expect(await envoySettings({ ENVOY_HEARTBEAT_MS: "45000" }, config)).toMatchObject({
      heartbeatMs: 45_000,
      passDeadlineMs: 45_000,
    });
  });

  // The raise is the resolver's own decision, so the resolver is where it is recorded: the start
  // notice reads this field rather than testing ENVOY_PASS_DEADLINE_MS a second time
  // (`startNotice`, session-settings.ts), and the two cannot drift apart.
  test("a raised ENVOY_PASS_DEADLINE_MS is reported, and nothing else is", async () => {
    const config = await configFrom({ envoy: listener });
    const raisedFrom = async (env: EnvoyEnvironment): Promise<number | undefined> => {
      const settings = await envoySettings(env, config);
      if (!settings.enabled) throw new Error(`Envoy is off: ${settings.notice ?? settings.error}`);
      return settings.passDeadlineRaisedFrom;
    };
    // Raised: the value the variable named, as written, not the deadline in force.
    expect(await raisedFrom({ ENVOY_PASS_DEADLINE_MS: "7500" })).toBe(7500);
    expect(await raisedFrom({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "1500" })).toBe(
      1500
    );
    // Used as given, at the interval or above it: nothing was raised.
    expect(
      await raisedFrom({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: "5000" })
    ).toBeUndefined();
    expect(await raisedFrom({ ENVOY_PASS_DEADLINE_MS: "120000" })).toBeUndefined();
    // Unusable, so the fallback applies: no deadline of the operator's was overridden.
    for (const value of ["soon", "0", "-5000", ""]) {
      expect(
        await raisedFrom({ ENVOY_HEARTBEAT_MS: "5000", ENVOY_PASS_DEADLINE_MS: value })
      ).toBeUndefined();
    }
    expect(await raisedFrom({})).toBeUndefined();
  });

  // A delay past 2_147_483_647 ms overflows the host timer's 32-bit field and fires *at once*, so
  // an unclamped value turns each setting into its opposite with nothing logged: a heartbeat that
  // ticks continuously instead of hourly, and a pass deadline that abandons every pass the moment
  // it is queued.
  test("a heartbeat or pass deadline past the timer's ceiling is clamped to it", async () => {
    const config = await configFrom({ envoy: listener });
    for (const value of ["2147483648", "99999999999"]) {
      expect(await envoySettings({ ENVOY_HEARTBEAT_MS: value }, config)).toMatchObject({
        heartbeatMs: 2_147_483_647,
        // The deadline is never shorter than the heartbeat, so it cannot escape over the ceiling
        // by that route either.
        passDeadlineMs: 2_147_483_647,
      });
      expect(await envoySettings({ ENVOY_PASS_DEADLINE_MS: value }, config)).toMatchObject({
        heartbeatMs: 90_000,
        passDeadlineMs: 2_147_483_647,
      });
    }
  });

  // The ceiling is the largest delay a timer takes as asked, so a value just under it is a
  // legitimate configuration and must come back untouched: clamping low would shorten a deadline
  // its caller chose and abandon passes that were meant to run on.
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

  // The cache spares a shared tmux server one call per session per event; a test that shortens
  // the heartbeat shortens this with it, so it is held to the same bounds the heartbeat is.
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

  test("no envoy section and no variables is off, as a missing ENVOY_NATS_URL is", async () => {
    const config = await configFrom({ dispatch: { enabled: false } });
    const settings = await envoySettings({}, config);
    expect(settings.enabled).toBe(false);
    expect(settings).toMatchObject({ error: null });

    // The variables alone still name an Envoy: how a Legion pane gets the one its daemon names.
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

  test("an invalid file is off with its error", async () => {
    const config = await configFrom({ envoy: { enabled: true, bogus: 1 } });
    expect(await envoySettings({}, config)).toEqual({
      enabled: false,
      notice: null,
      error: errorOf(config),
    });
    expect(errorOf(config)).toContain("envoy.bogus");
  });

  // An empty variable reads as unset everywhere, as a launcher that writes `X=` means; the two
  // seed variables alone refuse it, since a set seed is authoritative. A seed is for NATS alone, so
  // its refusal turns off inbound messages and leaves the listener on.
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
        ENVOY_TOKEN: "S3CRET\nnotes", // fixture-secret: bearerSource refuses its newline (sendable) before any holdSecret
      },
      config
    );
    expect(settings).toEqual({
      enabled: false,
      notice: null,
      error: "ENVOY_TOKEN holds whitespace or a control character",
    });
  });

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
    expect(await envoySettings({ PATH: process.env.PATH }, noServers)).toMatchObject({
      enabled: true,
      inbound: { off: "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)" },
    });
    expect(existsSync(ran)).toBe(false);
  });

  // A caller that opens no NATS connection (`nats: false`; `envoySettings` names which they are):
  // a seed it would never send must neither run a command nor turn its Envoy off.
  test("nats: false resolves no NATS server and no seed", async () => {
    const home = tempDir();
    const ran = path.join(home, "ran");
    const config = await configFrom({
      envoy: { ...listener, natsSeed: `!touch ${shellQuote(ran)}; exit 1` },
    });
    for (const env of [
      { PATH: process.env.PATH },
      { PATH: process.env.PATH, NATS_NKEY_SEED_FILE: path.join(home, "missing") },
      { PATH: process.env.PATH, ENVOY_NATS_URL: "nats://elsewhere.internal.example:4222" },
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
    // Each pointer with the directory it is in, which its error must not name.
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
    // An origin is scheme, host and port: each differs from the file's listener on its own.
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

// nkey sign-in sends a signature of the server's nonce, never the seed, but a server that is not the
// real one can relay the real server's nonce and replay the signature. A file's seed therefore goes
// only with the servers written in that same file.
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

  // A refused seed turns off inbound messages alone: the listener, its bearer and its tools stay.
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
      PATH: process.env.PATH,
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
    // A set holding one other server is other servers too, whether it replaces one of the file's
    // or adds to them.
    for (const mixed of [
      "nats://one.internal.example:4222,nats://elsewhere.internal.example:4222",
      "nats://one.internal.example:4222,nats://two.internal.example:4222,nats://elsewhere.internal.example:4222",
    ]) {
      expect(
        await envoySettings({ PATH: process.env.PATH, ENVOY_NATS_URL: mixed }, config)
      ).toMatchObject({ enabled: true, inbound: { off: expect.any(String) } });
    }
    expect(existsSync(runs)).toBe(false);

    const same = {
      PATH: process.env.PATH,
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

  // Two spellings of one server pair: scheme and host lower-cased, a trailing `/` dropped, and the
  // default port 4222 written when none is.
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

// Both plugins' heartbeats arm their one extra registration from this draw, so the window it
// stays inside is what keeps a listener that failed many sessions at once from being met by all
// of them on the same tick.
describe("heartbeatRetryDelayMs", () => {
  test("spans the retry window and never leaves it", () => {
    expect(heartbeatRetryDelayMs(() => 0)).toBe(HEARTBEAT_RETRY_MIN_MS);
    expect(heartbeatRetryDelayMs(() => 1)).toBe(HEARTBEAT_RETRY_MAX_MS);
    expect(heartbeatRetryDelayMs(() => 0.5)).toBe(
      (HEARTBEAT_RETRY_MIN_MS + HEARTBEAT_RETRY_MAX_MS) / 2
    );
  });

  test("draws afresh each call, so failing sessions come back spread out", () => {
    const drawn = new Set(Array.from({ length: 50 }, () => heartbeatRetryDelayMs()));
    for (const delay of drawn) {
      expect(delay).toBeGreaterThanOrEqual(HEARTBEAT_RETRY_MIN_MS);
      expect(delay).toBeLessThanOrEqual(HEARTBEAT_RETRY_MAX_MS);
    }
    expect(drawn.size).toBeGreaterThan(1);
  });
});

/** The settings `env` and an envoy.json holding `file` resolve, as a session of `ses_a` reads
 *  them, or, with `{}`, a caller that names no session, beside that file's path (`configPath`). */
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

// Which inbound a session takes: NATS, or the listener's relay socket (`../listener-relay.ts`),
// and each setting that refuses the socket, naming why.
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

  /** The settings `env` resolves to for a session of `ses_a`, with no envoy.json, off or on;
   *  `nats: false` as a caller that opens no inbound connection asks. */
  const resolve = async (env: EnvoyEnvironment, caller: { readonly nats?: boolean } = {}) =>
    envoySettings(
      env,
      await readEnvoyConfig(path.join(tempDir(), "envoy.json"), env, { cwd: tempDir() }),
      { ...caller, session: "ses_a" }
    );

  test("the edge uses only the configured Dispatch agent bearer for HTTP and the relay", async () => {
    const token = AGENT_TOKEN;
    const { resolved } = await settings(
      { ...pod(), ENVOY_URL: "" },
      { envoy: { url: "https://edge.example", token, inbound: "listener" } }
    );
    const { inbound, credential, url } = resolved;
    if (!("relaySetting" in inbound))
      throw new Error(`no relay socket: ${JSON.stringify(inbound)}`);
    expect(await credential?.headers("POST", `${url}/v1/interests/subscribe`)).toEqual({
      Authorization: `Bearer ${token}`,
    });
    expect(await inbound.relayCredential.headers("GET", `${url}/v1/sessions/ses_a/relay`)).toEqual({
      Authorization: `Bearer ${token}`,
    });
  });

  test("ENVOY_INBOUND=nats overrides envoy.inbound listener in the file", async () => {
    expect(
      (await settings({ ...pod(), ENVOY_INBOUND: "nats" }, { envoy: { inbound: "listener" } }))
        .resolved.inbound
    ).toEqual({
      off: "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)",
    });
  });

  test("ENVOY_INBOUND=listener beside ENVOY_NATS_URL is refused naming both", async () => {
    const env = {
      ...pod(),
      ENVOY_INBOUND: "listener",
      ENVOY_NATS_URL: "nats://nats.internal.example:4222",
      ENVOY_TOKEN: AGENT_TOKEN,
    };
    expect((await settings(env)).resolved.inbound).toEqual({
      off: "ENVOY_INBOUND is listener, and ENVOY_NATS_URL names NATS servers: set one of the two",
    });
    const { configPath, resolved } = await settings(
      { ...pod(), ENVOY_TOKEN: AGENT_TOKEN },
      { envoy: { inbound: "listener", natsUrls: ["nats://nats.internal.example:4222"] } }
    );
    const fromFile = resolved.inbound;
    expect("off" in fromFile && fromFile.off).toBe(
      `envoy.inbound in ${configPath} is listener, and envoy.natsUrls in ${configPath} names NATS servers: set one of the two`
    );
  });

  test("an edge without an Envoy bearer never falls back to the configured broker", async () => {
    const env = { ...pod(), ENVOY_INBOUND: "listener" };
    for (const caller of [{}, { nats: false }]) {
      expect(await resolve(env, caller)).toMatchObject({
        enabled: false,
        error: expect.stringContaining("Dispatch agent token"),
      });
    }
  });

  test("an edge without a URL does not send the token to the default listener", async () => {
    const result = await resolve({
      ...pod(),
      ENVOY_URL: "",
      ENVOY_INBOUND: "listener",
      ENVOY_TOKEN: AGENT_TOKEN,
    });
    expect(result).toMatchObject({
      enabled: false,
      error: expect.stringContaining("ENVOY_URL"),
    });
  });

  test("an edge refuses a bearer that is not a Dispatch agent token", async () => {
    const result = await resolve({
      ...pod(),
      ENVOY_INBOUND: "listener",
      ENVOY_TOKEN: "not-an-agent-token",
    });
    expect(result).toMatchObject({
      enabled: false,
      error: expect.stringContaining("Dispatch agent token"),
    });
  });

  test("ENVOY_INBOUND=listener for a caller that names no session is refused naming it", async () => {
    expect(
      (
        await settings(
          { ...pod(), ENVOY_INBOUND: "listener", ENVOY_TOKEN: AGENT_TOKEN },
          undefined,
          {}
        )
      ).resolved.inbound
    ).toEqual({
      off: "ENVOY_INBOUND is listener, but this process names no session for its relay socket's token",
      noSessionNamed: true,
    });
  });

  test("ENVOY_INBOUND=listener with a plain http listener off this machine turns Envoy off, its tools too; on this machine it is taken, and a session not set to listener keeps it", async () => {
    // Over plain http to another machine the session's token, on the socket and on every call of
    // its tools, crosses the network unencrypted, so Envoy is off as a whole: no credential is
    // left for a tool to send. A session not set to listener (a pod's, inside its cluster) keeps
    // it.
    expect(
      await resolve({ ...pod(), ENVOY_INBOUND: "listener", ENVOY_URL: "http://envoy.example:9020" })
    ).toEqual({
      enabled: false,
      notice: null,
      error:
        "ENVOY_INBOUND is listener, but the listener's address is plain http to envoy.example, which is not this machine, so the session's token would cross the network unencrypted; use an https address",
    });
    for (const url of ["http://127.0.0.1:9020", "http://localhost:9020", "http://[::1]:9020"]) {
      const { resolved } = await settings({
        ...pod(),
        ENVOY_INBOUND: "listener",
        ENVOY_URL: url,
        ENVOY_TOKEN: AGENT_TOKEN,
      });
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
    // The conflict alone turns off the inbound and would leave the tools sending the token in the
    // clear, so plain http to another machine turns Envoy off here too, the conflict named first;
    // with an https listener the conflict is what the session is told (the row above on
    // `ENVOY_NATS_URL`), and a session not set to listener keeps plain http.
    const env = {
      ...pod(),
      ENVOY_INBOUND: "listener",
      ENVOY_TOKEN: AGENT_TOKEN,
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

    // The file's own NATS servers and `!` token: the command does not run.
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
    const fromFile = await envoySettings({ PATH: process.env.PATH }, config, {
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
    // A send command, the `dispatch` command and a notice publisher resolve Envoy with
    // `nats: false`: they send the same token and the message bodies to the same listener, so the
    // same rule holds for them; on this machine they keep it.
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
      {
        ...pod(),
        ENVOY_INBOUND: "listener",
        ENVOY_URL: "http://127.0.0.1:9020",
        ENVOY_TOKEN: AGENT_TOKEN,
      },
      { nats: false }
    );
    expect({
      enabled: local.enabled,
      credential: local.enabled ? local.credential?.scheme : undefined,
    }).toEqual({ enabled: true, credential: "Bearer" });
  });

  test("ENVOY_INBOUND=listener with a plain http listener off this machine runs no token command of the file's", async () => {
    // The refusal comes before any credential resolves, so a file's `!` token, which runs a
    // command, does not run for a setting that is off; on this machine's listener it runs.
    const home = tempDir();
    const runs = path.join(home, "runs");
    const withListener = async (url: string) =>
      configFrom({
        envoy: {
          enabled: true,
          url,
          inbound: "listener",
          token: `!echo run >> ${shellQuote(runs)}; echo ${AGENT_TOKEN}`,
        },
      });
    expect(
      await envoySettings(
        { PATH: process.env.PATH },
        await withListener("http://envoy.example:9020"),
        {
          nats: false,
          session: "ses_a",
        }
      )
    ).toMatchObject({ enabled: false });
    expect(existsSync(runs)).toBe(false);
    const local = await withListener("http://127.0.0.1:9020");
    expect(
      await onHeldClock(() =>
        envoySettings({ PATH: process.env.PATH }, local, { nats: false, session: "ses_a" })
      )
    ).toMatchObject({ enabled: true, credential: { scheme: "Bearer" } });
    expect(existsSync(runs)).toBe(true);
  });

  test("another value is refused naming the setting and its two values, not the value", async () => {
    expect((await settings({ ...pod(), ENVOY_INBOUND: "Listener" })).resolved.inbound).toEqual({
      off: "ENVOY_INBOUND is neither nats nor listener",
    });
  });

  test("ENVOY_INBOUND=nats is what an unset one is", async () => {
    const env = { ...pod(), ENVOY_NATS_URL: "nats://nats.internal.example:4222" };
    expect((await settings({ ...env, ENVOY_INBOUND: "nats" })).resolved.inbound).toEqual(
      (await settings(env)).resolved.inbound
    );
    expect((await settings({ ...env, ENVOY_INBOUND: "" })).resolved.inbound).toEqual(
      (await settings(env)).resolved.inbound
    );
  });

  test("the start notice says the relay socket carries no live view", async () => {
    const env = { ...pod(), ENVOY_INBOUND: "listener", ENVOY_TOKEN: AGENT_TOKEN };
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
