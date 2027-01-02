import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { chmod, mkdir, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { FileTooLargeError } from "../bounded-file";
import { readSettingsFile, SettingsFileError } from "../settings-file";
import { refusalOf } from "./stub";

const makeDirectory = temporaryDirectories("settings-file");

function home(): { HOME: string; path: string } {
  const HOME = makeDirectory();
  return { HOME, path: join(HOME, ".config", "agent-secrets", "config") };
}

async function settingsAt(path: string, text: string): Promise<void> {
  await mkdir(dirname(path), { recursive: true });
  await writeFile(path, text, { mode: 0o600 });
}

test("reads every setting recognized by the shared settings contract", async () => {
  const shared = JSON.parse(
    readFileSync(
      new URL("../../../envoy/cmd/cipher/testdata/settings-file-keys.json", import.meta.url),
      "utf8"
    )
  ) as { readonly keys: readonly string[] };
  expect(shared.keys.length).toBeGreaterThan(0);
  const { HOME, path } = home();
  const settings = shared.keys.map((name, index) => [name, `example-value-${index}`] as const);
  await settingsAt(path, settings.map(([key, value]) => `${key}=${value}`).join("\n"));
  expect(await readSettingsFile({ HOME })).toEqual(new Map(settings));
});

test("no HOME, or no file under it, is no settings and no refusal", async () => {
  expect([...(await readSettingsFile({}))]).toEqual([]);
  expect([...(await readSettingsFile({ HOME: "" }))]).toEqual([]);
  expect([...(await readSettingsFile({ HOME: home().HOME }))]).toEqual([]);
});

test("KEY=value lines, comments and blank lines, each read as it stands", async () => {
  const { HOME, path } = home();
  await settingsAt(
    path,
    [
      "# the broker and the sign-in client",
      "",
      "  AGENT_SECRETS_URL = https://broker.example/  ",
      'AGENT_SECRETS_SIGNIN_CLIENT_ID="quoted"',
      "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=$HOME/secret=with=equals\r",
      "AGENT_SECRETS_SIGNIN_ISSUER=",
    ].join("\n")
  );
  expect(Object.fromEntries(await readSettingsFile({ HOME }))).toEqual({
    AGENT_SECRETS_URL: "https://broker.example/",
    AGENT_SECRETS_SIGNIN_CLIENT_ID: '"quoted"',
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: "$HOME/secret=with=equals",
    AGENT_SECRETS_SIGNIN_ISSUER: "",
  });
});

const CANARY = "canary-pasted-token-4f1d";
const SHOWN = "~/.config/agent-secrets/config";
test.each([
  ["missing separator", `# ok\n${CANARY}\n`, "not-key-value", 2],
  ["unknown key", `# ok\n${CANARY}=x\n`, "unknown-key", 2],
  ["test-only setting", `AGENT_SECRETS_RENEW_TEST_SECOND=${CANARY}\n`, "test-only-key", 1],
  [
    "unsupported byte-order mark",
    "\ufeffAGENT_SECRETS_URL=https://broker.example\n",
    "unknown-key",
    1,
  ],
  [
    "line as long as the file's bound",
    `AGENT_SECRETS_URL=https://broker.example/${CANARY}`.padEnd(64 * 1024, "x"),
    "line-too-long",
    undefined,
  ],
  [
    "file over its bound",
    `AGENT_SECRETS_URL=https://broker.example/${CANARY}${"x".repeat(64 * 1024)}\n`,
    "too-large",
    undefined,
  ],
] as const)(
  "refuses a settings file with %s without printing its contents",
  async (_, text, kind, line) => {
    const { HOME, path } = home();
    await settingsAt(path, text);
    const refusal = await refusalOf(() => readSettingsFile({ HOME }));
    expect(refusal).toBeInstanceOf(SettingsFileError);
    const { kind: refused, line: at } = refusal as SettingsFileError;
    expect({ refused, at }).toEqual({ refused: kind, at: line });
    expect(refusal?.message).toContain(SHOWN);
    if (line !== undefined) expect(refusal?.message).toMatch(new RegExp(`\\b${line}\\b`));
    if (kind === "test-only-key") {
      expect(refusal?.message).toContain("AGENT_SECRETS_RENEW_TEST_SECOND");
    }
    if (kind === "too-large") {
      expect((refusal?.cause as FileTooLargeError | undefined)?.most).toBe(64 * 1024);
    }
    expect(Bun.inspect(refusal)).not.toContain(CANARY);
    expect(Bun.inspect(refusal)).not.toContain(HOME);
  }
);

test("Go's white space, U+0085 among it, is taken off a line, its key and its value", async () => {
  const { HOME, path } = home();
  await settingsAt(path, "\u0085AGENT_SECRETS_SIGNIN_CLIENT_ID\u00a0=\u2003example-client\u0085\n");
  expect(Object.fromEntries(await readSettingsFile({ HOME }))).toEqual({
    AGENT_SECRETS_SIGNIN_CLIENT_ID: "example-client",
  });
});

test("a line's length is its bytes in the file, before they are read as UTF-8", async () => {
  const { HOME, path } = home();
  await mkdir(dirname(path), { recursive: true });
  await writeFile(
    path,
    Buffer.concat([
      Buffer.from("#"),
      Buffer.alloc(30_000, 0xff),
      Buffer.from("\nAGENT_SECRETS_SIGNIN_CLIENT_ID=example-client\n"),
    ]),
    { mode: 0o600 }
  );
  expect(Object.fromEntries(await readSettingsFile({ HOME }))).toEqual({
    AGENT_SECRETS_SIGNIN_CLIENT_ID: "example-client",
  });
});

test.each([0o620, 0o602])("refuses a settings file with writable mode %i", async (mode) => {
  const { HOME, path } = home();
  await settingsAt(path, `AGENT_SECRETS_SIGNIN_CLIENT_ID=${CANARY}\n`);
  await chmod(path, mode);
  const refusal = await refusalOf(() => readSettingsFile({ HOME }));
  expect(refusal).toBeInstanceOf(SettingsFileError);
  expect((refusal as SettingsFileError).kind).toBe("writable");
  expect(refusal?.message).toContain(SHOWN);
  expect(refusal?.message).toContain(`0${mode.toString(8)}`);
  expect(Bun.inspect(refusal)).not.toContain(CANARY);
  expect(Bun.inspect(refusal)).not.toContain(HOME);
});

test("reads a settings file others may read but cannot write", async () => {
  const { HOME, path } = home();
  await settingsAt(path, "AGENT_SECRETS_SIGNIN_CLIENT_ID=example-client\n");
  await chmod(path, 0o644);
  expect(Object.fromEntries(await readSettingsFile({ HOME }))).toEqual({
    AGENT_SECRETS_SIGNIN_CLIENT_ID: "example-client",
  });
});

test("refuses a directory in place of the settings file", async () => {
  const { HOME, path } = home();
  await mkdir(path, { recursive: true });
  const refusal = await refusalOf(() => readSettingsFile({ HOME }));
  expect(refusal).toBeInstanceOf(SettingsFileError);
  expect((refusal as SettingsFileError).kind).toBe("not-a-regular-file");
  expect(refusal?.message).toContain(SHOWN);
  expect(Bun.inspect(refusal)).not.toContain(HOME);
});
