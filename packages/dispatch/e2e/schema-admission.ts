import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { ValidateFunction } from "ajv/dist/2020.js";

import type { BlockElementVersions, BlockSchema } from "../web/src/api/types";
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

let validateManifest: ValidateFunction<BlockSchema> | undefined;

export async function readSchemaManifest(
  path: string,
  expectedSha256?: string
): Promise<BlockSchema> {
  const bytes = readFileSync(path);
  if (expectedSha256 !== undefined) {
    const sha256 = createHash("sha256").update(bytes).digest("hex");
    if (sha256 !== expectedSha256) {
      throw new Error(
        `${path} has SHA-256 ${sha256}, expected ${expectedSha256} from the earlier commit`
      );
    }
  }
  return validatedManifest(bytes.toString("utf8"), path);
}

async function validatedManifest(text: string, path: string): Promise<BlockSchema> {
  const manifest: unknown = JSON.parse(text);
  if (!validateManifest) {
    // The Go parity runner uses the numeric rule without installed npm packages.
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

export function manifestNumbers(manifest: BlockSchema): PageNumbers {
  const { version } = manifest;
  const typedEntries = manifest.types.flatMap((block) => [
    block,
    ...Object.values(block.attributes).flatMap((attribute) => [
      attribute,
      ...(attribute.choices ?? []).map((choice) => attribute.choice_versions?.[choice]),
    ]),
  ]);
  const entries = [...(manifest.nodes ?? []), ...(manifest.marks ?? []), ...typedEntries];
  const creatable = entries.reduce(
    (maximum, entry) =>
      (entry?.creatable_since ?? 1) <= version ? Math.max(maximum, entry?.since ?? 1) : maximum,
    0
  );
  return { version, creatable };
}

export function releaseCommitAt(build: string): string {
  const path = join(build, "COMMIT");
  const commit = readFileSync(path, "utf8").trim();
  if (!commitShape.test(commit)) throw new Error(`${path} does not contain a full commit`);
  return commit;
}

export async function releasePageFrom(dist: string) {
  const root = dirname(dist);
  const commit = releaseCommitAt(root);
  const candidates = [
    join(root, "blocks.json"),
    join(root, schemaManifest),
    join(root, "src/packages/envoy/internal/dispatch", schemaManifest),
  ];
  const path = candidates.find((candidate) => existsSync(candidate));
  if (path === undefined)
    throw new Error(`cannot read blocks.json for the page at ${commit} in ${dist}`);
  return { commit, pair: manifestNumbers(await readSchemaManifest(path)) };
}

export function requireStageTyping(scope: "read-write" | "readonly", stage: string): void {
  if (scope === "readonly")
    throw new Error(`UNKNOWN: ${stage} needs typing, but the computed form is readonly`);
}

export async function servedSchemaNumbers(manifest: Record<string, unknown>): Promise<PageNumbers> {
  const { version, nodes, marks, types } = manifest;
  const value = await validatedManifest(
    JSON.stringify({ version, nodes, marks, types }),
    "the served block manifest"
  );
  return manifestNumbers(value);
}

export async function readLiveFleet(read: Read): Promise<LiveProcess[]> {
  const rows = await read(
    `select instance, commit, schema_version, schema_creatable
     from server_processes where heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})
     order by started_at, instance`
  );
  if (rows === "") return [];
  const instances = new Set<string>();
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
    if (instances.has(instance)) throw new Error(`duplicate live server instance ${instance}`);
    instances.add(instance);
    if (!Number.isSafeInteger(schema_version) || !Number.isSafeInteger(schema_creatable)) {
      throw new Error(`invalid live server process row: ${JSON.stringify(line)}`);
    }
    if (schema_creatable < 1 || schema_creatable > schema_version) {
      throw new Error(
        `invalid live schema numbers for instance ${instance}, commit ${commit}: ${schema_version}/${schema_creatable}`
      );
    }
    return { instance, commit, schema_version, schema_creatable };
  });
}

export function admits(
  page: PageNumbers,
  live: readonly Pick<LiveProcess, "schema_version" | "schema_creatable">[],
  documentSince = 1
): boolean {
  let minVersion = Infinity;
  let maxCreatable = 0;
  for (const row of live) {
    minVersion = Math.min(minVersion, row.schema_version);
    maxCreatable = Math.max(maxCreatable, row.schema_creatable);
  }
  return (
    page.creatable >= 1 &&
    page.creatable <= Math.min(minVersion, maxCreatable) &&
    page.version >= Math.max(maxCreatable, documentSince)
  );
}

export async function pageWritable(
  read: Read,
  pageProcess: DispatchProcess,
  server: DispatchProcess,
  {
    buildB,
    envoyDir,
    readCommit,
    tagManifestPath,
  }: {
    buildB: string | undefined;
    envoyDir: string;
    readCommit: (target: DispatchProcess) => Promise<string>;
    tagManifestPath?: string | undefined;
  }
): Promise<boolean> {
  try {
    const live = await readLiveFleet(read);
    if (live.length !== 2) {
      throw new Error(`expected two live server processes, found ${live.length}`);
    }
    const [commitA, commitB] = await Promise.all([readCommit("a"), readCommit("b")]);
    if (commitA !== "" && !commitShape.test(commitA)) {
      throw new Error(`Dispatch A reports a malformed commit: ${JSON.stringify(commitA)}`);
    }
    const manifestA = manifestNumbers(
      await readSchemaManifest(
        tagManifestPath ?? join(envoyDir, "internal", "dispatch", schemaManifest)
      )
    );
    if (buildB === undefined) {
      if (commitA !== commitB || live.some(({ commit }) => commit !== commitA)) {
        throw new Error("the two source-tree servers and their registry rows disagree on commit");
      }
      for (const row of live) checkManifestNumbers(manifestA, row, "source-tree");
      return admits(manifestA, live);
    }
    const expectedB = earlierCommitOf(buildB);
    if (commitB !== expectedB) {
      throw new Error(
        `Dispatch B serves commit ${commitB || "(unstamped)"}, expected ${expectedB}`
      );
    }
    if (commitA === commitB) {
      throw new Error(`Dispatch A and the earlier build both serve commit ${commitA}`);
    }
    const a = liveProcessOf(live, commitA);
    const b = liveProcessOf(live, commitB);
    checkManifestNumbers(manifestA, a, "Dispatch A");
    let manifestB: PageNumbers | undefined;
    try {
      manifestB = manifestNumbers(await readSchemaManifest(join(buildB, schemaManifest)));
    } catch (error) {
      if (
        !(error instanceof Error && "code" in error && error.code === "ENOENT") ||
        assetsContain(join(buildB, "web"), "schema_creatable")
      ) {
        throw error;
      }
    }
    if (manifestB !== undefined) checkManifestNumbers(manifestB, b, "Dispatch B");
    // Markerless clients use the server's read version and default to creating version 1.
    const page =
      pageProcess === "a"
        ? manifestA
        : (manifestB ?? { version: (server === "a" ? a : b).schema_version, creatable: 1 });
    return admits(page, live);
  } catch (error) {
    throw new Error(`UNKNOWN: ${error instanceof Error ? error.message : String(error)}`, {
      cause: error,
    });
  }
}

function earlierCommitOf(build: string): string {
  const path = join(build, "COMMIT");
  const commit = readFileSync(path, "utf8").trim();
  if (!commitShape.test(commit)) {
    throw new Error(`${path} must name a 40-character hexadecimal commit`);
  }
  return commit;
}

function checkManifestNumbers(page: PageNumbers, row: LiveProcess, build: string): void {
  if (page.version !== row.schema_version || page.creatable !== row.schema_creatable) {
    throw new Error(
      `schema numbers disagree for ${build} commit ${row.commit || "(unstamped)"}, instance ${row.instance}: manifest ${page.version}/${page.creatable}, live ${row.schema_version}/${row.schema_creatable}`
    );
  }
}

function liveProcessOf(
  live: readonly LiveProcess[],
  commit: string,
  instance?: string
): LiveProcess {
  let found: LiveProcess | undefined;
  let count = 0;
  for (const row of live) {
    if (row.commit !== commit) continue;
    found = row;
    count += 1;
  }
  if (count !== 1 || found === undefined) {
    throw new Error(
      `expected exactly one live row for commit ${commit || "(unstamped)"}, found ${count}`
    );
  }
  if (instance !== undefined && found.instance !== instance) {
    throw new Error(
      `live row for commit ${commit} is instance ${found.instance}, expected ${instance}`
    );
  }
  return found;
}

export async function schemaPairVerdict(
  read: Read,
  {
    tagCommit,
    tagManifestPath,
    earlierDir,
    tagInstance,
    earlierInstance,
    earlierManifestSha256,
    pageManifestPath,
    pageManifestSha256,
  }: {
    tagCommit: string;
    tagManifestPath: string;
    earlierDir: string;
    tagInstance: string;
    earlierInstance: string;
    earlierManifestSha256: string;
    pageManifestPath?: string | undefined;
    pageManifestSha256?: string | undefined;
  }
): Promise<SchemaPair> {
  let live: LiveProcess[] = [];
  let page: PageNumbers | null = null;
  try {
    if (!commitShape.test(tagCommit)) {
      throw new Error("RELEASE_SMOKE_TAG_COMMIT must be a 40-character hexadecimal commit");
    }
    if (!tagManifestPath) throw new Error("RELEASE_SMOKE_TAG_MANIFEST is not set");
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
    const earlierCommit = earlierCommitOf(earlierDir);
    if (tagCommit === earlierCommit) {
      throw new Error(`the tag and earlier build both name commit ${tagCommit}`);
    }
    live = await readLiveFleet(read);
    const tag = liveProcessOf(live, tagCommit, tagInstance);
    const earlier = liveProcessOf(live, earlierCommit, earlierInstance);
    const unexpected = live.find((row) => row.commit !== tagCommit && row.commit !== earlierCommit);
    if (unexpected) {
      throw new Error(
        unexpected.commit
          ? `unexpected live server process for commit ${unexpected.commit}`
          : "unexpected live server process with no commit"
      );
    }
    const earlierServer = manifestNumbers(
      await readSchemaManifest(join(earlierDir, schemaManifest), earlierManifestSha256)
    );
    checkManifestNumbers(earlierServer, earlier, "earlier server");
    if (pageManifestPath !== undefined && !sha256Shape.test(pageManifestSha256 ?? "")) {
      throw new Error("the selected page needs the SHA-256 of its pinned source manifest");
    }
    page =
      pageManifestPath === undefined
        ? earlierServer
        : manifestNumbers(await readSchemaManifest(pageManifestPath, pageManifestSha256));
    checkManifestNumbers(manifestNumbers(await readSchemaManifest(tagManifestPath)), tag, "tag");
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
