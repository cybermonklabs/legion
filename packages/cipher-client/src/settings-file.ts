// packages/cipher-client/src/settings-file.ts
//
// The client's own settings file, `~/.config/agent-secrets/config`, read as `agent-secrets` reads
// it (`packages/envoy/cmd/cipher/config.go`, `loadClientConfig`): `KEY=value` lines, `#` comments
// and blank lines, each line read as it stands, with no quotes taken off, no `export` understood
// and nothing expanded.
//
// This client takes one thing from it: the sign-in client a person's sign-in is renewed with, where
// the environment names none (`signInSettings`, `signins.ts`). So a session whose launcher handed
// it no sign-in client renews its person's sign-in with the client the machine configures, the one
// `agent-secrets` run in the same session reads. It does not mirror Go's setting-by-setting
// `clientGetenv`: the client's id and secret file come whole from the environment or whole from
// the file, and an environment that names the client reads no file. On 2026-12-18 two sessions of
// one machine were started with the broker and the machine's identity in their environment but not
// the sign-in client, which that machine's settings file named: their person's trade was refused
// at every heartbeat for two and a half hours, so neither received a message, while `agent-secrets`
// in the same sessions read the client from the file. The broker and the machine identity stay the
// environment's alone: whether a session trades at all is decided from them before this file is
// read (`brokerRouteConfigured`, `@legion/envoy-client/broker-credential`).
//
// The file is held as Go holds it, and refused for what Go refuses it for: whoever but its user
// (or root) could change it could point the machine at a broker or a sign-in client of their own,
// so a path that is not a regular file, a file another user than this one or root owns, and one
// its group or others can write are refused, and nothing in it is read. So is a line that is not
// `KEY=value`, and a key outside the nine the file takes. Its HOME is the environment's alone: a
// process whose environment names no HOME reads no settings file, so a test's environment never
// reaches the home of the user who runs it.

import type { Stats } from "node:fs";
import { open, stat } from "node:fs/promises";
import { join } from "node:path";
import { readErrorCode, SettingError } from "./error-text";

/** The keys the settings file takes, as Go's `clientConfigKeys` names them, in its order. A line
 *  that sets any other key is refused, though this client reads three of them. Both suites hold
 *  their list to `packages/envoy/cmd/cipher/testdata/settings-file-keys.json`. */
export const SETTINGS_FILE_KEYS = [
  "AGENT_SECRETS_URL",
  "AGENT_SECRETS_SIGNIN_ISSUER",
  "AGENT_SECRETS_SIGNIN_CLIENT_ID",
  "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE",
  "AGENT_SECRETS_MACHINE_IDENTITY",
  "AGENT_SECRETS_MACHINE_TOKEN_FILE",
  "AGENT_SECRETS_MACHINE_AUDIENCE",
  "AGENT_SECRETS_POOL_AUDIENCE",
  "AGENT_SECRETS_POOL_ACCOUNT",
] as const;

/** A test's setting of Go's renewal model, which only the environment gives (Go's
 *  `renewTestSecondVar`): the one key outside {@link SETTINGS_FILE_KEYS} a refusal names. */
const RENEW_TEST_SECOND_VAR = "AGENT_SECRETS_RENEW_TEST_SECOND";

/** The settings file as a refusal names it, whatever HOME it is under: a HOME is a variable's
 *  value, which a secret pasted into the variable would be, and a log prints a refusal whole. */
export const SETTINGS_FILE_SHOWN = "~/.config/agent-secrets/config";

/** The settings file could not be read, or holds what the file does not take. Its message says
 *  what Go's says for the same file, naming the file as {@link SETTINGS_FILE_SHOWN}, its owner's
 *  uid, its mode and the line at fault, never a line's key or value, which a token pasted into the
 *  file would be, so a log may print it whole. */
export class SettingsFileError extends SettingError {
  constructor(message: string) {
    super(message);
    this.name = "SettingsFileError";
  }
}

/** The white space Go's `strings.TrimSpace` takes off (`unicode.IsSpace`): it takes U+0085 off,
 *  which JavaScript's `trim` keeps, and keeps U+FEFF, which `trim` takes off. */
const GO_SPACE =
  "\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000";
const GO_SPACE_ENDS = new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, "gu");

/** `text` with Go's white space ({@link GO_SPACE}) taken off both ends, as `strings.TrimSpace`. */
function trimGoSpace(text: string): string {
  return text.replace(GO_SPACE_ENDS, "");
}

/** The longest line Go's `bufio.Scanner` reads, in bytes with the newline that ends it
 *  (`bufio.MaxScanTokenSize`); a longer one fails the read with `bufio.ErrTooLong`. */
const MAX_LINE_BYTES = 64 * 1024;

/** An environment HOME is read from: a process's own, or a caller's record of one. HOME is named,
 *  so it reads as a property under every package's compiler settings. */
type HomeEnvironment = Readonly<Record<string, string | undefined>> & {
  readonly HOME?: string | undefined;
};

/** `$HOME/.config/agent-secrets/config` of `env`, or "" where `env` names no HOME. */
export function settingsFilePath(env: HomeEnvironment): string {
  const home = env.HOME ?? "";
  return home === "" ? "" : join(home, ".config", "agent-secrets", "config");
}

/** What a non-regular file at the path is, as Go's `fs.FileMode.Type` names its kind. */
function kindOf(named: Stats): string {
  if (named.isDirectory()) return "a directory";
  if (named.isFIFO()) return "a named pipe";
  if (named.isSocket()) return "a socket";
  if (named.isCharacterDevice()) return "a character device";
  if (named.isBlockDevice()) return "a device";
  return "not a plain file";
}

/**
 * The settings `env`'s settings file holds ({@link settingsFilePath}), by key, each value with its
 * whitespace trimmed: none where `env` names no HOME or no file is there. A file that cannot be
 * read, or that the file's rules refuse, is a {@link SettingsFileError}.
 */
export async function readSettingsFile(env: HomeEnvironment): Promise<ReadonlyMap<string, string>> {
  const path = settingsFilePath(env);
  if (path === "") return new Map();
  const refuse = (message: string) =>
    new SettingsFileError(message.replaceAll(path, SETTINGS_FILE_SHOWN));
  // Stat before the open, as Go does: an open of a FIFO left at the path waits for a writer.
  let named: Stats;
  try {
    named = await stat(path);
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return new Map();
    throw refuse(`read the settings file ${path}: ${readErrorCode(error)}`);
  }
  if (!named.isFile()) {
    throw refuse(
      `the settings file ${path} is not a regular file (${kindOf(named)}); nothing was read from it`
    );
  }
  let data: Buffer;
  const file = await open(path, "r").catch((error: unknown) => {
    throw refuse(`read the settings file ${path}: ${readErrorCode(error)}`);
  });
  try {
    const info = await file.stat();
    if (info.dev !== named.dev || info.ino !== named.ino || !info.isFile()) {
      throw refuse(
        `the settings file ${path} changed while it was opened; nothing was read from it`
      );
    }
    const uid = process.getuid?.();
    if (uid !== undefined && info.uid !== uid && info.uid !== 0) {
      throw refuse(
        `the settings file ${path} is owned by uid ${info.uid}, not by this user (uid ${uid}), and it names the broker this machine proves its identity to; nothing in it was read: make it yours, or remove it`
      );
    }
    const mode = info.mode & 0o777;
    if ((mode & 0o022) !== 0) {
      throw refuse(
        `the settings file ${path} can be written by its group or by others (mode ${mode.toString(8).padStart(4, "0")}), and it names the broker this machine proves its identity to; nothing in it was read: run chmod go-w ${path}`
      );
    }
    data = await file.readFile();
  } catch (error) {
    if (error instanceof SettingsFileError) throw error;
    throw refuse(`read the settings file ${path}: ${readErrorCode(error)}`);
  } finally {
    await file.close();
  }
  const settings = new Map<string, string>();
  // Go's line scanner ends a line at "\n" and drops one "\r" before it. A line's length is counted
  // in the file's own bytes, before they are read as UTF-8: an invalid byte read as U+FFFD would
  // count three.
  const lines: Buffer[] = [];
  for (let start = 0; start < data.length; ) {
    const end = data.indexOf(0x0a, start);
    lines.push(data.subarray(start, end < 0 ? data.length : end));
    start = end < 0 ? data.length : end + 1;
  }
  for (const [index, bytes] of lines.entries()) {
    const n = index + 1;
    if (bytes.length + 1 > MAX_LINE_BYTES) {
      throw refuse(`read the settings file ${path}: bufio.Scanner: token too long`);
    }
    const raw = bytes.toString("utf8");
    const line = trimGoSpace(raw.replace(/\r$/, ""));
    if (line === "" || line.startsWith("#")) continue;
    const cut = line.indexOf("=");
    if (cut < 0) throw refuse(`${path} line ${n} is not KEY=value`);
    const key = trimGoSpace(line.slice(0, cut));
    if (key === RENEW_TEST_SECOND_VAR) {
      throw refuse(
        `${path} line ${n} sets ${RENEW_TEST_SECOND_VAR}, which is for tests alone and never allowed in the settings file; remove it`
      );
    }
    if (!(SETTINGS_FILE_KEYS as readonly string[]).includes(key)) {
      // The key is not printed: a token pasted into the file as a line of its own reads as a key
      // up to its first "=".
      throw refuse(
        `${path} line ${n} sets a key this file does not take (not printed); it takes ${SETTINGS_FILE_KEYS.join(", ")}`
      );
    }
    settings.set(key, trimGoSpace(line.slice(cut + 1)));
  }
  return settings;
}
