import { lstat, readFile, stat } from "node:fs/promises";
import { join } from "node:path";
import { PROJECT_KEY_PATTERN, PROJECT_KEY_RULE } from "@legion/contracts/dispatch-tools";
import { isHttpUrl } from "@legion/contracts/log-text";
import { fileReadCause, fileReadReason, readBoundedFile } from "./bounded-file";
import { DeviceLoginIdentity, deviceLoginSessionName } from "./device-login";
import { DEVICE_LOGIN_FILE_VAR, deviceLoginFile } from "./device-login-file";
import { type DpopKey, importDpopKey, newDpopKey } from "./dpop";
import { readErrorCode, SettingError } from "./error-text";
import {
  ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR,
  ACTIONS_ID_TOKEN_REQUEST_URL_VAR,
  githubActionsIdentity,
} from "./github-actions-identity";
import { MACHINE_AUDIENCE_VAR } from "./machine-audience";
import { METADATA_HOST_VAR, metadataIdentity } from "./metadata-identity";
import { paneIdentity } from "./pane-identity";
import { personIdentity } from "./person-identity";
import { poolIdentity } from "./pool-identity";
import { projectedToken } from "./projected-token";
import { settingsFilePath } from "./settings-file";
import { enrollmentEnded, unrenewable } from "./signin-pass-over";
import {
  chooseSignIn,
  NoSignInClientError,
  PERSON_TRADE_VAR,
  PERSON_VAR,
  personNamed,
  personTradeOff,
  SIGNIN_CLIENT_ID_VAR,
  SIGNIN_CLIENT_SECRET_FILE_VAR,
  SIGNIN_DIR_VAR,
  SIGNIN_ISSUER_VAR,
  type SignInRecord,
  signInFlow,
  signInSessionName,
} from "./signins";
import type { TokenSource } from "./source";
import { BrokerTokenClient, type BrokerTokenClientOptions, sleep } from "./token-client";
import { TOKEN_FILE_VAR, TokenFileClient } from "./token-file";
import { SCOPE_READ, SUBJECT_TOKEN_TYPE_JWT } from "./wire";

export const BROKER_URL_VAR = "AGENT_SECRETS_URL";
export const IDENTITY_VAR = "AGENT_SECRETS_MACHINE_IDENTITY";
export const IDENTITY_TOKEN_FILE = "token-file";
export { TOKEN_FILE_VAR, type TokenFileClient };
export const MACHINE_TOKEN_FILE_VAR = "AGENT_SECRETS_MACHINE_TOKEN_FILE";
export { MACHINE_AUDIENCE_VAR };
export const KEY_DIR_VAR = "AGENT_SECRETS_KEY_DIR";
export const ROLE_KEY_FILE = "key.pem";
export const ENROLL_WAIT_VAR = "AGENT_SECRETS_ENROLL_WAIT";
export const SESSION_VAR = "AGENT_SECRETS_SESSION";
export const PROJECTS_VAR = "AGENT_SECRETS_PROJECTS";
export const MAX_PROJECTS = 16;
export const POOL_AUDIENCE_VAR = "AGENT_SECRETS_POOL_AUDIENCE";
export const POOL_ACCOUNT_VAR = "AGENT_SECRETS_POOL_ACCOUNT";

export const IDENTITY_KUBERNETES = "kubernetes";
export const IDENTITY_OIDC = "oidc";
export const IDENTITY_METADATA = "metadata";
export const IDENTITY_POOL = "pool";
export const IDENTITY_GITHUB_ACTIONS = "github-actions";
export const IDENTITY_DEVICE_LOGIN = "device-login";
export const IDENTITY_PANE = "pane";
export const PANE_REGISTRAR_VAR = "AGENT_SECRETS_PANE_REGISTRAR";

export const BROKER_VARIABLES = [
  BROKER_URL_VAR,
  IDENTITY_VAR,
  TOKEN_FILE_VAR,
  MACHINE_TOKEN_FILE_VAR,
  KEY_DIR_VAR,
  PANE_REGISTRAR_VAR,
  ENROLL_WAIT_VAR,
  MACHINE_AUDIENCE_VAR,
  METADATA_HOST_VAR,
  SESSION_VAR,
  PROJECTS_VAR,
  POOL_AUDIENCE_VAR,
  POOL_ACCOUNT_VAR,
  ACTIONS_ID_TOKEN_REQUEST_URL_VAR,
  ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR,
  DEVICE_LOGIN_FILE_VAR,
  SIGNIN_DIR_VAR,
  "XDG_STATE_HOME",
  "HOME",
  PERSON_VAR,
  PERSON_TRADE_VAR,
  SIGNIN_ISSUER_VAR,
  SIGNIN_CLIENT_ID_VAR,
  SIGNIN_CLIENT_SECRET_FILE_VAR,
] as const;

type BrokerVariables = {
  readonly [Name in (typeof BROKER_VARIABLES)[number]]?: string | undefined;
};

export type BrokerEnvironment = BrokerVariables & Readonly<Record<string, string | undefined>>;

function value(env: BrokerEnvironment, name: keyof BrokerVariables): string {
  return (env[name] ?? "").trim();
}

function required(env: BrokerEnvironment, name: keyof BrokerVariables, kind: string): string {
  const named = value(env, name);
  if (named === "") throw new SettingError(`${name} is required by ${IDENTITY_VAR}=${kind}`);
  return named;
}

export function machineIdentity(env: BrokerEnvironment): TokenSource | undefined {
  const kind = value(env, IDENTITY_VAR);
  switch (kind) {
    case "":
      return undefined;
    case IDENTITY_KUBERNETES:
      return projectedToken(required(env, MACHINE_TOKEN_FILE_VAR, kind), MACHINE_TOKEN_FILE_VAR);
    case IDENTITY_OIDC:
      return projectedToken(
        required(env, MACHINE_TOKEN_FILE_VAR, kind),
        MACHINE_TOKEN_FILE_VAR,
        SUBJECT_TOKEN_TYPE_JWT
      );
    case IDENTITY_METADATA:
      return metadataIdentity(required(env, MACHINE_AUDIENCE_VAR, kind));
    case IDENTITY_POOL: {
      const subject = required(env, MACHINE_TOKEN_FILE_VAR, kind);
      const tokenAudience = required(env, MACHINE_AUDIENCE_VAR, kind);
      const audience = required(env, POOL_AUDIENCE_VAR, kind);
      const serviceAccount = required(env, POOL_ACCOUNT_VAR, kind);
      return poolIdentity({
        subject: projectedToken(subject, MACHINE_TOKEN_FILE_VAR),
        audience,
        serviceAccount,
        tokenAudience,
      });
    }
    case IDENTITY_GITHUB_ACTIONS: {
      const requestUrl = required(env, ACTIONS_ID_TOKEN_REQUEST_URL_VAR, kind);
      const requestToken = required(env, ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR, kind);
      const audience = required(env, MACHINE_AUDIENCE_VAR, kind);
      return githubActionsIdentity({ requestUrl, requestToken, audience });
    }
    case IDENTITY_DEVICE_LOGIN: {
      const brokerUrl = required(env, BROKER_URL_VAR, kind);
      return new DeviceLoginIdentity({ path: deviceLoginFile(env), brokerUrl });
    }
    case IDENTITY_PANE:
      return paneIdentity(required(env, PANE_REGISTRAR_VAR, kind), PANE_REGISTRAR_VAR);
    default:
      throw new SettingError(
        `${IDENTITY_VAR} names no identity this machine can prove; it takes ${IDENTITY_KUBERNETES}, ${IDENTITY_OIDC}, ${IDENTITY_METADATA}, ${IDENTITY_POOL}, ${IDENTITY_GITHUB_ACTIONS}, ${IDENTITY_DEVICE_LOGIN} or ${IDENTITY_PANE}`
      );
  }
}

export function tradeSession(env: BrokerEnvironment, own = ""): string {
  const acting = own.trim();
  return acting !== "" ? acting : value(env, SESSION_VAR);
}

export function tradeProjects(env: BrokerEnvironment): string[] {
  const keys = value(env, PROJECTS_VAR)
    .split(/\s+/)
    .filter((key) => key !== "");
  if (keys.length > MAX_PROJECTS) {
    throw new SettingError(
      `${PROJECTS_VAR}: ${keys.length} projects are named, and a token names at most ${MAX_PROJECTS}`
    );
  }
  for (const key of keys) {
    if (!PROJECT_KEY_PATTERN.test(key)) {
      // Quoted, so a plain `Error`, which a line naming a failed trade withholds (`SettingError`):
      // the key failed the check, and may be a secret pasted into the wrong variable.
      throw new Error(`${PROJECTS_VAR}: "${key}" is not a project key: ${PROJECT_KEY_RULE}`);
    }
  }
  const sorted = keys.sort();
  for (let at = 1; at < sorted.length; at += 1) {
    if (sorted[at] === sorted[at - 1]) {
      // The key is not named: a key of the project shape may still be a secret pasted here.
      throw new SettingError(
        `${PROJECTS_VAR} names a project twice, and a list names each project once`
      );
    }
  }
  return sorted;
}

const ROLE_KEY_NAMED = `this role's agent-secrets key in the directory ${KEY_DIR_VAR} names`;

export function usesTokenFile(env: BrokerEnvironment): boolean {
  return value(env, IDENTITY_VAR) === IDENTITY_TOKEN_FILE;
}

export async function tokenFileClient(
  env: BrokerEnvironment,
  own = "",
  read?: ReadTrade
): Promise<TokenFileClient> {
  const path = required(env, TOKEN_FILE_VAR, IDENTITY_TOKEN_FILE);
  const session = required(env, SESSION_VAR, IDENTITY_TOKEN_FILE);
  if (own.trim() !== "" && own.trim() !== session) {
    throw new Error(`token file ${TOKEN_FILE_VAR} cannot serve a different session`);
  }
  const dir = required(env, KEY_DIR_VAR, IDENTITY_TOKEN_FILE);
  const key = await importDpopKey(await readRequiredRoleKeyPem(dir), ROLE_KEY_NAMED, SettingError);
  return new TokenFileClient(path, key, session, read);
}

export const PROCESS_KEY_FILE_VAR = "LEGION_PROCESS_KEY_FILE";

export async function processKey(env: BrokerEnvironment): Promise<DpopKey> {
  const file = env[PROCESS_KEY_FILE_VAR]?.trim() ?? "";
  if (file !== "") {
    const named = `the key file that ${PROCESS_KEY_FILE_VAR} names`;
    let pem: string;
    try {
      pem = await readFile(file, "utf8");
    } catch (error) {
      throw new SettingError(`read ${named}: ${readErrorCode(error)}`);
    }
    return await importDpopKey(pem, named, SettingError);
  }
  const dir = value(env, KEY_DIR_VAR);
  if (dir === "")
    throw new SettingError(`neither ${PROCESS_KEY_FILE_VAR} nor ${KEY_DIR_VAR} is set`);
  return await importDpopKey(await readRequiredRoleKeyPem(dir), ROLE_KEY_NAMED, SettingError);
}

async function machineKey(env: BrokerEnvironment, boxKey: DpopKey | undefined): Promise<DpopKey> {
  if (boxKey !== undefined) return boxKey;
  const dir = value(env, KEY_DIR_VAR);
  const identity = value(env, IDENTITY_VAR);
  const roleKey =
    identity === IDENTITY_KUBERNETES || identity === IDENTITY_OIDC || identity === IDENTITY_PANE;
  if (dir !== "" && roleKey) {
    return await importDpopKey(await readRequiredRoleKeyPem(dir), ROLE_KEY_NAMED, SettingError);
  }
  return await newDpopKey();
}

async function enrolledBoxKey(env: BrokerEnvironment): Promise<DpopKey | undefined> {
  const dir = value(env, KEY_DIR_VAR);
  if (dir === "" || value(env, IDENTITY_VAR) !== IDENTITY_METADATA) return undefined;
  const { pem, sawMarker } = await launcherKey(dir, enrollWaitMs(env));
  const key =
    pem === undefined ? undefined : await importDpopKey(pem, ROLE_KEY_NAMED, SettingError);
  const unfinished = await unfinishedEnrollment(dir, pem !== undefined, sawMarker);
  if (unfinished !== "") {
    throw new SettingError(
      `${ROLE_KEY_NAMED} is not enrolled: the directory holds ${unfinished}, so this box proves no key of its own in its place and trades nothing until its launcher enrolls it`
    );
  }
  return key;
}

function enrollWaitMs(env: BrokerEnvironment): number {
  const raw = value(env, ENROLL_WAIT_VAR);
  if (raw === "") return ENROLL_WAIT_MS;
  const ms = goDurationMs(raw);
  if (ms === undefined || ms < 0) {
    throw new SettingError(`${ENROLL_WAIT_VAR} is not a Go duration of zero or more, such as 20s`);
  }
  return ms;
}

const GO_DURATION_UNIT_MS: Readonly<Record<string, number>> = {
  ns: 1e-6,
  us: 1e-3,
  µs: 1e-3,
  μs: 1e-3,
  ms: 1,
  s: 1_000,
  m: 60_000,
  h: 3_600_000,
};

function goDurationMs(text: string): number | undefined {
  const sign = text.startsWith("-") ? -1 : 1;
  const rest = text.replace(/^[+-]/, "");
  if (rest === "0") return 0;
  if (rest === "") return undefined;
  const part = /(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)/y;
  let total = 0;
  while (part.lastIndex < rest.length) {
    const match = part.exec(rest);
    if (match === null) return undefined;
    total += Number(match[1]) * (GO_DURATION_UNIT_MS[match[2] ?? ""] ?? Number.NaN);
  }
  return Number.isFinite(total) ? sign * total : undefined;
}

const PENDING_MARKER = "enrollment.pending";
const ENROLLMENT_FILE = "enrollment";
const ENROLLMENT_ERROR_FILE = "enrollment.error";
const KEY_WAIT_FILE = "enrollment.wait";
const PENDING_MARKER_LIFE_MS = 160_000;
const ENROLL_WAIT_MS = 20_000;
const ENROLL_POLL_MS = 100;

async function launcherKey(
  dir: string,
  waitMs: number
): Promise<{ pem: string | undefined; sawMarker: boolean }> {
  const deadline = Date.now() + waitMs;
  let sawMarker = false;
  for (;;) {
    const fresh = await freshMarker(dir);
    sawMarker ||= fresh;
    const missing = fresh ? await missingSessionFiles(dir) : "";
    if (missing === "") return { pem: await readKeyFile(dir), sawMarker };
    if (Date.now() >= deadline) {
      throw new SettingError(
        `wait for ${ROLE_KEY_NAMED}: its launcher's ${PENDING_MARKER} is still there and no ${missing} within ${ENROLL_WAIT_VAR}; try again once the launcher has enrolled this box`
      );
    }
    await sleep(ENROLL_POLL_MS, undefined, true);
  }
}

async function missingSessionFiles(dir: string): Promise<string> {
  const missing: string[] = [];
  for (const name of [ROLE_KEY_FILE, ENROLLMENT_FILE]) {
    try {
      await stat(join(dir, name));
    } catch {
      missing.push(name);
    }
  }
  return missing.join(" and ");
}

async function unfinishedEnrollment(
  dir: string,
  key: boolean,
  sawMarker: boolean
): Promise<string> {
  const marker = sawMarker || (await holds(dir, PENDING_MARKER));
  const failed = await holds(dir, ENROLLMENT_ERROR_FILE);
  const enrollment = await readEnrollmentFile(dir);
  if (key && enrollment !== undefined && enrollment.trim() !== "") return "";
  const launcherWasHere =
    marker ||
    failed ||
    key ||
    enrollment !== undefined ||
    (await holds(dir, ROLE_KEY_FILE)) ||
    (await holds(dir, ENROLLMENT_FILE)) ||
    (await holds(dir, KEY_WAIT_FILE));
  if (!launcherWasHere) return "";
  const lacks: string[] = [];
  if (!key) lacks.push(`no ${ROLE_KEY_FILE}`);
  if (enrollment === undefined) lacks.push(`no ${ENROLLMENT_FILE}`);
  else if (enrollment.trim() === "") lacks.push(`an empty ${ENROLLMENT_FILE}`);
  return lacks.join(" and ");
}

async function holds(dir: string, name: string): Promise<boolean> {
  try {
    await lstat(join(dir, name));
    return true;
  } catch (error) {
    return readErrorCode(error) !== "ENOENT";
  }
}

async function readEnrollmentFile(dir: string): Promise<string | undefined> {
  try {
    return (await readBoundedFile(join(dir, ENROLLMENT_FILE))).toString("utf8");
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return undefined;
    throw new SettingError(
      `read the ${ENROLLMENT_FILE} in the directory ${KEY_DIR_VAR} names: ${fileReadReason(error)}`,
      fileReadCause(error)
    );
  }
}

async function freshMarker(dir: string): Promise<boolean> {
  try {
    return Date.now() - (await stat(join(dir, PENDING_MARKER))).mtimeMs < PENDING_MARKER_LIFE_MS;
  } catch {
    return false;
  }
}

async function readKeyFile(dir: string): Promise<string | undefined> {
  try {
    return (await readBoundedFile(join(dir, ROLE_KEY_FILE))).toString("utf8");
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return undefined;
    throw new SettingError(
      `read ${ROLE_KEY_NAMED}: ${fileReadReason(error)}`,
      fileReadCause(error)
    );
  }
}

function readRequiredRoleKeyPem(dir: string): Promise<string> {
  return readKeyFile(dir).then((pem) => pem ?? missingKey());
}

function missingKey(): never {
  throw new SettingError(`read ${ROLE_KEY_NAMED}: ENOENT`);
}

export interface MadeBrokerClient {
  readonly client: BrokerTokenClient;
  readonly signIn: Pick<SignInRecord, "person" | "thumbprint"> | undefined;
}

export interface ReadTrade {
  readonly asOf?: string | undefined;
}

export type PathTrade = Pick<BrokerTokenClientOptions, "paths" | "replaces">;

export async function brokerTokenClient(
  env: BrokerEnvironment,
  own = "",
  read?: ReadTrade | undefined,
  path?: PathTrade | undefined
): Promise<MadeBrokerClient | undefined> {
  const brokerUrl = value(env, BROKER_URL_VAR);
  const machine = machineIdentity(env);
  if (brokerUrl === "" || machine === undefined) return undefined;
  if (!isHttpUrl(brokerUrl)) {
    throw new SettingError(`${BROKER_URL_VAR} is not an http or https URL`);
  }
  const narrowed = read === undefined ? {} : { scope: SCOPE_READ, asOf: read.asOf };
  const heldApart = async () =>
    read === undefined ? {} : { ...narrowed, holderKey: await newDpopKey() };
  if (machine instanceof DeviceLoginIdentity) {
    if (personTradeOff(env)) {
      throw new SettingError(
        `${PERSON_TRADE_VAR}=off turns off every trade made as a person, and ${IDENTITY_VAR}=${IDENTITY_DEVICE_LOGIN} trades this machine's device login as the person who approved it; unset one of them`
      );
    }
    const client = new BrokerTokenClient({
      brokerUrl,
      key: await machine.key(),
      subject: machine,
      session: tradeSession(env, own) || deviceLoginSessionName(await machine.thumbprint()),
      projects: tradeProjects(env),
      ...path,
      ...(await heldApart()),
    });
    return { client, signIn: undefined };
  }
  const boxKey = await enrolledBoxKey(env);
  const record = await chooseSignIn(env);
  const machineOwn = async (): Promise<MadeBrokerClient> => {
    const client = new BrokerTokenClient({
      brokerUrl,
      key: await machineKey(env, boxKey),
      subject: machine,
      session: tradeSession(env, own),
      launcherCredential: false,
      ...path,
      ...narrowed,
    });
    return { client, signIn: undefined };
  };
  if (record === undefined) return await machineOwn();
  const flow = await signInFlow(env);
  if (unrenewable(record, flow) && (await enrollmentEnded(brokerUrl, record))) {
    return await machineOwn();
  }
  if (flow === undefined) throw new NoSignInClientError(settingsFilePath(env) !== "");
  const client = new BrokerTokenClient({
    brokerUrl,
    key: await importDpopKey(
      record.box_key,
      `${personNamed(record.person)}'s box key`,
      SettingError
    ),
    subject: personIdentity(record, flow),
    actor: machine,
    session: own.trim() || signInSessionName(record),
    projects: tradeProjects(env),
    ...path,
    ...(await heldApart()),
  });
  return { client, signIn: { person: record.person, thumbprint: record.thumbprint } };
}
