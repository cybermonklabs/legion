import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";

import { requiredKeyPaths } from "../src/legion-api-key-paths";

const PACKAGE_DIR = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_DIR, "..", "..");

const GENERATOR = "packages/contracts/scripts/gen-daemon-schema-key-paths.ts";
const MAP_MODULE = "packages/contracts/src/legion-api-key-paths.ts";

export const FIXTURE = "packages/contracts/fixtures/daemon-api/schema-required-key-paths.json";

export const WRITES_IT = "bun run gen:daemon-key-paths, run in packages/contracts";

const RELATIVE_IMPORT = /(?:^|\n)\s*(?:import|export)[^;]*?from\s+"(\.[^"]+)"/g;

/** sources are the files this record is written from: the generator, the module that maps each
 * answer to the schemas a client installs for it, and the modules that map imports those schemas
 * from. The modules below those hold patterns, limits and word lists, which change what a value
 * may be and not which keys a body must carry, so they are left out, and a reader of this record
 * cannot tell from it whether one of them moved. The contracts package's own test writes the
 * record again from the live schemas and refuses a file that differs from it, whatever moved.
 * Each digest is the first 16 digits of the file's sha256: a whole one reads as a secret to the
 * leak check every push runs. */
function sources(): Record<string, string> {
  const files = [GENERATOR, MAP_MODULE];
  const map = readFileSync(path.join(REPO_ROOT, MAP_MODULE), "utf8");
  for (const found of map.matchAll(RELATIVE_IMPORT)) {
    files.push(path.posix.join(path.posix.dirname(MAP_MODULE), `${found[1] ?? ""}.ts`));
  }
  const digests: Record<string, string> = {};
  for (const file of files.sort()) {
    const bytes = readFileSync(path.join(REPO_ROOT, file), "utf8");
    digests[file] = createHash("sha256").update(bytes).digest("hex").slice(0, 16);
  }
  return digests;
}

export function schemaRequiredKeyPathsDocument(): string {
  const required = requiredKeyPaths();
  const answers: Record<string, string[]> = {};
  for (const answer of Object.keys(required).sort()) answers[answer] = required[answer] ?? [];
  return `${JSON.stringify({ sources: sources(), answers }, null, 2)}\n`;
}

if (import.meta.main) {
  writeFileSync(path.join(REPO_ROOT, FIXTURE), schemaRequiredKeyPathsDocument());
  process.stdout.write(`wrote ${FIXTURE}\n`);
}
