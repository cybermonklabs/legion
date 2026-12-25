import { expect, test } from "bun:test";
import { copyFileSync, cpSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { schemaPairVerdict } from "./schema-admission";

const fixtures = join(import.meta.dir, "fixtures", "schema-admission");
const v44Dir = join(fixtures, "legion-envoy-v44.1.0");
const v37Dir = join(fixtures, "legion-envoy-v37.0.0");
const manifestPath = "pmdoc/schema/blocks.json";
const tag = {
  commit: "478c2b4f29fed284bdb155d5b744e3e5f3a62ac8",
  schema_version: 23,
  schema_creatable: 18,
};
const v44 = {
  commit: "d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a",
  schema_version: 22,
  schema_creatable: 18,
};
const v37 = {
  commit: "49c6a355c8d3758573cd917e23fd7599fdb0198b",
  schema_version: 16,
  schema_creatable: 16,
};
const pair = { tagCommit: tag.commit, earlierDir: v44Dir };

function psqlRows(...rows: (typeof tag)[]): string {
  return rows
    .map((row) => `${row.commit}|${row.schema_version}|${row.schema_creatable}`)
    .join("\n");
}

const scratch = temporaryDirectory("schema-admission");

function withoutMarker(name: string, hasManifest: boolean): string {
  const earlierDir = join(scratch, name);
  const assets = join(earlierDir, "web/assets");
  mkdirSync(assets, { recursive: true });
  writeFileSync(join(assets, "index-fixture.js"), 'export const endpoint = "/ws/doc/";\n');
  copyFileSync(join(v44Dir, "COMMIT"), join(earlierDir, "COMMIT"));
  if (hasManifest) {
    mkdirSync(join(earlierDir, "pmdoc/schema"), { recursive: true });
    copyFileSync(join(v44Dir, manifestPath), join(earlierDir, manifestPath));
  }
  return earlierDir;
}

test("admits the v44.1.0 page writable beside v45.0.0 from one fleet read", async () => {
  let reads = 0;
  const result = await schemaPairVerdict(async () => {
    reads += 1;
    return psqlRows(v44, tag);
  }, pair);
  expect(result).toMatchObject({
    verdict: "writable",
    page: { version: 22, creatable: 18 },
    live: [v44, tag],
  });
  expect(reads).toBe(1);
});

test("admits the v37.0.0 page read-only beside v45.0.0", async () => {
  const result = await schemaPairVerdict(async () => psqlRows(tag, v37), {
    ...pair,
    earlierDir: v37Dir,
  });
  expect(result).toMatchObject({
    verdict: "read-only",
    page: { version: 16, creatable: 16 },
    live: [tag, v37],
  });
});

test.each([16, 22])(
  "returns UNKNOWN for an unexpected live process at schema %i",
  async (version) => {
    const unexpected = { commit: "3".repeat(40), schema_version: version, schema_creatable: 16 };
    const result = await schemaPairVerdict(async () => psqlRows(tag, v44, unexpected), pair);
    expect(result).toMatchObject({ verdict: "UNKNOWN", live: [tag, v44, unexpected] });
    expect(result.reason).toContain(unexpected.commit);
  }
);

test("returns UNKNOWN when the manifest contains a malformed node", async () => {
  const earlierDir = join(scratch, "malformed-node");
  cpSync(v44Dir, earlierDir, { recursive: true });
  const target = join(earlierDir, manifestPath);
  const manifest = JSON.parse(readFileSync(target, "utf8"));
  writeFileSync(target, JSON.stringify({ ...manifest, nodes: [null] }));
  const result = await schemaPairVerdict(async () => psqlRows(tag, v44), { ...pair, earlierDir });
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(target);
  expect(result.reason).toContain("/nodes/0");
});

test("returns UNKNOWN when the earlier manifest's version disagrees with the live process", async () => {
  const earlierDir = join(scratch, "wrong-version");
  cpSync(v37Dir, earlierDir, { recursive: true });
  const target = join(earlierDir, manifestPath);
  const manifest = JSON.parse(readFileSync(target, "utf8"));
  writeFileSync(target, JSON.stringify({ ...manifest, version: 22 }));
  const result = await schemaPairVerdict(async () => psqlRows(tag, v37), { ...pair, earlierDir });
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("manifest 22/16");
  expect(result.reason).toContain("live 16/16");
  expect(result.reason).toContain(v37.commit);
});

test("returns UNKNOWN when the earlier manifest's creatable version disagrees with the live process", async () => {
  const result = await schemaPairVerdict(
    async () => psqlRows(tag, { ...v44, schema_creatable: 16 }),
    pair
  );
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("manifest 22/18");
  expect(result.reason).toContain("live 22/16");
  expect(result.reason).toContain(v44.commit);
});

test("does not trust a compatible registry row with no commit", async () => {
  const unstamped = { ...v44, commit: "" };
  const result = await schemaPairVerdict(async () => psqlRows(tag, v44, unstamped), pair);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("no commit");
});

test("returns UNKNOWN instead of trusting an inconsistent pair that looks read-only", async () => {
  const result = await schemaPairVerdict(
    async () => psqlRows({ ...tag, schema_creatable: 16 }, { ...v44, schema_creatable: 16 }),
    pair
  );
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("live 22/16");
});

test("returns UNKNOWN with the manifest path, even when the page has no marker", async () => {
  const earlierDir = withoutMarker("no-manifest", false);
  const result = await schemaPairVerdict(async () => psqlRows(tag, v44), { ...pair, earlierDir });
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(join(earlierDir, manifestPath));
});

test("returns UNKNOWN naming the earlier commit when its live row is absent", async () => {
  const result = await schemaPairVerdict(async () => psqlRows(tag), pair);
  expect(result).toMatchObject({ verdict: "UNKNOWN", live: [tag] });
  expect(result.reason).toContain(v44.commit);
});

test("returns UNKNOWN when the registry has no live rows", async () => {
  const result = await schemaPairVerdict(async () => "", pair);
  expect(result).toMatchObject({ verdict: "UNKNOWN", live: [] });
  expect(result.reason).toContain(tag.commit);
});

test.each([tag, v44])("returns UNKNOWN for duplicate live rows of $commit", async (duplicate) => {
  const result = await schemaPairVerdict(async () => psqlRows(tag, v44, duplicate), pair);
  expect(result).toMatchObject({ verdict: "UNKNOWN", live: [tag, v44, duplicate] });
  expect(result.reason).toContain(duplicate.commit);
});

test("does not use the same live row for both expected commits", async () => {
  const result = await schemaPairVerdict(async () => psqlRows(v44), {
    ...pair,
    tagCommit: v44.commit,
  });
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(v44.commit);
});

test("returns UNKNOWN with the registry read error", async () => {
  const result = await schemaPairVerdict(async () => {
    throw new Error("registry connection closed");
  }, pair);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("registry connection closed");
});

test("with no marker, uses the tag server's live schema version and creatable 1", async () => {
  const earlierDir = withoutMarker("no-marker", true);
  const result = await schemaPairVerdict(
    async () => psqlRows({ ...tag, schema_version: 24 }, v44),
    { ...pair, earlierDir }
  );
  expect(result).toMatchObject({ verdict: "writable", page: { version: 24, creatable: 1 } });
});
