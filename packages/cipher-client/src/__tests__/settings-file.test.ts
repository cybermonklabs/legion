// packages/cipher-client/src/__tests__/settings-file.test.ts
//
// The machine's settings file, `~/.config/agent-secrets/config`, read as `agent-secrets` reads it
// (`packages/envoy/cmd/cipher/config.go`): where it is, what a line may hold, and the files it
// refuses, each in the words of Go's refusal of the same file, naming no key or value a line holds.
// A file another user than this one or root owns is refused too; no row here makes one, since only
// root can give a file away.

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { chmod, mkdir, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { readSettingsFile, SettingsFileError } from "../settings-file";
import { refusalOf } from "./stub";

const makeDirectory = temporaryDirectories("settings-file");

/** A HOME of its own, and the settings file's path under it. */
function home(): { HOME: string; path: string } {
  const HOME = makeDirectory();
  return { HOME, path: join(HOME, ".config", "agent-secrets", "config") };
}

/** Writes `text` as the settings file at `path`, its user's alone. */
async function settingsAt(path: string, text: string): Promise<void> {
  await mkdir(dirname(path), { recursive: true });
  await writeFile(path, text, { mode: 0o600 });
}

// The keys the file takes are one list, `packages/envoy/cmd/cipher/testdata/settings-file-keys.json`,
// which `agent-secrets`' suite holds Go's `clientConfigKeys` to (`config_test.go`): a key Go took
// and this reader did not would have it refuse a whole file `agent-secrets` reads.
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
    // No quotes are taken off and nothing is expanded, as Go reads the file.
    AGENT_SECRETS_SIGNIN_CLIENT_ID: '"quoted"',
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: "$HOME/secret=with=equals",
    AGENT_SECRETS_SIGNIN_ISSUER: "",
  });
});

const CANARY = "canary-pasted-token-4f1d";
test.each([
  ["missing separator", `# ok\n${CANARY}\n`, "line 2", "not KEY=value"],
  ["unknown key", `# ok\n${CANARY}=x\n`, "line 2", "key this file does not take"],
  [
    "test-only setting",
    `AGENT_SECRETS_RENEW_TEST_SECOND=${CANARY}\n`,
    "line 1",
    "AGENT_SECRETS_RENEW_TEST_SECOND",
  ],
  [
    "unsupported byte-order mark",
    "\ufeffAGENT_SECRETS_URL=https://broker.example\n",
    "line 1",
    "key this file does not take",
  ],
  [
    "overlong line",
    `AGENT_SECRETS_URL=https://broker.example/${CANARY}${"x".repeat(64 * 1024)}\n`,
    "",
    "token too long",
  ],
] as const)(
  "refuses a settings file with %s without printing its contents",
  async (_, text, location, reason) => {
    const { HOME, path } = home();
    await settingsAt(path, text);
    const refusal = await refusalOf(() => readSettingsFile({ HOME }));
    expect(refusal).toBeInstanceOf(SettingsFileError);
    expect(refusal?.message).toContain("~/.config/agent-secrets/config");
    if (location !== "") expect(refusal?.message).toContain(location);
    expect(refusal?.message).toContain(reason);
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
  // 30,001 bytes, under Go's 64 KiB: read as UTF-8, each 0xff byte becomes U+FFFD, three bytes
  // again, which a count after decoding would refuse as too long.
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
  expect(refusal?.message).toContain(`mode 0${mode.toString(8)}`);
  expect(refusal?.message).toContain("chmod go-w");
  expect(Bun.inspect(refusal)).not.toContain(CANARY);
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
  expect(refusal?.message).toContain("not a regular file");
});
