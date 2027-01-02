import type { Dirent } from "node:fs";
import { readdir } from "node:fs/promises";
import { join } from "node:path";
import { isHttpUrl } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import {
  FILE_MOST_BYTES,
  FileTooLargeError,
  fileReadCause,
  fileReadReason,
  NotARegularFileError,
  readBoundedFile,
} from "./bounded-file";
import { messageOf, readErrorCode, SettingError } from "./error-text";
import { PERSON_ADDRESS } from "./refusal-text";
import { readSettingsFile, SETTINGS_FILE_SHOWN } from "./settings-file";

export const SIGNIN_DIR_VAR = "AGENT_SECRETS_SIGNIN_DIR";
export const PERSON_VAR = "AGENT_SECRETS_PERSON";
export const PERSON_TRADE_VAR = "PERSON_SIGNIN_TRADE";
export const SIGNIN_ISSUER_VAR = "AGENT_SECRETS_SIGNIN_ISSUER";
export const SIGNIN_CLIENT_ID_VAR = "AGENT_SECRETS_SIGNIN_CLIENT_ID";
export const SIGNIN_CLIENT_SECRET_FILE_VAR = "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE";
const SIGNIN_STORE_NAMED = `the sign-in store (${SIGNIN_DIR_VAR}, or $XDG_STATE_HOME/agent-secrets/signins where it is unset)`;
export const DEFAULT_SIGNIN_ISSUER = "https://accounts.google.com";
export const SIGNIN_COMMAND = "agent-secrets login";

const SIGNINS_DIR = "signins";

type Environment = Readonly<Record<string, string | undefined>> & {
  readonly XDG_STATE_HOME?: string | undefined;
  readonly HOME?: string | undefined;
};

export interface SignInRecord {
  readonly person: string;
  readonly issuer: string;
  readonly client_id: string;
  readonly refresh_token: string;
  readonly box_key: string;
  readonly thumbprint: string;
  readonly enrollment_id: string;
  readonly signed_in_at: string;
}

const RECORD_MEMBERS = [
  "person",
  "issuer",
  "client_id",
  "refresh_token",
  "box_key",
  "thumbprint",
  "enrollment_id",
  "signed_in_at",
] as const satisfies readonly (keyof SignInRecord)[];

export interface SignInFlow {
  readonly issuer: string;
  readonly clientId: string;
  readonly clientSecret: string;
}

export function signInDirectory(env: Environment): string {
  const named = env[SIGNIN_DIR_VAR] ?? "";
  if (named !== "") return named;
  const state = env.XDG_STATE_HOME ?? "";
  const base = state !== "" ? state : join(env.HOME ?? "", ".local", "state");
  return join(base, "agent-secrets", SIGNINS_DIR);
}

async function readSignIn(path: string): Promise<SignInRecord> {
  let text: string;
  try {
    text = (await readBoundedFile(path)).toString("utf8");
  } catch (error) {
    if (error instanceof NotARegularFileError || readErrorCode(error) === "EISDIR") {
      throw new Error(
        `a sign-in in ${SIGNIN_STORE_NAMED} is not a regular file`,
        fileReadCause(error)
      );
    }
    if (error instanceof FileTooLargeError) {
      throw new Error(
        `a sign-in in ${SIGNIN_STORE_NAMED} is over ${FILE_MOST_BYTES} bytes, many times a sign-in's size`,
        { cause: error }
      );
    }
    throw new Error(`read the sign-in at ${path}: ${messageOf(error)}`, { cause: error });
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    throw new Error(`read the sign-in at ${path}: it is not JSON; run: ${SIGNIN_COMMAND}`);
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    throw new Error(`read the sign-in at ${path}: it holds no JSON object; run: ${SIGNIN_COMMAND}`);
  }
  const fields = parsed as Record<string, unknown>;
  const record: Record<string, string> = {};
  for (const member of RECORD_MEMBERS) {
    const given = fields[member] ?? "";
    if (typeof given !== "string") {
      throw new Error(
        `read the sign-in at ${path}: its ${member} is not a string; run: ${SIGNIN_COMMAND}`
      );
    }
    record[member] = given;
  }
  const read = record as unknown as SignInRecord;
  if (read.person === "" || read.refresh_token === "" || read.box_key === "") {
    throw new Error(
      `the sign-in at ${path} names no person, no refresh token or no box key; run: ${SIGNIN_COMMAND}`
    );
  }
  return read;
}

export async function listSignIns(dir: string): Promise<SignInRecord[]> {
  let entries: Dirent[];
  try {
    entries = await readdir(dir, { withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw new Error(`read this machine's sign-ins: ${messageOf(error)}`, { cause: error });
  }
  const names = entries
    .filter((entry) => !entry.isDirectory() && entry.name.endsWith(".json"))
    .map((entry) => entry.name)
    .sort();
  const records: SignInRecord[] = [];
  for (const name of names) records.push(await readSignIn(join(dir, name)));
  return records.sort((a, b) => (a.person < b.person ? -1 : a.person > b.person ? 1 : 0));
}

export function personNamed(person: string): string {
  return PERSON_ADDRESS.test(person) ? person : "a person whose sign-in names no email address";
}

export function signInNamed(person: string): string {
  return PERSON_ADDRESS.test(person)
    ? `${person}'s sign-in`
    : "a sign-in that names no email address";
}

function namesOf(records: readonly SignInRecord[]): string {
  return records.map((record) => personNamed(record.person)).join(", ");
}

export function personTradeOff(env: Environment): boolean {
  const written = (env[PERSON_TRADE_VAR] ?? "").trim();
  if (written === "") return false;
  if (written === "off") return true;
  // Its value is not quoted: it may be a secret pasted into the wrong variable. So the refusal names
  // the variable and its cure, and prints whole (`SettingError`).
  throw new SettingError(
    `${PERSON_TRADE_VAR} holds a value other than off: it takes off or nothing; set it to off where this process's own credentials trade this machine and never a person signed in on it, and leave it unset where they trade the person signed in here`
  );
}

export async function chooseSignIn(env: Environment): Promise<SignInRecord | undefined> {
  if (personTradeOff(env)) return undefined;
  const records = await listSignIns(signInDirectory(env));
  const person = (env[PERSON_VAR] ?? "").trim().toLowerCase();
  if (records.length === 0) return undefined;
  if (person !== "") {
    const named = records.find((record) => record.person.toLowerCase() === person);
    if (named !== undefined) return named;
    // The person named is not quoted: the value may be a secret pasted into the wrong variable.
    // So the refusal names the variable, who is signed in here, and its cure (`SettingError`).
    throw new SettingError(
      `${PERSON_VAR} names someone who is not signed in on this machine; set it to one of the people signed in here (${namesOf(records)}), or sign that person in with: ${SIGNIN_COMMAND}`
    );
  }
  if (records.length === 1) return records[0];
  throw new SettingError(
    `${records.length} people are signed in on this machine (${namesOf(records)}), so this session must say which one it acts for: set ${PERSON_VAR} to one of them`
  );
}

export function signInSessionName(record: Pick<SignInRecord, "person" | "thumbprint">): string {
  const name = `signin-${record.person}`;
  return record.thumbprint === "" ? name : `${name}-${record.thumbprint.slice(0, 12)}`;
}

export class NoSignInClientError extends SettingError {
  constructor(readHome: boolean) {
    const where = readHome
      ? `neither this process's environment nor ${SETTINGS_FILE_SHOWN} names a sign-in client to renew that sign-in with`
      : "this process's environment names no sign-in client to renew that sign-in with, and names no HOME to read the settings file under";
    super(
      `a person is signed in on this machine, and ${where}: set ${SIGNIN_CLIENT_ID_VAR} and ${SIGNIN_CLIENT_SECRET_FILE_VAR} in one of them`
    );
    this.name = "NoSignInClientError";
  }
}

async function signInSettings(
  env: Environment
): Promise<{ clientId: string; secretFile: string; issuer: string }> {
  const own = (name: string): string => (env[name] ?? "").trim();
  const given = {
    clientId: own(SIGNIN_CLIENT_ID_VAR),
    secretFile: own(SIGNIN_CLIENT_SECRET_FILE_VAR),
    issuer: own(SIGNIN_ISSUER_VAR),
  };
  if (given.clientId !== "" || given.secretFile !== "") return given;
  const file = await readSettingsFile(env);
  return {
    clientId: file.get(SIGNIN_CLIENT_ID_VAR) ?? "",
    secretFile: file.get(SIGNIN_CLIENT_SECRET_FILE_VAR) ?? "",
    issuer: given.issuer !== "" ? given.issuer : (file.get(SIGNIN_ISSUER_VAR) ?? ""),
  };
}

export class SignInClientError extends SettingError {
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "SignInClientError";
  }
}

export async function signInFlow(env: Environment): Promise<SignInFlow | undefined> {
  const { clientId, secretFile, issuer } = await signInSettings(env);
  if (clientId === "" && secretFile === "") return undefined;
  if (clientId === "" || secretFile === "") {
    throw new SignInClientError(
      `a person's sign-in needs both ${SIGNIN_CLIENT_ID_VAR} and ${SIGNIN_CLIENT_SECRET_FILE_VAR}; this machine has one of them`
    );
  }
  let secret: string;
  try {
    secret = (await readBoundedFile(secretFile)).toString("utf8");
  } catch (error) {
    throw new SignInClientError(
      `read the sign-in client's secret: ${SIGNIN_CLIENT_SECRET_FILE_VAR} names a file that could not be read (${fileReadReason(error)})`,
      fileReadCause(error)
    );
  }
  if (issuer !== "" && !isHttpUrl(issuer))
    throw new SignInClientError(`${SIGNIN_ISSUER_VAR} is not an http or https URL`);
  return {
    issuer: withoutTrailingSlashes(issuer === "" ? DEFAULT_SIGNIN_ISSUER : issuer),
    clientId,
    clientSecret: secret.trim(),
  };
}
