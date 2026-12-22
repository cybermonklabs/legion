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
import {
  readSettingsFile,
  SETTINGS_FILE_KEYS,
  SETTINGS_FILE_SHOWN,
  SettingsFileError,
} from "../settings-file";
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
test("the keys the file takes are the list agent-secrets' suite reads", () => {
  const shared = JSON.parse(
    readFileSync(
      new URL("../../../envoy/cmd/cipher/testdata/settings-file-keys.json", import.meta.url),
      "utf8"
    )
  ) as { readonly keys: readonly string[] };
  const keys: readonly string[] = SETTINGS_FILE_KEYS;
  expect(keys).toEqual(shared.keys);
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

test("a line the file does not take is refused naming the file and the line, never what it holds", async () => {
  const { HOME, path } = home();
  const canary = "canary-pasted-token-4f1d";
  const file = SETTINGS_FILE_SHOWN;
  for (const [text, said] of [
    [`# ok\n${canary}\n`, `${file} line 2 is not KEY=value`],
    [
      `AGENT_SECRETS_URL=https://broker.example\n${canary}=x\n`,
      `${file} line 2 sets a key this file does not take (not printed); it takes ${SETTINGS_FILE_KEYS.join(", ")}`,
    ],
    [
      `AGENT_SECRETS_RENEW_TEST_SECOND=${canary}\n`,
      `${file} line 1 sets AGENT_SECRETS_RENEW_TEST_SECOND, which is for tests alone and never allowed in the settings file; remove it`,
    ],
    // Go's strings.TrimSpace keeps U+FEFF, so a key a byte-order mark starts is no key it takes.
    [
      "\ufeffAGENT_SECRETS_URL=https://broker.example\n",
      `${file} line 1 sets a key this file does not take (not printed); it takes ${SETTINGS_FILE_KEYS.join(", ")}`,
    ],
    // Go's bufio.Scanner reads no line longer than 64 KiB.
    [
      `AGENT_SECRETS_URL=https://broker.example/${canary}${"x".repeat(64 * 1024)}\n`,
      `read the settings file ${file}: bufio.Scanner: token too long`,
    ],
  ] as const) {
    await settingsAt(path, text);
    const refusal = await refusalOf(() => readSettingsFile({ HOME }));
    expect(refusal).toBeInstanceOf(SettingsFileError);
    expect(refusal?.message).toBe(said);
    expect(Bun.inspect(refusal)).not.toContain(canary);
    // The file is named whatever HOME it is under: a HOME may be a secret pasted into it.
    expect(Bun.inspect(refusal)).not.toContain(HOME);
  }
});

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

test("a file its group or others can write, or a path that is no regular file, is refused and nothing in it is read", async () => {
  const { HOME, path } = home();
  await settingsAt(path, "AGENT_SECRETS_SIGNIN_CLIENT_ID=example-client\n");
  await chmod(path, 0o620);
  expect((await refusalOf(() => readSettingsFile({ HOME })))?.message).toBe(
    `the settings file ${SETTINGS_FILE_SHOWN} can be written by its group or by others (mode 0620), and it names the broker this machine proves its identity to; nothing in it was read: run chmod go-w ${SETTINGS_FILE_SHOWN}`
  );
  await chmod(path, 0o602);
  expect((await refusalOf(() => readSettingsFile({ HOME })))?.message).toContain("(mode 0602)");
  // Readable by everyone is no write: the file is read.
  await chmod(path, 0o644);
  expect(Object.fromEntries(await readSettingsFile({ HOME }))).toEqual({
    AGENT_SECRETS_SIGNIN_CLIENT_ID: "example-client",
  });

  const other = home();
  await mkdir(other.path, { recursive: true });
  expect((await refusalOf(() => readSettingsFile({ HOME: other.HOME })))?.message).toBe(
    `the settings file ${SETTINGS_FILE_SHOWN} is not a regular file (a directory); nothing was read from it`
  );
});
