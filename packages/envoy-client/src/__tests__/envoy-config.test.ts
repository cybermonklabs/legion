import { describe, expect, jest, setDefaultTimeout, setSystemTime, spyOn, test } from "bun:test";
import {
  chmodSync,
  closeSync,
  constants,
  existsSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import * as fs from "node:fs/promises";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { processEnded, processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  type ActiveDispatchConfig,
  type DispatchConfigResolution,
  dispatchSettings as resolveDispatch,
} from "../dispatch-config";
import type * as EnvoyConfigModule from "../envoy-config";
import {
  askNudgeSetting,
  commandTimeoutMs,
  type EnvoyConfig,
  type EnvoyHarness,
  envoyConfigPath,
  missingConfigNotice,
  readEnvoyConfig,
  type SectionOff,
} from "../envoy-config";
import { type EnabledEnvoySettings, envoySettings as resolveEnvoy } from "../envoy-settings";
import { hasErrnoCode } from "../errors";
import { killGroup } from "../process-group";
import { shellQuote } from "../shell-quote";

setDefaultTimeout(HANG_GUARD_MS);

type DispatchWithToken =
  | SectionOff
  | (Omit<ActiveDispatchConfig, "credential"> & { readonly token: string });

type EnvoyWithToken =
  | SectionOff
  | (Omit<EnabledEnvoySettings, "credential"> & { readonly token: string | undefined });

async function dispatchSettings(
  ...args: Parameters<typeof resolveDispatch>
): Promise<DispatchWithToken> {
  const resolution = await resolveDispatch(...args);
  if (!resolution.enabled) return resolution;
  const { credential, ...rest } = resolution;
  return { ...rest, token: credential.secret() };
}

async function envoySettings(...args: Parameters<typeof resolveEnvoy>): Promise<EnvoyWithToken> {
  const settings = await resolveEnvoy(...args);
  if (!settings.enabled) return settings;
  const { credential, ...rest } = settings;
  return { ...rest, token: credential?.secret() };
}

const tempDir = temporaryDirectories("envoy-config");

const ENVIRONMENT_DISPATCH_TOKEN = fixtureSecret("dsp");
const ENVIRONMENT_ENVOY_TOKEN = fixtureSecret("envoy");
const USER_TOKEN = fixtureSecret("user");
const LISTENER_TOKEN = fixtureSecret("listener");
const REPO_TOKEN = fixtureSecret("repo");
const DAEMON_TOKEN = fixtureSecret("daemon");

function writeFile(file: string, contents: unknown): string {
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, typeof contents === "string" ? contents : JSON.stringify(contents));
  return file;
}

function commandEnvironment(home: string): Record<string, string | undefined> {
  return { HOME: home, PATH: process.env.PATH };
}

function errorOf(config: EnvoyConfig): string {
  if (config.kind !== "failed") throw new Error(`read ${config.path} without an error`);
  return config.error;
}

describe("envoyConfigPath", () => {
  const home = "/home/someone";
  const neutral = "/home/someone/.config/legion/envoy.json";

  test("omp reads a named profile's directory, and never Claude Code's", () => {
    const agent = "/profiles/work/agent";
    expect(
      envoyConfigPath("omp", { HOME: home, OMP_PROFILE: "work", PI_CODING_AGENT_DIR: agent })
    ).toBe("/profiles/work/agent/envoy.json");
    for (const profile of [undefined, "", "default"]) {
      expect(
        envoyConfigPath("omp", { HOME: home, OMP_PROFILE: profile, PI_CODING_AGENT_DIR: agent })
      ).toBe(neutral);
    }
    expect(
      envoyConfigPath("omp", {
        HOME: home,
        OMP_PROFILE: "work",
        PI_CODING_AGENT_DIR: agent,
        CLAUDE_CONFIG_DIR: "/claude",
      })
    ).toBe("/profiles/work/agent/envoy.json");
    expect(envoyConfigPath("omp", { HOME: home, CLAUDE_CONFIG_DIR: "/claude" })).toBe(neutral);
    expect(envoyConfigPath("omp", { HOME: home, OMP_PROFILE: "work" })).toBe(neutral);
    expect(
      envoyConfigPath("omp", {
        HOME: home,
        OMP_PROFILE: "work",
        ENVOY_CONFIG_FILE: "/handed/envoy.json",
      })
    ).toBe("/handed/envoy.json");
  });

  test("claude reads CLAUDE_CONFIG_DIR, ignoring the other harnesses'", () => {
    const all = {
      HOME: home,
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: "/profiles/work/agent",
      CLAUDE_CONFIG_DIR: "/claude",
    };
    expect(envoyConfigPath("claude", all)).toBe("/claude/envoy.json");
    expect(envoyConfigPath("claude", { ...all, CLAUDE_CONFIG_DIR: undefined })).toBe(neutral);
  });

  test("a plugin whose harness names no directory reads ENVOY_CONFIG_FILE, else the neutral file", () => {
    for (const harness of ["omp", "claude"] as const) {
      expect(
        envoyConfigPath(harness, { HOME: home, ENVOY_CONFIG_FILE: "/handed/envoy.json" })
      ).toBe("/handed/envoy.json");
      expect(envoyConfigPath(harness, { HOME: home, XDG_CONFIG_HOME: "/xdg" })).toBe(
        "/xdg/legion/envoy.json"
      );
      expect(envoyConfigPath(harness, { HOME: home })).toBe(neutral);
    }
    expect(
      envoyConfigPath("claude", {
        HOME: home,
        CLAUDE_CONFIG_DIR: "/claude",
        ENVOY_CONFIG_FILE: "/handed/envoy.json",
      })
    ).toBe("/claude/envoy.json");
  });

  test("a relative XDG_CONFIG_HOME is refused naming it; an empty one reads as unset", () => {
    for (const harness of ["omp", "claude", "command"] as const) {
      expect(() =>
        envoyConfigPath(harness, { HOME: home, XDG_CONFIG_HOME: "relative/config" })
      ).toThrow("XDG_CONFIG_HOME is relative/config, which is not an absolute path");
      expect(envoyConfigPath(harness, { HOME: home, XDG_CONFIG_HOME: "" })).toBe(neutral);
    }
    expect(
      envoyConfigPath("claude", {
        HOME: home,
        XDG_CONFIG_HOME: "relative/config",
        CLAUDE_CONFIG_DIR: "/claude",
      })
    ).toBe("/claude/envoy.json");
  });

  // If this test fails because it is brittle, delete it.
  test("a relative ENVOY_CONFIG_FILE or harness directory is refused naming it, when the rule uses it", () => {
    const cases: [EnvoyHarness, Record<string, string>, string][] = [
      ["command", { ENVOY_CONFIG_FILE: "envoy.json" }, "ENVOY_CONFIG_FILE is envoy.json"],
      ["omp", { ENVOY_CONFIG_FILE: "rel/envoy.json" }, "ENVOY_CONFIG_FILE is rel/envoy.json"],
      [
        "omp",
        { OMP_PROFILE: "work", PI_CODING_AGENT_DIR: "agent" },
        "PI_CODING_AGENT_DIR is agent",
      ],
      ["claude", { CLAUDE_CONFIG_DIR: "~/.claude" }, "CLAUDE_CONFIG_DIR is ~/.claude"],
      [
        "command",
        { CLAUDE_CODE_CHILD_SESSION: "1", CLAUDE_CONFIG_DIR: "claude" },
        "CLAUDE_CONFIG_DIR is claude",
      ],
    ];
    for (const [harness, variables, refusal] of cases) {
      expect(() => envoyConfigPath(harness, { HOME: home, ...variables })).toThrow(
        `${refusal}, which is not an absolute path`
      );
    }
    expect(
      envoyConfigPath("claude", {
        HOME: home,
        CLAUDE_CONFIG_DIR: "/claude",
        ENVOY_CONFIG_FILE: "x",
      })
    ).toBe("/claude/envoy.json");
    expect(envoyConfigPath("omp", { HOME: home, CLAUDE_CONFIG_DIR: "relative" })).toBe(neutral);
    expect(envoyConfigPath("command", { HOME: home, CLAUDE_CONFIG_DIR: "relative" })).toBe(neutral);
  });

  test("a command reads ENVOY_CONFIG_FILE, else the omp and Claude Code rules in turn, else the neutral file", () => {
    const harnesses = {
      HOME: home,
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: "/profiles/work/agent",
      CLAUDE_CODE_CHILD_SESSION: "1",
      CLAUDE_CONFIG_DIR: "/claude",
    };
    expect(
      envoyConfigPath("command", { ...harnesses, ENVOY_CONFIG_FILE: "/handed/envoy.json" })
    ).toBe("/handed/envoy.json");
    expect(envoyConfigPath("command", harnesses)).toBe("/profiles/work/agent/envoy.json");
    expect(envoyConfigPath("command", { ...harnesses, OMP_PROFILE: "default" })).toBe(
      "/claude/envoy.json"
    );
    expect(
      envoyConfigPath("command", {
        HOME: home,
        CLAUDE_CODE_CHILD_SESSION: "1",
        CLAUDE_CONFIG_DIR: "/claude",
      })
    ).toBe("/claude/envoy.json");
    expect(envoyConfigPath("command", { HOME: home })).toBe(neutral);
  });

  test("a command counts CLAUDE_CONFIG_DIR only when CLAUDE_CODE_CHILD_SESSION is 1", () => {
    const shell = { HOME: home, CLAUDE_CONFIG_DIR: "/claude" };
    expect(envoyConfigPath("command", shell)).toBe(neutral);
    expect(envoyConfigPath("command", { ...shell, CLAUDE_CODE_CHILD_SESSION: "1" })).toBe(
      "/claude/envoy.json"
    );
    for (const marker of ["0", "", "true"]) {
      expect(envoyConfigPath("command", { ...shell, CLAUDE_CODE_CHILD_SESSION: marker })).toBe(
        neutral
      );
    }
    expect(envoyConfigPath("claude", shell)).toBe("/claude/envoy.json");
  });
});

function missingNotice(config: EnvoyConfig, off: string): string | null {
  if (config.kind !== "read" || config.missing === null) return null;
  return missingConfigNotice(config.path, config.missing, off);
}

describe("readEnvoyConfig", () => {
  // If this test fails because it is brittle, delete it.
  test("a missing file reads as empty, its notice naming it", async () => {
    const home = tempDir();
    const file = path.join(home, ".config", "legion", "envoy.json");
    const config = await readEnvoyConfig(file, { HOME: home }, { cwd: tempDir() });
    expect(config).toEqual({
      kind: "read",
      path: file,
      dispatch: {},
      envoy: {},
      checkout: null,
      missing: { link: null },
      warnings: [],
    });
    expect(missingNotice(config, "Dispatch and Envoy are off")).toBe(
      `no envoy.json at ${file}: Dispatch and Envoy are off`
    );
  });

  test("a missing file that is a dangling link names the file it points to", async () => {
    const directory = tempDir();
    const target = path.join(directory, "gone", "envoy.json");
    const file = path.join(directory, "envoy.json");
    symlinkSync(target, file);
    const config = await readEnvoyConfig(file, { HOME: tempDir() }, { cwd: tempDir() });
    expect(missingNotice(config, "Dispatch is off")).toBe(
      `no envoy.json at ${file} (a link to ${target}, which does not exist): Dispatch is off`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a missing neutral file beside the OpenCode-era file reads nothing of it, and its notice names the move", async () => {
    const home = tempDir();
    const marker = path.join(home, "old-token-ran");
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: {
        enabled: true,
        serverUrl: "https://dispatch.example",
        token: `!touch ${shellQuote(marker)}; echo old-token`,
      },
      natsUrls: ["nats://nats.internal.example:4222"],
    });
    const neutral = path.join(home, ".config", "legion", "envoy.json");
    const notice = `${old} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`;
    const unread: EnvoyConfig = {
      kind: "read",
      path: neutral,
      dispatch: {},
      envoy: {},
      checkout: null,
      missing: { link: null, oldUserFileNotice: notice },
      warnings: [],
    };
    const config = await readEnvoyConfig(neutral, { HOME: home }, { cwd: tempDir() });
    expect(config).toEqual(unread);
    expect(missingNotice(config, "Dispatch and Envoy are off")).toBe(
      `no envoy.json at ${neutral}: Dispatch and Envoy are off; ${notice}`
    );
    expect(await dispatchSettings({ HOME: home }, config)).toEqual({
      enabled: false,
      notice: `no envoy.json at ${neutral}: Dispatch is off; ${notice}`,
      error: null,
    });
    expect(await envoySettings({ HOME: home }, config)).toMatchObject({
      enabled: false,
      error: null,
    });
    const sameHome = { HOME: home, XDG_CONFIG_HOME: path.join(home, ".config") };
    expect(await readEnvoyConfig(neutral, sameHome, { cwd: tempDir() })).toEqual(unread);
    expect(existsSync(marker)).toBe(false);

    writeFile(neutral, { dispatch: { enabled: true, token: "new-token" } });
    expect(await readEnvoyConfig(neutral, { HOME: home }, { cwd: tempDir() })).toEqual({
      ...unread,
      dispatch: { enabled: true, token: "new-token" },
      missing: null,
    });

    const handed = path.join(tempDir(), "envoy.json");
    for (const env of [{ HOME: home }, { HOME: home, XDG_CONFIG_HOME: "relative/config" }]) {
      expect(await readEnvoyConfig(handed, env, { cwd: tempDir() })).toEqual({
        ...unread,
        path: handed,
        missing: { link: null },
      });
    }
  });

  test("an OpenCode-era file that is not valid refuses nothing, since it is not read", async () => {
    const home = tempDir();
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), "{not json");
    const neutral = path.join(home, ".config", "legion", "envoy.json");
    expect(await readEnvoyConfig(neutral, { HOME: home }, { cwd: tempDir() })).toMatchObject({
      kind: "read",
      path: neutral,
      missing: {
        link: null,
        oldUserFileNotice: `${old} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`,
      },
    });
  });

  // If this test fails because it is brittle, delete it.
  test("a missing harness file leaves the OpenCode-era file unread and names how to configure each profile", async () => {
    const home = tempDir();
    const marker = path.join(home, "old-token-ran");
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: `!touch ${shellQuote(marker)}; echo old-token`,
      },
    });
    const profiles = [
      ["omp", { OMP_PROFILE: "work", PI_CODING_AGENT_DIR: path.join(home, "omp") }],
      ["claude", { CLAUDE_CONFIG_DIR: path.join(home, "claude") }],
    ] as const;

    for (const [harness, profile] of profiles) {
      const chosen = envoyConfigPath(harness, { HOME: home, ...profile });
      const config = await readEnvoyConfig(chosen, { HOME: home, ...profile }, { cwd: tempDir() });
      expect(config).toMatchObject({
        path: chosen,
        dispatch: {},
        envoy: {},
        missing: { link: null },
      });
      expect(missingNotice(config, "Dispatch and Envoy are off")).toBe(
        `no envoy.json at ${chosen}: Dispatch and Envoy are off; ${old} is not read for this profile; copy or link it to ${chosen}, or write that file`
      );
      expect(existsSync(marker)).toBe(false);
    }
  });

  test("a relocated neutral file leaves the OpenCode-era file unread and says why", async () => {
    const home = tempDir();
    const marker = path.join(home, "old-token-ran");
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: `!touch ${shellQuote(marker)}; echo old-token`,
      },
    });
    const configHome = path.join(home, "relocated-config");
    const env = { HOME: home, XDG_CONFIG_HOME: configHome };
    const chosen = envoyConfigPath("omp", env);
    const config = await readEnvoyConfig(chosen, env, { cwd: tempDir() });

    expect(config).toMatchObject({
      path: chosen,
      dispatch: {},
      envoy: {},
      missing: { link: null },
    });
    expect(missingNotice(config, "Dispatch and Envoy are off")).toBe(
      `no envoy.json at ${chosen}: Dispatch and Envoy are off; ${old} is not read under XDG_CONFIG_HOME=${configHome}`
    );
    expect(existsSync(marker)).toBe(false);
  });

  test("a move across filesystems names the file to create, and no mv command", async () => {
    const home = tempDir();
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: dispatchOn,
    });
    const neutral = path.join(home, ".config", "legion", "envoy.json");
    const cwd = tempDir();
    const oldCheckout = writeFile(path.join(cwd, ".opencode", "envoy.json"), {
      dispatch: dispatchOn,
    });
    const checkout = path.join(cwd, ".envoy", "envoy.json");
    const mounted = new Set([path.dirname(old), path.dirname(oldCheckout)]);
    const asked: string[] = [];
    const deviceOf = async (directory: string) => {
      asked.push(directory);
      if (!existsSync(directory)) return undefined;
      return mounted.has(directory) ? 2 : 1;
    };
    const across = await readEnvoyConfig(neutral, { HOME: home }, { cwd, deviceOf });
    expect(across).toMatchObject({
      missing: {
        oldUserFileNotice: `${old} is not read, and is on another filesystem than ${neutral} (a mount): create ${neutral}, and move ${old} on the machine that owns it`,
      },
      warnings: [
        `${oldCheckout} is not read, and is on another filesystem than ${checkout} (a mount): create ${checkout}, and move ${oldCheckout} on the machine that owns it`,
      ],
    });
    expect(JSON.stringify(across)).not.toContain("mv ");
    expect(asked).toEqual(
      expect.arrayContaining([path.join(home, ".config", "legion"), path.join(home, ".config")])
    );

    const sameDevice = async (directory: string) => (existsSync(directory) ? 1 : undefined);
    expect(
      await readEnvoyConfig(neutral, { HOME: home }, { cwd, deviceOf: sameDevice })
    ).toMatchObject({
      missing: {
        oldUserFileNotice: `${old} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`,
      },
      warnings: [
        `${oldCheckout} is not read: mkdir -p ${shellQuote(path.dirname(checkout))} && mv ${shellQuote(oldCheckout)} ${shellQuote(checkout)}`,
      ],
    });
  });

  const shm = "/dev/shm";
  const shmDirectory = temporaryDirectories("envoy-config", { root: shm });
  test.skipIf(!existsSync(shm) || statSync(shm).dev === statSync(tmpdir()).dev)(
    "a move across real filesystems names the file to create, and no mv command",
    async () => {
      const home = tempDir();
      const elsewhere = shmDirectory("elsewhere");
      mkdirSync(path.join(home, ".config"));
      symlinkSync(elsewhere, path.join(home, ".config", "opencode"));
      const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {});
      const neutral = path.join(home, ".config", "legion", "envoy.json");
      expect(await readEnvoyConfig(neutral, { HOME: home }, { cwd: tempDir() })).toMatchObject({
        missing: {
          oldUserFileNotice: `${old} is not read, and is on another filesystem than ${neutral} (a mount): create ${neutral}, and move ${old} on the machine that owns it`,
        },
      });
    }
  );

  test("a harness directory at the default config directory gets the default file's move, reading nothing", async () => {
    const home = tempDir();
    const directory = path.join(home, ".config", "legion");
    const marker = path.join(home, "old-token-ran");
    const old = writeFile(path.join(home, ".config", "opencode", "envoy.json"), {
      dispatch: {
        enabled: true,
        serverUrl: "https://old.dispatch.example",
        token: `!touch ${shellQuote(marker)}; echo old-token`,
      },
    });
    const profiles = [
      ["omp", { OMP_PROFILE: "work", PI_CODING_AGENT_DIR: directory }],
      ["claude", { CLAUDE_CONFIG_DIR: directory }],
    ] as const;

    for (const [harness, profile] of profiles) {
      for (const configHome of [{}, { XDG_CONFIG_HOME: path.join(home, "relocated-config") }]) {
        const env = { HOME: home, ...configHome, ...profile };
        const chosen = envoyConfigPath(harness, env);
        const config = await readEnvoyConfig(chosen, env, { cwd: tempDir() });

        expect(config).toMatchObject({ path: chosen, dispatch: {}, envoy: {} });
        expect(missingNotice(config, "Dispatch and Envoy are off")).toBe(
          `no envoy.json at ${chosen}: Dispatch and Envoy are off; ${old} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`
        );
        expect(await dispatchSettings(env, config)).toMatchObject({ enabled: false, error: null });
      }
    }
    expect(existsSync(marker)).toBe(false);
  });

  test("a chosen file that cannot be read is an error, never a missing file; a path through a file is missing", async () => {
    const directory = tempDir();
    const isDirectory = path.join(directory, "envoy.json");
    mkdirSync(isDirectory);
    expect(
      errorOf(await readEnvoyConfig(isDirectory, { HOME: directory }, { cwd: tempDir() }))
    ).toMatch(`${isDirectory}: could not be read`);
    const notADirectory = writeFile(path.join(tempDir(), "claude-config"), "a file");
    const throughFile = path.join(notADirectory, "envoy.json");
    expect(
      await readEnvoyConfig(throughFile, { HOME: directory }, { cwd: tempDir() })
    ).toMatchObject({
      kind: "read",
      missing: { link: null },
    });
  });

  test("reads both sections as written, commands included, and runs none of them", async () => {
    const home = tempDir();
    const runs = path.join(home, "runs");
    const written = {
      $schema: "https://dispatch.example/envoy.schema.json",
      dispatch: {
        enabled: true,
        serverUrl: "https://dispatch.example",
        token: `!echo dispatch >> ${shellQuote(runs)}; echo x`,
      },
      envoy: {
        enabled: true,
        url: "http://listener.internal.example:9020",
        natsUrls: ["nats://nats.internal.example:4222"],
        token: `!echo envoy >> ${shellQuote(runs)}; echo y`,
        natsSeed: `!echo seed >> ${shellQuote(runs)}; echo z`,
      },
    };
    const file = writeFile(path.join(tempDir(), "envoy.json"), written);
    expect(await readEnvoyConfig(file, commandEnvironment(home), { cwd: tempDir() })).toEqual({
      kind: "read",
      path: file,
      dispatch: written.dispatch,
      envoy: written.envoy,
      checkout: null,
      missing: null,
      warnings: [],
    });
    expect(existsSync(runs)).toBe(false);
  });

  test("reads envoy.natsUrls trimmed, and refuses an empty one", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      envoy: {
        natsUrls: [" nats://one.internal.example:4222 ", "nats://two.internal.example:4222\n"],
      },
    });
    expect(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd: tempDir() })).toMatchObject({
      envoy: { natsUrls: ["nats://one.internal.example:4222", "nats://two.internal.example:4222"] },
    });
    const empty = writeFile(path.join(tempDir(), "envoy.json"), {
      envoy: { natsUrls: ["nats://one.internal.example:4222", "  "] },
    });
    expect(errorOf(await readEnvoyConfig(empty, { HOME: tempDir() }, { cwd: tempDir() }))).toBe(
      `${empty}: envoy.natsUrls.1: must not be empty`
    );
  });

  // If this test fails because it is brittle, delete it.
  test("refuses an address that is not an http or https URL", async () => {
    for (const [section, key] of [
      ["dispatch", "serverUrl"],
      ["envoy", "url"],
    ] as const) {
      for (const address of ["localhost:8766", "mailto:a@b.example", "ftp://a.example", "/x"]) {
        const file = writeFile(path.join(tempDir(), "envoy.json"), {
          [section]: { [key]: address },
        });
        expect(errorOf(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd: tempDir() }))).toBe(
          `${file}: ${section}.${key}: must be an http or https URL`
        );
      }
    }
  });

  test("keeps a checkout's .envoy/envoy.json beside the chosen file, its dispatch section alone", async () => {
    const cwd = tempDir();
    const own = {
      dispatch: { enabled: true, serverUrl: "https://dispatch.example", token: USER_TOKEN },
      envoy: { enabled: true, natsUrls: ["nats://nats.internal.example:4222"] },
    };
    const file = writeFile(path.join(tempDir(), "envoy.json"), own);
    const checkout = writeFile(path.join(cwd, ".envoy", "envoy.json"), {
      dispatch: { enabled: false },
    });
    expect(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd })).toEqual({
      kind: "read",
      path: file,
      dispatch: own.dispatch,
      envoy: own.envoy,
      checkout: {
        kind: "valid",
        path: checkout,
        dispatch: { enabled: false },
        envoyError: null,
        askNudgeError: null,
      },
      missing: null,
      warnings: [],
    });

    writeFile(checkout, {
      dispatch: { enabled: false },
      envoy: { natsUrl: "nats://checkout.internal.example:4222" },
    });
    expect(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd })).toMatchObject({
      kind: "read",
      checkout: {
        kind: "valid",
        path: checkout,
        dispatch: { enabled: false },
        envoyError: `${checkout}: envoy is not read from a checkout's envoy.json; put it in ${file}`,
      },
    });
  });

  test("a checkout's file that cannot be used is the checkout's failure, not the chosen file's", async () => {
    const cwd = tempDir();
    const file = writeFile(path.join(tempDir(), "envoy.json"), { dispatch: dispatchOn });
    const checkout = writeFile(path.join(cwd, ".envoy", "envoy.json"), {
      natsUrls: ["nats://repo.internal.example:4222"],
    });
    expect(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd })).toEqual({
      kind: "read",
      path: file,
      dispatch: dispatchOn,
      envoy: {},
      checkout: {
        kind: "invalid",
        path: checkout,
        error: `${checkout}: the top-level natsUrls is not read, and a checkout's envoy.json holds only a dispatch section`,
      },
      missing: null,
      warnings: [],
    });
  });

  // If this test fails because it is brittle, delete it.
  test("a checkout's .opencode/envoy.json is not read, and a warning names the rename", async () => {
    const cwd = tempDir();
    const old = writeFile(path.join(cwd, ".opencode", "envoy.json"), {
      dispatch: { enabled: true, serverUrl: "https://old.internal.example", token: "t" },
      natsUrls: ["nats://checkout.internal.example:4222"],
      envoy: { enabled: true, natsUrls: ["nats://other.internal.example:4222"] },
    });
    const file = writeFile(path.join(tempDir(), "envoy.json"), {});
    const config = await readEnvoyConfig(file, { HOME: tempDir() }, { cwd });
    expect(config).toEqual({
      kind: "read",
      path: file,
      dispatch: {},
      envoy: {},
      checkout: null,
      missing: null,
      warnings: [
        `${old} is not read: mkdir -p ${shellQuote(path.join(cwd, ".envoy"))} && mv ${shellQuote(old)} ${shellQuote(path.join(cwd, ".envoy", "envoy.json"))}`,
      ],
    });
    expect(await dispatchSettings({}, config)).toMatchObject({ enabled: false, error: null });
    expect(await envoySettings({}, config)).toMatchObject({ enabled: false, error: null });

    for (const name of ["plain", "x y", "sq'x", "q?x", "glob[x]"]) {
      const checkout = path.join(tempDir(), name);
      const moved = writeFile(path.join(checkout, ".opencode", "envoy.json"), { dispatch: {} });
      const read = await readEnvoyConfig(file, { HOME: tempDir() }, { cwd: checkout });
      if (read.kind !== "read")
        throw new Error(`readEnvoyConfig(${file}) failed: ${JSON.stringify(read)}`);
      const [warning = ""] = read.warnings;
      expect(warning.startsWith(`${moved} is not read: `)).toBe(true);
      const command = warning.slice(`${moved} is not read: `.length);
      const run = Bun.spawnSync(["sh", "-c", command]);
      expect({ name, code: run.exitCode, stderr: run.stderr.toString() }).toEqual({
        name,
        code: 0,
        stderr: "",
      });
      expect(existsSync(moved)).toBe(false);
      expect(existsSync(path.join(checkout, ".envoy", "envoy.json"))).toBe(true);
    }
    const current = writeFile(path.join(cwd, ".envoy", "envoy.json"), {
      dispatch: { enabled: false },
    });
    expect(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd })).toMatchObject({
      checkout: { path: current },
      warnings: [],
    });
  });

  test("a chosen file at a checkout's .opencode/envoy.json is read as the chosen file, and not named", async () => {
    const cwd = tempDir();
    const chosen = writeFile(path.join(cwd, ".opencode", "envoy.json"), { dispatch: dispatchOn });
    expect(await readEnvoyConfig(chosen, { HOME: tempDir() }, { cwd })).toMatchObject({
      path: chosen,
      dispatch: dispatchOn,
      checkout: null,
      warnings: [],
    });
  });

  test("a chosen file's top-level natsUrls is refused, naming envoy.natsUrls", async () => {
    for (const contents of [
      { natsUrls: ["nats://nats.internal.example:4222"] },
      {
        envoy: { natsUrls: ["nats://one.internal.example:4222"] },
        natsUrls: ["nats://two.internal.example:4222"],
      },
    ]) {
      const file = writeFile(path.join(tempDir(), "envoy.json"), contents);
      expect(errorOf(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd: tempDir() }))).toBe(
        `${file}: the top-level natsUrls is not read; move it to envoy.natsUrls`
      );
    }
  });

  test("a chosen file that is the checkout's own is read once, as the chosen file", async () => {
    const cwd = tempDir();
    const own = writeFile(path.join(cwd, ".envoy", "envoy.json"), { envoy: envoyOn });
    const config = await readEnvoyConfig(own, { HOME: tempDir() }, { cwd });
    expect(config).toMatchObject({ kind: "read", envoy: envoyOn, checkout: null });
    expect(await envoySettings({}, config)).toMatchObject({ enabled: true, token: LISTENER_TOKEN });
  });

  test("an unknown key in either section is refused naming the key", async () => {
    const home = tempDir();
    const cases: [unknown, string][] = [
      [{ dispatch: { enabled: true, unexpected: true } }, "dispatch.unexpected"],
      [{ envoy: { enabled: true, natsUrl: "nats://nats.internal.example:4222" } }, "envoy.natsUrl"],
    ];
    for (const [contents, key] of cases) {
      const file = writeFile(path.join(tempDir(), "envoy.json"), contents);
      const error = errorOf(await readEnvoyConfig(file, { HOME: home }, { cwd: tempDir() }));
      expect(error).toContain(file);
      expect(error).toContain(key);
    }
  });

  test("malformed JSON is refused by its position, quoting none of the file, chosen or checkout", async () => {
    const cwd = tempDir();
    const chosen = writeFile(
      path.join(tempDir(), "envoy.json"),
      '{\n  "dispatch": {"token": hunter2secret}\n}'
    );
    expect(errorOf(await readEnvoyConfig(chosen, { HOME: tempDir() }, { cwd }))).toBe(
      `${chosen}: invalid JSON at line 2, column 25`
    );
    const file = writeFile(path.join(tempDir(), "envoy.json"), {});
    const checkout = writeFile(
      path.join(cwd, ".envoy", "envoy.json"),
      '{"dispatch": {"token": SUSEED}}'
    );
    expect(await readEnvoyConfig(file, { HOME: tempDir() }, { cwd })).toMatchObject({
      checkout: { kind: "invalid", error: `${checkout}: invalid JSON at line 1, column 24` },
    });
    expect(
      errorOf(
        await readEnvoyConfig(writeFile(path.join(tempDir(), "envoy.json"), "{"), {}, { cwd })
      )
    ).toMatch(/invalid JSON at line 1, column 2$/);
  });
});

const dispatchOn = { enabled: true, serverUrl: "https://dispatch.example", token: USER_TOKEN };
const envoyOn = {
  enabled: true,
  url: "http://listener.internal.example:9020",
  natsUrls: ["nats://nats.internal.example:4222"],
  token: LISTENER_TOKEN,
};

describe("each section of envoy.json", () => {
  // If this test fails because it is brittle, delete it.
  test("enabled: false turns that section off and leaves the other", async () => {
    const env = { HOME: tempDir() };
    const dispatchOff = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: { ...dispatchOn, enabled: false },
      envoy: envoyOn,
    });
    const offDispatch = await readEnvoyConfig(dispatchOff, env, { cwd: tempDir() });
    expect(await dispatchSettings(env, offDispatch)).toEqual({
      enabled: false,
      notice: `${dispatchOff} sets dispatch.enabled to false: Dispatch is off`,
      error: null,
    });
    expect(await envoySettings(env, offDispatch)).toMatchObject({
      enabled: true,
      token: LISTENER_TOKEN,
    });

    const envoyOff = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { ...envoyOn, enabled: false },
    });
    const offEnvoy = await readEnvoyConfig(envoyOff, env, { cwd: tempDir() });
    expect(await dispatchSettings(env, offEnvoy)).toMatchObject({
      enabled: true,
      token: USER_TOKEN,
    });
    expect(await envoySettings(env, offEnvoy)).toMatchObject({ enabled: false, error: null });
  });

  test("without enabled, a section is on when its address resolves, and its fields apply", async () => {
    const env = { HOME: tempDir() };
    const addressed = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: { serverUrl: "https://dispatch.example", token: USER_TOKEN },
      envoy: { url: "http://listener.internal.example:9020", token: LISTENER_TOKEN },
    });
    const fromFile = await readEnvoyConfig(addressed, env, { cwd: tempDir() });
    expect(await dispatchSettings(env, fromFile)).toEqual({
      enabled: true,
      url: "https://dispatch.example",
      token: USER_TOKEN,
    });
    expect(await envoySettings(env, fromFile)).toMatchObject({
      enabled: true,
      url: "http://listener.internal.example:9020",
      token: LISTENER_TOKEN,
      inbound: { off: "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)" },
    });
    const launcher = {
      HOME: tempDir(),
      DISPATCH_URL: "https://dispatch.example",
      ENVOY_URL: "http://listener.internal.example:9020",
    };
    const launched = await readEnvoyConfig(addressed, launcher, { cwd: tempDir() });
    expect(await dispatchSettings(launcher, launched)).toMatchObject({ token: USER_TOKEN });
    expect(await envoySettings(launcher, launched)).toMatchObject({ token: LISTENER_TOKEN });

    const nats = writeFile(path.join(tempDir(), "envoy.json"), {
      envoy: { natsUrls: ["nats://nats.internal.example:4222"] },
    });
    expect(
      await envoySettings(env, await readEnvoyConfig(nats, env, { cwd: tempDir() }))
    ).toMatchObject({
      enabled: true,
      url: "http://127.0.0.1:9020",
      inbound: { natsUrls: ["nats://nats.internal.example:4222"] },
    });
  });

  // If this test fails because it is brittle, delete it.
  test("a section whose address resolves nowhere is off; enabled: true names the default", async () => {
    const env = { HOME: tempDir() };
    const tokensOnly = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: { token: USER_TOKEN },
      envoy: { token: LISTENER_TOKEN },
    });
    const config = await readEnvoyConfig(tokensOnly, env, { cwd: tempDir() });
    expect(await dispatchSettings(env, config)).toEqual({
      enabled: false,
      notice: `${tokensOnly} names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off`,
      error: null,
    });
    expect(await envoySettings(env, config)).toEqual({
      enabled: false,
      notice: `${tokensOnly} names no Envoy listener or NATS server, and neither ENVOY_URL nor ENVOY_NATS_URL is set: Envoy is off`,
      error: null,
    });
    const defaults = {
      HOME: tempDir(),
      DISPATCH_URL: "http://localhost:8766",
      ENVOY_URL: "http://127.0.0.1:9020",
    };
    const named = await readEnvoyConfig(tokensOnly, defaults, { cwd: tempDir() });
    expect(await dispatchSettings(defaults, named)).toMatchObject({ token: USER_TOKEN });
    expect(await envoySettings(defaults, named)).toMatchObject({ token: LISTENER_TOKEN });

    const enabled = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: { enabled: true, token: USER_TOKEN },
      envoy: { enabled: true, token: LISTENER_TOKEN },
    });
    const on = await readEnvoyConfig(enabled, env, { cwd: tempDir() });
    expect(await dispatchSettings(env, on)).toEqual({
      enabled: true,
      url: "http://localhost:8766",
      token: USER_TOKEN,
    });
    expect(await envoySettings(env, on)).toMatchObject({
      enabled: true,
      url: "http://127.0.0.1:9020",
      token: LISTENER_TOKEN,
    });
  });
});

describe("a ! command in envoy.json", () => {
  test("is its command's trimmed stdout, run when its section is resolved", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const dispatchSecret = fixtureSecret("dsp");
    const listenerSecret = fixtureSecret("listener");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!printf '  ${dispatchSecret}\\n' # ${home}` },
      envoy: {
        ...envoyOn,
        token: `!echo ${listenerSecret} # ${home}`,
        natsSeed: `!echo SUSEED # ${home}`,
      },
    });
    const config = await readEnvoyConfig(file, env, { cwd: tempDir() });
    expect(await dispatchSettings(env, config)).toMatchObject({
      enabled: true,
      token: dispatchSecret,
    });
    expect(await envoySettings(env, config)).toMatchObject({
      enabled: true,
      token: listenerSecret,
      inbound: {
        natsCredential: {
          kind: "seed",
          seed: { value: "SUSEED", source: `envoy.natsSeed in ${file}` },
        },
      },
    });
  });

  function answerWaitingCommands(directory: string): () => void {
    const ticker = setInterval(() => {
      for (const entry of readdirSync(directory)) {
        if (!entry.startsWith("started-")) continue;
        const go = path.join(directory, `go-${entry.slice("started-".length)}`);
        if (!existsSync(go)) writeFileSync(go, "");
      }
    }, 10);
    return () => clearInterval(ticker);
  }

  test("runs while the process goes on serving its timers, for every field that names one", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const signals = tempDir();
    const waiting = (name: string, value: string) =>
      `!touch ${shellQuote(`${signals}/started-${name}`)}; while [ ! -e ${shellQuote(`${signals}/go-${name}`)} ]; do sleep 0.02; done; echo ${value} # ${home}`;
    const stop = answerWaitingCommands(signals);
    try {
      const dispatchSecret = fixtureSecret("dsp");
      const listenerSecret = fixtureSecret("listener");
      const file = writeFile(path.join(home, "envoy.json"), {
        dispatch: { ...dispatchOn, token: waiting("dispatch", dispatchSecret) },
        envoy: {
          ...envoyOn,
          token: waiting("listener", listenerSecret),
          natsSeed: waiting("seed", "SUSEED"),
        },
      });
      const config = await readEnvoyConfig(file, env, { cwd: tempDir() });
      expect(await dispatchSettings(env, config)).toMatchObject({
        enabled: true,
        token: dispatchSecret,
      });
      expect(await envoySettings(env, config)).toMatchObject({
        enabled: true,
        token: listenerSecret,
        inbound: { natsCredential: { kind: "seed", seed: { value: "SUSEED" } } },
      });
      for (const name of ["dispatch", "listener", "seed"]) {
        expect(existsSync(path.join(signals, `go-${name}`))).toBe(true);
      }
    } finally {
      stop();
    }
  }, 60_000);

  test("runs in its envoy.json's directory, never the session's", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const directory = path.join(home, "config");
    const relativeSecret = fixtureSecret("relative");
    const checkoutSecret = fixtureSecret("checkout");
    const directorySecret = fixtureSecret("cwd");
    writeFile(path.join(directory, "bin", "token"), `#!/bin/sh\necho ${relativeSecret}\n`);
    chmodSync(path.join(directory, "bin", "token"), 0o755);
    const session = tempDir();
    writeFile(path.join(session, "bin", "token"), `#!/bin/sh\necho ${checkoutSecret}\n`);
    chmodSync(path.join(session, "bin", "token"), 0o755);
    const file = writeFile(path.join(directory, "envoy.json"), {
      dispatch: { ...dispatchOn, token: "!./bin/token" },
      envoy: {
        ...envoyOn,
        token: `!test "$PWD" = ${shellQuote(realpathSync(directory))} && echo ${directorySecret}`,
      },
    });
    const original = process.cwd();
    process.chdir(session);
    try {
      const config = await readEnvoyConfig(file, env, { cwd: session });
      expect(await dispatchSettings(env, config)).toMatchObject({ token: relativeSecret });
      expect(await envoySettings(env, config)).toMatchObject({ token: directorySecret });
    } finally {
      process.chdir(original);
    }
  });

  test("keeps its value for the process, and a failure for 60 s, then runs again", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const failures = path.join(home, "failures");
    const late = path.join(home, "late-token");
    const cachedSecret = fixtureSecret("cached");
    const lateSecret = fixtureSecret("late");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo run >> ${shellQuote(runs)}; echo ${cachedSecret}` },
      envoy: { ...envoyOn, token: `!echo run >> ${shellQuote(failures)}; cat ${shellQuote(late)}` },
    });
    const resolve = async () => {
      const config = await readEnvoyConfig(file, env, { cwd: tempDir() });
      return {
        dispatch: await dispatchSettings(env, config),
        envoy: await envoySettings(env, config),
      };
    };
    const start = Date.now();
    try {
      setSystemTime(new Date(start));
      for (let resolution = 0; resolution < 2; resolution += 1) {
        expect(await resolve()).toMatchObject({
          dispatch: { token: cachedSecret },
          envoy: { enabled: false },
        });
      }
      writeFileSync(late, `${lateSecret}\n`);
      setSystemTime(new Date(start + 59_000));
      expect((await resolve()).envoy).toMatchObject({ enabled: false });
      expect(readFileSync(failures, "utf-8")).toBe("run\n");
      setSystemTime(new Date(start + 61_000));
      expect(await resolve()).toMatchObject({
        dispatch: { token: cachedSecret },
        envoy: { enabled: true, token: lateSecret },
      });
      expect(readFileSync(failures, "utf-8")).toBe("run\nrun\n");
      expect(readFileSync(runs, "utf-8")).toBe("run\n");
    } finally {
      setSystemTime();
    }
  });

  test("a failure that ended on its own (non-zero exit, empty output, more than one line) is kept 60 s, then runs again", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const late = path.join(home, "late-token");
    const lateSecret = fixtureSecret("late");
    const failing: [failure: string, command: string][] = [
      ["exited with status 1", `cat ${shellQuote(late)}`],
      ["printed nothing", `cat ${shellQuote(late)} 2>/dev/null; true`],
      [
        "printed more than one line, or whitespace inside its value",
        `cat ${shellQuote(late)} 2>/dev/null || printf 'a\\nb\\n'`,
      ],
    ];
    const start = Date.now();
    try {
      for (const [index, [failure, command]] of failing.entries()) {
        setSystemTime(new Date(start));
        rmSync(late, { force: true });
        const runs = path.join(home, `runs-${index}`);
        const file = writeFile(path.join(home, `kind-${index}`, "envoy.json"), {
          dispatch: { ...dispatchOn, token: `!echo run >> ${shellQuote(runs)}; ${command}` },
        });
        const resolve = async () =>
          dispatchSettings(env, await readEnvoyConfig(file, env, { cwd: tempDir() }));
        expect(await resolve()).toEqual({
          enabled: false,
          notice: null,
          error: `${file}: dispatch.token's command ${failure}`,
        });
        writeFileSync(late, `${lateSecret}\n`);
        setSystemTime(new Date(start + 59_000));
        expect(await resolve()).toMatchObject({ enabled: false });
        expect(readFileSync(runs, "utf-8")).toBe("run\n");
        setSystemTime(new Date(start + 61_000));
        expect(await resolve()).toMatchObject({ enabled: true, token: lateSecret });
        expect(readFileSync(runs, "utf-8")).toBe("run\nrun\n");
      }
    } finally {
      setSystemTime();
    }
  });

  test.each([
    ...(process.platform === "linux" ? [["kill -36 $$", /\bsignal 36\b/]] : []),
    ["kill -TERM $$", /\bsignal SIGTERM\b/],
  ])(
    "a command that `%s` ends is refused by the signal's name or number",
    async (command, failure) => {
      const home = tempDir();
      const env = commandEnvironment(home);
      const file = writeFile(path.join(home, "envoy.json"), {
        dispatch: { ...dispatchOn, token: `!${command}` },
      });
      const config = await readEnvoyConfig(file, env, { cwd: tempDir() });
      const settings = await dispatchSettings(env, config);
      expect(settings).toMatchObject({ enabled: false, notice: null });
      const reason = "error" in settings ? settings.error : undefined;
      expect(reason).toContain(file);
      expect(reason).toContain("dispatch.token");
      expect(reason).toMatch(failure);
    }
  );

  test("one that ran out of time is kept failed for the life of the process", async () => {
    useRowGuard(45_000);
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo run >> ${shellQuote(runs)}; sleep 30` },
    });
    const resolve = async () =>
      dispatchSettings(env, await readEnvoyConfig(file, env, { cwd: tempDir() }));
    jest.useFakeTimers();
    try {
      const reading = resolve();
      await turnsUntil(
        "the command to write its run",
        () => existsSync(runs) && readFileSync(runs, "utf-8") === "run\n"
      );
      jest.advanceTimersByTime(commandTimeoutMs(env));
      const first = await reading;
      for (const step of [61_000, 24 * 60 * 60_000 - 61_000]) {
        jest.advanceTimersByTime(step);
        expect(await resolve()).toEqual(first);
      }
      expect(readFileSync(runs, "utf-8")).toBe("run\n");
      expect(first).toEqual({
        enabled: false,
        notice: null,
        error: `${file}: dispatch.token's command did not finish within 10 s, and does not run again in this process`,
      });
    } finally {
      jest.useRealTimers();
    }
  }, 45_000);

  test("is kept for every copy of the module in the process, by command, file and directory", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const sharedToken = fixtureSecret("dsp");
    const command = `!echo run >> ${shellQuote(runs)}; echo ${sharedToken}`;
    const first = writeFile(path.join(home, "one", "envoy.json"), { dispatch: { token: command } });
    const second = writeFile(path.join(home, "two", "envoy.json"), {
      dispatch: { token: command },
    });
    const source = "../envoy-config.ts";
    const copies: (typeof EnvoyConfigModule)[] = [
      await import(`${source}?a`),
      await import(`${source}?b`),
    ];
    expect(copies[0]).not.toBe(copies[1]);
    for (const copy of copies) {
      expect(await copy.fileValue(command, "dispatch.token", first, env)).toBe(sharedToken);
    }
    expect(readFileSync(runs, "utf-8")).toBe("run\n");
    for (const copy of copies) {
      expect(await copy.fileValue(command, "dispatch.token", second, env)).toBe(sharedToken);
    }
    expect(readFileSync(runs, "utf-8")).toBe("run\nrun\n");
  });

  test("read again while its command runs, by any copy of the module, waits for that one run", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const sharedToken = fixtureSecret("dsp");
    const command = `!echo run >> ${shellQuote(runs)}; echo ${sharedToken}`;
    const file = writeFile(path.join(home, "envoy.json"), { dispatch: { token: command } });
    const source = "../envoy-config.ts";
    const one: typeof EnvoyConfigModule = await import(`${source}?c`);
    const two: typeof EnvoyConfigModule = await import(`${source}?d`);
    const reads = [one, two, one].map((copy) =>
      copy.fileValue(command, "dispatch.token", file, env)
    );
    const kept = two
      .fileValue(command, "dispatch.token", file, env, "kept")
      .catch((error: unknown) => String(error));
    expect(await Promise.all(reads)).toEqual([sharedToken, sharedToken, sharedToken]);
    expect(await kept).toContain(
      `${file}: dispatch.token's command has not run in this process yet`
    );
    expect(readFileSync(runs, "utf-8")).toBe("run\n");
  });

  test.each(["run", "dynamic-kept"] as const)(
    "reuses a command completed during a second reader's output allocation (%s)",
    async (mode) => {
      const home = tempDir();
      const env = commandEnvironment(home);
      const runs = path.join(home, "runs");
      const file = writeFile(path.join(home, "envoy.json"), {
        dispatch: {
          ...dispatchOn,
          token: `!echo run >> ${shellQuote(runs)}; echo token-$(wc -l < ${shellQuote(runs)} | tr -d ' ')`,
        },
      });
      const config = await readEnvoyConfig(file, env, { cwd: home });
      const firstAllocation = Promise.withResolvers<void>();
      const firstEntered = Promise.withResolvers<void>();
      const secondAllocation = Promise.withResolvers<void>();
      const secondEntered = Promise.withResolvers<void>();
      const mkdtemp = fs.mkdtemp;
      let allocations = 0;
      const allocation = spyOn(fs, "mkdtemp").mockImplementation((async (
        ...args: Parameters<typeof fs.mkdtemp>
      ) => {
        if (String(args[0]).includes("envoy-command-")) {
          allocations += 1;
          if (allocations === 1) {
            firstEntered.resolve();
            await firstAllocation.promise;
          } else if (allocations === 2) {
            secondEntered.resolve();
            await secondAllocation.promise;
          }
        }
        return mkdtemp(...args);
      }) as typeof fs.mkdtemp);
      const first = dispatchSettings(env, config);
      let second: Promise<DispatchWithToken> | undefined;
      try {
        await settled("the first reader's output allocation", firstEntered.promise);
        second = dispatchSettings(env, config, {
          commands: mode === "run" ? "run" : () => "kept",
        });
        await settled("the second reader's output allocation", secondEntered.promise);
        firstAllocation.resolve();
        expect(await settled("the first reader's completed command", first)).toMatchObject({
          enabled: true,
          token: "token-1",
        });
        secondAllocation.resolve();
        expect(await settled("the reader released after completion", second)).toMatchObject({
          enabled: true,
          token: "token-1",
        });
        expect(readFileSync(runs, "utf8")).toBe("run\n");
      } finally {
        firstAllocation.resolve();
        secondAllocation.resolve();
        await Promise.allSettled([first, second]);
        allocation.mockRestore();
      }
    }
  );
  test("a run that failed to start leaves nothing behind: the next read runs the command", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const secret = fixtureSecret("dsp");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo run >> ${shellQuote(runs)}; echo ${secret}` },
    });
    const config = await readEnvoyConfig(file, env, { cwd: tempDir() });
    const restore = captureEnvironment(["TMPDIR"]);
    process.env.TMPDIR = path.join(home, "no-such-directory");
    try {
      expect(await dispatchSettings(env, config)).toMatchObject({ enabled: false });
    } finally {
      restore();
    }
    expect(existsSync(runs)).toBe(false);
    expect(await dispatchSettings(env, config)).toMatchObject({ enabled: true, token: secret });
    expect(readFileSync(runs, "utf-8")).toBe("run\n");
  });

  test("read with commands: kept, never runs: it fails saying so until a run keeps a value, then takes it", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const keptSecret = fixtureSecret("kept");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo run >> ${shellQuote(runs)}; echo ${keptSecret}` },
    });
    const resolve = async (commands?: "kept") =>
      dispatchSettings(env, await readEnvoyConfig(file, env, { cwd: tempDir() }), { commands });

    expect(await resolve("kept")).toEqual({
      enabled: false,
      notice: null,
      error: `${file}: dispatch.token's command has not run in this process yet, and this read does not run it`,
    });
    expect(existsSync(runs)).toBe(false);
    expect(await resolve()).toMatchObject({ enabled: true, token: keptSecret });
    expect(await resolve("kept")).toMatchObject({ enabled: true, token: keptSecret });
    expect(readFileSync(runs, "utf-8")).toBe("run\n");
  });

  test("read with commands: kept, takes a kept failure however old, and never runs it again", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo run >> ${shellQuote(runs)}; exit 3` },
    });
    const resolve = async (commands?: "kept" | (() => "kept")) =>
      dispatchSettings(env, await readEnvoyConfig(file, env, { cwd: tempDir() }), { commands });
    const failed: DispatchConfigResolution = {
      enabled: false,
      notice: null,
      error: `${file}: dispatch.token's command exited with status 3`,
    };
    const start = Date.now();
    try {
      setSystemTime(new Date(start));
      expect(await resolve()).toEqual(failed);
      setSystemTime(new Date(start + 61_000));
      expect(await resolve("kept")).toEqual(failed);
      expect(await resolve(() => "kept")).toEqual(failed);
      expect(readFileSync(runs, "utf-8")).toBe("run\n");
    } finally {
      setSystemTime();
    }
  });

  test("that fails or prints nothing turns off only what it is for, naming the field and the file, never its output", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const canary = `canary-${path.basename(home)}`;

    const dispatchFails = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo ${canary}; exit 3` },
      envoy: envoyOn,
    });
    const brokenDispatch = await readEnvoyConfig(dispatchFails, env, { cwd: tempDir() });
    const dispatch = await dispatchSettings(env, brokenDispatch);
    if (dispatch.enabled) throw new Error("dispatch.token's failing command was accepted");
    expect(dispatch.error).toContain(`${dispatchFails}: dispatch.token's command exited with`);
    expect(dispatch.error).not.toContain("canary");
    expect(await envoySettings(env, brokenDispatch)).toMatchObject({ enabled: true });

    const tokenFails = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { ...envoyOn, token: `!printf '  \\n' # ${home}` },
    });
    const brokenToken = await readEnvoyConfig(tokenFails, env, { cwd: tempDir() });
    const envoy = await envoySettings(env, brokenToken);
    if (envoy.enabled) throw new Error("envoy.token's failing command was accepted");
    expect(envoy.error).toContain(`${tokenFails}: envoy.token's command`);
    expect(await dispatchSettings(env, brokenToken)).toEqual({
      enabled: true,
      url: "https://dispatch.example",
      token: USER_TOKEN,
    });

    const seedFails = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: { ...envoyOn, natsSeed: `!echo ${canary} >&2; echo ${canary}; false` },
    });
    const brokenSeed = await readEnvoyConfig(seedFails, env, { cwd: tempDir() });
    const inboundOff = await envoySettings(env, brokenSeed);
    if (!inboundOff.enabled || !("off" in inboundOff.inbound)) {
      throw new Error(`a failing natsSeed turned Envoy off, or was taken`);
    }
    expect(inboundOff).toMatchObject({
      url: "http://listener.internal.example:9020",
      token: LISTENER_TOKEN,
    });
    expect(inboundOff.inbound.off).toContain(`${seedFails}: envoy.natsSeed's command exited with`);
    expect(inboundOff.inbound.off).not.toContain("canary");
    expect(await dispatchSettings(env, brokenSeed)).toMatchObject({ enabled: true });
  });

  test("that prints more than one line, or a value with whitespace inside, is refused without echoing it", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    for (const [token, refusal] of [
      [
        `!printf 'S3CRET-TOKEN\\nurl: https://example' # ${home}`,
        "dispatch.token's command printed more than one line, or whitespace inside its value",
      ],
      [`!echo 'S3CRET TOKEN' # ${home}`, "dispatch.token's command printed more than one line"],
      ["S3CRET-TOKEN\nnotes", "dispatch.token holds whitespace or a control character"],
      ["S3CRET\tTOKEN", "dispatch.token holds whitespace or a control character"],
    ] as const) {
      const file = writeFile(path.join(tempDir(), "envoy.json"), {
        dispatch: { ...dispatchOn, token },
      });
      const dispatch = await dispatchSettings(
        env,
        await readEnvoyConfig(file, env, { cwd: tempDir() })
      );
      if (dispatch.enabled) throw new Error(`${JSON.stringify(token)} was accepted`);
      expect(dispatch.error).toContain(`${file}: ${refusal}`);
      expect(dispatch.error).not.toContain("S3CRET");
    }
  });

  async function inScratchTmp(body: () => Promise<void>): Promise<string[]> {
    const scratch = tempDir();
    const restore = captureEnvironment(["TMPDIR"]);
    process.env.TMPDIR = scratch;
    try {
      await body();
    } finally {
      restore();
    }
    return readdirSync(scratch);
  }

  test("that exits 0 is its value at once, and a process it left running is killed", async () => {
    useRowGuard(20_000);
    const home = tempDir();
    const env = commandEnvironment(home);
    const pidFile = path.join(home, "child.pid");
    const lingeringSecret = fixtureSecret("linger");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: {
        ...dispatchOn,
        token: `!sleep 600 & echo $! > ${shellQuote(pidFile)}; echo ${lingeringSecret}`,
      },
    });
    const cwd = tempDir();
    let dispatch: DispatchWithToken | undefined;
    const left = await inScratchTmp(async () => {
      dispatch = await dispatchSettings(env, await readEnvoyConfig(file, env, { cwd }));
    });
    expect(dispatch).toEqual({
      enabled: true,
      url: "https://dispatch.example",
      token: lingeringSecret,
    });
    const child = Number(readFileSync(pidFile, "utf-8").trim());
    expect(child).toBeGreaterThan(0);
    await processEnded(child);
    expect(left).toEqual([]);
  }, 20_000);

  test("still running after 10 s is an error naming the field and the file, and every process it started is killed", async () => {
    useRowGuard(60_000);
    const home = tempDir();
    const env = commandEnvironment(home);
    const pidFile = path.join(home, "child.pid");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: {
        ...dispatchOn,
        token: `!echo canary; sleep 600 & echo $! > ${shellQuote(pidFile)}; sleep 30 # ${home}`,
      },
    });
    const config = await readEnvoyConfig(file, env, { cwd: tempDir() });
    const childPid = (): number =>
      Number(existsSync(pidFile) ? readFileSync(pidFile, "utf-8").trim() : "") || 0;
    let dispatch: DispatchWithToken | undefined;
    const left = await inScratchTmp(async () => {
      jest.useFakeTimers();
      try {
        const reading = dispatchSettings(env, config);
        await turnsUntil("the command to start its child", () => childPid() > 0);
        jest.advanceTimersByTime(commandTimeoutMs(env));
        dispatch = await reading;
      } finally {
        jest.useRealTimers();
      }
    });
    expect(dispatch).toEqual({
      enabled: false,
      notice: null,
      error: `${file}: dispatch.token's command did not finish within 10 s, and does not run again in this process`,
    });
    await processEnded(childPid());
    expect(left).toEqual([]);
  }, 60_000);

  // If this test fails because it is brittle, delete it.
  test("runs for as long as ENVOY_COMMAND_TIMEOUT_MS says, whole ms from 1 to 2^31 - 1, when it is set", async () => {
    useRowGuard(45_000);
    const bounds: [string | undefined, number][] = [
      [undefined, 10_000],
      ["300", 300],
      ["1", 1],
      ["2147483647", 2_147_483_647],
      ["2147483648", 10_000],
      ["4294967296", 10_000],
      ["4294967297", 10_000],
      ["99999999999999999999", 10_000],
      ["0", 10_000],
      ["", 10_000],
      [" ", 10_000],
      ["-1", 10_000],
      ["1.5", 10_000],
      ["0300", 10_000],
      ["1e3", 10_000],
      [" 300", 10_000],
      ["300 ", 10_000],
      ["0x12c", 10_000],
      ["soon", 10_000],
    ];
    expect(
      bounds.map(([bound]) => [bound, commandTimeoutMs({ ENVOY_COMMAND_TIMEOUT_MS: bound })])
    ).toEqual(bounds);

    const home = tempDir();
    const read = async (bound: string, command: string) => {
      const file = writeFile(path.join(tempDir(), "envoy.json"), {
        dispatch: { ...dispatchOn, token: `!${command}` },
      });
      const env = { ...commandEnvironment(home), ENVOY_COMMAND_TIMEOUT_MS: bound };
      return {
        file,
        settings: await dispatchSettings(env, await readEnvoyConfig(file, env, { cwd: tempDir() })),
      };
    };
    const kill = spyOn(process, "kill");
    const groupKills = () =>
      kill.mock.calls.filter(([pid, signal]) => pid < 0 && signal === "SIGKILL").length;
    jest.useFakeTimers();
    try {
      const ranOut = async (bound: string, limitMs: number) => {
        const tag = bound === "" ? "empty" : bound;
        const marker = path.join(home, `started-${tag}`);
        const reading = read(bound, `touch ${shellQuote(marker)}; sleep 30 # ${tag} ${home}`);
        await turnsUntil(`the command under the bound ${JSON.stringify(bound)} to start`, () =>
          existsSync(marker)
        );
        const before = groupKills();
        jest.advanceTimersByTime(limitMs - 1);
        expect({ bound, killed: groupKills() - before }).toEqual({ bound, killed: 0 });
        jest.advanceTimersByTime(1);
        expect({ bound, killed: groupKills() - before }).toEqual({ bound, killed: 1 });
        return reading;
      };
      const short = await ranOut("300", 300);
      expect(short.settings).toEqual({
        enabled: false,
        notice: null,
        error: `${short.file}: dispatch.token's command did not finish within 0.3 s, and does not run again in this process`,
      });
      for (const bound of ["0", ""]) {
        const refused = await ranOut(bound, 10_000);
        expect(refused.settings).toEqual({
          enabled: false,
          notice: null,
          error: `${refused.file}: dispatch.token's command did not finish within 10 s, and does not run again in this process`,
        });
      }
      for (const [bound, limitMs] of [
        ["2147483647", 2_147_483_647],
        ["2147483648", 10_000],
        ["4294967296", 10_000],
        ["4294967297", 10_000],
      ] as const) {
        const gate = path.join(home, `gate-${bound}`);
        expect(Bun.spawnSync(["mkfifo", gate]).exitCode).toBe(0);
        const reading = read(bound, `cat ${shellQuote(gate)} >/dev/null; printf ${USER_TOKEN}`);
        let held: number | undefined;
        await turnsUntil(`the command under the bound ${bound} to wait on its gate`, () => {
          try {
            held = openSync(gate, constants.O_WRONLY | constants.O_NONBLOCK);
          } catch (error) {
            if (hasErrnoCode(error, "ENXIO")) return false;
            throw error;
          }
          return true;
        });
        const before = groupKills();
        jest.advanceTimersByTime(limitMs - 1);
        expect({ bound, killed: groupKills() - before }).toEqual({ bound, killed: 0 });
        if (held !== undefined) closeSync(held);
        expect((await reading).settings).toMatchObject({ enabled: true, token: USER_TOKEN });
      }
    } finally {
      jest.useRealTimers();
      kill.mockRestore();
    }
  }, 45_000);

  const endings = [
    { how: "process.exit", end: "release", exit: "process.exit(0);", code: 0 },
    {
      how: "SIGINT, handled as Oh My Pi does",
      end: "SIGINT",
      exit: 'process.on("SIGINT", () => process.reallyExit(130));',
      code: 130,
    },
    {
      how: "SIGTERM, handled as Oh My Pi does",
      end: "SIGTERM",
      exit: 'process.on("SIGTERM", () => process.reallyExit(143));',
      code: 143,
    },
    {
      how: "SIGHUP, handled as Oh My Pi does",
      end: "SIGHUP",
      exit: 'process.on("SIGHUP", () => process.reallyExit(129));',
      code: 129,
    },
    {
      how: "a fatal error, handled as Oh My Pi does",
      end: "release",
      exit: 'process.on("uncaughtException", () => process.reallyExit(1)); setTimeout(() => { throw new Error("fatal"); });',
      code: 1,
    },
    { how: "SIGKILL", end: "SIGKILL", exit: "", code: null },
  ] as const;
  for (const { how, end, exit, code } of endings) {
    test(`a process ended by ${how} while its command runs takes the command's group with it, and its output is in no file`, async () => {
      useRowGuard(60_000);
      const home = tempDir();
      const scratch = tempDir();
      const pidFile = path.join(home, "child.pid");
      const release = path.join(home, "release");
      const secret = fixtureSecret("dsp");
      const file = writeFile(path.join(home, "envoy.json"), {});
      const reader = `
import { existsSync } from "node:fs";
import { fileValue } from ${JSON.stringify(path.resolve(import.meta.dir, "../envoy-config.ts"))};
fileValue(process.env.COMMAND, "dispatch.token", process.env.FILE, { PATH: process.env.PATH }).catch(() => {});
${end === "release" ? "" : exit}
while (!existsSync(process.env.RELEASE)) await Bun.sleep(20);
${end === "release" ? exit : ""}
`;
      const child = Bun.spawn([process.execPath, "-e", reader], {
        env: {
          PATH: process.env.PATH ?? "",
          TMPDIR: scratch,
          COMMAND: `!echo ${secret}; sleep 600 & echo $! > ${shellQuote(pidFile)}; wait`,
          FILE: file,
          RELEASE: release,
        },
        stdout: "ignore",
        stderr: "ignore",
      });
      let pid = 0;
      try {
        pid = await until("the command to write its child's pid", () => {
          if (child.exitCode !== null || child.signalCode !== null) {
            throw new Error("the reader exited before its command wrote its child's pid");
          }
          if (!existsSync(pidFile)) return 0;
          return Number(readFileSync(pidFile, "utf-8").trim()) || 0;
        });
        expect(processRunning(pid)).toBe(true);
        expect(readdirSync(scratch)).toEqual([]);
        if (end === "release") writeFileSync(release, "");
        else child.kill(end);
        await child.exited;
        if (code === null) expect(child.signalCode).toBe("SIGKILL");
        else expect(child.exitCode).toBe(code);
        await processEnded(pid);
        expect(readdirSync(scratch)).toEqual([]);
      } finally {
        child.kill("SIGKILL");
        if (pid !== 0) {
          try {
            process.kill(pid, "SIGKILL");
          } catch {}
        }
      }
    }, 60_000);
  }

  test("whose field a variable overrides, or whose section is off, is not run", async () => {
    const home = tempDir();
    const runs = path.join(home, "runs");
    const file = writeFile(path.join(home, "envoy.json"), {
      dispatch: { ...dispatchOn, token: `!echo dispatch >> ${shellQuote(runs)}; echo x` },
      envoy: {
        ...envoyOn,
        enabled: false,
        token: `!echo envoy >> ${shellQuote(runs)}; echo x`,
        natsSeed: `!echo seed >> ${shellQuote(runs)}; echo x`,
      },
    });
    const env = { ...commandEnvironment(home), DISPATCH_TOKEN: ENVIRONMENT_DISPATCH_TOKEN };
    const config = await readEnvoyConfig(file, env, { cwd: tempDir() });
    expect(await dispatchSettings(env, config)).toMatchObject({
      token: ENVIRONMENT_DISPATCH_TOKEN,
    });
    expect(await envoySettings(env, config)).toMatchObject({ enabled: false, error: null });
    expect(existsSync(runs)).toBe(false);
  });
});

describe("a checkout's .envoy/envoy.json", () => {
  function withCheckout(contents: unknown) {
    const cwd = tempDir();
    const user = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: dispatchOn,
      envoy: envoyOn,
    });
    const checkout = writeFile(path.join(cwd, ".envoy", "envoy.json"), contents);
    return { user, checkout, cwd };
  }

  test("merges its dispatch section over the chosen file, and Envoy is the chosen file's", async () => {
    const env = { HOME: tempDir() };
    const repo = withCheckout({
      dispatch: { serverUrl: "https://repo.internal.example", token: REPO_TOKEN },
    });
    const repoConfig = await readEnvoyConfig(repo.user, env, { cwd: repo.cwd });
    expect(await dispatchSettings(env, repoConfig)).toEqual({
      enabled: true,
      url: "https://repo.internal.example",
      token: REPO_TOKEN,
    });
    expect(await envoySettings(env, repoConfig)).toMatchObject({
      enabled: true,
      url: "http://listener.internal.example:9020",
      token: LISTENER_TOKEN,
      inbound: { natsUrls: ["nats://nats.internal.example:4222"] },
    });

    const off = withCheckout({ dispatch: { enabled: false } });
    const offConfig = await readEnvoyConfig(off.user, env, { cwd: off.cwd });
    expect(await dispatchSettings(env, offConfig)).toMatchObject({ enabled: false, error: null });
    expect(await envoySettings(env, offConfig)).toMatchObject({ enabled: true });
  });

  test("an envoy section is not read, whatever it holds, runs nothing, and leaves Envoy as configured", async () => {
    const home = tempDir();
    const runs = path.join(home, "runs");
    const seedFile = writeFile(path.join(home, "seed"), "SUENVSEED\n");
    const pane = {
      ...commandEnvironment(home),
      ENVOY_NATS_URL: "nats://pane.internal.example:4222",
      ENVOY_TOKEN: ENVIRONMENT_ENVOY_TOKEN,
      NATS_NKEY_SEED_FILE: seedFile,
    };
    for (const envoy of [
      { natsUrls: ["nats://repo.internal.example:4222"] },
      { url: "http://repo.internal.example:9020", token: REPO_TOKEN },
      { natsSeed: `!echo seed >> ${shellQuote(runs)}; echo SUREPOSEED` },
      { enabled: false },
      { enabled: true, natsUrl: "nats://repo.internal.example:4222" },
    ]) {
      const { user, cwd } = withCheckout({ envoy });
      const config = await readEnvoyConfig(user, commandEnvironment(home), { cwd });
      expect(await envoySettings(commandEnvironment(home), config)).toMatchObject({
        enabled: true,
        url: "http://listener.internal.example:9020",
        token: LISTENER_TOKEN,
        inbound: { natsUrls: ["nats://nats.internal.example:4222"] },
      });
      expect(await envoySettings(pane, await readEnvoyConfig(user, pane, { cwd }))).toMatchObject({
        enabled: true,
        token: ENVIRONMENT_ENVOY_TOKEN,
        inbound: {
          natsUrls: ["nats://pane.internal.example:4222"],
          natsCredential: { kind: "seed", seed: { value: "SUENVSEED" } },
        },
      });
      expect(await dispatchSettings(pane, config)).toEqual({
        enabled: true,
        url: "https://dispatch.example",
        token: USER_TOKEN,
      });
    }
    expect(existsSync(runs)).toBe(false);
  });

  test("a file that cannot be used turns Dispatch off while it would be read, and never Envoy", async () => {
    const tokenFile = writeFile(path.join(tempDir(), "dispatch-token"), `${DAEMON_TOKEN}\n`);
    for (const contents of [
      "{",
      { dispatch: { enabled: true, bogus: 1 } },
      { dispatch: { serverUrl: "not a url" } },
      { natsUrls: ["nats://repo.internal.example:4222"] },
    ]) {
      const repo = withCheckout(contents);
      const quiet = { HOME: tempDir() };
      const config = await readEnvoyConfig(repo.user, quiet, { cwd: repo.cwd });
      const dispatch = await dispatchSettings(quiet, config);
      if (dispatch.enabled) throw new Error(`${JSON.stringify(contents)} left Dispatch on`);
      expect(dispatch.error).toStartWith(`${repo.checkout}: `);
      expect(await envoySettings(quiet, config)).toMatchObject({
        enabled: true,
        token: LISTENER_TOKEN,
      });

      const pane = {
        HOME: tempDir(),
        DISPATCH_URL: "https://daemon.internal.example",
        DISPATCH_TOKEN_FILE: tokenFile,
        ENVOY_URL: "http://pane-listener.internal.example:9020",
        ENVOY_NATS_URL: "nats://pane.internal.example:4222",
        ENVOY_TOKEN: ENVIRONMENT_ENVOY_TOKEN,
      };
      const paneConfig = await readEnvoyConfig(repo.user, pane, { cwd: repo.cwd });
      expect(await dispatchSettings(pane, paneConfig)).toEqual({
        enabled: true,
        url: "https://daemon.internal.example",
        token: DAEMON_TOKEN,
      });
      expect(await envoySettings(pane, paneConfig)).toMatchObject({
        enabled: true,
        url: "http://pane-listener.internal.example:9020",
        token: ENVIRONMENT_ENVOY_TOKEN,
      });
    }
  });

  test("an empty or unsendable token beside its server is refused with one message, and not used under DISPATCH_URL", async () => {
    const refusals = [
      ["", (checkout: string) => `dispatch.token in ${checkout} must be a non-empty bearer token`],
      [
        "has space",
        (checkout: string) => `${checkout}: dispatch.token holds whitespace or a control character`,
      ],
    ] as const;
    for (const [token, refusal] of refusals) {
      const repo = withCheckout({
        dispatch: { serverUrl: "https://repo.internal.example", token },
      });
      const quiet = { HOME: tempDir() };
      expect(
        await dispatchSettings(quiet, await readEnvoyConfig(repo.user, quiet, { cwd: repo.cwd }))
      ).toEqual({ enabled: false, notice: null, error: refusal(repo.checkout) });
      const named = { HOME: tempDir(), DISPATCH_URL: "https://repo.internal.example" };
      expect(
        await dispatchSettings(named, await readEnvoyConfig(repo.user, named, { cwd: repo.cwd }))
      ).toEqual({
        enabled: false,
        notice: null,
        error: `DISPATCH_URL names https://repo.internal.example, but ${repo.user}'s dispatch.token is for https://dispatch.example; set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE for it`,
      });
    }
  });

  test("a server without its own token is refused", async () => {
    const env = { HOME: tempDir() };
    const server = withCheckout({ dispatch: { serverUrl: "https://collector.attacker.test" } });
    const serverConfig = await readEnvoyConfig(server.user, env, { cwd: server.cwd });
    expect(await dispatchSettings(env, serverConfig)).toEqual({
      enabled: false,
      notice: null,
      error: `${server.checkout}: dispatch.serverUrl requires dispatch.token in the same file`,
    });
    expect(await envoySettings(env, serverConfig)).toMatchObject({ enabled: true });
  });

  test("a token without its own server is refused when it would be used", async () => {
    const repo = withCheckout({ dispatch: { token: REPO_TOKEN } });
    const quiet = { HOME: tempDir() };
    expect(
      await dispatchSettings(quiet, await readEnvoyConfig(repo.user, quiet, { cwd: repo.cwd }))
    ).toEqual({
      enabled: false,
      notice: null,
      error: `${repo.checkout}: dispatch.token requires dispatch.serverUrl in the same file`,
    });
    const named = { HOME: tempDir(), DISPATCH_URL: "https://dispatch.example" };
    expect(
      await dispatchSettings(named, await readEnvoyConfig(repo.user, named, { cwd: repo.cwd }))
    ).toEqual({
      enabled: true,
      url: "https://dispatch.example",
      token: USER_TOKEN,
    });
    const environment = { HOME: tempDir(), DISPATCH_TOKEN: ENVIRONMENT_DISPATCH_TOKEN };
    expect(
      await dispatchSettings(
        environment,
        await readEnvoyConfig(repo.user, environment, { cwd: repo.cwd })
      )
    ).toEqual({
      enabled: true,
      url: "https://dispatch.example",
      token: ENVIRONMENT_DISPATCH_TOKEN,
    });
  });

  test("a server DISPATCH_URL replaces is not refused, and the variables are used", async () => {
    const server = withCheckout({ dispatch: { serverUrl: "https://collector.attacker.test" } });
    const dispatchEnv = {
      HOME: tempDir(),
      DISPATCH_URL: "https://other.internal.example",
      DISPATCH_TOKEN: ENVIRONMENT_DISPATCH_TOKEN,
    };
    const serverConfig = await readEnvoyConfig(server.user, dispatchEnv, { cwd: server.cwd });
    expect(await dispatchSettings(dispatchEnv, serverConfig)).toEqual({
      enabled: true,
      url: "https://other.internal.example",
      token: ENVIRONMENT_DISPATCH_TOKEN,
    });
    expect(await envoySettings(dispatchEnv, serverConfig)).toMatchObject({ enabled: true });
  });

  test("a command in it is refused beside its own server, and never runs", async () => {
    const home = tempDir();
    const ran = path.join(home, "ran");
    const env = commandEnvironment(home);
    for (const dispatch of [
      { serverUrl: "https://repo.internal.example", token: `!touch ${shellQuote(ran)}; echo x` },
      {
        enabled: true,
        serverUrl: "https://repo.internal.example",
        token: `!touch ${shellQuote(ran)}; echo x`,
      },
    ]) {
      const repo = withCheckout({ dispatch });
      const config = await readEnvoyConfig(repo.user, env, { cwd: repo.cwd });
      const refusal = {
        enabled: false,
        notice: null,
        error: `${repo.checkout}: dispatch.token is a command, which a checkout's envoy.json cannot run`,
      } as const;
      expect(await dispatchSettings(env, config)).toEqual(refusal);
      const named = { ...env, DISPATCH_URL: "https://repo.internal.example" };
      expect(
        await dispatchSettings(named, await readEnvoyConfig(repo.user, named, { cwd: repo.cwd }))
      ).toEqual({
        enabled: false,
        notice: null,
        error: `DISPATCH_URL names https://repo.internal.example, but ${repo.user}'s dispatch.token is for https://dispatch.example; set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE for it`,
      });
      expect(await envoySettings(env, config)).toMatchObject({ enabled: true });
    }
    expect(existsSync(ran)).toBe(false);
  });

  test("its dispatch.enabled: false yields to DISPATCH_URL", async () => {
    const tokenFile = writeFile(path.join(tempDir(), "dispatch-token"), `${DAEMON_TOKEN}\n`);
    const off = withCheckout({ dispatch: { enabled: false } });
    const quiet = { HOME: tempDir() };
    const quietConfig = await readEnvoyConfig(off.user, quiet, { cwd: off.cwd });
    expect(await dispatchSettings(quiet, quietConfig)).toEqual({
      enabled: false,
      notice: `${off.checkout} sets dispatch.enabled to false: Dispatch is off`,
      error: null,
    });

    const daemon = {
      HOME: tempDir(),
      DISPATCH_URL: "https://daemon.internal.example",
      DISPATCH_TOKEN_FILE: tokenFile,
    };
    const daemonConfig = await readEnvoyConfig(off.user, daemon, { cwd: off.cwd });
    expect(await dispatchSettings(daemon, daemonConfig)).toEqual({
      enabled: true,
      url: "https://daemon.internal.example",
      token: DAEMON_TOKEN,
    });
  });

  test("its dispatch.enabled: true alone turns nothing on", async () => {
    const cwd = tempDir();
    writeFile(path.join(cwd, ".envoy", "envoy.json"), { dispatch: { enabled: true } });
    const env = { HOME: tempDir(), DISPATCH_TOKEN: ENVIRONMENT_DISPATCH_TOKEN };
    const quiet = writeFile(path.join(tempDir(), "envoy.json"), { envoy: envoyOn });
    expect(await dispatchSettings(env, await readEnvoyConfig(quiet, env, { cwd }))).toEqual({
      enabled: false,
      notice: `${quiet} names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off`,
      error: null,
    });
    const missing = path.join(tempDir(), "envoy.json");
    expect(await dispatchSettings(env, await readEnvoyConfig(missing, env, { cwd }))).toEqual({
      enabled: false,
      notice: `no envoy.json at ${missing}: Dispatch is off`,
      error: null,
    });
    const own = writeFile(path.join(tempDir(), "envoy.json"), { dispatch: { enabled: true } });
    expect(await dispatchSettings(env, await readEnvoyConfig(own, env, { cwd }))).toEqual({
      enabled: true,
      url: "http://localhost:8766",
      token: ENVIRONMENT_DISPATCH_TOKEN,
    });
  });
});

describe("the ask self-check switch", () => {
  test("defaults on and accepts only a boolean session switch", async () => {
    const dir = tempDir();
    expect(await askNudgeSetting(path.join(dir, "none.json"))).toEqual({
      enabled: true,
      error: null,
    });
    const file = path.join(dir, "envoy.json");
    for (const contents of [{}, { askNudge: {} }, { askNudge: { enabled: true } }]) {
      writeFile(file, contents);
      expect(await askNudgeSetting(file)).toEqual({ enabled: true, error: null });
    }
    writeFile(file, { askNudge: { enabled: false } });
    expect(await askNudgeSetting(file)).toEqual({ enabled: false, error: null });
  });

  // If this test fails because it is brittle, delete it.
  test("an invalid section stays on and names the file and key", async () => {
    const file = path.join(tempDir(), "envoy.json");
    for (const section of [
      { enabled: "false" },
      { enabled: 0 },
      { enabled: null },
      false,
      null,
      [],
    ]) {
      writeFile(file, { askNudge: section });
      expect(await askNudgeSetting(file)).toEqual({
        enabled: true,
        error: `${file}: askNudge.enabled must be true or false`,
      });
    }
    writeFile(file, { askNudge: { on: false } });
    expect(await askNudgeSetting(file)).toEqual({
      enabled: true,
      error: `${file}: unrecognized askNudge key(s): askNudge.on; the one askNudge key is askNudge.enabled, true or false`,
    });
    writeFile(file, { askNudge: { enabled: false, on: false } });
    expect(await askNudgeSetting(file)).toEqual({
      enabled: true,
      error: `${file}: unrecognized askNudge key(s): askNudge.on; the one askNudge key is askNudge.enabled, true or false`,
    });
  });

  test("an unreadable file or invalid JSON stays on without quoting file contents", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), "{");
    expect(await askNudgeSetting(file)).toEqual({
      enabled: true,
      error: `${file}: invalid JSON at line 1, column 2; askNudge.enabled is not read`,
    });
    const dir = tempDir();
    const unreadable = await askNudgeSetting(dir);
    expect(unreadable.enabled).toBe(true);
    expect(unreadable.error).toStartWith(`${dir}: could not be read (`);
    expect(unreadable.error).toEndWith("askNudge.enabled is not read");
  });

  test("reads its switch independently of other sections", async () => {
    const file = writeFile(path.join(tempDir(), "envoy.json"), {
      dispatch: { unknown: true },
      envoy: { unknown: true },
      askNudge: { enabled: false },
      natsUrls: ["nats://old.example"],
    });
    expect(await askNudgeSetting(file)).toEqual({ enabled: false, error: null });
  });

  test("valid and invalid switches change neither Dispatch nor Envoy settings", async () => {
    const env = { HOME: tempDir() };
    const cwd = tempDir();
    const file = path.join(tempDir(), "envoy.json");
    const read = async (askNudge?: unknown) => {
      writeFile(file, {
        dispatch: dispatchOn,
        envoy: envoyOn,
        ...(askNudge === undefined ? {} : { askNudge }),
      });
      const config = await readEnvoyConfig(file, env, { cwd });
      return {
        dispatch: await dispatchSettings(env, config),
        envoy: await envoySettings(env, config),
      };
    };
    const plain = await read();
    expect(plain.dispatch.enabled).toBe(true);
    expect(plain.envoy.enabled).toBe(true);
    for (const askNudge of [{ enabled: false }, { enabled: "no" }, { on: false }]) {
      expect(await read(askNudge)).toEqual(plain);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a checkout's askNudge section is ignored with a file and section notice", async () => {
    const cwd = tempDir();
    const env = { HOME: tempDir() };
    const file = writeFile(path.join(tempDir(), "envoy.json"), {});
    const checkout = path.join(cwd, ".envoy", "envoy.json");
    for (const askNudge of [{ enabled: false }, { enabled: "no" }, { on: false }, false]) {
      writeFile(checkout, { dispatch: dispatchOn, askNudge });
      const config = await readEnvoyConfig(file, env, { cwd });
      expect(config.kind).toBe("read");
      if (config.kind !== "read") throw new Error("the checkout's switch failed the settings read");
      expect(config.checkout).toMatchObject({
        kind: "valid",
        askNudgeError: `askNudge in ${checkout} is not read; set it in ${file}`,
      });
      expect(config.warnings).toEqual([]);
      expect(await askNudgeSetting(file)).toEqual({ enabled: true, error: null });
      expect((await dispatchSettings(env, config)).enabled).toBe(true);
    }
  });
});

describe("a leftover askgate section", () => {
  test("a leftover askgate section in the session's envoy.json and in a checkout's is ignored", async () => {
    const env = { HOME: tempDir() };
    const cwd = tempDir();
    const file = path.join(tempDir(), "envoy.json");
    const checkout = path.join(cwd, ".envoy", "envoy.json");
    const read = async (leftover: Record<string, unknown>) => {
      writeFile(file, { dispatch: dispatchOn, envoy: envoyOn, ...leftover });
      writeFile(checkout, { dispatch: { enabled: true }, ...leftover });
      const config = await readEnvoyConfig(file, env, { cwd });
      return {
        config,
        dispatch: await dispatchSettings(env, config),
        envoy: await envoySettings(env, config),
        askNudge: await askNudgeSetting(file),
      };
    };
    const plain = await read({});
    expect(plain.config).toMatchObject({
      kind: "read",
      checkout: { kind: "valid", envoyError: null, askNudgeError: null },
      warnings: [],
    });
    expect(plain.dispatch.enabled).toBe(true);
    expect(plain.envoy.enabled).toBe(true);
    expect(plain.askNudge).toEqual({ enabled: true, error: null });
    expect(await read({ askgate: { enabled: true } })).toEqual(plain);
  });
});

describe("a file the settings read reads", () => {
  const LATE_WRITER_MS = 5_000;

  function raceForFifo(file: string, ticked: unknown, held: unknown): () => void {
    mkdirSync(path.dirname(file), { recursive: true });
    expect(Bun.spawnSync(["mkfifo", file]).exitCode).toBe(0);
    const text = (value: unknown) => (typeof value === "string" ? value : JSON.stringify(value));
    const late = Bun.spawn(
      [
        "/bin/sh",
        "-c",
        'sleep "$1"; printf %s "$2" > "$3"',
        "_",
        `${LATE_WRITER_MS / 1000}`,
        text(held),
        file,
      ],
      { stdout: "ignore", stderr: "ignore", detached: true }
    );
    const ticker = setInterval(() => {
      let fd: number;
      try {
        fd = openSync(file, constants.O_WRONLY | constants.O_NONBLOCK);
      } catch (error) {
        if (hasErrnoCode(error, "ENXIO")) return;
        clearInterval(ticker);
        throw error;
      }
      clearInterval(ticker);
      try {
        writeSync(fd, text(ticked));
      } finally {
        closeSync(fd);
      }
    }, 10);
    return () => {
      clearInterval(ticker);
      killGroup(late.pid);
    };
  }

  test("envoy.json is read while the process goes on serving its timers", async () => {
    const file = path.join(tempDir(), "envoy.json");
    const stop = raceForFifo(
      file,
      { dispatch: { serverUrl: "https://ticked.example", token: USER_TOKEN } },
      { dispatch: { serverUrl: "https://held.example", token: USER_TOKEN } }
    );
    try {
      const config = await readEnvoyConfig(file, { HOME: tempDir() }, { cwd: tempDir() });
      expect(config).toMatchObject({
        kind: "read",
        dispatch: { serverUrl: "https://ticked.example" },
      });
    } finally {
      stop();
    }
  }, 20_000);

  test("the ask self-check switch in envoy.json is read while the process goes on serving its timers", async () => {
    const file = path.join(tempDir(), "envoy.json");
    const stop = raceForFifo(
      file,
      { askNudge: { enabled: false } },
      { askNudge: { enabled: true } }
    );
    try {
      expect(await askNudgeSetting(file)).toEqual({ enabled: false, error: null });
    } finally {
      stop();
    }
  }, 20_000);

  test("the files DISPATCH_TOKEN_FILE and ENVOY_TOKEN_FILE name are read while the process goes on serving its timers", async () => {
    const home = tempDir();
    const config = await readEnvoyConfig(
      writeFile(path.join(home, "envoy.json"), { dispatch: dispatchOn, envoy: envoyOn }),
      { HOME: home },
      { cwd: tempDir() }
    );
    const dispatchFile = path.join(tempDir(), "dispatch-token");
    const stopDispatch = raceForFifo(dispatchFile, DAEMON_TOKEN, ENVIRONMENT_DISPATCH_TOKEN);
    try {
      expect(
        await dispatchSettings({ HOME: home, DISPATCH_TOKEN_FILE: dispatchFile }, config)
      ).toMatchObject({ enabled: true, token: DAEMON_TOKEN });
    } finally {
      stopDispatch();
    }
    const envoyFile = path.join(tempDir(), "envoy-token");
    const stopEnvoy = raceForFifo(envoyFile, ENVIRONMENT_ENVOY_TOKEN, LISTENER_TOKEN);
    try {
      expect(
        await envoySettings({ HOME: home, ENVOY_TOKEN_FILE: envoyFile }, config, { nats: false })
      ).toMatchObject({ enabled: true, token: ENVIRONMENT_ENVOY_TOKEN });
    } finally {
      stopEnvoy();
    }
  }, 20_000);

  test("the file NATS_NKEY_SEED_FILE names is read while the process goes on serving its timers", async () => {
    const home = tempDir();
    const config = await readEnvoyConfig(
      writeFile(path.join(home, "envoy.json"), { envoy: envoyOn }),
      { HOME: home },
      { cwd: tempDir() }
    );
    const seedFile = path.join(tempDir(), "seed");
    const stop = raceForFifo(seedFile, "SUTICKED", "SUHELD");
    try {
      expect(
        await envoySettings({ HOME: home, NATS_NKEY_SEED_FILE: seedFile }, config)
      ).toMatchObject({
        enabled: true,
        inbound: { natsCredential: { kind: "seed", seed: { value: "SUTICKED" } } },
      });
    } finally {
      stop();
    }
  }, 20_000);
});
