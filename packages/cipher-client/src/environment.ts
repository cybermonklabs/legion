// packages/cipher-client/src/environment.ts
//
// The variables every program holding one of these identities reads, so a deployment writes one
// set of values and the Go client (`packages/envoy/internal/cipherclient/environment.go`) and this
// one are told the same things the same way.

import { lstat, readFile, stat } from "node:fs/promises";
import { join } from "node:path";
import { PROJECT_KEY_PATTERN, PROJECT_KEY_RULE } from "@legion/contracts/dispatch-tools";
import { isHttpUrl } from "@legion/contracts/log-text";
import { DeviceLoginIdentity, deviceLoginSessionName } from "./device-login";
import { DEVICE_LOGIN_FILE_VAR, deviceLoginFile } from "./device-login-file";
import { type DpopKey, importDpopKey, newDpopKey } from "./dpop";
import { readErrorCode } from "./error-text";
import {
  ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR,
  ACTIONS_ID_TOKEN_REQUEST_URL_VAR,
  githubActionsIdentity,
} from "./github-actions-identity";
import { MACHINE_AUDIENCE_VAR } from "./machine-audience";
import { METADATA_HOST_VAR, metadataIdentity } from "./metadata-identity";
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
import { BrokerTokenClient, sleep } from "./token-client";
import { TOKEN_FILE_VAR, TokenFileClient } from "./token-file";
import { SCOPE_READ } from "./wire";

/** Names the secrets broker, as it does for every other form of `agent-secrets`. */
export const BROKER_URL_VAR = "AGENT_SECRETS_URL";
/** Says which identity this machine proves. Unset, this machine has none and nothing trades,
 *  which is every deployment that has not turned the exchange on. */
export const IDENTITY_VAR = "AGENT_SECRETS_MACHINE_IDENTITY";
export const IDENTITY_TOKEN_FILE = "token-file";
export { TOKEN_FILE_VAR, type TokenFileClient };
/** The projected Kubernetes service-account token file, which {@link IDENTITY_KUBERNETES} reads
 *  and {@link IDENTITY_POOL} federates. */
export const MACHINE_TOKEN_FILE_VAR = "AGENT_SECRETS_MACHINE_TOKEN_FILE";
/** The audience of this machine's identity token, held in `machine-audience.ts`, which imports
 *  nothing, so the identities this module builds read it too. */
export { MACHINE_AUDIENCE_VAR };
/** The directory a session's agent-secrets identity lives in: in a pod, the role's own, where
 *  `agent-secrets keygen` wrote {@link ROLE_KEY_FILE} before the role's first hello (Go's
 *  `KeyDirVar`); in an agent box, the box's, holding the key its person's launcher enrolled.
 *  {@link brokerTokenClient} reads it beside {@link IDENTITY_VAR}. */
export const KEY_DIR_VAR = "AGENT_SECRETS_KEY_DIR";
/** The key in {@link KEY_DIR_VAR}'s directory: the PKCS#8 P-256 PEM `agent-secrets keygen`
 *  writes (Go's `RoleKeyFile`). */
export const ROLE_KEY_FILE = "key.pem";
/** How long a box's client waits while its launcher is still setting it up, as a Go duration
 *  (Go's `AGENT_SECRETS_ENROLL_WAIT`, `packages/envoy/cmd/cipher/identity.go`). */
export const ENROLL_WAIT_VAR = "AGENT_SECRETS_ENROLL_WAIT";
/** The session a trade writes under for a caller that acts as no session of its own, which a
 *  daemon, a command and a helper are ({@link tradeSession}). */
export const SESSION_VAR = "AGENT_SECRETS_SESSION";
/** The projects a session works on, project keys separated by white space, which a person's
 *  trade asks the broker to name in its token ({@link tradeProjects}; Go's `ProjectsVar`). The
 *  broker names only projects the person may see. */
export const PROJECTS_VAR = "AGENT_SECRETS_PROJECTS";
/** The most projects one token names (`oauthwire.MaxProjects`). */
export const MAX_PROJECTS = 16;
/** The workload identity pool provider an external credential is traded at, the full
 *  `//iam.googleapis.com/projects/…` resource name (Go's `PoolAudienceVar`). */
export const POOL_AUDIENCE_VAR = "AGENT_SECRETS_POOL_AUDIENCE";
/** The managed identity `generateIdToken` is called on (Go's `PoolAccountVar`). */
export const POOL_ACCOUNT_VAR = "AGENT_SECRETS_POOL_ACCOUNT";

/** A pod's projected service-account token. */
export const IDENTITY_KUBERNETES = "kubernetes";
/** A Compute Engine machine's own Google identity token. */
export const IDENTITY_METADATA = "metadata";
/** A Google identity token minted through a workload identity pool, from the projected token
 *  {@link MACHINE_TOKEN_FILE_VAR} names (`pool-identity.ts`): a machine with no Google service
 *  account of its own. */
export const IDENTITY_POOL = "pool";
/** A GitHub Actions run's OIDC token, asked of GitHub at {@link ACTIONS_ID_TOKEN_REQUEST_URL_VAR}
 *  with {@link ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR} for {@link MACHINE_AUDIENCE_VAR}
 *  (`github-actions-identity.ts`): a job that holds `id-token: write`. */
export const IDENTITY_GITHUB_ACTIONS = "github-actions";
/** A machine's device login at the broker's device grant, kept in the file
 *  `AGENT_SECRETS_DEVICE_LOGIN_FILE` names (`device-login.ts`), which `dispatch login --device`
 *  makes: a machine with no platform identity of its own, such as a person's laptop. Only this
 *  client trades one; the Go client's `MachineIdentity` knows no such kind. */
export const IDENTITY_DEVICE_LOGIN = "device-login";

/**
 * The variables this package reads, by name: this module's, `metadata-identity.ts`'s
 * `GCE_METADATA_HOST`, `github-actions-identity.ts`'s `ACTIONS_ID_TOKEN_REQUEST_URL` and
 * `ACTIONS_ID_TOKEN_REQUEST_TOKEN`, `device-login.ts`'s
 * `AGENT_SECRETS_DEVICE_LOGIN_FILE`, and those `signins.ts` reads to find a person's sign-in on
 * this machine and the client that renews it, whose names that module
 * holds (`SIGNIN_DIR_VAR`, `PERSON_VAR`, `SIGNIN_ISSUER_VAR`, `SIGNIN_CLIENT_ID_VAR` and
 * `SIGNIN_CLIENT_SECRET_FILE_VAR`), `PERSON_TRADE_VAR`, which turns a person's trade off for a
 * process whose own credentials are a service's, and `XDG_STATE_HOME` and `HOME`, which its
 * directory is read from when `SIGNIN_DIR_VAR` names none. A caller that keeps what this package
 * made by the environment that made it reads the names here, so a variable added to the package
 * reaches its key. The metadata identity reads `GCE_METADATA_HOST` from the process's own
 * environment, as Go's reader does, never from the environment a caller passes.
 */
export const BROKER_VARIABLES = [
  BROKER_URL_VAR,
  IDENTITY_VAR,
  TOKEN_FILE_VAR,
  MACHINE_TOKEN_FILE_VAR,
  KEY_DIR_VAR,
  ENROLL_WAIT_VAR,
  MACHINE_AUDIENCE_VAR,
  // metadata-identity.ts reads it from the process's own environment to pick the metadata server.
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

/** {@link BROKER_VARIABLES}, each an optional string. */
type BrokerVariables = {
  readonly [Name in (typeof BROKER_VARIABLES)[number]]?: string | undefined;
};

/** An environment this module reads those variables out of, over whatever else it holds: a
 *  process's own, or a caller's record of one. `GCE_METADATA_HOST` alone is read from the
 *  process's own environment whatever the caller passes ({@link BROKER_VARIABLES}). */
export type BrokerEnvironment = BrokerVariables & Readonly<Record<string, string | undefined>>;

/** `name`'s value with its whitespace trimmed, or "" when it is unset or blank. */
function value(env: BrokerEnvironment, name: keyof BrokerVariables): string {
  return (env[name] ?? "").trim();
}

/** A variable a named identity cannot do without. */
function required(env: BrokerEnvironment, name: keyof BrokerVariables, kind: string): string {
  const named = value(env, name);
  if (named === "") throw new Error(`${name} is required by ${IDENTITY_VAR}=${kind}`);
  return named;
}

/**
 * The identity {@link IDENTITY_VAR} names, or undefined when it names none, which is a machine
 * that trades nothing and is no error. A named identity whose own variables are missing throws
 * naming them, since a deployment that asked for one and gave it nothing has a mistake in it.
 * Each kind reads the variables Go's `MachineIdentity` reads for it
 * (`packages/envoy/internal/cipherclient/environment.go`), in the same order; a device login,
 * which Go has no kind for, reads the broker it was made at and the file that keeps it. Go's also
 * takes `github-actions`, a CI job's own identity, which this client never trades: a job's
 * `dispatch result` holds the proxy placeholder of its run, and the broker holds the run's
 * token.
 */
export function machineIdentity(env: BrokerEnvironment): TokenSource | undefined {
  const kind = value(env, IDENTITY_VAR);
  switch (kind) {
    case "":
      return undefined;
    case IDENTITY_KUBERNETES:
      return projectedToken(required(env, MACHINE_TOKEN_FILE_VAR, kind), MACHINE_TOKEN_FILE_VAR);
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
    default:
      // Its value is not quoted: a secret pasted into the wrong variable would be printed.
      throw new Error(
        `${IDENTITY_VAR} names no identity this machine can prove; it takes ${IDENTITY_KUBERNETES}, ${IDENTITY_METADATA}, ${IDENTITY_POOL}, ${IDENTITY_GITHUB_ACTIONS} or ${IDENTITY_DEVICE_LOGIN}`
      );
  }
}

/**
 * The session a trade writes under, which the broker records the minted token against: `own`,
 * the session the caller is acting as, where it acts as one, and otherwise `AGENT_SECRETS_SESSION`.
 * The Go client reads the same rule out of the same two places
 * (`packages/envoy/internal/cipherclient/environment.go`, `TradeSession`).
 *
 * The caller's own session comes first because a token names one session and the Envoy listener
 * holds every write that acts as a session to the session its token names
 * (`packages/envoy/cmd/listener/brokerauth.go`, `sessionNotBound`): a token minted under some
 * other name is one its own holder cannot spend, so a deployment's variable winning here would
 * turn a refused trade, which says which name the entry fixes, into a 403 on every subscribe,
 * unsubscribe, role claim and send. `AGENT_SECRETS_SESSION` is therefore the name for a caller
 * that acts as no session of its own — a daemon, a command, the helper — and the only name such
 * a caller has.
 */
export function tradeSession(env: BrokerEnvironment, own = ""): string {
  const acting = own.trim();
  return acting !== "" ? acting : value(env, SESSION_VAR);
}

/**
 * The projects a person's trade asks for: {@link PROJECTS_VAR}, project keys separated by white
 * space, answered sorted and each once, and empty when it is blank. A value that is no list — a
 * key that is not a project key, a key named twice, more than {@link MAX_PROJECTS} — throws
 * naming the variable, so a session never trades for fewer projects than it was started with.
 * The Go client reads the same variable by the same grammar
 * (`packages/envoy/internal/cipherclient/environment.go`, `TradeProjects`, through
 * `oauthwire.ParseProjects`).
 */
export function tradeProjects(env: BrokerEnvironment): string[] {
  const keys = value(env, PROJECTS_VAR)
    .split(/\s+/)
    .filter((key) => key !== "");
  if (keys.length > MAX_PROJECTS) {
    throw new Error(
      `${PROJECTS_VAR}: ${keys.length} projects are named, and a token names at most ${MAX_PROJECTS}`
    );
  }
  for (const key of keys) {
    if (!PROJECT_KEY_PATTERN.test(key)) {
      throw new Error(`${PROJECTS_VAR}: "${key}" is not a project key: ${PROJECT_KEY_RULE}`);
    }
  }
  const sorted = keys.sort();
  for (let at = 1; at < sorted.length; at += 1) {
    if (sorted[at] === sorted[at - 1]) {
      throw new Error(
        `${PROJECTS_VAR}: ${sorted[at]} is named twice, and a list names each project once`
      );
    }
  }
  return sorted;
}

/** What a refusal of the role's key calls it: the key in the directory {@link KEY_DIR_VAR} names,
 *  by the variable and never the path, which can be a token a person pasted where the directory
 *  goes (Go's `MachineKey` names it the same way). */
const ROLE_KEY_NAMED = `this role's agent-secrets key in the directory ${KEY_DIR_VAR} names`;

export function usesTokenFile(env: BrokerEnvironment): boolean {
  return value(env, IDENTITY_VAR) === IDENTITY_TOKEN_FILE;
}

/** A file is a final access token, not a subject of a broker exchange. */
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
  const pem = await readRequiredRoleKeyPem(dir);
  return new TokenFileClient(path, await importDpopKey(pem, ROLE_KEY_NAMED), session, read);
}

/**
 * The key a machine trade proves: for the two identities a session's agent-secrets directory
 * belongs to, the key in the {@link ROLE_KEY_FILE} of the directory {@link KEY_DIR_VAR} names,
 * which the broker knows that session by; for every other identity, and where the variable names
 * no directory, a key this process makes.
 *
 * - A role in a pod ({@link IDENTITY_KUBERNETES}): the broker refuses a pod session's exchange
 *   whose DPoP key is not the one its registration names, which is that key, so the file must be
 *   there (Go's `MachineKey` reads it the same way).
 * - An agent box ({@link IDENTITY_METADATA}): `boxKey`, the key {@link enrolledBoxKey} found,
 *   which the caller looked up before it read any sign-in. A box whose launcher never began to
 *   enroll it has none, and proves a key this process makes.
 *
 * Any other failure to read the file, the missing file of a pod included, or a file that holds no
 * P-256 key, throws naming the directory by {@link KEY_DIR_VAR} and a read's failure by its code
 * ({@link readErrorCode}), with no cause, since the runtime's error repeats the path: a fresh key in
 * its place would be refused at the broker in words that name neither the file nor the key.
 */
async function machineKey(env: BrokerEnvironment, boxKey: DpopKey | undefined): Promise<DpopKey> {
  if (boxKey !== undefined) return boxKey;
  const dir = value(env, KEY_DIR_VAR);
  if (dir !== "" && value(env, IDENTITY_VAR) === IDENTITY_KUBERNETES) {
    return await importDpopKey(await readRequiredRoleKeyPem(dir), ROLE_KEY_NAMED);
  }
  return await newDpopKey();
}

/**
 * An agent box's enrolled key: for the {@link IDENTITY_METADATA} identity with a directory
 * {@link KEY_DIR_VAR} names, the key of its session, which the person's launcher enrolled under
 * the session's name. The broker admits a machine's trade under that name, which it holds for the
 * person, only when the trade proves the key of the person's own live enrollment of it
 * (`ExchangeClaim.Key`, `packages/envoy/internal/cipher/oauthstore/session_bindings.go`). While the
 * launcher is still setting the box up ({@link launcherKey}), it waits for the key and the
 * enrollment the launcher writes. It is undefined for any other identity, where no directory is
 * named, and for a directory that holds no file of a launcher's (a box its launcher never began to
 * enroll). A directory that shows a launcher's enrollment that did not finish
 * ({@link unfinishedEnrollment}) throws: the name may not be held yet, so a key of this process's
 * own would trade the machine's identity under it in the person's place, and a person's sign-in
 * would trade in place of the session.
 */
async function enrolledBoxKey(env: BrokerEnvironment): Promise<DpopKey | undefined> {
  const dir = value(env, KEY_DIR_VAR);
  if (dir === "" || value(env, IDENTITY_VAR) !== IDENTITY_METADATA) return undefined;
  const { pem, sawMarker } = await launcherKey(dir, enrollWaitMs(env));
  const key = pem === undefined ? undefined : await importDpopKey(pem, ROLE_KEY_NAMED);
  const unfinished = await unfinishedEnrollment(dir, pem !== undefined, sawMarker);
  if (unfinished !== "") {
    throw new Error(
      `${ROLE_KEY_NAMED} is not enrolled: the directory holds ${unfinished}, so this box proves no key of its own in its place and trades nothing until its launcher enrolls it`
    );
  }
  return key;
}

/** {@link ENROLL_WAIT_VAR} in milliseconds, else {@link ENROLL_WAIT_MS}. A value that is no Go
 *  duration of zero or more throws naming the variable and its rule, never the value, as Go's
 *  `enrollWait` does. */
function enrollWaitMs(env: BrokerEnvironment): number {
  const raw = value(env, ENROLL_WAIT_VAR);
  if (raw === "") return ENROLL_WAIT_MS;
  const ms = goDurationMs(raw);
  if (ms === undefined || ms < 0) {
    throw new Error(`${ENROLL_WAIT_VAR} is not a Go duration of zero or more, such as 20s`);
  }
  return ms;
}

/** Milliseconds per unit of a Go duration (time.ParseDuration). */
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

/** `text` read as time.ParseDuration reads it, in milliseconds, or undefined where it reads none:
 *  an optional sign, then one or more decimal numbers each with a unit, or a bare "0". */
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

/** The marker a box's launcher keeps in the key dir while it sets the box up, and the file it
 *  writes last, the enrollment's id (Go's `pendingMarker` and `enrollmentFile`,
 *  `packages/envoy/cmd/cipher/identity.go`). */
const PENDING_MARKER = "enrollment.pending";
const ENROLLMENT_FILE = "enrollment";
/** What a launcher writes when the broker refused the box's enrollment (Go's
 *  `enrollmentErrorFile`). */
const ENROLLMENT_ERROR_FILE = "enrollment.error";
/** How long a marker is trusted by its mtime, how long a client waits on a fresh one where
 *  {@link ENROLL_WAIT_VAR} is unset (Go's `pendingMarkerLife` and `defaultEnrollWait`), and how
 *  often it looks again meanwhile. */
const PENDING_MARKER_LIFE_MS = 160_000;
const ENROLL_WAIT_MS = 20_000;
const ENROLL_POLL_MS = 100;

/**
 * A box's key, the text of the {@link ROLE_KEY_FILE} in `dir`, or undefined where the box holds
 * none and its launcher is not setting it up, and whether any look found a fresh
 * {@link PENDING_MARKER}. The launcher starts the box before it copies the
 * session's key in and enrols it, and marks that window with a fresh {@link PENDING_MARKER}: it
 * copies the key first and writes {@link ENROLLMENT_FILE} once the broker has made the
 * enrollment, which binds the session's name to its person. While the marker is fresh and either
 * file is missing, this waits, for `waitMs` at most ({@link ENROLL_WAIT_VAR}), as Go's
 * `awaitEnrollment` does: a trade made with the key before the enrollment exists would claim the
 * still unheld name for the machine's fleet, and the launcher's enrollment would then be refused
 * it. A wait that runs out with the marker still fresh throws, naming what is missing and the
 * directory by {@link KEY_DIR_VAR}, never its path, so the caller keeps no client that would trade
 * too early or with a key of its own; its next call asks again. A marker gone or stale ends the
 * wait with one last read of the key. A box enrolled again keeps its earlier enrollment file, so
 * it does not wait, as in Go.
 */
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
      throw new Error(
        `wait for ${ROLE_KEY_NAMED}: its launcher's ${PENDING_MARKER} is still there and no ${missing} within ${ENROLL_WAIT_VAR}; try again once the launcher has enrolled this box`
      );
    }
    // A wait the trade awaits to go on, so its timer holds the process open (sleep's holdsProcess).
    await sleep(ENROLL_POLL_MS, undefined, true);
  }
}

/** The files of {@link ROLE_KEY_FILE} and {@link ENROLLMENT_FILE} that `dir` does not hold yet,
 *  as "key.pem and enrollment", "key.pem" or "enrollment", and "" when it holds both (Go's
 *  `missingSessionFiles`). */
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

/**
 * What `dir` lacks of a finished enrollment where it shows a launcher's enrollment that did not
 * finish: "no key.pem", "no enrollment" or "an empty enrollment", two of them joined by "and".
 * `key` is whether {@link launcherKey} read a key, which is the key the trade would prove, so the
 * answer never rests on a second look at {@link ROLE_KEY_FILE}. It is "" where that key sits beside
 * a non-empty enrollment, and where no launcher was there: no fresh marker seen while
 * {@link launcherKey} waited (`sawMarker`), and no entry of a name a launcher writes
 * ({@link PENDING_MARKER}, {@link ENROLLMENT_ERROR_FILE}, {@link ROLE_KEY_FILE} or
 * {@link ENROLLMENT_FILE}). An entry of such a name counts whatever it is, a link to nothing
 * among them ({@link holds}). It reads the marker before enrollment.error, since a launcher whose
 * enrollment the broker refused writes enrollment.error before it removes the marker: a look that
 * misses the one finds the other.
 */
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
    (await holds(dir, ENROLLMENT_FILE));
  if (!launcherWasHere) return "";
  const lacks: string[] = [];
  if (!key) lacks.push(`no ${ROLE_KEY_FILE}`);
  if (enrollment === undefined) lacks.push(`no ${ENROLLMENT_FILE}`);
  else if (enrollment.trim() === "") lacks.push(`an empty ${ENROLLMENT_FILE}`);
  return lacks.join(" and ");
}

/** Whether `dir` holds an entry called `name`, looked at without following a link, so a link to
 *  nothing counts as there; and anything but a look that says it does not exist, so an entry that
 *  cannot be looked at counts as there too and the box refuses. */
async function holds(dir: string, name: string): Promise<boolean> {
  try {
    await lstat(join(dir, name));
    return true;
  } catch (error) {
    return readErrorCode(error) !== "ENOENT";
  }
}

/** The text of the {@link ENROLLMENT_FILE} in `dir`, or undefined where there is none; any other
 *  failure to read it throws naming the directory by {@link KEY_DIR_VAR} and the failure by its
 *  code. */
async function readEnrollmentFile(dir: string): Promise<string | undefined> {
  try {
    return await readFile(join(dir, ENROLLMENT_FILE), "utf8");
  } catch (error) {
    const code = readErrorCode(error);
    if (code === "ENOENT") return undefined;
    throw new Error(`read the ${ENROLLMENT_FILE} in the directory ${KEY_DIR_VAR} names: ${code}`);
  }
}

/** Whether `dir` holds a {@link PENDING_MARKER} younger than {@link PENDING_MARKER_LIFE_MS}. */
async function freshMarker(dir: string): Promise<boolean> {
  try {
    return Date.now() - (await stat(join(dir, PENDING_MARKER))).mtimeMs < PENDING_MARKER_LIFE_MS;
  } catch {
    return false;
  }
}

/** The text of the {@link ROLE_KEY_FILE} in `dir`, or undefined where there is none; any other
 *  failure to read it throws naming the directory by {@link KEY_DIR_VAR} and the failure by its
 *  code. */
async function readKeyFile(dir: string): Promise<string | undefined> {
  try {
    return await readFile(join(dir, ROLE_KEY_FILE), "utf8");
  } catch (error) {
    const code = readErrorCode(error);
    if (code === "ENOENT") return undefined;
    throw new Error(`read ${ROLE_KEY_NAMED}: ${code}`);
  }
}

function readRequiredRoleKeyPem(dir: string): Promise<string> {
  return readKeyFile(dir).then((pem) => pem ?? missingKey());
}

/** A pod role's missing key, which its registration names, refused as any unreadable one is. */
function missingKey(): never {
  throw new Error(`read ${ROLE_KEY_NAMED}: ENOENT`);
}

/** A client {@link brokerTokenClient} made, and the sign-in it trades. */
export interface MadeBrokerClient {
  readonly client: BrokerTokenClient;
  /**
   * The sign-in the client trades, as its person and its box key's thumbprint, where it trades a
   * person's; undefined where it trades this machine's own identity. The pair names a sign-in as
   * the broker records one (the person and the thumbprint of the key the proof is signed with),
   * so a caller that remembers a sign-in refused for good keys the refusal by it, as Go's
   * `SignInAuthority.refused` does (`packages/envoy/internal/cipherclient/signinauthority.go`):
   * only a new `agent-secrets login`, which makes a box key of its own, cures that refusal.
   */
  readonly signIn: Pick<SignInRecord, "person" | "thumbprint"> | undefined;
}

/** A trade narrowed to reading, as a caller of {@link brokerTokenClient} asks for one: the scope
 *  `read` ({@link SCOPE_READ}), and the cut where the token reads as of a past time. */
export interface ReadTrade {
  /** The cut, an RFC 3339 time sent as written (`FORM_AS_OF`); absent or empty for none. */
  readonly asOf?: string | undefined;
}

/**
 * The client this environment describes for a caller acting as the session `own`, with the
 * sign-in it trades, or undefined where it names no broker or no identity — a machine that trades
 * nothing, which every deployment that has not turned the exchange on is.
 *
 * Where a person has signed in on this machine ({@link chooseSignIn}), the client trades that
 * person: their Google identity token, renewed at their issuer through the sign-in client the
 * deployment configures, in the environment or else in the machine's settings file
 * ({@link signInFlow}), is the subject (`person-identity.ts`); this machine's identity is the
 * actor; and the proof is signed with the sign-in's box key, because the broker binds the sign-in
 * to that key's thumbprint and a trade with any other key would be a new sign-in, which a revoke
 * of this one does not reach. It trades under `own`, else under {@link signInSessionName}, and
 * never under `AGENT_SECRETS_SESSION`: the machine trades under that name, and while the broker
 * admits a person signed in on the machine under a name the machine holds, a person's trade there
 * first would hold the name for that person and refuse the machine its own. Go's own person trades ask under
 * `SessionFor` alone; this client asks under the caller's own session where it has one, since
 * the Envoy listener holds a session's writes to the session its token names
 * (`packages/envoy/cmd/listener/brokerauth.go`, `sessionNotBound`). It leaves
 * `launcherCredential` unset, because the broker refuses a person's trade that declines
 * (`personDeclinesNothing`, `packages/envoy/internal/cipher/oauth/exchange.go`). It names the
 * projects {@link PROJECTS_VAR} lists ({@link tradeProjects}), which the broker names in the token
 * only when Dispatch says that person may see each one; the machine's own client below names
 * none, since its entry decides its project and the broker refuses one it is told. Every error
 * while it chooses the sign-in, reads it or builds this client is thrown: nothing here answers
 * the machine's own client while a sign-in that may still serve is on the machine, so a session
 * never writes as the machine where a person signed in to act. The answer names the sign-in the
 * client trades ({@link MadeBrokerClient}'s `signIn`).
 *
 * There are two exceptions. A process that turns the person trade off ({@link PERSON_TRADE_VAR}
 * set to `off`) trades the machine as when nobody signed in, even where a sign-in record is on the
 * machine, because its own credentials are a service's — the controller `legion controller start`
 * launches, whose operator's sign-in sits under the HOME it keeps. And a sign-in this machine
 * cannot renew ({@link unrenewable}: no sign-in client, or another client than the person's) that
 * holds no live enrollment ({@link enrollmentEnded}: its record names none, or the broker answers
 * that the one it names is not live) serves nobody, so the machine trades as itself, as Go's
 * `agent-secrets` chain passes such a sign-in over (`signInPassedOver`,
 * `packages/envoy/cmd/cipher/chain.go`). A check the broker does not answer with live or not live,
 * or does not answer in time, is thrown, naming the check.
 *
 * With no sign-in, it is the machine's own client. Its key is {@link machineKey}'s: a pod role's
 * or an agent box's own agent-secrets key, or one this process makes here, once per client;
 * either way only its public half ever leaves the process. The session is {@link tradeSession}'s.
 * It declines the launcher credential its identity holds (`launcherCredential`): every caller of
 * this factory wants a Dispatch access token and nothing else, and none of them reads
 * `credentialId`. A key is this process's and this session's, so asking would write a
 * `launcher_credentials` row and an audit row for every `dispatch` call, every Claude Code hook
 * run, every `envoy-send` and every session of a long-lived Oh My Pi or Claude Code process, each
 * of them on the operator's machine-logins list for its hour and removed by nothing. The
 * machine's own launcher credential is `agent-secrets`' and the helper's, which ask for it.
 *
 * A device login ({@link IDENTITY_DEVICE_LOGIN}) is none of those: it is a person's own
 * credential on their own machine, approved by them in Dispatch, so no sign-in is chosen beside
 * it and there is no actor. The login's access token is the subject (`device-login.ts`), the key
 * is the login's own, which the broker binds a trade of that token to, and the session is
 * {@link tradeSession}'s, else {@link deviceLoginSessionName}'s. It names the projects
 * {@link PROJECTS_VAR} lists, which the broker names only when Dispatch says the login's person
 * may see each one, and sends no launcher credential parameter: a trade of a machine login's
 * token mints no launcher credential. A machine with no login yet, or whose login file cannot be
 * read, is an error naming `dispatch login --device`. A process that turns the person trade off
 * ({@link PERSON_TRADE_VAR} set to `off`) is refused one: the broker mints its trade as the
 * login's person, so a controller would act on Dispatch and Envoy in its operator's name, and
 * there is no machine identity to trade in its place.
 *
 * Where `read` is given, each of the three clients asks for the scope read ({@link SCOPE_READ})
 * and the cut `read` names: the token keeps the identity the same trade would have had, and only
 * reads. The person's client and the device login's prove a key that signs launcher proofs, the
 * box key or the login's key, and the broker binds no read token to such a key, so each makes a
 * key of its own for the client and sends it as the holder key (`holderKey`): the token is bound
 * to that key, which signs every proof presented beside it, and the proof key signs the trade
 * alone. Neither sends `launcher_credential`, which the broker reads as declined for a read
 * trade. The machine's own client proves a key that holds no launcher credential, one this
 * process made or a pod role's or an agent box's agent-secrets key, which the broker enrolls as a
 * session key and mints no launcher credential on, and needs no holder key.
 */
export async function brokerTokenClient(
  env: BrokerEnvironment,
  own = "",
  read?: ReadTrade | undefined
): Promise<MadeBrokerClient | undefined> {
  const brokerUrl = value(env, BROKER_URL_VAR);
  const machine = machineIdentity(env);
  if (brokerUrl === "" || machine === undefined) return undefined;
  // Not quoted: every trade's text names this URL, and a value that is none may be a token pasted
  // into the variable.
  if (!isHttpUrl(brokerUrl)) throw new Error(`${BROKER_URL_VAR} is not an http or https URL`);
  const narrowed = read === undefined ? {} : { scope: SCOPE_READ, asOf: read.asOf };
  // A read trade of a client whose key signs launcher proofs, the person's or the device login's,
  // with a holder key made for that client alone.
  const heldApart = async () =>
    read === undefined ? {} : { ...narrowed, holderKey: await newDpopKey() };
  if (machine instanceof DeviceLoginIdentity) {
    if (personTradeOff(env)) {
      throw new Error(
        `${PERSON_TRADE_VAR}=off turns off every trade made as a person, and ${IDENTITY_VAR}=${IDENTITY_DEVICE_LOGIN} trades this machine's device login as the person who approved it; unset one of them`
      );
    }
    const client = new BrokerTokenClient({
      brokerUrl,
      key: await machine.key(),
      subject: machine,
      session: tradeSession(env, own) || deviceLoginSessionName(await machine.thumbprint()),
      projects: tradeProjects(env),
      ...(await heldApart()),
    });
    return { client, signIn: undefined };
  }
  // A box's key dir decides before a person's sign-in does: a launcher's enrollment that did not
  // finish refuses here (enrolledBoxKey), so no sign-in trades in place of the session the
  // launcher meant to enroll.
  const boxKey = await enrolledBoxKey(env);
  const record = await chooseSignIn(env);
  const machineOwn = async (): Promise<MadeBrokerClient> => {
    const client = new BrokerTokenClient({
      brokerUrl,
      key: await machineKey(env, boxKey),
      subject: machine,
      session: tradeSession(env, own),
      launcherCredential: false,
      ...narrowed,
    });
    return { client, signIn: undefined };
  };
  if (record === undefined) return await machineOwn();
  const flow = await signInFlow(env);
  // A sign-in this machine cannot renew, that holds no live enrollment, serves nobody: the
  // machine trades as itself, as Go's agent-secrets chain passes such a sign-in over
  // (`signInPassedOver`).
  if (unrenewable(record, flow) && (await enrollmentEnded(brokerUrl, record))) {
    return await machineOwn();
  }
  if (flow === undefined) throw new NoSignInClientError(settingsFilePath(env) !== "");
  const client = new BrokerTokenClient({
    brokerUrl,
    key: await importDpopKey(record.box_key, `${record.person}'s box key`),
    subject: personIdentity(record, flow),
    actor: machine,
    session: own.trim() || signInSessionName(record),
    projects: tradeProjects(env),
    ...(await heldApart()),
  });
  return { client, signIn: { person: record.person, thumbprint: record.thumbprint } };
}
