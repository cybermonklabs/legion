import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

const ENTRY_FIXTURE_NAME = /^[0-9]{14}_.+\.json$/;

const DAEMON_API_FIXTURES = join("packages", "contracts", "fixtures", "daemon-api");

export interface PluginManifest {
  readonly legion?: { readonly daemonApiVersion?: number; readonly skills?: readonly string[] };
  readonly [key: string]: unknown;
}

export function daemonContract(manifest: PluginManifest, from: string): number {
  const declared = manifest.legion?.daemonApiVersion;
  if (declared !== undefined) return declared;
  for (let dir = resolve(from); ; dir = dirname(dir)) {
    const fixtures = join(dir, DAEMON_API_FIXTURES);
    const releasedFile = join(fixtures, "released-contracts.json");
    if (existsSync(releasedFile)) {
      return lastReleased(releasedFile) + entryFixtures(join(fixtures, "contracts"));
    }
    if (dirname(dir) === dir) break;
  }
  throw new Error(
    `the plugin's package.json holds no legion.daemonApiVersion, which every pack writes, and ${from} is in no checkout: no directory from it up holds ${join(DAEMON_API_FIXTURES, "released-contracts.json")}`
  );
}

function lastReleased(file: string): number {
  const released: unknown = JSON.parse(readFileSync(file, "utf8"));
  if (
    !Array.isArray(released) ||
    released.length === 0 ||
    !released.every(
      (contract, at) => Number.isInteger(contract) && (at === 0 || contract > released[at - 1])
    )
  ) {
    throw new Error(`${file} is not a list of contract numbers in strictly ascending order`);
  }
  return released[released.length - 1] as number;
}

function entryFixtures(dir: string): number {
  if (!existsSync(dir)) return 0;
  return readdirSync(dir).filter((name) => ENTRY_FIXTURE_NAME.test(name)).length;
}
