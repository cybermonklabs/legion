import {
  existsSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir, userInfo } from "node:os";
import { join } from "node:path";

export interface Launcher {
  readonly fakeUrl: string;
  readonly pageUrl: string;
  readonly pid: number;
  readonly token: string;
}

export interface ServerState {
  readonly pid: number;
  readonly socket: string;
  readonly version: string;
}

export function stateDir(env: NodeJS.ProcessEnv = process.env): string {
  const runtime = env.XDG_RUNTIME_DIR;
  return runtime !== undefined && runtime !== "" && existsSync(runtime) ? runtime : tmpdir();
}

const user = String(process.getuid?.() ?? userInfo().username);

export function launcherFile(port: number, dir: string): string {
  return join(dir, `dispatch-ui-${user}-${port}.json`);
}

function shotServerPath(port: number, dir: string, suffix: string): string {
  return join(dir, `dispatch-ui-shot-${user}-${port}.${suffix}`);
}

export function serverFile(port: number, dir: string): string {
  return shotServerPath(port, dir, "json");
}

export function serverSocket(port: number, dir: string, pid: number): string {
  return shotServerPath(port, dir, `${pid}.sock`);
}

export function serverLog(port: number, dir: string): string {
  return shotServerPath(port, dir, "log");
}

export function serverLock(port: number, dir: string): string {
  return shotServerPath(port, dir, "starting");
}

export function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

export function writeState(file: string, state: Launcher | ServerState): void {
  const written = `${file}.${process.pid}.tmp`;
  writeFileSync(written, `${JSON.stringify(state)}\n`, { mode: 0o600 });
  renameSync(written, file);
}

function ownRecord(file: string): Record<string, unknown> | undefined {
  try {
    const uid = process.getuid?.();
    if (uid !== undefined && statSync(file).uid !== uid) return undefined;
    const parsed: unknown = JSON.parse(readFileSync(file, "utf8"));
    if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) return undefined;
    return parsed as Record<string, unknown>;
  } catch {
    return undefined;
  }
}

export function readLauncher(file: string): Launcher | undefined {
  const record = ownRecord(file);
  if (record === undefined) return undefined;
  const { fakeUrl, pageUrl, pid, token } = record;
  if (typeof fakeUrl !== "string" || typeof pageUrl !== "string" || typeof token !== "string") {
    return undefined;
  }
  if (typeof pid !== "number" || !alive(pid)) return undefined;
  return { fakeUrl, pageUrl, pid, token };
}

export function readServer(file: string): ServerState | undefined {
  const record = ownRecord(file);
  if (record === undefined) return undefined;
  const { pid, socket, version } = record;
  if (typeof socket !== "string" || typeof version !== "string") return undefined;
  if (typeof pid !== "number" || !alive(pid)) return undefined;
  return { pid, socket, version };
}

export function removeState(file: string, pid: number): void {
  if (ownRecord(file)?.pid === pid) rmSync(file, { force: true });
}

export function publishLauncher(launcher: Launcher, dir: string = stateDir()): () => void {
  const file = launcherFile(Number(new URL(launcher.pageUrl).port), dir);
  try {
    writeState(file, launcher);
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    process.stderr.write(`ui: bun run ui:shot cannot find this launch: ${reason}\n`);
  }
  return () => removeState(file, launcher.pid);
}

export function liveLaunchers(dir: string): readonly Launcher[] {
  const named = new RegExp(`^dispatch-ui-${user}-(\\d+)\\.json$`, "u");
  let names: string[];
  try {
    names = readdirSync(dir);
  } catch {
    return [];
  }
  return names
    .filter((name) => named.test(name))
    .map((name) => readLauncher(join(dir, name)))
    .filter((launcher): launcher is Launcher => launcher !== undefined)
    .sort((a, b) => a.pageUrl.localeCompare(b.pageUrl, "en", { numeric: true }));
}
