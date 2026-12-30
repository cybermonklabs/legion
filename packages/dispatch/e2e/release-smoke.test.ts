import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  differing,
  earlierRow,
  image,
  otherCommit,
  otherDigest,
  releaseSmokeFixture,
  rowLimit,
  tag,
  tagDigest,
  verdict,
  versionReference,
} from "./release-smoke.fixture";

describe.concurrent("release-smoke.sh", () => {
  const { earlier, mini, pageOnly, release, smoke, unrelated, writablePair } =
    releaseSmokeFixture();
  const row = "e2e/smoke.e2e.ts:an anonymous user is sent to Google sign-in";

  test(
    "a stack that serves the tag's image and a row that passes exit 0, wanting the version tag's digest",
    async () => {
      const passed = await smoke([tag, row], {
        inheritedTagManifest: join(mini, "unrelated-manifest.json"),
      });
      expect(verdict(passed), passed.stderr).toEqual({
        code: 0,
        digest_served: tagDigest,
        digest_wanted: tagDigest,
        result: "PASS",
        rows: [`${row} PASS`],
      });
      expect(passed.stdout.split("\n")).toHaveLength(1);
      expect(passed.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(passed.record).toMatchObject({
        commit_tag_digest: tagDigest,
        digest_wanted_from: versionReference,
        earlier_commit: null,
        rows_commit: release.rowsCommit,
        rows_dirty: false,
        tag,
        version_tag_digest: tagDigest,
      });
      expect(passed.record?.served).toMatchObject({
        exe_sha256: passed.record?.image_files?.exe_sha256,
        healthz_commit: release.tagCommit,
        entry_chunk: "/assets/index-tag.js",
      });
      expect(differing(passed.record?.served, passed.record?.image_files)).toEqual({
        binary: false,
        commit: false,
        web: false,
      });
      expect(passed.contractBuilds).toBe(1);
      expect(passed.rowsRun).toHaveLength(1);
      expect(passed.rowsRun[0]).toContain("e2e/smoke.e2e.ts");
      expect(
        passed.childEnv.filter((line) => line.startsWith("DISPATCH_E2E_DOCUMENT_DELETE_FILE="))
      ).toEqual(["DISPATCH_E2E_DOCUMENT_DELETE_FILE=/fixture/dispatch.flag"]);
      expect(passed.rowManifest).toBeUndefined();
    },
    rowLimit("short")
  );

  test(
    "the server has no test hooks and embeds by itself, whatever the caller's shell asks of the harness",
    async () => {
      const asked = await smoke([tag, row], {
        inherited: {
          DISPATCH_E2E_EMBEDDER: "fake",
          DISPATCH_E2E_IDENTITY: "iap",
          DISPATCH_E2E_SIGNIN: "oidc",
        },
      });
      expect(verdict(asked), asked.stderr).toMatchObject({ code: 0, result: "PASS" });
      expect(asked.harness).toMatchObject({
        DISPATCH_E2E_EMBEDDER: "1",
        DISPATCH_E2E_NO_TEST_HOOKS: "1",
      });
      expect(asked.harness).not.toHaveProperty("DISPATCH_E2E_IDENTITY");
      expect(asked.harness).not.toHaveProperty("DISPATCH_E2E_SIGNIN");
    },
    rowLimit("short")
  );

  test(
    "a release with no version tag wants the digest of its commit tag",
    async () => {
      const older = await smoke([tag, row], {
        tags: { [`${image}:${release.tagCommit}`]: tagDigest },
      });
      expect(verdict(older), older.stderr).toMatchObject({ code: 0, digest_wanted: tagDigest });
      expect(older.record).toMatchObject({
        digest_wanted_from: `${image}:${release.tagCommit}`,
        version_tag_digest: "absent",
      });
    },
    rowLimit("short")
  );

  for (const { name, tags } of [
    {
      name: "a commit tag moved to another image than the version tag's",
      tags: () => ({
        [versionReference]: tagDigest,
        [`${image}:${release.tagCommit}`]: otherDigest,
      }),
    },
    {
      name: "a version tag the registry did not answer for",
      tags: () => ({ [versionReference]: "down", [`${image}:${release.tagCommit}`]: tagDigest }),
    },
  ]) {
    test(
      `${name} reads the digest wanted as UNKNOWN and starts no stack`,
      async () => {
        const unread = await smoke([tag, row], { tags: tags() });
        expect(verdict(unread), unread.stderr).toMatchObject({
          code: 2,
          digest_wanted: "UNKNOWN",
          result: "UNKNOWN",
          rows: [`${row} UNKNOWN`],
        });
        expect(unread.record?.digest_wanted_from).toBe("UNKNOWN");
        expect(unread.harness).toBeUndefined();
      },
      rowLimit("short")
    );
  }

  test(
    "a tag this checkout does not hold reads UNKNOWN and starts no stack",
    async () => {
      const unread = await smoke(["legion-envoy-v9.9.9", row]);
      expect(unread.code, unread.stderr).toBe(2);
      expect(unread.record?.digest_wanted).toBe("UNKNOWN");
      expect(unread.record?.result).toBe("UNKNOWN");
      expect(unread.harness).toBeUndefined();
    },
    rowLimit("short")
  );

  test(
    "a stack told to serve another image's digest fails the digest step, and runs no row",
    async () => {
      const wrong = await smoke(["--serve-digest", otherDigest, tag, row]);
      expect(verdict(wrong), wrong.stderr).toEqual({
        code: 1,
        digest_served: otherDigest,
        digest_wanted: tagDigest,
        result: "FAIL",
        rows: [`${row} UNKNOWN`],
      });
      expect(wrong.rowsRun).toEqual([]);
    },
    rowLimit("short")
  );

  for (const { reading, server } of [
    { reading: "binary", server: () => ({ binary: join(unrelated, "envoy-dispatch") }) },
    { reading: "commit", server: () => ({ commit: otherCommit }) },
    { reading: "web", server: () => ({ web: join(earlier, "web") }) },
  ] as const) {
    test(
      `a Dispatch A whose ${reading} is not the image's serves an UNKNOWN digest and runs no row`,
      async () => {
        const blind = await smoke([tag, row], { a: server() });
        expect(verdict(blind), blind.stderr).toEqual({
          code: 2,
          digest_served: "UNKNOWN",
          digest_wanted: tagDigest,
          result: "UNKNOWN",
          rows: [`${row} UNKNOWN`],
        });
        expect(differing(blind.record?.served, blind.record?.image_files)).toEqual({
          binary: reading === "binary",
          commit: reading === "commit",
          web: reading === "web",
        });
        expect(blind.rowsRun).toEqual([]);
      },
      rowLimit("short")
    );
  }

  test(
    "a smoke row with no socket phase table entry is UNKNOWN",
    async () => {
      const rowTitle = "safe delete: release smoke: an unlisted row";
      const scopeRow = `e2e/cross-build-safe-delete.multiprocess.e2e.ts:${rowTitle}`;
      const result = await smoke([tag, scopeRow], {
        rowTitle,
        rowAnnotations: [],
      });
      expect(result.code, result.stderr).toBe(2);
      expect(result.record?.rows[0]).toMatchObject({
        result: "UNKNOWN",
        detail: `no socket-phase table entry for ${rowTitle}`,
      });
    },
    rowLimit("short")
  );

  test("each smoke socket phase title identifies one browser test", () => {
    const source = readFileSync(
      join(import.meta.dir, "cross-build-safe-delete.multiprocess.e2e.ts"),
      "utf8"
    );
    const titles = [...source.matchAll(/\btest\(\s*["`]([^"`\n]*)/gu)].map(
      ([, title]) => title ?? ""
    );
    const phases = JSON.parse(
      readFileSync(join(import.meta.dir, "acceptance/release-smoke-phases.json"), "utf8")
    ) as Record<string, { prefix?: boolean }>;
    expect(Object.keys(phases).length).toBeGreaterThan(0);
    for (const [title, entry] of Object.entries(phases)) {
      expect(
        titles.filter((actual) => (entry.prefix ? actual.startsWith(title) : actual === title)),
        title
      ).toHaveLength(1);
    }
  });

  for (const [kind, input] of [
    ["server", "RELEASE_SMOKE_EXPECTED_SERVER_COMMIT"],
    ["page", "RELEASE_SMOKE_EXPECTED_PAGE_COMMIT"],
  ] as const) {
    test(
      `a self-consistent Dispatch B ${kind} cannot replace the selected release`,
      async () => {
        const run = await smoke(
          [tag, earlierRow, "--earlier", earlier, "--earlier-page", pageOnly],
          {
            inherited: { [input]: otherCommit },
          }
        );
        expect(run.code, run.stderr).toBe(2);
        expect(run.stderr).toContain(`Dispatch B's ${kind} commit differs from ${input}`);
        expect(run.harness).toBeUndefined();
        expect(run.rowsRun).toEqual([]);
      },
      rowLimit("short")
    );
  }

  test(
    "Dispatch B runs the named release and serves an independent earlier page",
    async () => {
      const pair = {
        ...writablePair(),
        verdict: "read-only",
        reason: "the earlier page cannot read the serving schema's creatable version",
        page: { version: 16, creatable: 16 },
      };
      const run = await smoke([tag, earlierRow, "--earlier", earlier, "--earlier-page", pageOnly], {
        schemaPairs: [JSON.stringify(pair)],
      });
      expect(verdict(run), run.stderr).toMatchObject({ code: 0, result: "PASS" });
      expect(run.record?.build_b).toEqual({
        server_commit: release.earlierCommit,
        server_exe_sha256: createHash("sha256")
          .update(readFileSync(join(earlier, "envoy-dispatch")))
          .digest("hex"),
        page_commit: release.pageCommit,
      });
      expect(run.record?.rows[0]?.schema_pair).toEqual(pair);
    },
    rowLimit("short")
  );

  test(
    "the tagged page cannot satisfy the independent earlier page while the B executable still matches",
    async () => {
      const run = await smoke([
        tag,
        earlierRow,
        "--earlier",
        earlier,
        "--earlier-page",
        pageOnly,
        "--no-earlier-page",
      ]);
      expect(verdict(run), run.stderr).toMatchObject({ code: 2, result: "UNKNOWN" });
      expect(differing(run.record?.earlier_served, run.record?.earlier_files)).toEqual({
        binary: false,
        commit: false,
        web: true,
      });
      expect(run.record?.build_b).toMatchObject({
        server_commit: release.earlierCommit,
        page_commit: release.pageCommit,
      });
      expect(run.rowsRun).toEqual([]);
    },
    rowLimit("short")
  );

  for (const { reading, args, server } of [
    { reading: "binary", args: [], server: () => ({ binary: join(unrelated, "envoy-dispatch") }) },
    { reading: "commit", args: [], server: () => ({ commit: otherCommit }) },
    { reading: "web", args: ["--no-earlier-page"], server: () => ({}) },
  ] as const) {
    test(
      `a Dispatch B whose ${reading} is not the earlier build's makes each row UNKNOWN, unrun`,
      async () => {
        const stray = await smoke([tag, earlierRow, "--earlier", earlier, ...args], {
          b: server(),
        });
        expect(verdict(stray), stray.stderr).toEqual({
          code: 2,
          digest_served: tagDigest,
          digest_wanted: tagDigest,
          result: "UNKNOWN",
          rows: [`${earlierRow} UNKNOWN`],
        });
        expect(stray.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
        expect(differing(stray.record?.earlier_served, stray.record?.earlier_files)).toEqual({
          binary: reading === "binary",
          commit: reading === "commit",
          web: reading === "web",
        });
        expect({ preconditions: stray.preconditions, rows: stray.rowsRun }).toEqual({
          preconditions: [],
          rows: [],
        });
        if (reading === "web") {
          expect(stray.harness?.DISPATCH_E2E_BINARY_B).toBe(join(earlier, "envoy-dispatch"));
          expect(stray.harness?.DISPATCH_E2E_WEB_DIST_B).toBeUndefined();
        }
      },
      rowLimit("short")
    );
  }

  for (const [buildBChange, reason] of [
    ["wrong", "Dispatch B does not match the selected server release and page"],
    ["missing", "the selected server release and page for Dispatch B could not be read"],
  ] as const) {
    test(
      `a ${buildBChange} Dispatch B selection prevents smoke even when the server matches its files`,
      async () => {
        const refused = await smoke([tag, earlierRow, "--earlier", earlier], { buildBChange });
        expect(verdict(refused), refused.stderr).toMatchObject({
          code: 2,
          digest_served: tagDigest,
          result: "UNKNOWN",
          rows: [`${earlierRow} UNKNOWN`],
        });
        expect(refused.record?.earlier_served).toHaveProperty("exe_sha256");
        expect(refused.record?.earlier_files).toHaveProperty("exe_sha256");
        expect(differing(refused.record?.earlier_served, refused.record?.earlier_files)).toEqual({
          binary: false,
          commit: false,
          web: false,
        });
        expect(refused.record?.earlier_detail).toContain(reason);
        expect(refused.preconditions).toEqual([]);
        expect(refused.rowsRun).toEqual([]);
      },
      rowLimit("short")
    );
  }

  test(
    "the smoke hands its stack, its Playwright runs and the pair recheck only the variables each needs",
    async () => {
      const canary = "GH_TOKEN=release-smoke-canary";
      const database = "DATABASE_URL=postgresql://smoke@127.0.0.1/smoke";
      const handed = await smoke([tag, earlierRow, "--earlier", earlier], {
        inherited: { GH_TOKEN: "release-smoke-canary" },
      });
      expect(verdict(handed), handed.stderr).toMatchObject({
        code: 0,
        result: "PASS",
        rows: [`${earlierRow} PASS`],
      });
      expect(handed.contractBuilds).toBe(1);
      expect(handed.contractsEnv).not.toContain(canary);
      expect(handed.harness?.DISPATCH_E2E_BINARY_B).toBe(join(earlier, "envoy-dispatch"));
      expect(handed.harness?.GH_TOKEN).toBeUndefined();
      const listed = (prefix: string) => handed.childEnv.filter((line) => line.startsWith(prefix));
      expect(listed("PLAYWRIGHT_JSON_OUTPUT_NAME=")).toHaveLength(2);
      expect(listed("DATABASE_URL=")).toEqual([database, database, database]);
      expect(listed("DISPATCH_E2E_DOCUMENT_DELETE_FILE_A=")).toEqual([
        "DISPATCH_E2E_DOCUMENT_DELETE_FILE_A=/fixture/dispatch-a.flag",
        "DISPATCH_E2E_DOCUMENT_DELETE_FILE_A=/fixture/dispatch-a.flag",
      ]);
      expect(listed("DISPATCH_E2E_DOCUMENT_DELETE_FILE_B=")).toEqual([
        "DISPATCH_E2E_DOCUMENT_DELETE_FILE_B=/fixture/dispatch-b.flag",
        "DISPATCH_E2E_DOCUMENT_DELETE_FILE_B=/fixture/dispatch-b.flag",
      ]);
      expect(listed("GH_TOKEN=")).toEqual([]);
      expect(listed("DISPATCH_TOKEN=")).toEqual([]);
    },
    rowLimit("short")
  );

  test(
    "a skipped row fails the smoke, and a row that matched no test is UNKNOWN",
    async () => {
      const skipped = await smoke([tag, row], { row: "skipped" });
      expect(verdict(skipped), skipped.stderr).toMatchObject({
        code: 1,
        result: "FAIL",
        rows: [`${row} FAIL`],
      });
      const none = await smoke([tag, row], { row: "none" });
      expect(verdict(none), none.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${row} UNKNOWN`],
      });
    },
    rowLimit("short", "short")
  );

  test(
    "a requested row whose result cannot be read is UNKNOWN, and the run does not pass on the rows left",
    async () => {
      const second = "e2e/smoke.e2e.ts:a second row";
      const damaged = await smoke([tag, row, second], { damage: true });
      expect(verdict(damaged), damaged.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${row} UNKNOWN`, `${second} PASS`],
      });
    },
    rowLimit("short")
  );

  test(
    "a contracts build that fails reads UNKNOWN and starts no stack",
    async () => {
      const unbuilt = await smoke([tag, row], { contracts: 1 });
      expect(verdict(unbuilt), unbuilt.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${row} UNKNOWN`],
      });
      expect(unbuilt.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(unbuilt.contractBuilds).toBe(1);
      expect(unbuilt.harness).toBeUndefined();
    },
    rowLimit("short")
  );

  test(
    "a call without a row, or with a row that names no spec, is refused before any read",
    async () => {
      for (const args of [[tag], [tag, "smoke"], ["--earlier", earlier, tag]]) {
        const refused = await smoke(args);
        expect({ args, code: refused.code, stdout: refused.stdout }).toEqual({
          args,
          code: 2,
          stdout: "",
        });
      }
    },
    rowLimit("short", "short", "short")
  );
});
