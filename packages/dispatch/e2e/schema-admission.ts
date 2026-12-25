import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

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

function manifestOf(dir: string): BlockSchema {
  const path = join(dir, "pmdoc", "schema", "blocks.json");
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

export function assetsContain(dist: string, text: string): boolean {
  const assets = join(dist, "assets");
  return readdirSync(assets).some(
    (file) => file.endsWith(".js") && readFileSync(join(assets, file), "utf8").includes(text)
  );
}

function pageCarriesManifest(earlierDir: string | undefined): boolean {
  return earlierDir === undefined || assetsContain(join(earlierDir, "web"), "schema_creatable");
}

function pageNumbers(
  earlierDir: string | undefined,
  readManifest: () => BlockSchema,
  serverVersion: () => number
): PageNumbers {
  if (!pageCarriesManifest(earlierDir)) {
    return { version: serverVersion(), creatable: 1 };
  }
  const manifest = readManifest();
  return { version: manifest.version, creatable: schemaCreatable(manifest) };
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
    () => manifestOf(pageDir ?? treeManifestDir),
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
    const manifest = manifestOf(earlierDir);
    const commitPath = join(earlierDir, "COMMIT");
    const earlierCommit = readFileSync(commitPath, "utf8").trim();
    if (!earlierCommit) throw new Error(`${commitPath} declares no commit`);
    if (tagCommit === earlierCommit) {
      throw new Error(`the tag and earlier build both name commit ${tagCommit}`);
    }
    const tag = liveProcessOf(live, tagCommit);
    page = pageNumbers(
      earlierDir,
      () => manifest,
      () => tag.schema_version
    );
    liveProcessOf(live, earlierCommit);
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
