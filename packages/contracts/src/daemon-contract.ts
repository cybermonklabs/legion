import { existsSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

const DAEMON_VERSION = join("packages", "daemon", "internal", "api", "version.go");

export interface PluginManifest {
  readonly legion?: { readonly daemonApiVersion?: number; readonly skills?: readonly string[] };
  readonly [key: string]: unknown;
}

export function daemonContract(manifest: PluginManifest, from: string): number {
  const declared = manifest.legion?.daemonApiVersion;
  if (declared !== undefined) return declared;
  for (let dir = resolve(from); ; dir = dirname(dir)) {
    const version = join(dir, DAEMON_VERSION);
    if (existsSync(version)) return daemonApiVersion(version);
    if (dirname(dir) === dir) break;
  }
  throw new Error(
    `the plugin's package.json holds no legion.daemonApiVersion, which every pack writes, and ${from} is in no checkout: no directory from it up holds ${DAEMON_VERSION}`
  );
}

function daemonApiVersion(file: string): number {
  const number = /^const DaemonAPIVersion = ([0-9]+)$/m.exec(readFileSync(file, "utf8"))?.[1];
  if (number === undefined) {
    throw new Error(`${file} holds no line \`const DaemonAPIVersion = <n>\``);
  }
  return Number(number);
}
