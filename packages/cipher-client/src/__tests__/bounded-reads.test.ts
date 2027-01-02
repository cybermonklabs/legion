import { describe, expect, spyOn, test } from "bun:test";
import { closeSync, constants, openSync } from "node:fs";
import * as fs from "node:fs/promises";
import { mkdir, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { writeDeviceLoginFile } from "../../test/device-logins";
import { writeRoleKey } from "../../test/role-key";
import { signedIn, writeSignIn } from "../../test/sign-ins";
import { FileTooLargeError, readSystemFile } from "../bounded-file";
import { readDeviceLogin } from "../device-login-file";
import { newDpopKey } from "../dpop";
import { brokerTokenClient, tokenFileClient } from "../environment";
import { projectedToken } from "../projected-token";
import { readSettingsFile } from "../settings-file";
import { listSignIns, signInFlow } from "../signins";
import { TokenFileClient } from "../token-file";

const makeDirectory = temporaryDirectories("bounded-reads");

const WITHIN_MS = 2_000;
const RELEASE_AFTER_S = 3;
const FILE_MOST_BYTES = 64 * 1024;
const SYSTEM_FILE_MOST_BYTES = 1024 * 1024;

interface Place {
  readonly path: string;
  readonly content: string;
  readonly call: () => Promise<unknown>;
}

interface Row {
  readonly name: string;
  readonly setting: string;
  readonly most: number;
  readonly place: (dir: string) => Promise<Place>;
  readonly directory?: (path: string) => Promise<void>;
  readonly refusesWithNull?: boolean;
}

async function written(path: string, content: string): Promise<string> {
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  await writeFile(path, content, { mode: 0o600 });
  return content;
}

function tokenFileJson(): string {
  return JSON.stringify({
    access_token: fixtureSecret("access"),
    token_type: "DPoP",
    expires_at: new Date(Date.now() + 3_600_000).toISOString(),
    session: "session-one",
  });
}

const ROWS: readonly Row[] = [
  {
    name: "the token file, read at a request",
    setting: "CIPHER_TOKEN_FILE",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      const path = join(dir, "token");
      const client = new TokenFileClient(path, await newDpopKey(), "session-one");
      return { path, content: await written(path, tokenFileJson()), call: () => client.token() };
    },
  },
  {
    name: "the token file, read at once",
    setting: "CIPHER_TOKEN_FILE",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      const path = join(dir, "token");
      const client = new TokenFileClient(path, await newDpopKey(), "session-one");
      return {
        path,
        content: await written(path, tokenFileJson()),
        call: async () => client.tokenSync(),
      };
    },
  },
  {
    name: "the projected service-account token",
    setting: "AGENT_SECRETS_MACHINE_TOKEN_FILE",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      const path = join(dir, "projected-token");
      return {
        path,
        content: await written(path, `${fixtureSecret("pod")}\n`),
        call: () => projectedToken(path, "AGENT_SECRETS_MACHINE_TOKEN_FILE").read(),
      };
    },
  },
  {
    name: "the role key",
    setting: "AGENT_SECRETS_KEY_DIR",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      await writeRoleKey(dir);
      const path = join(dir, "key.pem");
      const env = {
        AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
        CIPHER_TOKEN_FILE: join(dir, "token"),
        AGENT_SECRETS_SESSION: "session-one",
        AGENT_SECRETS_KEY_DIR: dir,
      };
      return { path, content: await readFile(path, "utf8"), call: () => tokenFileClient(env) };
    },
  },
  {
    name: "the box's enrollment",
    setting: "AGENT_SECRETS_KEY_DIR",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      await writeRoleKey(dir);
      const path = join(dir, "enrollment");
      const env = {
        AGENT_SECRETS_URL: "http://127.0.0.1:9",
        AGENT_SECRETS_MACHINE_IDENTITY: "metadata",
        AGENT_SECRETS_MACHINE_AUDIENCE: "https://broker.example/machines",
        AGENT_SECRETS_KEY_DIR: dir,
        AGENT_SECRETS_SIGNIN_DIR: join(dir, "signins"),
      };
      return {
        path,
        content: await written(path, `${fixtureSecret("enroll")}\n`),
        call: async () => {
          const made = await brokerTokenClient(env, "box-session");
          if (made === undefined) throw new Error("the factory made no client for the box");
          made.client.close();
        },
      };
    },
  },
  {
    name: "the settings file",
    setting: "~/.config/agent-secrets/config",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      const path = join(dir, ".config", "agent-secrets", "config");
      return {
        path,
        content: await written(path, "AGENT_SECRETS_URL=https://broker.example\n"),
        call: () => readSettingsFile({ HOME: dir }),
      };
    },
  },
  {
    name: "a sign-in record",
    setting: "AGENT_SECRETS_SIGNIN_DIR",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      const store = join(dir, "signins");
      const path = await writeSignIn(store, await signedIn("ada@example.com"));
      return { path, content: await readFile(path, "utf8"), call: () => listSignIns(store) };
    },
    directory: async (path) => {
      const target = join(dirname(path), "kept-apart");
      await mkdir(target);
      await symlink(target, path);
    },
  },
  {
    name: "the sign-in client's secret",
    setting: "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      const path = join(dir, "client-secret");
      const env = {
        AGENT_SECRETS_SIGNIN_CLIENT_ID: "example-device-client",
        AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: path,
      };
      return {
        path,
        content: await written(path, `${fixtureSecret("client")}\n`),
        call: () => signInFlow(env),
      };
    },
  },
  {
    name: "the device login",
    setting: "AGENT_SECRETS_DEVICE_LOGIN_FILE",
    most: FILE_MOST_BYTES,
    place: async (dir) => {
      const path = join(dir, "legion", "device-login.json");
      await writeDeviceLoginFile(path, "https://broker.example");
      return { path, content: await readFile(path, "utf8"), call: () => readDeviceLogin(path) };
    },
  },
  {
    name: "a system record",
    setting: "",
    most: SYSTEM_FILE_MOST_BYTES,
    refusesWithNull: true,
    place: async (dir) => {
      const path = join(dir, "passwd");
      return {
        path,
        content: await written(path, "root:x:0:0:root:/root:/bin/sh\n"),
        call: () => readSystemFile(path),
      };
    },
  },
];

interface Outcome {
  readonly value?: unknown;
  readonly error?: Error;
  readonly ms: number;
  readonly settled: boolean;
}

async function settle(call: () => Promise<unknown>): Promise<Outcome> {
  const { promise: watchdog, resolve } = Promise.withResolvers<"watchdog">();
  const timer = setTimeout(() => resolve("watchdog"), WITHIN_MS);
  const started = performance.now();
  const result = await Promise.race([
    call().then(
      (value) => ({ value }),
      (error: unknown) => ({ error: error instanceof Error ? error : new Error(String(error)) })
    ),
    watchdog,
  ]);
  clearTimeout(timer);
  const ms = performance.now() - started;
  return result === "watchdog" ? { ms, settled: false } : { ...result, ms, settled: true };
}

function kindsOf(error: unknown): string[] {
  const kinds: string[] = [];
  for (let at = error; at instanceof Error; at = at.cause) {
    if ("kind" in at && typeof at.kind === "string") kinds.push(at.kind);
  }
  return kinds;
}

function boundOf(error: unknown): number | undefined {
  for (let at = error; at instanceof Error; at = at.cause) {
    if (at instanceof FileTooLargeError) return at.most;
  }
  return undefined;
}

function releaseThePipe(pipe: string): void {
  try {
    closeSync(openSync(pipe, constants.O_WRONLY | constants.O_NONBLOCK));
  } catch {}
}

function expectRefused(row: Row, outcome: Outcome, dir: string, content: string, why: string) {
  const shown = outcome.error?.message ?? "";
  const summary = `${row.name} as ${why}: settled ${outcome.settled} after ${Math.round(outcome.ms)} ms, refused ${outcome.error !== undefined}, value ${row.refusesWithNull ? JSON.stringify(outcome.value) : typeof outcome.value}`;
  expect(summary).toBe(
    `${row.name} as ${why}: settled true after ${Math.round(outcome.ms)} ms, refused ${!row.refusesWithNull}, value ${row.refusesWithNull ? "null" : "undefined"}`
  );
  expect(outcome.ms).toBeLessThan(WITHIN_MS);
  if (row.refusesWithNull) return;
  expect(shown).toContain(row.setting);
  expect(shown).not.toContain(dir);
  for (const line of content.split("\n").filter((part) => part.length >= 12)) {
    expect(shown).not.toContain(line);
  }
}

describe("every file a setting names is read bounded, without waiting on a pipe", () => {
  for (const row of ROWS) {
    test(`${row.name}: a regular file is read`, async () => {
      const place = await row.place(makeDirectory());
      const outcome = await settle(place.call);
      expect({ settled: outcome.settled, refusal: outcome.error?.message }).toEqual({
        settled: true,
        refusal: undefined,
      });
      if (row.refusesWithNull) expect(outcome.value).toBe(place.content);
    });

    test(`${row.name}: a named pipe is refused at once`, async () => {
      const dir = makeDirectory();
      const place = await row.place(dir);
      await rm(place.path);
      const made = Bun.spawnSync(["mkfifo", "-m", "600", place.path]);
      if (made.exitCode !== 0) throw new Error("mkfifo failed");
      const releaser = Bun.spawn(
        ["sh", "-c", `sleep ${RELEASE_AFTER_S}; exec 3>"$0"`, place.path],
        { stdout: "ignore", stderr: "ignore" }
      );
      try {
        const outcome = await settle(place.call);
        releaseThePipe(place.path);
        expectRefused(row, outcome, dir, place.content, "a named pipe");
        if (!row.refusesWithNull) expect(kindsOf(outcome.error)).toContain("not-a-regular-file");
      } finally {
        releaseThePipe(place.path);
        releaser.kill();
      }
    }, 10_000);

    test(`${row.name}: a file one byte over ${row.most} bytes is refused`, async () => {
      const dir = makeDirectory();
      const place = await row.place(dir);
      const padded = place.content + "\n".repeat(row.most + 1 - Buffer.byteLength(place.content));
      await writeFile(place.path, padded, { mode: 0o600 });
      const outcome = await settle(place.call);
      expectRefused(row, outcome, dir, place.content, "a file one byte over its bound");
      if (!row.refusesWithNull) {
        expect(kindsOf(outcome.error)).toContain("too-large");
        expect(boundOf(outcome.error)).toBe(row.most);
      }
    });

    test(`${row.name}: a directory is refused`, async () => {
      const dir = makeDirectory();
      const place = await row.place(dir);
      await rm(place.path);
      await (row.directory ?? ((path: string) => mkdir(path)))(place.path);
      const outcome = await settle(place.call);
      expectRefused(row, outcome, dir, place.content, "a directory");
    });
  }
});

describe("a read its caller cancels while the file is read gives no token", () => {
  const cancelled: readonly (readonly [
    string,
    (dir: string) => Promise<{ path: string; read: (signal: AbortSignal) => Promise<unknown> }>,
  ])[] = [
    [
      "the token file",
      async (dir) => {
        const path = join(dir, "token");
        await written(path, tokenFileJson());
        const client = new TokenFileClient(path, await newDpopKey(), "session-one");
        return { path, read: (signal) => client.token(signal) };
      },
    ],
    [
      "the projected service-account token",
      async (dir) => {
        const path = join(dir, "projected-token");
        await written(path, `${fixtureSecret("pod")}\n`);
        const source = projectedToken(path, "AGENT_SECRETS_MACHINE_TOKEN_FILE");
        return { path, read: (signal) => source.read(signal) };
      },
    ],
  ];
  for (const [name, make] of cancelled) {
    test(name, async () => {
      const { path, read } = await make(makeDirectory());
      const controller = new AbortController();
      const reason = new Error("the caller stopped waiting");
      const realOpen = fs.open;
      const opens = spyOn(fs, "open").mockImplementation((async (
        ...args: Parameters<typeof fs.open>
      ) => {
        const handle = await realOpen(...args);
        if (String(args[0]) === path) controller.abort(reason);
        return handle;
      }) as typeof fs.open);
      try {
        const outcome = await read(controller.signal).then(
          () => "a token",
          (error: unknown) => error
        );
        expect(outcome).toBe(reason);
      } finally {
        opens.mockRestore();
      }
    });
  }
});
