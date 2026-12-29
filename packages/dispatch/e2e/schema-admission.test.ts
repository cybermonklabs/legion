import { beforeAll, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  appendFileSync,
  copyFileSync,
  cpSync,
  mkdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import type { BlockSchema } from "../web/src/api/types";
import type { DispatchProcess } from "./harness-processes";
import {
  admits,
  manifestNumbers,
  pageWritable,
  releasePageFrom,
  requireStageTyping,
  schemaPairVerdict,
} from "./schema-admission";

const fixtures = join(import.meta.dir, "fixtures", "schema-admission");
const v44Dir = join(fixtures, "legion-envoy-v44.1.0");
const v37Dir = join(fixtures, "legion-envoy-v37.0.0");
const manifestPath = "pmdoc/schema/blocks.json";
const scratch = temporaryDirectory("schema-admission");
const envoyDir = join(scratch, "envoy");
const tagManifestPath = join(envoyDir, "internal", "dispatch", manifestPath);
const tag = {
  instance: "053dd2ee-0316-490b-a410-a2b8923dffbf",
  commit: "478c2b4f29fed284bdb155d5b744e3e5f3a62ac8",
  schema_version: 23,
  schema_creatable: 18,
};
const v44 = {
  instance: "1549bb52-110c-46dc-bfa9-586014399d73",
  commit: "d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a",
  schema_version: 22,
  schema_creatable: 18,
};
const v37 = {
  instance: "1da42776-df04-40e5-8e75-7b7bd773e16b",
  commit: "49c6a355c8d3758573cd917e23fd7599fdb0198b",
  schema_version: 16,
  schema_creatable: 16,
};
const otherInstance = "aaf8ace1-c14c-472e-bbdc-afcc9c862515";

function releasePair(earlierDir: string, earlier: typeof tag) {
  return {
    tagCommit: tag.commit,
    tagManifestPath,
    earlierDir,
    tagInstance: tag.instance,
    earlierInstance: earlier.instance,
    earlierManifestSha256: createHash("sha256")
      .update(readFileSync(join(earlierDir, manifestPath)))
      .digest("hex"),
  };
}

const pair = releasePair(v44Dir, v44);
const oldPair = releasePair(v37Dir, v37);

type Row = Omit<typeof tag, "schema_creatable"> & { schema_creatable: number | "" };

function sqlFor(...rows: Row[]) {
  const output = rows
    .map((row) => `${row.instance}|${row.commit}|${row.schema_version}|${row.schema_creatable}`)
    .join("\n");
  return async () => output;
}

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

function changedManifest(dir: string, name: string, change: (manifest: BlockSchema) => unknown) {
  const earlierDir = join(scratch, name);
  cpSync(dir, earlierDir, { recursive: true });
  const target = join(earlierDir, manifestPath);
  const manifest: BlockSchema = JSON.parse(readFileSync(target, "utf8"));
  writeFileSync(target, JSON.stringify(change(manifest)));
  return earlierDir;
}

function escapedMarker(name: string): string {
  const earlierDir = join(scratch, name);
  cpSync(v37Dir, earlierDir, { recursive: true });
  const asset = join(earlierDir, "web/assets/index-fixture.js");
  writeFileSync(
    asset,
    readFileSync(asset, "utf8").replace("schema_creatable", String.raw`schema_creat\u0061ble`)
  );
  return earlierDir;
}

const tagManifest = {
  version: 23,
  types: [
    {
      name: "fixture",
      content: "block+",
      render: "host",
      attributes: {},
      since: 18,
      creatable_since: 18,
    },
  ],
};
beforeAll(() => {
  mkdirSync(join(envoyDir, "internal", "dispatch", "pmdoc", "schema"), { recursive: true });
  writeFileSync(tagManifestPath, JSON.stringify(tagManifest));
});

test("derives the creatable bound from the literal versions of enabled manifest entries", () => {
  const typedBlock = {
    name: "fixture",
    content: "block+",
    render: "host",
    attributes: {},
  } as const;
  expect(manifestNumbers({ version: 23, nodes: [{ name: "doc" }], types: [] })).toEqual({
    version: 23,
    creatable: 1,
  });
  expect(
    manifestNumbers({
      version: 23,
      nodes: [{ name: "node", since: 18, creatable_since: 23 }],
      types: [],
    })
  ).toEqual({ version: 23, creatable: 18 });
  expect(
    manifestNumbers({
      version: 23,
      marks: [{ name: "mark", since: 19, creatable_since: 23 }],
      types: [],
    })
  ).toEqual({ version: 23, creatable: 19 });
  expect(
    manifestNumbers({
      version: 23,
      types: [{ ...typedBlock, since: 20, creatable_since: 23 }],
    })
  ).toEqual({ version: 23, creatable: 20 });
  expect(
    manifestNumbers({
      version: 23,
      types: [
        {
          ...typedBlock,
          attributes: { note: { kind: "string", since: 21, creatable_since: 23 } },
        },
      ],
    })
  ).toEqual({ version: 23, creatable: 21 });
  expect(
    manifestNumbers({
      version: 23,
      types: [
        {
          ...typedBlock,
          attributes: {
            state: {
              kind: "enum",
              choices: ["default", "enabled", "future"],
              choice_versions: {
                enabled: { since: 22, creatable_since: 23 },
                future: { since: 23, creatable_since: 24 },
              },
            },
          },
        },
      ],
    })
  ).toEqual({ version: 23, creatable: 22 });
});

test("an independent page supplies its own pair even when Dispatch B has a newer manifest", async () => {
  const bundle = join(scratch, "independent-page");
  mkdirSync(bundle, { recursive: true });
  copyFileSync(join(v37Dir, "COMMIT"), join(bundle, "COMMIT"));
  copyFileSync(join(v37Dir, manifestPath), join(bundle, "blocks.json"));
  const page = await releasePageFrom(join(bundle, "web"));
  expect(page).toEqual({ commit: v37.commit, pair: { version: 16, creatable: 16 } });
  expect(admits(page.pair, [v44])).toBe(false);
});

test("a page with only a commit has no readable pair", async () => {
  const bundle = join(scratch, "unreadable-page");
  mkdirSync(bundle, { recursive: true });
  copyFileSync(join(v37Dir, "COMMIT"), join(bundle, "COMMIT"));
  await expect(releasePageFrom(join(bundle, "web"))).rejects.toThrow(
    `cannot read blocks.json for the page at ${v37.commit}`
  );
});

test("a read-only form gives UNKNOWN at a step that must stage typing", () => {
  expect(() => requireStageTyping("readonly", "staging text B")).toThrow(
    "UNKNOWN: staging text B needs typing, but the computed form is readonly"
  );
  expect(() => requireStageTyping("read-write", "staging text B")).not.toThrow();
});

test("admits the v44.1.0 page writable beside v45.0.0 from one fleet read", async () => {
  let reads = 0;
  const read = sqlFor(v44, tag);
  const result = await schemaPairVerdict(async () => {
    reads += 1;
    return read();
  }, pair);
  expect(result).toMatchObject({
    verdict: "writable",
    page: { version: 22, creatable: 18 },
    live: [v44, tag],
  });
  expect(reads).toBe(1);
});

test("admits the v37.0.0 page read-only beside v45.0.0", async () => {
  const result = await schemaPairVerdict(sqlFor(tag, v37), oldPair);
  expect(result).toMatchObject({
    verdict: "read-only",
    page: { version: 16, creatable: 16 },
    live: [tag, v37],
  });
});

test("computes admission from a page manifest separate from Dispatch B's server manifest", async () => {
  const pageManifestPath = join(v37Dir, manifestPath);
  const pageManifestSha256 = createHash("sha256")
    .update(readFileSync(pageManifestPath))
    .digest("hex");
  const selected = { ...pair, pageManifestPath, pageManifestSha256 };
  expect(await schemaPairVerdict(sqlFor(tag, v44), selected)).toMatchObject({
    verdict: "read-only",
    page: { version: 16, creatable: 16 },
    live: [tag, v44],
  });
  const corrupt = await schemaPairVerdict(sqlFor(tag, v44), {
    ...selected,
    pageManifestSha256: pair.earlierManifestSha256,
  });
  expect(corrupt.verdict).toBe("UNKNOWN");
  expect(corrupt.reason).toContain("SHA-256");
  const wrongServer = await schemaPairVerdict(
    sqlFor(tag, { ...v44, schema_version: 16, schema_creatable: 16 }),
    selected
  );
  expect(wrongServer.verdict).toBe("UNKNOWN");
  expect(wrongServer.reason).toContain("earlier server");
});

test("returns UNKNOWN for a selected page path without a pinned manifest digest", async () => {
  const result = await schemaPairVerdict(sqlFor(tag, v44), {
    ...pair,
    pageManifestPath: join(v37Dir, manifestPath),
    pageManifestSha256: undefined,
  });
  expect(result).toMatchObject({
    verdict: "UNKNOWN",
    reason: "the selected page needs the SHA-256 of its pinned source manifest",
    page: null,
    live: [tag, v44],
  });
});

test("returns UNKNOWN for the tag's stamped instance and commit with v37 schema numbers", async () => {
  const wrongTag = { ...v37, instance: tag.instance, commit: tag.commit };
  const result = await schemaPairVerdict(sqlFor(wrongTag, v37), oldPair);
  expect(result).toMatchObject({ verdict: "UNKNOWN", live: [wrongTag, v37] });
  expect(result.reason).toContain("manifest 23/18");
  expect(result.reason).toContain("live 16/16");
  expect(result.reason).toContain(tag.commit);
});

test("returns UNKNOWN when the tag's manifest is absent", async () => {
  const missingManifest = join(scratch, "missing-tag-manifest.json");
  const result = await schemaPairVerdict(sqlFor(tag, v44), {
    ...pair,
    tagManifestPath: missingManifest,
  });
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(missingManifest);
});

test.each([16, 22])(
  "returns UNKNOWN for an unexpected live process at schema %i",
  async (version) => {
    const unexpected = { ...v37, commit: "3".repeat(40), schema_version: version };
    const result = await schemaPairVerdict(sqlFor(tag, v44, unexpected), pair);
    expect(result).toMatchObject({ verdict: "UNKNOWN", live: [tag, v44, unexpected] });
    expect(result.reason).toContain(unexpected.commit);
  }
);

test("returns UNKNOWN when the manifest contains a malformed node", async () => {
  const earlierDir = changedManifest(v44Dir, "malformed-node", (manifest) => ({
    ...manifest,
    nodes: [null],
  }));
  const result = await schemaPairVerdict(sqlFor(tag, v44), releasePair(earlierDir, v44));
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(join(earlierDir, manifestPath));
  expect(result.reason).toContain("/nodes/0");
});

test("returns UNKNOWN when the earlier manifest's version disagrees with the live process", async () => {
  const earlierDir = changedManifest(v37Dir, "wrong-version", (manifest) => ({
    ...manifest,
    version: 22,
  }));
  const result = await schemaPairVerdict(sqlFor(tag, v37), releasePair(earlierDir, v37));
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("manifest 22/16");
  expect(result.reason).toContain("live 16/16");
  expect(result.reason).toContain(v37.commit);
});

test("returns UNKNOWN when the earlier manifest's creatable version disagrees with the live process", async () => {
  const result = await schemaPairVerdict(sqlFor(tag, { ...v44, schema_creatable: 16 }), pair);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("manifest 22/18");
  expect(result.reason).toContain("live 22/16");
  expect(result.reason).toContain(v44.commit);
});

test("does not trust a compatible registry row with no commit", async () => {
  const unstamped = { ...v44, instance: otherInstance, commit: "" };
  const result = await schemaPairVerdict(sqlFor(tag, v44, unstamped), pair);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("no commit");
});

test("returns UNKNOWN instead of trusting an inconsistent pair that looks read-only", async () => {
  const result = await schemaPairVerdict(
    sqlFor({ ...tag, schema_creatable: 16 }, { ...v44, schema_creatable: 16 }),
    pair
  );
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("live 22/16");
});

test("returns UNKNOWN with the manifest path, even when the page has no marker", async () => {
  const earlierDir = withoutMarker("no-manifest", false);
  const result = await schemaPairVerdict(sqlFor(tag, v44), { ...pair, earlierDir });
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(join(earlierDir, manifestPath));
});

test("returns UNKNOWN naming the earlier commit when its live row is absent", async () => {
  const result = await schemaPairVerdict(sqlFor(tag), pair);
  expect(result).toMatchObject({ verdict: "UNKNOWN", live: [tag] });
  expect(result.reason).toContain(v44.commit);
});

test("returns UNKNOWN when the registry has no live rows", async () => {
  const result = await schemaPairVerdict(async () => "", pair);
  expect(result).toMatchObject({ verdict: "UNKNOWN", live: [] });
  expect(result.reason).toContain(tag.commit);
});

test.each([tag, v44])("returns UNKNOWN for duplicate live rows of $commit", async (duplicate) => {
  const additional = { ...duplicate, instance: otherInstance };
  const result = await schemaPairVerdict(sqlFor(tag, v44, additional), pair);
  expect(result).toMatchObject({ verdict: "UNKNOWN", live: [tag, v44, additional] });
  expect(result.reason).toContain(duplicate.commit);
});

test("does not use the same live row for both expected commits", async () => {
  const result = await schemaPairVerdict(sqlFor(v44), {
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

test("uses the earlier manifest even when the page has no marker", async () => {
  const earlierDir = withoutMarker("no-marker", true);
  const result = await schemaPairVerdict(sqlFor(tag, v44), {
    ...pair,
    earlierDir,
  });
  expect(result).toMatchObject({ verdict: "writable", page: { version: 22, creatable: 18 } });
});

function appendProbeType(manifest: BlockSchema, fields: Partial<BlockSchema["types"][number]>) {
  return {
    ...manifest,
    types: [
      ...manifest.types,
      { name: "probe_type", content: "block+", render: "host", attributes: {}, ...fields },
    ],
  };
}

const future = { since: 23, creatable_since: 23 };
test.each([
  [
    "duplicate node name",
    (manifest: BlockSchema) => ({
      ...manifest,
      nodes: [...(manifest.nodes ?? []), { name: "doc" }],
    }),
  ],
  [
    "node introduced after version 22",
    (manifest: BlockSchema) => ({
      ...manifest,
      nodes: [...(manifest.nodes ?? []), { name: "future_node", ...future }],
    }),
  ],
  [
    "mark introduced after version 22",
    (manifest: BlockSchema) => ({
      ...manifest,
      marks: [...(manifest.marks ?? []), { name: "future_mark", ...future }],
    }),
  ],
  [
    "typed block that is also a node",
    (manifest: BlockSchema) => appendProbeType(manifest, { name: "doc" }),
  ],
  [
    "typed block introduced after version 22",
    (manifest: BlockSchema) => appendProbeType(manifest, future),
  ],
  [
    "attribute created before it can be read",
    (manifest: BlockSchema) =>
      appendProbeType(manifest, {
        attributes: { note: { kind: "string", since: 3, creatable_since: 2 } },
      }),
  ],
  [
    "enum choice introduced after version 22",
    (manifest: BlockSchema) =>
      appendProbeType(manifest, {
        attributes: {
          note: { kind: "enum", choices: ["normal"], choice_versions: { normal: future } },
        },
      }),
  ],
  [
    "duplicate enum choice",
    (manifest: BlockSchema) =>
      appendProbeType(manifest, {
        attributes: { note: { kind: "enum", choices: ["normal", "normal"] } },
      }),
  ],
  [
    "version on an undeclared enum choice",
    (manifest: BlockSchema) =>
      appendProbeType(manifest, {
        attributes: {
          note: { kind: "enum", choices: ["normal"], choice_versions: { other: future } },
        },
      }),
  ],
] as const)("returns UNKNOWN for a manifest with a %s", async (name, change) => {
  const earlierDir = changedManifest(v44Dir, name, change);
  const result = await schemaPairVerdict(sqlFor(tag, v44), releasePair(earlierDir, v44));
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(join(earlierDir, manifestPath));
});

test("refuses a duplicate attribute even when one spelling is escaped", async () => {
  const earlierDir = join(scratch, "duplicate-attribute");
  cpSync(v44Dir, earlierDir, { recursive: true });
  const target = join(earlierDir, manifestPath);
  writeFileSync(
    target,
    readFileSync(target, "utf8").replace(
      '"title": {',
      String.raw`"titl\u0065": { "kind": "string" }, "title": {`
    )
  );
  const result = await schemaPairVerdict(sqlFor(tag, v44), releasePair(earlierDir, v44));
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(target);
});

test.each([
  ["a defaulted creatable version", 23, 0],
  ["a blank creatable column", 23, ""],
  ["a creatable version greater than its read version", 18, 21],
] as const)("returns UNKNOWN for a tag row with %s", async (_case, version, creatable) => {
  const result = await schemaPairVerdict(
    sqlFor({ ...tag, schema_version: version, schema_creatable: creatable }, v44),
    pair
  );
  expect(result.verdict).toBe("UNKNOWN");
});

test("returns UNKNOWN when the tag row is missing the creatable column", async () => {
  const read = sqlFor(v44);
  const result = await schemaPairVerdict(
    async () => `${tag.instance}|${tag.commit}|${tag.schema_version}\n${await read()}`,
    pair
  );
  expect(result.verdict).toBe("UNKNOWN");
});

test("refuses a v37 process stamped with the tag commit", async () => {
  const impostor = { ...v37, instance: otherInstance, commit: tag.commit };
  const result = await schemaPairVerdict(sqlFor(impostor, v37), oldPair);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain(tag.commit);
});

test.each([
  ["the tag receipt is absent", { ...pair, tagInstance: "" }],
  ["the earlier receipt is absent", { ...pair, earlierInstance: "" }],
  ["the tag receipt is malformed", { ...pair, tagInstance: "not-a-uuid" }],
  ["the earlier receipt is malformed", { ...pair, earlierInstance: "not-a-uuid" }],
  ["the receipts name one process twice", { ...pair, earlierInstance: tag.instance }],
  ["the earlier manifest digest is absent", { ...pair, earlierManifestSha256: "" }],
] as const)("returns UNKNOWN when %s", async (_case, expected) => {
  const result = await schemaPairVerdict(sqlFor(tag, v44), expected);
  expect(result.verdict).toBe("UNKNOWN");
});

test("refuses a malformed tag commit even if its registry row matches", async () => {
  const commit = "not-a-commit";
  const result = await schemaPairVerdict(sqlFor({ ...tag, commit }, v44), {
    ...pair,
    tagCommit: commit,
  });
  expect(result.verdict).toBe("UNKNOWN");
});

test("refuses a malformed earlier commit even if its registry row matches", async () => {
  const commit = "not-a-commit";
  const earlierDir = withoutMarker("malformed-commit", true);
  writeFileSync(join(earlierDir, "COMMIT"), commit);
  const result = await schemaPairVerdict(sqlFor(tag, { ...v44, commit }), { ...pair, earlierDir });
  expect(result.verdict).toBe("UNKNOWN");
});

test.each([tag, v44])("refuses a blank registry instance for $commit", async (row) => {
  const live = [tag, v44].map((reading) =>
    reading === row ? { ...reading, instance: "" } : reading
  );
  const result = await schemaPairVerdict(sqlFor(...live), pair);
  expect(result.verdict).toBe("UNKNOWN");
});

test("reports the v37 page's manifest numbers when the asset escapes the marker", async () => {
  const result = await schemaPairVerdict(sqlFor(tag, v37), {
    ...oldPair,
    earlierDir: escapedMarker("release-escaped-marker"),
  });
  expect(result).toMatchObject({ verdict: "read-only", page: { version: 16, creatable: 16 } });
});

test("does not trust a changed manifest with the same schema bounds", async () => {
  const earlierDir = join(scratch, "changed-manifest");
  cpSync(v44Dir, earlierDir, { recursive: true });
  appendFileSync(join(earlierDir, manifestPath), "\n");
  const result = await schemaPairVerdict(sqlFor(tag, v44), { ...pair, earlierDir });
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.reason).toContain("SHA-256");
});

function rollingBuilds(
  buildB: string | undefined,
  { a = tag.commit, b = buildB === undefined ? a : v44.commit }: { a?: string; b?: string } = {}
) {
  return {
    buildB,
    envoyDir,
    readCommit: async (target: DispatchProcess) => (target === "a" ? a : b),
  };
}

test("the cross-build verdict uses the tag manifest when the smoke runs a released A", async () => {
  const read = sqlFor({ ...tag, schema_version: 22 }, v44);
  const writable = await pageWritable(read, "b", "a", {
    ...rollingBuilds(v44Dir),
    tagManifestPath: join(v44Dir, manifestPath),
  });
  expect(writable).toBe(true);
});

test("the cross-build verdict accepts an unstamped native A beside a released B", async () => {
  const read = sqlFor(v44, { ...tag, commit: "" });
  expect(await pageWritable(read, "b", "a", rollingBuilds(v44Dir, { a: "" }))).toBe(true);
});

test("the cross-build verdict does not attribute an unrelated row to native A", async () => {
  await expect(
    pageWritable(sqlFor(tag, v44), "b", "a", rollingBuilds(v44Dir, { a: "" }))
  ).rejects.toThrow(/UNKNOWN: .*commit \(unstamped\).*found 0/);
});

test("the cross-build verdict uses the selected page's manifest when the asset escapes the marker", async () => {
  const buildB = escapedMarker("cross-build-escaped-marker");
  const writable = await pageWritable(
    sqlFor(tag, v37),
    "b",
    "a",
    rollingBuilds(buildB, { b: v37.commit })
  );
  expect(writable).toBe(false);
});

test("the cross-build verdict rejects a duplicate node in the earlier build's manifest", async () => {
  const buildB = changedManifest(v44Dir, "rolling-duplicate-node", (manifest) => ({
    ...manifest,
    nodes: [...(manifest.nodes ?? []), { name: "doc" }],
  }));
  await expect(pageWritable(sqlFor(tag, v44), "b", "a", rollingBuilds(buildB))).rejects.toThrow(
    /UNKNOWN: .*declared twice/
  );
});

test("the cross-build verdict rejects a malformed source-tree manifest even for a B page", async () => {
  const envoyDir = join(scratch, "bad-tree");
  const manifest = join(envoyDir, "internal", "dispatch", manifestPath);
  mkdirSync(join(envoyDir, "internal", "dispatch", "pmdoc", "schema"), { recursive: true });
  writeFileSync(manifest, JSON.stringify({ ...tagManifest, types: [null] }));
  await expect(
    pageWritable(sqlFor(tag, v44), "b", "a", { ...rollingBuilds(v44Dir), envoyDir })
  ).rejects.toThrow(/UNKNOWN: .*\/types\/0/);
});

test.each([
  [
    "A creates newer schema than it can read",
    [{ ...tag, schema_version: 18, schema_creatable: 21 }, v44],
    /^UNKNOWN: invalid live schema numbers/,
  ],
  ["A is missing", [v44], /^UNKNOWN: expected two live server processes, found 1/],
  [
    "A and B reuse one UUID",
    [{ ...tag, instance: v44.instance }, v44],
    /^UNKNOWN: duplicate live server instance/,
  ],
  [
    "A disagrees with its manifest",
    [{ ...tag, schema_creatable: 17 }, v44],
    /^UNKNOWN: .*manifest 23\/18, live 23\/17/,
  ],
] as const)("the cross-build verdict returns UNKNOWN when %s", async (_case, live, reason) => {
  await expect(pageWritable(sqlFor(...live), "b", "a", rollingBuilds(v44Dir))).rejects.toThrow(
    reason
  );
});

test("the cross-build verdict checks the earlier process's numbers even for an A page", async () => {
  const wrongB = { ...v44, schema_creatable: 17 };
  await expect(pageWritable(sqlFor(tag, wrongB), "a", "a", rollingBuilds(v44Dir))).rejects.toThrow(
    /UNKNOWN: .*manifest 22\/18, live 22\/17/
  );
});

test("the cross-build verdict requires B's expected commit", async () => {
  const unexpectedB = { ...v44, commit: "3".repeat(40) };
  await expect(
    pageWritable(
      sqlFor(tag, unexpectedB),
      "b",
      "a",
      rollingBuilds(v44Dir, { b: unexpectedB.commit })
    )
  ).rejects.toThrow(/UNKNOWN: .*Dispatch B serves commit.*expected/);
});

test("without a B override the cross-build verdict does not pass when the registry read fails", async () => {
  const read = async () => {
    throw new Error("no live read");
  };
  await expect(pageWritable(read, "b", "a", rollingBuilds(undefined))).rejects.toThrow(
    /UNKNOWN: .*no live read/
  );
});

test("without a B override the cross-build verdict can use two unstamped source-tree rows", async () => {
  const read = sqlFor({ ...tag, commit: "" }, { ...tag, instance: v44.instance, commit: "" });
  expect(await pageWritable(read, "b", "a", rollingBuilds(undefined, { a: "" }))).toBe(true);
});

test("without a B override the cross-build verdict rejects a lone source-tree row", async () => {
  await expect(
    pageWritable(sqlFor({ ...tag, commit: "" }), "b", "a", rollingBuilds(undefined, { a: "" }))
  ).rejects.toThrow(/UNKNOWN:/);
});

test("without a B override both rows must agree with the source-tree manifest", async () => {
  const read = sqlFor(
    { ...tag, commit: "" },
    { ...tag, instance: v44.instance, commit: "", schema_version: 22 }
  );
  await expect(pageWritable(read, "b", "a", rollingBuilds(undefined, { a: "" }))).rejects.toThrow(
    /UNKNOWN: .*manifest 23\/18, live 22\/18/
  );
});

test("a markerless page with no manifest still requires evidence from both processes", async () => {
  const buildB = withoutMarker("legacy-no-live-A", false);
  await expect(pageWritable(sqlFor(v44), "b", "a", rollingBuilds(buildB))).rejects.toThrow(
    /UNKNOWN:/
  );
});

test("the cross-build verdict still admits a markerless page with no manifest", async () => {
  const buildB = withoutMarker("legacy-no-manifest", false);
  const writable = await pageWritable(sqlFor(tag, v44), "b", "a", rollingBuilds(buildB));
  expect(writable).toBe(true);
});

test("the cross-build verdict does not fall back when a markerless page's manifest is unreadable", async () => {
  const buildB = withoutMarker("bad-legacy-manifest", false);
  mkdirSync(join(buildB, manifestPath), { recursive: true });
  await expect(
    pageWritable(sqlFor(tag, v44), "b", "a", rollingBuilds(buildB))
  ).rejects.toMatchObject({
    message: expect.stringMatching(/^UNKNOWN:/),
    cause: { code: "EISDIR" },
  });
});

test("the cross-build verdict does not fall back when a markerless page's manifest has invalid JSON", async () => {
  const buildB = withoutMarker("invalid-legacy-manifest", true);
  writeFileSync(join(buildB, manifestPath), "{");
  await expect(
    pageWritable(sqlFor(tag, v44), "b", "a", rollingBuilds(buildB))
  ).rejects.toMatchObject({
    message: expect.stringMatching(/^UNKNOWN:/),
    cause: expect.any(SyntaxError),
  });
});
