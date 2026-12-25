import { createHash } from "node:crypto";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { ValidateFunction } from "ajv/dist/2020.js";

import type { BlockElementVersions, BlockSchema } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
import type { DispatchProcess } from "./harness-processes";

export const liveWindowSeconds = 15;

type Read = (query: string) => Promise<string>;

type LiveProcess = {
  instance: string;
  commit: string;
  schema_version: number;
  schema_creatable: number;
};

type PageNumbers = { version: number; creatable: number };

type SchemaPair = {
  verdict: "writable" | "read-only" | "UNKNOWN";
  reason: string;
  live: readonly LiveProcess[];
  page: PageNumbers | null;
};

const schemaManifest = "pmdoc/schema/blocks.json";
const commitShape = /^[0-9a-f]{40}$/;
const instanceShape = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const sha256Shape = /^[0-9a-f]{64}$/;

function manifestOf(dir: string): BlockSchema {
  const path = join(dir, schemaManifest);
  const manifest: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (
    manifest === null ||
    typeof manifest !== "object" ||
    !("version" in manifest) ||
    !Number.isInteger(manifest.version)
  ) {
    throw new Error(`${path} declares no schema version`);
  }
  const schema = manifest as BlockSchema;
  return { ...schema, types: schema.types ?? [] };
}

let validateManifest: ValidateFunction<BlockSchema> | undefined;

async function releasedManifestOf(dir: string, expectedSha256: string): Promise<BlockSchema> {
  const path = join(dir, schemaManifest);
  const bytes = readFileSync(path);
  const sha256 = createHash("sha256").update(bytes).digest("hex");
  if (sha256 !== expectedSha256) {
    throw new Error(
      `${path} has SHA-256 ${sha256}, expected ${expectedSha256} from the earlier commit`
    );
  }
  const text = bytes.toString("utf8");
  const manifest: unknown = JSON.parse(text);
  if (!validateManifest) {
    // The Go parity test runs pageWritable with Bun but no installed npm packages.
    const { Ajv2020 } = await import("ajv/dist/2020.js");
    const schema = new URL("../../contracts/schemas/block-schema.schema.json", import.meta.url);
    validateManifest ??= new Ajv2020({ strict: false }).compile<BlockSchema>(
      JSON.parse(readFileSync(schema, "utf8"))
    );
  }
  if (!validateManifest(manifest)) {
    const error = validateManifest.errors?.[0];
    throw new Error(
      `${path} is not a block schema manifest: ${error?.instancePath || "/"} ${error?.message ?? "is invalid"}`
    );
  }
  try {
    validateUniqueProperties(text);
    validateElementVersions(manifest);
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    throw new Error(`${path} is not a block schema manifest: ${reason}`);
  }
  return manifest;
}

function validateUniqueProperties(text: string): void {
  // JSON.parse drops duplicate attribute names; the Go manifest decoder rejects them.
  const names: Set<string>[] = [];
  for (const [token, quotedName, colon] of text.matchAll(/("(?:[^"\\]|\\.)*")(\s*:)?|[{}]/gs)) {
    if (token === "{") {
      names.push(new Set());
    } else if (token === "}") {
      names.pop();
    } else if (quotedName !== undefined && colon !== undefined) {
      const name: string = JSON.parse(quotedName);
      const object = names.at(-1);
      if (object?.has(name)) throw new Error(`property ${JSON.stringify(name)} is declared twice`);
      object?.add(name);
    }
  }
}

function validateElementVersions(manifest: BlockSchema): void {
  const check = (name: string, { since = 1, creatable_since = 1 }: BlockElementVersions = {}) => {
    if (since > manifest.version) {
      throw new Error(`${name} has since ${since}, after manifest version ${manifest.version}`);
    }
    if (creatable_since < since) {
      throw new Error(`${name} has creatable_since ${creatable_since}, before its since ${since}`);
    }
  };
  const declaredNames = (kind: string, elements: NonNullable<BlockSchema["nodes"]> = []) => {
    const names = new Set<string>();
    for (const element of elements) {
      const name = `${kind} ${JSON.stringify(element.name)}`;
      if (element.name === "") throw new Error(`a ${kind} has no name`);
      if (names.has(element.name)) throw new Error(`${name} is declared twice`);
      check(name, element);
      names.add(element.name);
    }
    return names;
  };

  const nodes = declaredNames("node", manifest.nodes);
  declaredNames("mark", manifest.marks);
  declaredNames("typed block", manifest.types);
  for (const type of manifest.types) {
    const block = `typed block ${JSON.stringify(type.name)}`;
    if (nodes.has(type.name)) throw new Error(`${block} is also a node`);
    for (const [name, attribute] of Object.entries(type.attributes)) {
      const member = `${block} attribute ${JSON.stringify(name)}`;
      check(member, attribute);
      if (attribute.choices === undefined && attribute.choice_versions === undefined) continue;
      const choices = new Set<string>();
      for (const choice of attribute.choices ?? []) {
        const label = `${member} choice ${JSON.stringify(choice)}`;
        if (choices.has(choice)) throw new Error(`${label} is declared twice`);
        check(label, attribute.choice_versions?.[choice]);
        choices.add(choice);
      }
      for (const choice of Object.keys(attribute.choice_versions ?? {})) {
        if (!choices.has(choice)) {
          throw new Error(
            `${member} gives versions to undeclared choice ${JSON.stringify(choice)}`
          );
        }
      }
    }
  }
}

export function assetsContain(dist: string, text: string): boolean {
  const assets = join(dist, "assets");
  return readdirSync(assets).some(
    (file) => file.endsWith(".js") && readFileSync(join(assets, file), "utf8").includes(text)
  );
}

function manifestNumbers(manifest: BlockSchema): PageNumbers {
  return { version: manifest.version, creatable: schemaCreatable(manifest) };
}

async function liveFleet(read: Read): Promise<LiveProcess[]> {
  const rows = await read(
    `select instance, commit, schema_version, schema_creatable
     from server_processes where heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})
     order by started_at, instance`
  );
  if (rows === "") return [];
  return rows.split("\n").map((line) => {
    const [instance, commit, version, creatable, extra] = line.split("|");
    if (
      instance === undefined ||
      !instanceShape.test(instance) ||
      commit === undefined ||
      version === undefined ||
      creatable === undefined ||
      extra !== undefined ||
      !/^\d+$/.test(version) ||
      !/^\d+$/.test(creatable)
    ) {
      throw new Error(`invalid live server process row: ${JSON.stringify(line)}`);
    }
    const schema_version = Number(version);
    const schema_creatable = Number(creatable);
    if (!Number.isSafeInteger(schema_version) || !Number.isSafeInteger(schema_creatable)) {
      throw new Error(`invalid live server process row: ${JSON.stringify(line)}`);
    }
    return { instance, commit, schema_version, schema_creatable };
  });
}

function admits(page: PageNumbers, live: readonly LiveProcess[]): boolean {
  let minVersion = Infinity;
  let maxCreatable = 0;
  for (const row of live) {
    minVersion = Math.min(minVersion, row.schema_version);
    maxCreatable = Math.max(maxCreatable, row.schema_creatable);
  }
  return (
    page.creatable >= 1 &&
    page.creatable <= Math.min(minVersion, maxCreatable) &&
    page.version >= maxCreatable
  );
}

export async function pageWritable(
  read: Read,
  pageProcess: DispatchProcess,
  server: DispatchProcess,
  { buildB, envoyDir }: { buildB: string | undefined; envoyDir: string }
): Promise<boolean> {
  if (buildB === undefined) return true;
  const treeManifestDir = join(envoyDir, "internal", "dispatch");
  let page: PageNumbers;
  try {
    page = manifestNumbers(manifestOf(pageProcess === "b" ? buildB : treeManifestDir));
  } catch (error) {
    if (
      pageProcess !== "b" ||
      !(error instanceof Error && "code" in error && error.code === "ENOENT") ||
      assetsContain(join(buildB, "web"), "schema_creatable")
    ) {
      throw error;
    }
    page = {
      version: manifestOf(server === "b" ? buildB : treeManifestDir).version,
      creatable: 1,
    };
  }
  const live = await liveFleet(read);
  if (live.length === 0) throw new Error("the registry has no live server processes");
  return admits(page, live);
}

function liveProcessOf(
  live: readonly LiveProcess[],
  commit: string,
  instance: string
): LiveProcess {
  let found: LiveProcess | undefined;
  let count = 0;
  for (const row of live) {
    if (row.commit !== commit) continue;
    found = row;
    count += 1;
  }
  if (count !== 1 || found === undefined) {
    throw new Error(`expected exactly one live row for commit ${commit}, found ${count}`);
  }
  if (found.instance !== instance) {
    throw new Error(
      `live row for commit ${commit} is instance ${found.instance}, expected ${instance}`
    );
  }
  if (found.schema_creatable < 1 || found.schema_creatable > found.schema_version) {
    throw new Error(
      `invalid live schema numbers for instance ${instance}, commit ${commit}: ${found.schema_version}/${found.schema_creatable}`
    );
  }
  return found;
}

export async function schemaPairVerdict(
  read: Read,
  {
    tagCommit,
    earlierDir,
    tagInstance,
    earlierInstance,
    earlierManifestSha256,
  }: {
    tagCommit: string;
    earlierDir: string;
    tagInstance: string;
    earlierInstance: string;
    earlierManifestSha256: string;
  }
): Promise<SchemaPair> {
  let live: LiveProcess[] = [];
  let page: PageNumbers | null = null;
  try {
    if (!commitShape.test(tagCommit)) {
      throw new Error("RELEASE_SMOKE_TAG_COMMIT must be a 40-character hexadecimal commit");
    }
    if (!earlierDir) throw new Error("RELEASE_SMOKE_EARLIER_DIR is not set");
    if (!instanceShape.test(tagInstance) || !instanceShape.test(earlierInstance)) {
      throw new Error(
        "RELEASE_SMOKE_TAG_INSTANCE and RELEASE_SMOKE_EARLIER_INSTANCE must be UUIDs"
      );
    }
    if (tagInstance === earlierInstance) {
      throw new Error(`the tag and earlier build both name instance ${tagInstance}`);
    }
    if (!sha256Shape.test(earlierManifestSha256)) {
      throw new Error(
        "RELEASE_SMOKE_EARLIER_MANIFEST_SHA256 must be a SHA-256 digest in hexadecimal"
      );
    }
    const commitPath = join(earlierDir, "COMMIT");
    const earlierCommit = readFileSync(commitPath, "utf8").trim();
    if (!commitShape.test(earlierCommit)) {
      throw new Error(`${commitPath} must name a 40-character hexadecimal commit`);
    }
    if (tagCommit === earlierCommit) {
      throw new Error(`the tag and earlier build both name commit ${tagCommit}`);
    }
    live = await liveFleet(read);
    liveProcessOf(live, tagCommit, tagInstance);
    const earlier = liveProcessOf(live, earlierCommit, earlierInstance);
    const unexpected = live.find((row) => row.commit !== tagCommit && row.commit !== earlierCommit);
    if (unexpected) {
      throw new Error(
        unexpected.commit
          ? `unexpected live server process for commit ${unexpected.commit}`
          : "unexpected live server process with no commit"
      );
    }
    page = manifestNumbers(await releasedManifestOf(earlierDir, earlierManifestSha256));
    if (page.version !== earlier.schema_version || page.creatable !== earlier.schema_creatable) {
      throw new Error(
        `schema numbers disagree for earlier commit ${earlierCommit}: manifest ${page.version}/${page.creatable}, live ${earlier.schema_version}/${earlier.schema_creatable}`
      );
    }
    const writable = admits(page, live);
    return {
      verdict: writable ? "writable" : "read-only",
      reason: writable
        ? "the live fleet admits Dispatch B's page writable"
        : "Dispatch B's page is outside the live fleet's schema bounds",
      live,
      page,
    };
  } catch (error) {
    return {
      verdict: "UNKNOWN",
      reason: error instanceof Error ? error.message : String(error),
      live,
      page,
    };
  }
}
