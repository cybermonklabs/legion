import type { Stats } from "node:fs";
import { open, stat } from "node:fs/promises";
import { join } from "node:path";
import {
  BOUNDED_READ,
  FILE_MOST_BYTES,
  type FileReadKind,
  FileTooLargeError,
  readOpenedFile,
} from "./bounded-file";
import { readErrorCode, SettingError } from "./error-text";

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

const RENEW_TEST_SECOND_VAR = "AGENT_SECRETS_RENEW_TEST_SECOND";

export const SETTINGS_FILE_SHOWN = "~/.config/agent-secrets/config";

export type SettingsFileRefusal =
  | FileReadKind
  | "read-failed"
  | "changed"
  | "foreign-owner"
  | "writable"
  | "line-too-long"
  | "not-key-value"
  | "test-only-key"
  | "unknown-key";

/**
 * The settings file was refused. `kind` says why, and `line` is the line refused, where the
 * refusal is of one line.
 */
export class SettingsFileError extends SettingError {
  constructor(
    message: string,
    readonly kind: SettingsFileRefusal,
    readonly line?: number,
    options?: ErrorOptions
  ) {
    super(message, options);
    this.name = "SettingsFileError";
  }
}

const GO_SPACE =
  "\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000";
const GO_SPACE_ENDS = new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, "gu");

function trimGoSpace(text: string): string {
  return text.replace(GO_SPACE_ENDS, "");
}

const MAX_LINE_BYTES = 64 * 1024;

type HomeEnvironment = Readonly<Record<string, string | undefined>> & {
  readonly HOME?: string | undefined;
};

export function settingsFilePath(env: HomeEnvironment): string {
  const home = env.HOME ?? "";
  return home === "" ? "" : join(home, ".config", "agent-secrets", "config");
}

function kindOf(named: Stats): string {
  if (named.isDirectory()) return "a directory";
  if (named.isFIFO()) return "a named pipe";
  if (named.isSocket()) return "a socket";
  if (named.isCharacterDevice()) return "a character device";
  if (named.isBlockDevice()) return "a device";
  return "not a plain file";
}

export async function readSettingsFile(env: HomeEnvironment): Promise<ReadonlyMap<string, string>> {
  const path = settingsFilePath(env);
  if (path === "") return new Map();
  const refuse = (
    message: string,
    kind: SettingsFileRefusal,
    line?: number,
    options?: ErrorOptions
  ) => new SettingsFileError(message.replaceAll(path, SETTINGS_FILE_SHOWN), kind, line, options);
  let named: Stats;
  try {
    named = await stat(path);
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return new Map();
    throw refuse(`read the settings file ${path}: ${readErrorCode(error)}`, "read-failed");
  }
  if (!named.isFile()) {
    throw refuse(
      `the settings file ${path} is not a regular file (${kindOf(named)}); nothing was read from it`,
      "not-a-regular-file"
    );
  }
  let data: Buffer;
  const file = await open(path, BOUNDED_READ).catch((error: unknown) => {
    throw refuse(`read the settings file ${path}: ${readErrorCode(error)}`, "read-failed");
  });
  try {
    const info = await file.stat();
    if (info.dev !== named.dev || info.ino !== named.ino || !info.isFile()) {
      throw refuse(
        `the settings file ${path} changed while it was opened; nothing was read from it`,
        "changed"
      );
    }
    const uid = process.getuid?.();
    if (uid !== undefined && info.uid !== uid && info.uid !== 0) {
      throw refuse(
        `the settings file ${path} is owned by uid ${info.uid}, not by this user (uid ${uid}), and it names the broker this machine proves its identity to; nothing in it was read: make it yours, or remove it`,
        "foreign-owner"
      );
    }
    const mode = info.mode & 0o777;
    if ((mode & 0o022) !== 0) {
      throw refuse(
        `the settings file ${path} can be written by its group or by others (mode ${mode.toString(8).padStart(4, "0")}), and it names the broker this machine proves its identity to; nothing in it was read: run chmod go-w ${path}`,
        "writable"
      );
    }
    data = await readOpenedFile(file, FILE_MOST_BYTES);
  } catch (error) {
    if (error instanceof SettingsFileError) throw error;
    if (error instanceof FileTooLargeError) {
      throw refuse(
        `the settings file ${path} is over ${FILE_MOST_BYTES} bytes; nothing was read from it`,
        "too-large",
        undefined,
        { cause: error }
      );
    }
    throw refuse(`read the settings file ${path}: ${readErrorCode(error)}`, "read-failed");
  } finally {
    await file.close();
  }
  const settings = new Map<string, string>();
  const lines: Buffer[] = [];
  for (let start = 0; start < data.length; ) {
    const end = data.indexOf(0x0a, start);
    lines.push(data.subarray(start, end < 0 ? data.length : end));
    start = end < 0 ? data.length : end + 1;
  }
  for (const [index, bytes] of lines.entries()) {
    const n = index + 1;
    if (bytes.length + 1 > MAX_LINE_BYTES) {
      throw refuse(
        `read the settings file ${path}: bufio.Scanner: token too long`,
        "line-too-long"
      );
    }
    const raw = bytes.toString("utf8");
    const line = trimGoSpace(raw.replace(/\r$/, ""));
    if (line === "" || line.startsWith("#")) continue;
    const cut = line.indexOf("=");
    if (cut < 0) throw refuse(`${path} line ${n} is not KEY=value`, "not-key-value", n);
    const key = trimGoSpace(line.slice(0, cut));
    if (key === RENEW_TEST_SECOND_VAR) {
      throw refuse(
        `${path} line ${n} sets ${RENEW_TEST_SECOND_VAR}, which is for tests alone and never allowed in the settings file; remove it`,
        "test-only-key",
        n
      );
    }
    if (!(SETTINGS_FILE_KEYS as readonly string[]).includes(key)) {
      throw refuse(
        `${path} line ${n} sets a key this file does not take (not printed); it takes ${SETTINGS_FILE_KEYS.join(", ")}`,
        "unknown-key",
        n
      );
    }
    settings.set(key, trimGoSpace(line.slice(cut + 1)));
  }
  return settings;
}
