import {
  closeSync,
  constants,
  fstatSync,
  lstatSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, isAbsolute, join } from "node:path";
import { z } from "zod";
import { codexPluginDataDirectory, electedCodexOwner } from "./codex-election";
import { hasErrnoCode } from "./errors";

export const CODEX_REFUSAL = "Start Codex with `dispatch codex` to use Dispatch.";
export const CODEX_PROCESS_MARKER = "DISPATCH_CODEX_PROCESS";
export const CODEX_WORKER_PROOF = "LEGION_CODEX_DISPATCH_PROOF";
export const CODEX_THREAD_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
export const CODEX_QUESTION = "tools.experimental_request_user_input.enabled";
export const CODEX_MESSAGE_FEATURE = "features.send_message_to_user_async";
export const CODEX_CATALOG = "model_catalog_json";
export const CODEX_SQLITE_HOME = "sqlite_home";
export const CODEX_RESUMED_THREAD_FILE = "resumed-thread.json";

type Environment = Readonly<
  Record<string, string | undefined> & {
    HOME?: string;
    XDG_STATE_HOME?: string;
  }
>;

const Launch = z.object({
  pid: z.number().int().positive(),
  start: z.string().regex(/^\d+$/),
  device: z.string(),
  inode: z.string(),
  marker: z.string().regex(CODEX_THREAD_ID),
  directory: z.string(),
  standbyRegistration: z.literal(true).optional(),
});

export type CodexLaunch = z.infer<typeof Launch>;

const WorkerProof = Launch.pick({ pid: true, start: true, device: true, inode: true }).extend({
  threadId: z.string().regex(CODEX_THREAD_ID),
  generation: z.number().int().positive(),
  catalog: z.string().refine(isAbsolute),
});

export type CodexWorkerProof = z.infer<typeof WorkerProof>;

interface CodexOrigin {
  readonly pid?: number;
  readonly launch?: CodexLaunch | undefined;
  readonly worker?: CodexWorkerProof | undefined;
}
export type CodexObject = Record<string, unknown>;

export function codexObject(value: unknown): CodexObject | undefined {
  if (typeof value === "object" && value !== null && !Array.isArray(value)) {
    return value as CodexObject;
  }
  return undefined;
}

export function codexLaunchDirectory(env: Environment): string {
  return join(
    env.XDG_STATE_HOME || join(env.HOME || homedir(), ".local", "state"),
    "claude-envoy",
    "codex",
    "launches"
  );
}

interface CodexProcessIdentity {
  readonly start: string;
  readonly parent: number;
  readonly command: string;
  readonly executable: string;
  readonly device: string;
  readonly inode: string;
}

function identity(pid: number): CodexProcessIdentity {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  const end = stat.lastIndexOf(")");
  const fields = stat.slice(end + 2).split(" ");
  const start = fields[19];
  const parent = Number(fields[1]);
  if (end < 0 || start === undefined || !/^\d+$/.test(start) || !Number.isSafeInteger(parent)) {
    throw new Error(`could not read Codex process ${pid}`);
  }
  const exe = `/proc/${pid}/exe`;
  const { dev, ino } = statSync(exe, { bigint: true });
  const command = stat.slice(stat.indexOf("(") + 1, end);
  const executable = basename(readlinkSync(exe)).replace(/ \(deleted\)$/, "");
  return { start, parent, command, executable, device: String(dev), inode: String(ino) };
}

function procEntryGone(error: unknown): boolean {
  return hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ESRCH");
}

function listeningSocketDescriptor(path: string): string | undefined {
  let descriptor: string | undefined;
  for (const row of readFileSync("/proc/self/net/unix", "utf8").split("\n")) {
    const socket = /^\s*\S+\s+\S+\s+\S+\s+00010000\s+0001\s+\S+\s+(\d+) (.*)$/.exec(row);
    if (socket === null || socket[2] !== path) continue;
    if (descriptor !== undefined) return undefined;
    descriptor = `socket:[${socket[1]}]`;
  }
  return descriptor;
}

function holdsListener(pid: number, descriptor: string): boolean {
  const directory = `/proc/${pid}/fd`;
  return readdirSync(directory).some((fd) => {
    try {
      return readlinkSync(join(directory, fd)) === descriptor;
    } catch (error) {
      if (!procEntryGone(error)) throw error;
      return false;
    }
  });
}

function channelEntry(pid: number, args: string[]): string | undefined {
  const path = args[1];
  if (!path?.endsWith("/dist/envoy-channel.js")) return undefined;
  return realpathSync(isAbsolute(path) ? path : join(`/proc/${pid}/cwd`, path));
}

function channelData(entry: string): string | undefined {
  const root = dirname(dirname(entry));
  return basename(dirname(root)) === "runtime"
    ? dirname(dirname(root))
    : codexPluginDataDirectory(root);
}

// A SessionStart child keeps the absolute cache path in argv after moving
// into its runtime copy. The installer can then remove that cache version.
function standbyKey(live: CodexProcessIdentity, args: string[], data: string): string {
  return JSON.stringify([live.start, live.device, live.inode, args, data]);
}

// Check lineage before a detached standby loses its parent. Neither an
// election entry nor possession of the launch marker proves this relationship.
export async function codexStandbyIdentity(
  appServer: number,
  pid: number,
  pluginData: string,
  standbys: ReadonlyMap<number, string>
): Promise<string | undefined> {
  try {
    const child = identity(pid);
    const data = realpathSync(pluginData);
    const next = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0");
    const key = standbyKey(child, next, data);
    if (standbys.get(pid) === key) return key;
    const owner = identity(child.parent);
    if (owner.executable !== "bun" || child.device !== owner.device || child.inode !== owner.inode)
      return undefined;
    const args = readFileSync(`/proc/${child.parent}/cmdline`, "utf8").split("\0");
    const hook = args.length === 6 && args[1] === "--no-env-file" &&
      args[2] === "--config=/dev/null" && args[3]?.endsWith("/dist/codex-hook.js") &&
      args[4] === "session-start";
    let bundle: string | undefined;
    if (owner.parent === appServer) {
      if (hook && args[3]) bundle = realpathSync(join(dirname(args[3]), "envoy-channel.js"));
      else if (args.length === 5 && args[2] === "--host" && args[3] === "codex")
        bundle = channelEntry(child.parent, args);
    } else {
      // An idle standby can be retiring when the next prompt arrives. Only
      // the previously bound, still elected standby may supply its successor.
      if (standbys.get(child.parent) !== standbyKey(owner, args, data)) return undefined;
      const elected = await electedCodexOwner(join(data, "codex-servers", String(appServer)), liveServer);
      if (!elected?.standby || elected.pid !== child.parent || elected.started !== owner.start)
        return undefined;
      bundle = realpathSync(`/proc/${child.parent}/cwd/dist/envoy-channel.js`);
    }
    if (!bundle || (hook ? next.length !== 7 || next[5] !== "--from-hook" : next.length !== 6) ||
        next[2] !== "--codex-standby" ||
        next[3] !== String(appServer) || next[4] !== identity(appServer).start ||
        channelData(bundle) !== data || channelEntry(pid, next) !== bundle ||
        identity(child.parent).start !== owner.start || identity(pid).start !== child.start) return undefined;
    return key;
  } catch {
    return undefined;
  }
}

function liveServer(entry: { pid: number; started: string | null }): boolean {
  try {
    const processInfo = identity(entry.pid);
    return entry.started === null || entry.started === processInfo.start;
  } catch (error) {
    if (procEntryGone(error)) return false;
    throw error;
  }
}

// A launch marker and a request ID both appear on disk. Neither authenticates
// the caller. Read the instruction back from the channel subprocess itself.
// Only a string authorizes readback. Null identifies an elected standby
// without a launcher registration so older plugins can report unavailability.
export async function codexControlOwner(
  appServer: number,
  pid: number,
  socket: string,
  inbox: string,
  standby?: string
): Promise<string | null | undefined> {
  try {
    const live = identity(pid);
    if (live.executable !== "bun") return undefined;
    const args = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0");
    const data = realpathSync(dirname(dirname(inbox)));
    const direct = live.parent === appServer;
    if (direct) {
      const entry = channelEntry(pid, args);
      if (args.length !== 5 || args[2] !== "--host" || args[3] !== "codex" ||
          !entry || channelData(entry) !== data) return undefined;
    } else if (args[2] !== "--codex-standby" ||
               args[3] !== String(appServer) || args[4] !== identity(appServer).start) {
      return undefined;
    }
    const owner = await electedCodexOwner(join(data, "codex-servers", String(appServer)), liveServer);
    if (owner?.pid !== pid || owner.started !== live.start || Boolean(owner.standby) === direct)
      return undefined;
    const path = realpathSync(socket);
    const file = statSync(path, { bigint: true });
    if (!file.isSocket() || Number(file.uid) !== process.getuid?.()) return undefined;
    const descriptor = listeningSocketDescriptor(path);
    if (!descriptor || !holdsListener(pid, descriptor) || identity(pid).start !== live.start) return undefined;
    if (!direct && standby !== standbyKey(live, args, data)) {
      return standby === undefined ? null : undefined;
    }
    return `${owner.seq}:${live.start}:${file.dev}:${file.ino}:${descriptor}`;
  } catch {
    return undefined;
  }
}

export function findCodexAppServer(
  pid: number,
  catalog: string,
  socket: string
): number | undefined {
  let descriptor: string | undefined;
  try {
    descriptor = listeningSocketDescriptor(realpathSync(socket));
  } catch {
    return undefined;
  }
  if (descriptor === undefined) return undefined;
  const catalogArg = `${CODEX_CATALOG}=${JSON.stringify(catalog)}`;
  const descendants = new Set([pid]);
  let owner: number | undefined;
  for (const candidate of descendants) {
    try {
      if (holdsListener(candidate, descriptor)) {
        const args = readFileSync(`/proc/${candidate}/cmdline`, "utf8").split("\0");
        const live = identity(candidate);
        if (
          (live.command === "codex" || /^codex(?:[-.]|$)/.test(live.executable)) &&
          args.includes("app-server") &&
          args.includes(catalogArg)
        ) {
          if (owner !== undefined) return undefined;
          owner = candidate;
        }
      }
      for (const task of readdirSync(`/proc/${candidate}/task`)) {
        try {
          const children = readFileSync(`/proc/${candidate}/task/${task}/children`, "utf8").trim();
          for (const child of children.split(/\s+/).map(Number)) {
            if (child > 1) descendants.add(child);
          }
        } catch (error) {
          if (!procEntryGone(error)) return undefined;
        }
      }
    } catch (error) {
      if (!procEntryGone(error)) return undefined;
    }
  }
  return owner;
}

export function captureCodexLaunch(pid: number, marker: string, directory: string): CodexLaunch {
  const { start, device, inode } = identity(pid);
  return { pid, start, device, inode, marker, directory };
}

function processEnvironment(pid: number): Environment {
  return Object.fromEntries(
    readFileSync(`/proc/${pid}/environ`, "utf8")
      .split("\0")
      .flatMap((entry) => {
        const equals = entry.indexOf("=");
        return equals > 0 ? [[entry.slice(0, equals), entry.slice(equals + 1)]] : [];
      })
  );
}

function launchFor(pid: number, env: Environment, live: CodexProcessIdentity) {
  const environ = processEnvironment(pid);
  const file = join(codexLaunchDirectory(environ), `${pid}.json`);
  const fs = statSync(file);
  if ((fs.mode & 0o777) !== 0o600 || fs.uid !== process.getuid?.()) return undefined;
  const record = Launch.parse(JSON.parse(readFileSync(file, "utf8")));
  const own = env[CODEX_PROCESS_MARKER];
  if (
    record.pid !== pid ||
    record.start !== live.start ||
    record.device !== live.device ||
    record.inode !== live.inode ||
    (own !== undefined && own !== record.marker)
  )
    return undefined;
  return environ[CODEX_PROCESS_MARKER] === record.marker ? record : undefined;
}

export function codexLaunchForPid(pid: number, env: Environment): CodexLaunch | undefined {
  if (process.platform !== "linux" || !Number.isSafeInteger(pid) || pid <= 1) return undefined;
  try {
    return launchFor(pid, env, identity(pid));
  } catch {
    return undefined;
  }
}

export function codexWorkerForPid(pid: number, env: Environment): CodexWorkerProof | undefined {
  if (process.platform !== "linux" || !Number.isSafeInteger(pid) || pid <= 1) return undefined;
  const proof = env[CODEX_WORKER_PROOF];
  if (proof === undefined) return undefined;
  try {
    const native = processEnvironment(pid);
    const home = native.CODEX_HOME ?? "";
    const generation = Number(native.LEGION_GENERATION);
    const directory = join(home, ".legion-dispatch");
    if (
      !isAbsolute(home) ||
      env.CODEX_HOME !== home ||
      !Number.isSafeInteger(generation) ||
      generation < 1 ||
      native.LEGION_GENERATION !== String(generation) ||
      env.LEGION_GENERATION !== native.LEGION_GENERATION ||
      native.LEGION_CODEX_THREAD_FILE !== join(home, `thread-${generation}.json`) ||
      env.LEGION_CODEX_THREAD_FILE !== native.LEGION_CODEX_THREAD_FILE ||
      proof !== join(directory, `${generation}.json`) ||
      native[CODEX_WORKER_PROOF] !== proof
    )
      return undefined;
    const parent = lstatSync(directory);
    if (!parent.isDirectory() || parent.uid !== process.getuid?.() || (parent.mode & 0o777) !== 0o700)
      return undefined;
    const file = openSync(proof, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    try {
      const info = fstatSync(file);
      if (
        !info.isFile() ||
        info.uid !== parent.uid ||
        (info.mode & 0o777) !== 0o600 ||
        info.size > 16_384
      )
        return undefined;
      const receipt = WorkerProof.parse(JSON.parse(readFileSync(file, "utf8")));
      const live = identity(pid);
      const named = live.command === "codex" || /^codex(?:[-.]|$)/.test(live.executable);
      if (
        !named ||
        receipt.pid !== pid ||
        receipt.start !== live.start ||
        receipt.device !== live.device ||
        receipt.inode !== live.inode ||
        receipt.generation !== generation ||
        dirname(receipt.catalog) !== directory
      )
        return undefined;
      return receipt;
    } finally {
      closeSync(file);
    }
  } catch {
    return undefined;
  }
}

export function nearestCodexLaunch(env: Environment): CodexOrigin | undefined {
  if (process.platform !== "linux") return undefined;
  let pid = process.ppid;
  for (let step = 0; pid > 1 && step < 64; step++) {
    try {
      const live = identity(pid);
      const named = live.command === "codex" || /^codex(?:[-.]|$)/.test(live.executable);
      if (named) {
        const launch = codexLaunchForPid(pid, env);
        if (launch !== undefined) return { pid, launch };
        const worker = codexWorkerForPid(pid, env);
        return worker === undefined ? { pid } : { pid, worker };
      }
      pid = live.parent;
    } catch {
      return undefined;
    }
  }
  return undefined;
}

type CodexAdmission = "admitted" | "refused" | "checking";

export function codexThreadAdmission(
  record: CodexLaunch | undefined,
  thread: string | undefined
): CodexAdmission {
  if (record === undefined || thread === undefined || !CODEX_THREAD_ID.test(thread))
    return "refused";
  try {
    const status = readFileSync(join(record.directory, thread), "utf8");
    return status === "admitted" || status === "checking" ? status : "refused";
  } catch {
    return "refused";
  }
}

export function codexThreadAdmitted(record: CodexLaunch | undefined, thread: string | undefined) {
  return codexThreadAdmission(record, thread) === "admitted";
}

export function codexDispatchAdmission(
  origin: CodexOrigin | undefined,
  thread: string | undefined
): CodexAdmission {
  if (thread !== undefined && origin?.worker?.threadId === thread) return "admitted";
  return codexThreadAdmission(origin?.launch, thread);
}

const ResumedThread = z.object({
  thread: z.string().regex(CODEX_THREAD_ID),
  cwd: z.string().refine(isAbsolute),
  transcript: z.string().refine(isAbsolute),
});

export function readCodexResumedThread(launch: CodexLaunch) {
  try {
    const resumed = ResumedThread.parse(
      JSON.parse(readFileSync(join(launch.directory, CODEX_RESUMED_THREAD_FILE), "utf8"))
    );
    return codexThreadAdmitted(launch, resumed.thread) ? resumed : undefined;
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined;
    throw error;
  }
}

export function codexResumeEndedFile(directory: string, thread: string, generation: string) {
  return join(directory, `${thread}.${generation}.ended`);
}

export function setCodexThreadAdmission(directory: string, thread: string, admitted: boolean) {
  if (!CODEX_THREAD_ID.test(thread)) throw new Error("Codex returned an invalid thread ID");
  writeFileSync(join(directory, thread), admitted ? "admitted" : "refused", { mode: 0o600 });
}

export function codexConfigArgs(catalog: string): string[] {
  return [
    "-c",
    `${CODEX_QUESTION}=false`,
    "-c",
    `${CODEX_MESSAGE_FEATURE}=false`,
    "-c",
    `${CODEX_CATALOG}=${JSON.stringify(catalog)}`,
  ];
}

export type CodexRpc = (method: string, params?: CodexObject) => Promise<CodexObject>;

function configValue(config: unknown, path: string): unknown {
  const entry = codexObject(config);
  if (entry === undefined) return undefined;
  if (Object.hasOwn(entry, path)) return entry[path];
  const split = path.indexOf(".");
  return split === -1 ? undefined : configValue(entry[path.slice(0, split)], path.slice(split + 1));
}

export async function codexConfigurationAdmitted(
  call: CodexRpc,
  cwd: string,
  catalog: string,
  sqliteHome: string | null = join(dirname(catalog), "sqlite")
): Promise<boolean> {
  try {
    const [{ config, origins, layers }, { requirements }] = await Promise.all([
      call("config/read", { cwd, includeLayers: true }),
      call("configRequirements/read"),
    ]);
    if (
      !Array.isArray(layers) ||
      !codexObject(config) ||
      !codexObject(origins) ||
      requirements === undefined
    )
      return false;
    const expected = [
      [CODEX_QUESTION, false],
      [CODEX_MESSAGE_FEATURE, false],
      [CODEX_CATALOG, catalog],
      [CODEX_SQLITE_HOME, sqliteHome],
    ] as const;
    for (const [key, value] of expected) {
      if (value === null) {
        if (layers.some((layer) => configValue(codexObject(layer)?.["config"], key) !== undefined))
          return false;
        continue;
      }
      if (configValue(codexObject(origins)?.[key], "name.type") !== "sessionFlags") return false;
      const actual = configValue(config, key);
      if (actual !== value && (key !== CODEX_QUESTION || actual !== undefined)) return false;
      if (
        !layers.some(
          (layer) =>
            configValue(layer, "name.type") === "sessionFlags" &&
            configValue(codexObject(layer)?.["config"], key) === value
        )
      )
        return false;
      for (const layer of layers) {
        const setting = configValue(codexObject(layer)?.["config"], key);
        if (
          setting !== undefined &&
          (configValue(layer, "name.type") !== "sessionFlags" || setting !== value)
        )
          return false;
      }
    }
    if (requirements === null) return true;
    const policy = codexObject(requirements);
    if (!policy || policy["sqliteHome"] != null || policy["sqlite_home"] != null) return false;
    const requiredFeature = configValue(policy, "featureRequirements.send_message_to_user_async");
    const requiredCatalog = policy["modelCatalogJson"] ?? policy["model_catalog_json"];
    const requiredQuestion = configValue(policy, CODEX_QUESTION);
    return requiredFeature == null && requiredCatalog == null && requiredQuestion == null;
  } catch {
    return false;
  }
}

export function codexFilteredCatalog(raw: string): string {
  const catalog: (CodexObject & { models?: unknown }) | undefined = codexObject(JSON.parse(raw));
  const models = catalog?.models;
  if (!Array.isArray(models) || models.length === 0) {
    throw new Error("codex debug models returned no model catalogue");
  }
  for (const model of models) {
    if (!Array.isArray(model?.experimental_supported_tools)) {
      throw new Error("codex debug models returned a model without a tool list");
    }
    model.experimental_supported_tools = model.experimental_supported_tools.filter(
      (name: unknown) => name !== "send_message_to_user_async"
    );
  }
  return JSON.stringify(catalog);
}

export async function codexRelayCall(
  launch: CodexLaunch,
  action: "queue" | "side-question" | "inbox",
  body: CodexObject,
  signal?: AbortSignal
): Promise<void> {
  const response = await fetch(`http://localhost/${action}`, {
    unix: join(launch.directory, "relay.sock"),
    body: JSON.stringify(body),
    method: "POST",
    signal: signal ?? null,
  });
  if (!response.ok) throw new Error(await response.text());
}
