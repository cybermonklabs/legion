import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { ValidateFunction } from "ajv/dist/2020.js";

import type { BlockSchema } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
import type { DispatchProcess } from "./harness-processes";

export const liveWindowSeconds = 15;

type Read = (query: string) => Promise<string>;

type LiveProcess = {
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

async function releasedManifestOf(dir: string): Promise<BlockSchema> {
  const path = join(dir, schemaManifest);
  const manifest: unknown = JSON.parse(readFileSync(path, "utf8"));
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
  return manifest;
}

export function assetsContain(dist: string, text: string): boolean {
  const assets = join(dist, "assets");
  return readdirSync(assets).some(
    (file) => file.endsWith(".js") && readFileSync(join(assets, file), "utf8").includes(text)
  );
}

function pageCarriesManifest(earlierDir: string | undefined): boolean {
  return earlierDir === undefined || assetsContain(join(earlierDir, "web"), "schema_creatable");
}

function manifestNumbers(manifest: BlockSchema): PageNumbers {
  return { version: manifest.version, creatable: schemaCreatable(manifest) };
}

function pageNumbers(
  earlierDir: string | undefined,
  numbers: () => PageNumbers,
  serverVersion: () => number
): PageNumbers {
  return pageCarriesManifest(earlierDir) ? numbers() : { version: serverVersion(), creatable: 1 };
}

async function liveFleet(read: Read): Promise<LiveProcess[]> {
  const rows = await read(
    `select commit, schema_version, schema_creatable
     from server_processes where heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})
     order by started_at, instance`
  );
  if (rows === "") return [];
  return rows.split("\n").map((line) => {
    const [commit, version, creatable, extra] = line.split("|");
    if (
      commit === undefined ||
      version === undefined ||
      creatable === undefined ||
      extra !== undefined ||
      !/^\d+$/.test(version) ||
      !/^\d+$/.test(creatable)
    ) {
      throw new Error(`invalid live server process row: ${JSON.stringify(line)}`);
    }
    return { commit, schema_version: Number(version), schema_creatable: Number(creatable) };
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
  const pageDir = pageProcess === "b" ? buildB : undefined;
  const page = pageNumbers(
    pageDir,
    () => manifestNumbers(manifestOf(pageDir ?? treeManifestDir)),
    () => manifestOf(server === "b" ? buildB : treeManifestDir).version
  );
  const live = await liveFleet(read);
  if (live.length === 0) throw new Error("the registry has no live server processes");
  return admits(page, live);
}

function liveProcessOf(live: readonly LiveProcess[], commit: string): LiveProcess {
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
  return found;
}

export async function schemaPairVerdict(
  read: Read,
  { tagCommit, earlierDir }: { tagCommit: string; earlierDir: string }
): Promise<SchemaPair> {
  let live: LiveProcess[] = [];
  let page: PageNumbers | null = null;
  try {
    if (!tagCommit) throw new Error("RELEASE_SMOKE_TAG_COMMIT is not set");
    if (!earlierDir) throw new Error("RELEASE_SMOKE_EARLIER_DIR is not set");
    live = await liveFleet(read);
    const commitPath = join(earlierDir, "COMMIT");
    const earlierCommit = readFileSync(commitPath, "utf8").trim();
    if (!earlierCommit) throw new Error(`${commitPath} declares no commit`);
    if (tagCommit === earlierCommit) {
      throw new Error(`the tag and earlier build both name commit ${tagCommit}`);
    }
    const tag = liveProcessOf(live, tagCommit);
    const earlier = liveProcessOf(live, earlierCommit);
    const unexpected = live.find((row) => row.commit !== tagCommit && row.commit !== earlierCommit);
    if (unexpected) {
      throw new Error(
        unexpected.commit
          ? `unexpected live server process for commit ${unexpected.commit}`
          : "unexpected live server process with no commit"
      );
    }
    const manifest = manifestNumbers(await releasedManifestOf(earlierDir));
    page = pageNumbers(
      earlierDir,
      () => manifest,
      () => tag.schema_version
    );
    if (
      manifest.version !== earlier.schema_version ||
      manifest.creatable !== earlier.schema_creatable
    ) {
      throw new Error(
        `schema numbers disagree for earlier commit ${earlierCommit}: manifest ${manifest.version}/${manifest.creatable}, live ${earlier.schema_version}/${earlier.schema_creatable}`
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
