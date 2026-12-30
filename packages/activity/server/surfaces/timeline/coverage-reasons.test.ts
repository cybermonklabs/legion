import { expect, test } from "bun:test";
import { apiRoutes } from "../../../shared/routes";
import { markersSchema } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import { createSources } from "../../sources";
import { queries } from "../../sources/queries";
import { storeAnswer } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { migrations, routes } from "./index";

const from = Date.parse("2025-01-01T00:00:00.000Z");
const to = Date.parse("2025-01-01T00:02:00.000Z");
const observedAt = to + 1_000;
const issueKey = "DEMO-1";
const host = "box";
const sessionId = "session";
const missingHost = {
  host: null,
  through: null,
  state: "unknown",
  detail: "No host coverage records.",
  code: "no_coverage_record",
} as const;
const missingUtc = {
  source: "observation UTC",
  host: null,
  through: null,
  state: "unknown",
  detail: expect.stringContaining("clock"),
  code: "utc_unbound",
} as const;

test.each([
  ["neither proof", false, null, true, ["no_coverage_record", "no_coverage_record", "utc_unbound"]],
  ["only host coverage", true, null, true, ["utc_unbound"]],
  ["only a UTC bound", false, 0, true, ["no_coverage_record", "no_coverage_record"]],
  ["both proofs", true, 25, true, []],
  ["both proofs without a visibility checkpoint", true, 25, false, ["no_coverage_record"]],
  [
    "a missing and an unresolved member host",
    "mixed",
    25,
    true,
    ["no_coverage_record", "no_coverage_record"],
  ],
  [
    "legacy host coverage fallback rows",
    "legacy",
    undefined,
    true,
    ["no_coverage_record", "no_coverage_record", "utc_unbound"],
  ],
] as const)(
  "Timeline coverage reasons with %s",
  async (_, hostCoverage, clockBoundMs, hasCheckpoint, codes) => {
    const model = openModel(":memory:", migrations);
    const memberHosts =
      hostCoverage === "mixed"
        ? [host, "missing", "unresolved"]
        : hostCoverage === true
          ? [host]
          : [];
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        if (String(form.get("query")).replaceAll("\r\n", "\n") !== queries.coverage) {
          return new Response("Unexpected fixture query", { status: 400 });
        }
        const rows = memberHosts.map((host) => ({
          host,
          loaded: host === "unresolved" ? null : to,
          classified: to,
          heldSince: null,
          aboveCut: 0,
          invalidations: 0,
        }));
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"));
      },
    });
    const readCoverage = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href }).coverage;
    const sources: Sources = {
      async *issues() {
        yield { key: issueKey, project: "DEMO", title: null, status: null, ancestors: [] };
      },
      async *memberships() {
        for (const host of memberHosts)
          yield {
            issueKey,
            host,
            sessionId,
            title: null,
            role: null,
            startedAt: from,
            endedAt: to,
            evidence: ["title"],
          };
      },
      async *transcriptSpans() {
        for (const host of memberHosts) yield { host, sessionId, from, to };
      },
      async *activity() {},
      async *intervals() {},
      async *markers() {},
      async transcript() {
        return [];
      },
      async issueTimeline() {
        return {
          base: null,
          checkpoint: { visibilityGeneration: "visible", cursor: "first", observedAt },
          replacements: [
            {
              project: "DEMO",
              issueKey,
              version: "first",
              marks: [
                {
                  id: "stage-proof",
                  at: from + 1_000,
                  kind: "stage.started",
                  label: "Stage",
                  href: null,
                },
              ],
            },
          ],
        };
      },
      async coverage(cut, signal, links) {
        if (hostCoverage !== "legacy") return readCoverage(cut, signal, links);
        return [
          {
            source: "transcripts",
            host: null,
            through: null,
            state: "unknown",
            detail: "No host coverage records.",
          },
          {
            source: "intervals",
            host: null,
            through: null,
            state: "unknown",
            detail: "No host coverage records.",
          },
        ];
      },
    };
    if (!hasCheckpoint) delete sources.issueTimeline;

    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: createHandler(routes({ model, sources })),
    });
    try {
      const range = {
        from,
        to,
        observedAt,
        ...(clockBoundMs === undefined ? {} : { clockBoundMs }),
      };
      const { id } = await model.refresh(sources, range, new AbortController().signal);
      if (hostCoverage === "mixed")
        expect(model.db.run("DELETE FROM coverage WHERE host = 'missing'").changes).toBe(2);
      const query = new URLSearchParams({
        root: issueKey,
        issue: issueKey,
        from: "2025-01-01T00:00:00.000Z",
        to: "2025-01-01T00:01:30.000Z",
        generation: id,
      });
      const get = async () => {
        const response = await fetch(new URL(`${apiRoutes.timelineMarkers}?${query}`, server.url), {
          headers: { "Tailscale-User-Login": "operator@example.com" },
        });
        expect(response.status).toBe(200);
        return markersSchema.parse(await response.json());
      };
      const { markers, receipt } = await get();
      expect(receipt.window.to).toBe("2025-01-01T00:01:30.000Z");
      expect(markers.rows.map(({ id }) => id)).toEqual(hasCheckpoint ? ["stage-proof"] : []);
      const visibility = receipt.coverage.find(
        ({ source }) => source === "issue timeline visibility"
      );
      if (hasCheckpoint) {
        expect(visibility).toBeUndefined();
      } else {
        expect(visibility).toMatchObject({
          code: "no_coverage_record",
          through: null,
          state: "unknown",
          detail: expect.stringContaining("certified visibility checkpoint"),
        });
      }
      expect(receipt.coverage.flatMap((row) => ("code" in row ? [row.code] : [])).sort()).toEqual([
        ...codes,
      ]);
      if (memberHosts.length > 0) {
        expect(receipt.coverage).toContainEqual({
          source: "transcripts",
          host,
          state: "complete",
          through: "2025-01-01T00:02:00.000Z",
          detail: null,
        });
      } else {
        expect(receipt.coverage).toContainEqual({ ...missingHost, source: "transcripts" });
        expect(receipt.coverage).toContainEqual({ ...missingHost, source: "intervals" });
      }
      if (hostCoverage === "mixed") {
        for (const source of ["transcripts", "intervals"]) {
          expect(
            receipt.coverage.find((row) => row.host === "missing" && row.source === source)
          ).toMatchObject({
            code: "no_coverage_record",
            state: "unknown",
            through: null,
            detail: expect.stringContaining("No coverage record for this host."),
          });
          const unresolved = receipt.coverage.find(
            (row) => row.host === "unresolved" && row.source === source
          );
          expect(unresolved).toMatchObject({ state: "unknown", through: null });
          expect(unresolved?.code).toBeUndefined();
        }
      }
      if (clockBoundMs == null) {
        expect(receipt.coverage).toContainEqual(missingUtc);
      } else {
        expect(receipt.coverage).toContainEqual({
          source: "observation UTC",
          host: null,
          through: "2025-01-01T00:02:01.000Z",
          state: "complete",
          detail: expect.stringContaining(`${clockBoundMs} ms`),
        });
      }
      if (hostCoverage === true && clockBoundMs === 25 && hasCheckpoint) {
        const laterObservation = observedAt + 60_000;
        const planted = model.db.run(
          "UPDATE coverage SET through = ?, complete_through = ? WHERE source = 'observation UTC'",
          [laterObservation, laterObservation]
        );
        expect(planted.changes).toBe(1);
        const { receipt: older } = await get();
        expect(older.generation).toBe(id);
        expect(older.coverage.filter(({ source }) => source === "observation UTC")).toEqual([
          missingUtc,
        ]);
      }
    } finally {
      model.close();
      server.stop(true);
      store.stop(true);
    }
  }
);
