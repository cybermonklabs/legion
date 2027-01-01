import { createPrivateKey, type KeyObject, randomUUID } from "node:crypto";
import { constants, type Stats } from "node:fs";
import {
  access,
  type FileHandle,
  lstat,
  mkdir,
  open,
  readlink,
  rename,
  rm,
  stat,
} from "node:fs/promises";
import { userInfo } from "node:os";
import { dirname, isAbsolute, join } from "node:path";
import { DISPATCH_SIGN_IN_SCOPES, type DispatchSignInScope } from "@legion/contracts";
import { holdSecret } from "@legion/contracts/held-secrets";
import {
  FileTooLargeError,
  NotARegularFileError,
  readOpenedFile,
  readSystemFile,
} from "./bounded-file";
import {
  DEVICE_LOGIN_MOST_BYTES,
  DEVICE_LOGIN_STALE_LOCK_MS,
  removeLeftLocks,
  removeUntouched,
} from "./device-login-lock";

export { loginLockHeldBy } from "./device-login-lock";

import { messageOf, readErrorCode, SettingError } from "./error-text";
import { DEVICE_LOGIN_COMMAND } from "./token-errors";

export const DEVICE_LOGIN_FILE_VAR = "AGENT_SECRETS_DEVICE_LOGIN_FILE";

export const DEVICE_LOGIN_FILE_NAMED = `the device login ${DEVICE_LOGIN_FILE_VAR} names (default ~/.config/legion/device-login.json)`;

function isTemporaryCopy(name: string): boolean {
  return /^\.device-login-[0-9a-f-]{36}\.json\.tmp$/.test(name);
}

export function deviceLoginFile(env: Readonly<Record<string, string | undefined>>): string {
  const named = (env[DEVICE_LOGIN_FILE_VAR] ?? "").trim();
  if (named !== "") return named;
  const home = (env["HOME"] ?? "").trim();
  if (home === "") {
    throw new SettingError(
      `${DEVICE_LOGIN_FILE_VAR} names no file and HOME names no home directory, so this machine has nowhere to keep its device login`
    );
  }
  return join(home, ".config", "legion", "device-login.json");
}

export interface DeviceLogin {
  readonly key: KeyObject;
  readonly credentialId: string;
  readonly refreshToken: string;
  readonly expiresAt: Date;
  readonly broker: string;
  readonly accessToken: string;
  readonly accessExpiresAt: Date | null;
  readonly accessLifeSeconds: number | null;
  readonly dispatchScopes: readonly DispatchSignInScope[] | null;
}

function member(json: Record<string, unknown>, name: string): string {
  const value = json[name];
  return typeof value === "string" ? value : "";
}

function wholeMember(json: Record<string, unknown>, name: string): number | null {
  const value = json[name];
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : null;
}

function scopesMember(
  json: Record<string, unknown>,
  name: string
): readonly DispatchSignInScope[] | null {
  if (!Object.hasOwn(json, name)) return null;
  const value = json[name];
  const consentable: readonly unknown[] = DISPATCH_SIGN_IN_SCOPES;
  if (
    !Array.isArray(value) ||
    new Set(value).size !== value.length ||
    value.some((scope) => !consentable.includes(scope))
  ) {
    throw new SettingError(
      `${DEVICE_LOGIN_FILE_NAMED}: ${name}, where it is given, is a list of distinct Dispatch scopes a sign-in may hold (${DISPATCH_SIGN_IN_SCOPES.join(", ")}); make the Dispatch sign-in again with: ${DEVICE_LOGIN_COMMAND} --scope <list>`
    );
  }
  return value as DispatchSignInScope[];
}

function checkPrivate(
  info: Stats,
  what: string,
  forbidden: number,
  opens: string,
  notOwned: string
): void {
  const mode = info.mode & 0o777;
  if ((mode & forbidden) !== 0) {
    throw new SettingError(`${what} is mode ${mode.toString(8).padStart(4, "0")}, which ${opens}`);
  }
  const uid = process.getuid?.();
  if (uid !== undefined && info.uid !== uid) {
    throw new SettingError(
      `${what} is owned by uid ${info.uid}, not this user (uid ${uid}); ${notOwned}`
    );
  }
}

const STICKY = 0o1000;

const INITIAL_UID_MAP = "0 0 4294967295";

const DEFAULT_OVERFLOW_UID = 65534;

async function safeOwner(uid: number, mine: number): Promise<boolean> {
  if (uid === mine || uid === 0) return true;
  const map = ((await readSystemFile("/proc/self/uid_map")) ?? "")
    .trim()
    .split("\n")
    .map((line) => line.trim().split(/\s+/).join(" "));
  if (map[0] === "" || (map.length === 1 && map[0] === INITIAL_UID_MAP)) return false;
  const named = Number.parseInt((await readSystemFile("/proc/sys/kernel/overflowuid")) ?? "", 10);
  return uid === (Number.isNaN(named) ? DEFAULT_OVERFLOW_UID : named);
}

async function records(
  file: string,
  fields: number,
  numbers: readonly number[]
): Promise<string[][] | null> {
  const text = await readSystemFile(file);
  if (text === null) return null;
  const read: string[][] = [];
  for (const line of text.split("\n")) {
    if (line.trim() === "" || line.startsWith("#")) continue;
    const record = line.split(":");
    if (record.length < fields || /^[+-]/.test(line)) return null;
    if (numbers.some((at) => !/^\d+$/.test(record[at] ?? ""))) return null;
    read.push(record);
  }
  return read;
}

async function privateGroup(gid: number, mine: number): Promise<boolean> {
  const [users, groups] = await Promise.all([
    records("/etc/passwd", 7, [2, 3]),
    records("/etc/group", 4, [2]),
  ]);
  if (users === null || groups === null) return false;
  const named = groups.filter((group) => Number(group[2]) === gid);
  if (named.length === 0) return false;
  const myNames = new Set(users.filter((user) => Number(user[2]) === mine).map((user) => user[0]));
  let members = 0;
  for (const user of users) {
    if (Number(user[3]) !== gid) continue;
    if (Number(user[2]) !== mine) return false;
    members += 1;
  }
  for (const group of named) {
    for (const name of (group[3] ?? "").split(",")) {
      if (name.trim() === "") continue;
      if (!myNames.has(name.trim())) return false;
      members += 1;
    }
  }
  return members > 0;
}

async function checkOnTheWay(info: Stats, what: string): Promise<void> {
  const onTheWay = `a directory on the way to ${what}`;
  const mode = info.mode & 0o7777;
  const shown = mode.toString(8).padStart(4, "0");
  const uid = process.getuid?.();
  if ((mode & STICKY) === 0 && (mode & 0o002) !== 0) {
    throw new SettingError(
      `${onTheWay} is mode ${shown}, which lets others replace what is in it; remove their write access (chmod go-w) or set its sticky bit (chmod +t), or keep the login elsewhere`
    );
  }
  if (
    (mode & STICKY) === 0 &&
    (mode & 0o020) !== 0 &&
    (uid === undefined || !(await privateGroup(info.gid, uid)))
  ) {
    throw new SettingError(
      `${onTheWay} is mode ${shown}, and its group, gid ${info.gid}, is not one that /etc/passwd and /etc/group show this user alone is in, so another member may replace what is in it; remove the group's write access (chmod g-w) or set its sticky bit (chmod +t), or keep the login elsewhere`
    );
  }
  if (uid !== undefined && !(await safeOwner(info.uid, uid))) {
    throw new SettingError(
      `${onTheWay} is owned by uid ${info.uid}, neither this user (uid ${uid}) nor root; keep the login under directories of this user's own`
    );
  }
}

async function checkLinkOnTheWay(info: Stats, what: string): Promise<void> {
  const uid = process.getuid?.();
  if (uid !== undefined && !(await safeOwner(info.uid, uid))) {
    throw new SettingError(
      `a link on the way to ${what} is owned by uid ${info.uid}, neither this user (uid ${uid}) nor root; keep the login under directories and links of this user's own`
    );
  }
}

async function lstatOnTheWay(path: string, what: string): Promise<Stats | null> {
  try {
    return await lstat(path);
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return null;
    throw refusedBy(error, `read a directory on the way to ${what}`);
  }
}

interface OnTheWay {
  readonly directory: (reached: string, info: Stats) => Promise<void>;
  readonly link: (inside: string, info: Stats) => Promise<void>;
}

async function walkTheWay(path: string, what: string, meet?: OnTheWay): Promise<string | null> {
  const names = (isAbsolute(path) ? path : `${process.cwd()}/${path}`).split("/");
  let reached = "/";
  let info = await lstatOnTheWay(reached, what);
  let followed = 0;
  for (let name = names.shift(); name !== undefined; name = names.shift()) {
    if (info === null) return null;
    if (name === "" || name === ".") continue;
    if (name === "..") {
      reached = dirname(reached);
      info = await lstatOnTheWay(reached, what);
      continue;
    }
    await meet?.directory(reached, info);
    const next = reached === "/" ? `/${name}` : `${reached}/${name}`;
    const here = await lstatOnTheWay(next, what);
    if (here === null || !here.isSymbolicLink()) {
      reached = next;
      info = here;
      continue;
    }
    await meet?.link(reached, here);
    followed += 1;
    if (followed > LINKS_FOLLOWED_AT_MOST) throw notARegularFile("a loop of links");
    let target: string;
    try {
      target = await readlink(next);
    } catch (error) {
      const code = readErrorCode(error);
      if (code !== "EINVAL" && code !== "ENOENT") {
        throw refusedBy(error, `read a directory on the way to ${what}`);
      }
      names.unshift(name);
      continue;
    }
    names.unshift(...target.split("/"));
    if (isAbsolute(target)) {
      reached = "/";
      info = await lstatOnTheWay(reached, what);
    }
  }
  return info === null ? null : reached;
}

async function homeReached(): Promise<string | null> {
  const uid = process.getuid?.();
  const passwd = await records("/etc/passwd", 7, [2, 3]);
  let home = passwd?.find((user) => Number(user[2]) === uid)?.[5];
  if (home === undefined) {
    try {
      home = userInfo().homedir;
    } catch {
      return null;
    }
  }
  if (!isAbsolute(home)) return null;
  return await walkTheWay(home, "the home directory").catch(() => null);
}

async function checkDirectoriesOnTheWay(dir: string, what: string): Promise<void> {
  const home = await homeReached();
  const aboveHome = (at: string) =>
    home !== null && home !== at && (at === "/" || home.startsWith(`${at}/`));
  await walkTheWay(dir, what, {
    directory: async (at, info) => {
      if (!aboveHome(at)) await checkOnTheWay(info, what);
    },
    link: async (inside, info) => {
      if (!aboveHome(inside)) await checkLinkOnTheWay(info, what);
    },
  });
}

async function checkLoginDirectory(
  dir: string,
  absent?: () => Error,
  what = `the directory of ${DEVICE_LOGIN_FILE_NAMED}`
): Promise<void> {
  let info: Stats;
  try {
    info = await stat(dir);
  } catch (error) {
    if (absent !== undefined && readErrorCode(error) === "ENOENT") throw absent();
    throw refusedBy(error, `read ${what}`);
  }
  checkPrivate(
    info,
    what,
    0o022,
    "lets others replace the login in it; run chmod 700 on it",
    "keep the login in a directory of this user's own"
  );
  await checkDirectoriesOnTheWay(dir, what);
}

function notARegularFile(there: Stats | string): Error {
  const what =
    typeof there === "string"
      ? there
      : there.isDirectory()
        ? "a directory"
        : there.isFIFO()
          ? "a named pipe"
          : there.isSocket()
            ? "a socket"
            : there.isCharacterDevice() || there.isBlockDevice()
              ? "a device"
              : "something";
  return new SettingError(
    `${DEVICE_LOGIN_FILE_NAMED} is ${what}, not a regular file, so no login can be kept in its place; remove it, or set ${DEVICE_LOGIN_FILE_VAR} to a file's path`,
    { cause: new NotARegularFileError() }
  );
}

function refusedBy(error: unknown, doing: string): Error {
  const code = readErrorCode(error);
  if (code === "ENXIO") return notARegularFile("a socket or a device");
  if (code === "ELOOP") return notARegularFile("a loop of links");
  if (code === "ENOTDIR") {
    return new SettingError(
      `${DEVICE_LOGIN_FILE_NAMED} has a file, not a directory, in its path, so no login can be kept there; set ${DEVICE_LOGIN_FILE_VAR} to a path in a directory`
    );
  }
  return new SettingError(`${doing}: ${code}`);
}

export async function deviceLoginDirectory(path: string): Promise<void> {
  const dir = dirname(path);
  try {
    await mkdir(dir, { recursive: true, mode: 0o700 });
  } catch (error) {
    throw refusedBy(error, `make the directory of ${DEVICE_LOGIN_FILE_NAMED}`);
  }
  await checkLoginDirectory(dir);
}

export async function deviceLoginPlace(path: string): Promise<void> {
  await deviceLoginDirectory(path);
  const dir = dirname(path);
  try {
    await access(dir, constants.W_OK | constants.X_OK);
  } catch (error) {
    const code = readErrorCode(error);
    throw new SettingError(
      `this user cannot enter and write to the directory of ${DEVICE_LOGIN_FILE_NAMED}: ${code}${code === "EACCES" ? "; run chmod 700 on it" : ""}`
    );
  }
  let info: Stats;
  try {
    info = await stat(path);
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return;
    throw refusedBy(error, `read ${DEVICE_LOGIN_FILE_NAMED}`);
  }
  if (!info.isFile()) throw notARegularFile(info);
}

const LOGIN_READ = constants.O_RDONLY | constants.O_NONBLOCK | constants.O_NOCTTY;

const LINKS_FOLLOWED_AT_MOST = 40;

async function checkLinkDirectories(path: string, absent: () => Error): Promise<void> {
  let checked = dirname(path);
  let at = path;
  for (let followed = 0; ; followed += 1) {
    if (dirname(at) !== checked) {
      checked = dirname(at);
      await checkLoginDirectory(
        checked,
        absent,
        `the directory of a file ${DEVICE_LOGIN_FILE_NAMED} links to`
      );
    }
    let info: Stats;
    try {
      info = await lstat(at);
    } catch (error) {
      if (readErrorCode(error) === "ENOENT") return;
      throw refusedBy(error, `read ${DEVICE_LOGIN_FILE_NAMED}`);
    }
    if (!info.isSymbolicLink()) return;
    if (followed === LINKS_FOLLOWED_AT_MOST) throw notARegularFile("a loop of links");
    let target: string;
    try {
      target = await readlink(at);
    } catch (error) {
      const code = readErrorCode(error);
      if (code === "EINVAL" || code === "ENOENT") return;
      throw refusedBy(error, `read ${DEVICE_LOGIN_FILE_NAMED}`);
    }
    at = isAbsolute(target) ? target : `${dirname(at)}/${target}`;
  }
}

export async function readDeviceLogin(path: string): Promise<DeviceLogin> {
  const absent = () =>
    new SettingError(
      `this machine has no device login: ${DEVICE_LOGIN_FILE_NAMED} is not there; log this machine in with: ${DEVICE_LOGIN_COMMAND}`
    );
  const failed = (error: unknown) =>
    new SettingError(`read ${DEVICE_LOGIN_FILE_NAMED}: ${readErrorCode(error)}`);
  const tooLarge = (cause = new FileTooLargeError(DEVICE_LOGIN_MOST_BYTES)) =>
    new SettingError(
      `${DEVICE_LOGIN_FILE_NAMED} is not a device login: it is over ${DEVICE_LOGIN_MOST_BYTES / 1024} KiB, many times a login's size; set ${DEVICE_LOGIN_FILE_VAR} to the login's own file, or log this machine in again with: ${DEVICE_LOGIN_COMMAND}`,
      { cause }
    );
  await checkLoginDirectory(dirname(path), absent);
  await checkLinkDirectories(path, absent);
  let handle: FileHandle;
  try {
    handle = await open(path, LOGIN_READ);
  } catch (error) {
    throw readErrorCode(error) === "ENOENT"
      ? absent()
      : refusedBy(error, `read ${DEVICE_LOGIN_FILE_NAMED}`);
  }
  let data: string;
  try {
    const info = await handle.stat().catch((error: unknown) => {
      throw failed(error);
    });
    if (!info.isFile()) throw notARegularFile(info);
    checkPrivate(
      info,
      DEVICE_LOGIN_FILE_NAMED,
      0o077,
      "lets others read the login's key; run chmod 600 on it",
      `remove it and log in again with: ${DEVICE_LOGIN_COMMAND}`
    );
    if (info.size > DEVICE_LOGIN_MOST_BYTES) throw tooLarge();
    data = await readOpenedFile(handle, DEVICE_LOGIN_MOST_BYTES).then(
      (read) => read.toString("utf8"),
      (error: unknown) => {
        throw error instanceof FileTooLargeError ? tooLarge(error) : failed(error);
      }
    );
  } catch (error) {
    await handle.close().catch(() => {});
    throw error;
  }
  await handle.close().catch((error: unknown) => {
    throw failed(error);
  });
  let json: Record<string, unknown>;
  try {
    const parsed: unknown = JSON.parse(data);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) throw new Error();
    json = parsed as Record<string, unknown>;
  } catch {
    throw new SettingError(
      `${DEVICE_LOGIN_FILE_NAMED} is not a device login: it does not read as one JSON object of the login's fields`
    );
  }
  const credentialId = member(json, "credential_id");
  const refreshToken = member(json, "refresh_token");
  const broker = member(json, "broker");
  const expiresAt = new Date(member(json, "expires_at"));
  if (
    credentialId === "" ||
    refreshToken === "" ||
    broker === "" ||
    Number.isNaN(expiresAt.getTime())
  ) {
    throw new SettingError(
      `${DEVICE_LOGIN_FILE_NAMED}: credential_id, refresh_token, broker and an RFC 3339 expires_at are all required`
    );
  }
  let key: KeyObject;
  try {
    key = createPrivateKey({
      key: Buffer.from(member(json, "key"), "base64"),
      format: "der",
      type: "pkcs8",
    });
  } catch {
    throw new SettingError(`${DEVICE_LOGIN_FILE_NAMED}: key is not a base64 PKCS#8 key`);
  }
  if (key.asymmetricKeyDetails?.namedCurve !== "prime256v1") {
    throw new SettingError(`${DEVICE_LOGIN_FILE_NAMED}: key is not a P-256 key`);
  }
  const dispatchScopes = scopesMember(json, "dispatch_scopes");
  const accessToken = member(json, "access_token");
  const accessText = member(json, "access_expires_at");
  const accessExpiresAt = accessToken === "" || accessText === "" ? null : new Date(accessText);
  const accessUsable = accessExpiresAt !== null && !Number.isNaN(accessExpiresAt.getTime());
  return {
    key,
    credentialId,
    refreshToken: holdSecret(refreshToken, expiresAt),
    expiresAt,
    broker,
    accessToken: accessUsable ? holdSecret(accessToken, accessExpiresAt) : "",
    accessExpiresAt: accessUsable ? accessExpiresAt : null,
    accessLifeSeconds: accessUsable ? wholeMember(json, "access_life_seconds") : null,
    dispatchScopes,
  };
}

/** The lock beside the device login stopped being this process's while it held it. */
export class DeviceLoginLockLostError extends Error {
  constructor(then: string) {
    super(
      `the lock beside ${DEVICE_LOGIN_FILE_NAMED} is no longer this process's: it stopped for over ${DEVICE_LOGIN_STALE_LOCK_MS / 1000} s while it held it (a laptop asleep, a process stopped), and another process took it; ${then}`
    );
    this.name = "DeviceLoginLockLostError";
  }
}

export function lockLost(
  then = "this trade refreshes and keeps nothing, and the next one reads the login again"
): Error {
  return new DeviceLoginLockLostError(then);
}

/** A new login was not put in its place, and a whole copy of it is kept beside the file. */
export class KeptCopyError extends Error {
  readonly suffix: string;
  readonly failure: unknown;

  constructor(suffix: string, failed: unknown) {
    super(
      `${messageOf(failed)}; a copy of the new login is kept beside ${DEVICE_LOGIN_FILE_NAMED}, under that file's name with ${suffix} added: move the copy over the file to use the login`
    );
    this.suffix = suffix;
    this.failure = failed;
  }
}

async function keptCopy(temp: string, path: string, error: unknown): Promise<unknown> {
  const suffix = `.kept-${randomUUID()}`;
  try {
    await rename(temp, `${path}${suffix}`);
  } catch {
    return error;
  }
  return new KeptCopyError(suffix, error);
}

export async function saveDeviceLogin(
  path: string,
  login: DeviceLogin,
  held: () => Promise<boolean>,
  keep = false
): Promise<void> {
  const dir = dirname(path);
  const data = JSON.stringify({
    key: login.key.export({ format: "der", type: "pkcs8" }).toString("base64"),
    credential_id: login.credentialId,
    refresh_token: login.refreshToken,
    expires_at: login.expiresAt.toISOString(),
    broker: login.broker,
    ...(login.dispatchScopes === null ? {} : { dispatch_scopes: login.dispatchScopes }),
    ...(login.accessToken === "" || login.accessExpiresAt === null
      ? {}
      : {
          access_token: login.accessToken,
          access_expires_at: login.accessExpiresAt.toISOString(),
          ...(login.accessLifeSeconds === null
            ? {}
            : { access_life_seconds: login.accessLifeSeconds }),
        }),
  });
  await deviceLoginPlace(path);
  await removeUntouched(dir, isTemporaryCopy);
  await removeLeftLocks(path);
  const temp = join(dir, `.device-login-${randomUUID()}.json.tmp`);
  const saveFailed = (error: unknown): Error =>
    new Error(`save ${DEVICE_LOGIN_FILE_NAMED}: ${readErrorCode(error)}`);
  let whole = false;
  try {
    try {
      const handle = await open(temp, "wx", 0o600);
      try {
        await handle.writeFile(data);
        await handle.sync();
      } finally {
        await handle.close();
      }
    } catch (error) {
      throw saveFailed(error);
    }
    whole = true;
    if (!(await held()))
      throw keep ? lockLost("the new login was not kept in its place") : lockLost();
    await rename(temp, path).catch((error: unknown) => {
      throw saveFailed(error);
    });
  } catch (error) {
    throw keep && whole ? await keptCopy(temp, path, error) : error;
  } finally {
    await rm(temp, { force: true }).catch(() => {});
  }
  try {
    const handle = await open(dir, "r");
    try {
      await handle.sync();
    } finally {
      await handle.close();
    }
  } catch {}
}
