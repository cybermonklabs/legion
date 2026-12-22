import { afterEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { causeTables } from "../../scripts/inbox-open-causes";

const made: string[] = [];

afterEach(() => {
  for (const directory of made.splice(0)) rmSync(directory, { recursive: true, force: true });
});

interface StoredPress {
  readonly layout: string;
  readonly kind: string;
  readonly sequence: string;
  readonly index: number;
  readonly ms: number | string | null;
  readonly noFigure: unknown;
  readonly outcome: string;
  readonly record: unknown;
}

/** One gate Job's `out/press` directory, laid out as `inbox-open-press.sh` stores it. */
function pressDirectory(
  placement: { side: string; builtCommit: string; runId: string },
  presses: readonly StoredPress[]
): string {
  const directory = mkdtempSync(join(tmpdir(), "inbox-open-causes-"));
  made.push(directory);
  writeFileSync(join(directory, "run.json"), JSON.stringify({ placement }));
  writeFileSync(
    join(directory, "report.json"),
    JSON.stringify({ presses: presses.map(({ record: _record, ...press }) => press) })
  );
  for (const press of presses) {
    mkdirSync(join(directory, press.layout, press.kind), { recursive: true });
    writeFileSync(
      join(directory, press.layout, press.kind, `${press.sequence}-${press.index}.json`),
      JSON.stringify(press.record)
    );
  }
  return directory;
}

function resource(path: string, startTime: number, responseEnd: number, decodedBodySize: number) {
  return { name: `http://127.0.0.1:4100${path}`, startTime, responseEnd, decodedBodySize };
}

/** The cells of each table row, under the heading of its build and sequence. */
function rowsOf(tables: string): Map<string, string[][]> {
  const rows = new Map<string, string[][]>();
  let heading = "";
  for (const line of tables.split("\n")) {
    if (line.startsWith("### ")) {
      heading = line.slice(4);
      rows.set(heading, []);
    } else if (line.startsWith("| ") && !line.startsWith("| Layout") && !line.startsWith("| ---")) {
      rows.get(heading)?.push(line.slice(2, -2).split(" | "));
    }
  }
  return rows;
}

test("a candidate's row reads the open's own request, which the browser starts after the start its mark gives, and counts presses at the bound and without a figure apart", () => {
  const candidate = pressDirectory(
    { side: "candidate", builtCommit: "1ca4ab8c0571289403913d7a", runId: "run-candidate" },
    [
      {
        layout: "desktop",
        kind: "issue-comment",
        sequence: "first",
        index: 1,
        ms: 50,
        noFigure: null,
        outcome: "completed",
        record: {
          inputAt: 1000,
          mark: {
            context: {
              render_source: "element",
              request_route: "/api/v1/comments/{id}",
              request_start_ms: 10,
            },
          },
          resources: [
            resource("/api/v1/me/replies?issue=PRESS-1&limit=200", 1002, 1003, 400),
            resource("/api/v1/comments/earlier", 1004, 1006, 900),
            resource("/api/v1/comments/opened", 1011.2, 1020, 7000),
          ],
        },
      },
      {
        layout: "desktop",
        kind: "issue-comment",
        sequence: "first",
        index: 2,
        ms: 70,
        noFigure: null,
        outcome: "completed",
        record: {
          inputAt: 2000,
          mark: {
            context: {
              render_source: "element",
              request_route: "/api/v1/comments/{id}",
              request_start_ms: 20,
            },
          },
          resources: [resource("/api/v1/comments/opened", 2021.5, 2040, 9000)],
        },
      },
      {
        layout: "desktop",
        kind: "issue-comment",
        sequence: "first",
        index: 3,
        ms: "over the bound",
        noFigure: null,
        outcome: "bound",
        record: { inputAt: 3000, resources: [] },
      },
      {
        layout: "desktop",
        kind: "decision",
        sequence: "first",
        index: 1,
        ms: null,
        noFigure: { reason: "the build cannot complete this kind" },
        outcome: "completed",
        record: { inputAt: 4000, resources: [] },
      },
    ]
  );

  const rows = rowsOf(causeTables([candidate]));

  expect(rows.get("candidate at `1ca4ab8c0571`, first presses")).toEqual([
    ["desktop", "decision", "0", "0", "1", "0", "0", "-", "-", "-", "-", "-", "-"],
    [
      "desktop",
      "issue-comment",
      "2",
      "1",
      "0",
      "2",
      "0",
      "16",
      "14",
      "8000",
      "30",
      "60",
      "element",
    ],
  ]);
});

test("a candidate's own read that the browser starts just before the start its mark gives is still the press's own read", () => {
  const candidate = pressDirectory(
    { side: "candidate", builtCommit: "1ca4ab8c0571289403913d7a", runId: "run-candidate" },
    [
      {
        layout: "phone",
        kind: "issue-message",
        sequence: "first",
        index: 1,
        ms: 60,
        noFigure: null,
        outcome: "completed",
        record: {
          inputAt: 1000,
          mark: {
            context: {
              render_source: "element",
              request_route: "/api/v1/issues/{key}/messages/{id}",
              request_start_ms: 10,
            },
          },
          resources: [resource("/api/v1/issues/PRESS-1/messages/m1", 1009.5, 1015, 6777)],
        },
      },
    ]
  );

  const rows = rowsOf(causeTables([candidate]));

  expect(rows.get("candidate at `1ca4ab8c0571`, first presses")).toEqual([
    ["phone", "issue-message", "1", "0", "0", "1", "0", "10", "6", "6777", "45", "60", "element"],
  ]);
});

test("a base's row, whose mark gives no request start, reads the one request on the mark's route after the press", () => {
  const base = pressDirectory(
    { side: "base", builtCommit: "64a377ca414d9c62", runId: "run-base" },
    [
      {
        layout: "phone",
        kind: "issue-comment",
        sequence: "repeated",
        index: 1,
        ms: 90,
        noFigure: null,
        outcome: "completed",
        record: {
          inputAt: 500,
          mark: {
            context: {
              render_source: "frame_bound",
              request_route: "/api/v1/issues/{key}/comments",
            },
          },
          resources: [
            resource("/api/v1/issues/PRESS-1/comments", 480, 495, 1),
            resource("/api/v1/issues/PRESS-1/comments/elsewhere", 510, 515, 2),
            resource("/api/v1/issues/PRESS-1/comments/elsewhere", 600, 650, 3),
            resource("/api/v1/issues/PRESS-1/comments", 530, 560, 50000),
          ],
        },
      },
    ]
  );

  const rows = rowsOf(causeTables([base]));

  expect(rows.get("base at `64a377ca414d`, repeated presses")).toEqual([
    [
      "phone",
      "issue-comment",
      "1",
      "0",
      "0",
      "1",
      "0",
      "30",
      "30",
      "50000",
      "30",
      "90",
      "frame_bound",
    ],
  ]);
});

test("a press where two requests could each be the open's own read is counted apart and left out of the medians, on either build", () => {
  const open = (index: number, inputAt: number, start: number | undefined, starts: number[]) => ({
    layout: "desktop",
    kind: "issue-comment",
    sequence: "first",
    index,
    ms: 40 + index * 10,
    noFigure: null,
    outcome: "completed",
    record: {
      inputAt,
      mark: {
        context: {
          render_source: "element",
          request_route: "/api/v1/comments/{id}",
          ...(start === undefined ? {} : { request_start_ms: start }),
        },
      },
      resources: starts.map((at) => resource(`/api/v1/comments/c${at}`, at, at + 10, 100 + at)),
    },
  });
  const candidate = pressDirectory(
    { side: "candidate", builtCommit: "1ca4ab8c0571289403913d7a", runId: "run-candidate" },
    [open(1, 1000, 10, [1010.5, 1012]), open(2, 2000, 10, [2011, 2030])]
  );
  const base = pressDirectory(
    { side: "base", builtCommit: "64a377ca414d9c62", runId: "run-base" },
    [open(1, 1000, undefined, [1020, 1040]), open(2, 2000, undefined, [2020])]
  );

  const rows = rowsOf(causeTables([candidate, base]));

  expect(rows.get("candidate at `1ca4ab8c0571`, first presses")).toEqual([
    [
      "desktop",
      "issue-comment",
      "2",
      "0",
      "0",
      "1",
      "1",
      "11",
      "10",
      "2111",
      "39",
      "55",
      "element",
    ],
  ]);
  expect(rows.get("base at `64a377ca414d`, first presses")).toEqual([
    [
      "desktop",
      "issue-comment",
      "2",
      "0",
      "0",
      "1",
      "1",
      "20",
      "10",
      "2120",
      "30",
      "55",
      "element",
    ],
  ]);
});

test("a frame estimate is a missing observation whether its support is supported, unknown, absent, `false` or a word the page never writes, and an unsupported estimate only when it is `unsupported`", () => {
  const press = (kind: string, index: number, context: Record<string, unknown>) => ({
    layout: "desktop",
    kind,
    sequence: "first",
    index,
    ms: 300,
    noFigure: null,
    outcome: "completed",
    record: { inputAt: 1000 * index, mark: { context }, resources: [] },
  });
  const estimate = { render_source: "frame_bound", render_bound_ms: 16 };
  const base = pressDirectory(
    { side: "base", builtCommit: "64a377ca414d9c62", runId: "run-base" },
    [
      press("spec-comment", 1, { ...estimate, element_timing: "supported" }),
      press("spec-comment", 2, estimate),
      press("spec-comment", 3, { ...estimate, element_timing: false }),
      press("spec-comment", 4, { ...estimate, element_timing: "bogus" }),
      press("spec-comment", 5, { ...estimate, element_timing: "unsupported" }),
      press("spec-comment", 6, { render_source: "element", element_timing: "supported" }),
      press("issue-comment", 1, { render_source: "element", element_timing: "supported" }),
      press("spec-comment", 7, { ...estimate, element_timing: "unknown" }),
    ]
  );

  const rows = rowsOf(causeTables([base]));

  expect(rows.get("base at `64a377ca414d`, frame estimates by support, first presses")).toEqual([
    ["desktop", "spec-comment", "6", "1", "1", "1", "2", "1", "5", "1"],
  ]);
});

interface StoredProfilePress {
  readonly attribution: Record<string, unknown> & {
    readonly layout: string;
    readonly kind: string;
    readonly sequence: string;
    readonly index: number;
  };
  readonly record: unknown;
  readonly access: readonly string[];
}

/** One profile Job's `out/press` directory: its report's attribution, its server log and each
 *  press's record. */
function profileDirectory(
  placement: { side: string; builtCommit: string; runId: string },
  presses: readonly StoredProfilePress[]
): string {
  const directory = mkdtempSync(join(tmpdir(), "inbox-open-causes-"));
  made.push(directory);
  writeFileSync(join(directory, "run.json"), JSON.stringify({ mode: "profile", placement }));
  writeFileSync(
    join(directory, "report.json"),
    JSON.stringify({ attribution: presses.map((press) => press.attribution), presses: [] })
  );
  writeFileSync(
    join(directory, "server.log"),
    `${presses.flatMap((press) => press.access).join("\n")}\n`
  );
  for (const { attribution, record } of presses) {
    mkdirSync(join(directory, attribution.layout, attribution.kind), { recursive: true });
    writeFileSync(
      join(
        directory,
        attribution.layout,
        attribution.kind,
        `${attribution.sequence}-${attribution.index}.json`
      ),
      JSON.stringify(record)
    );
  }
  return directory;
}

function accessLine(fields: Record<string, string | number>): string {
  return `time=${fields.time} level=INFO msg="dispatch: request" method=GET ${Object.entries(fields)
    .filter(([name]) => name !== "time")
    .map(([name, value]) => `${name}=${value}`)
    .join(" ")}`;
}

/** A copy of three presses of the base's profile run `20261217T092047Z-67cc136db84b-ba7a`: desktop
 *  spec-comment first presses 1 to 3, with their own read's access lines. */
function baseSpecCommentPress(
  index: number,
  parts: Record<string, number>,
  read: { start: number; end: number; decoded: number; wire: number; timingId: string },
  line: { time: string; elapsed: number; db: number; calls: number; wait: number },
  input: { at: number; clicked: number }
): StoredProfilePress {
  const url = "http://127.0.0.1:42811/api/v1/issues/PRESS-1/comments";
  const userAgent = `inbox-open-press/desktop/spec-comment/first/${index}`;
  return {
    access: [
      accessLine({
        time: line.time,
        route: "/api/v1/issues/{key}/comments",
        path: "/api/v1/issues/PRESS-1/comments",
        user_agent: userAgent,
        status: 200,
        elapsed_ms: line.elapsed,
        bytes: read.wire,
        db_ms: line.db,
        db_calls: line.calls,
        db_wait_ms: line.wait,
        request_id: read.timingId,
      }),
    ],
    attribution: {
      index,
      kind: "spec-comment",
      layout: "desktop",
      ownRead: "/api/v1/issues/PRESS-1/comments",
      reads: [],
      sequence: "first",
      ...parts,
    },
    record: {
      clickedAt: input.clicked,
      inputAt: input.at,
      prePress: [],
      resources: [
        {
          decodedBodySize: read.decoded,
          encodedBodySize: read.wire,
          name: url,
          responseEnd: read.end,
          startTime: read.start,
        },
      ],
      responses: [{ timingId: read.timingId, url }],
      userAgent,
    },
  };
}

test("a profile run's row gives each attribution part of the report, the own read's database wait and wire bytes, as medians by the report's rank", () => {
  const base = profileDirectory(
    {
      side: "base",
      builtCommit: "67cc136db84bf77fe1e1",
      runId: "20261217T092047Z-67cc136db84b-ba7a",
    },
    [
      baseSpecCommentPress(
        1,
        {
          answeredBytes: 50703969,
          beforeRequestMs: 490.30000000074506,
          bodyReadMs: 131.30000000074506,
          dbCalls: 7,
          dbMs: 4,
          drawMs: 38.5,
          nativeMs: 750.4000000022352,
          networkMs: -1.1000000014901161,
          parseMs: 53,
          pressMs: 742.3000000007451,
          requestMs: 11.899999998509884,
          serverMs: 13,
          transferMs: 119.40000000223517,
        },
        {
          decoded: 50703969,
          end: 4675.199999999255,
          start: 4543.89999999851,
          timingId: "24b722a4-0d21-4136-9000-fc6be043ba90",
          wire: 9817848,
        },
        { calls: 7, db: 4, elapsed: 13, time: "2026-12-17T09:26:02.425Z", wait: 5 },
        { at: 4053.599999997765, clicked: 1797499561892 }
      ),
      baseSpecCommentPress(
        2,
        {
          answeredBytes: 50704597,
          beforeRequestMs: 476.30000000074506,
          bodyReadMs: 117.29999999701977,
          dbCalls: 8,
          dbMs: 2,
          drawMs: 43.80000000074506,
          nativeMs: 715.1000000014901,
          networkMs: 0.09999999776482582,
          parseMs: 57.30000000074506,
          pressMs: 716,
          requestMs: 10.099999997764826,
          serverMs: 10,
          transferMs: 103.60000000149012,
        },
        {
          decoded: 50704597,
          end: 4694.89999999851,
          start: 4581.199999999255,
          timingId: "95148229-347c-4703-8204-94ba34be0e0f",
          wire: 9817899,
        },
        { calls: 8, db: 2, elapsed: 10, time: "2026-12-17T09:26:17.891Z", wait: 0 },
        { at: 4104.89999999851, clicked: 1797499577364 }
      ),
      baseSpecCommentPress(
        3,
        {
          answeredBytes: 50705225,
          beforeRequestMs: 405.8999999985099,
          bodyReadMs: 116.90000000223517,
          dbCalls: 7,
          dbMs: 1,
          drawMs: 32.099999997764826,
          nativeMs: 621.6000000014901,
          networkMs: -0.3999999985098839,
          parseMs: 45.5,
          pressMs: 625.3999999985099,
          requestMs: 9.600000001490116,
          serverMs: 10,
          transferMs: 92.39999999850988,
        },
        {
          decoded: 50705225,
          end: 4590.29999999702,
          start: 4488.29999999702,
          timingId: "95f6e1b9-12be-4125-9790-6a27fa58e015",
          wire: 9817950,
        },
        { calls: 7, db: 1, elapsed: 10, time: "2026-12-17T09:26:27.185Z", wait: 2 },
        { at: 4082.39999999851, clicked: 1797499586744 }
      ),
    ]
  );

  const rows = rowsOf(causeTables([base]));

  expect(rows.get("base at `67cc136db84b`, profile parts, first presses")).toEqual([
    [
      "desktop",
      "spec-comment",
      "3",
      "716",
      "715 (3)",
      "`/api/v1/issues/{key}/comments`",
      "476",
      "10",
      "10",
      "2",
      "7",
      "2",
      "0",
      "104",
      "117",
      "53",
      "39",
      "50704597",
      "9817899",
    ],
  ]);
  expect(
    rows.has("base at `67cc136db84b`, profile reads of the kinds with no own read, first presses")
  ).toBe(false);
});

test("a profile cell none of whose presses has an own read gets one row per read its presses waited on, by the route of its access line", () => {
  const clicked = Date.parse("2026-12-17T09:26:40.000Z");
  const origin = "http://127.0.0.1:36907";
  const readiness =
    "/api/v2/artifacts/a1/blocks/press-first/readiness?schema_creatable=16&schema_version=18";
  const userAgent = "inbox-open-press/desktop/decision/first/1";
  const candidate = profileDirectory(
    {
      side: "candidate",
      builtCommit: "d2cef9db9d36f35273ee",
      runId: "20261217T092014Z-d2cef9db9d36-9c39",
    },
    [
      {
        access: [
          accessLine({
            time: "2026-12-17T09:26:40.040Z",
            route: "/api/v1/issues/{key}",
            path: "/api/v1/issues/PRESS-1",
            user_agent: userAgent,
            status: 200,
            elapsed_ms: 11,
            db_wait_ms: 0,
          }),
          accessLine({
            time: "2026-12-17T09:26:40.036Z",
            route: "/api/v2/artifacts/{id}/blocks/{block_id}/readiness",
            path: "/api/v2/artifacts/a1/blocks/press-first/readiness",
            user_agent: userAgent,
            status: 200,
            elapsed_ms: 6,
            db_wait_ms: 1,
          }),
        ],
        attribution: {
          answeredBytes: null,
          beforeRequestMs: 92.4,
          bodyReadMs: null,
          dbCalls: null,
          dbMs: null,
          drawMs: null,
          index: 1,
          kind: "decision",
          layout: "desktop",
          nativeMs: 90.1,
          networkMs: null,
          ownRead: null,
          parseMs: null,
          pressMs: 92.4,
          reads: [
            { bytes: 11385, endMs: 44, path: "/api/v1/issues/PRESS-1", serverMs: 11, startMs: 31 },
            { bytes: 1058, endMs: 38, path: readiness, serverMs: 6, startMs: 30 },
          ],
          requestMs: null,
          sequence: "first",
          serverMs: null,
          transferMs: null,
        },
        record: {
          clickedAt: clicked,
          inputAt: 4000,
          prePress: [],
          resources: [
            {
              decodedBodySize: 11385,
              encodedBodySize: 2096,
              name: `${origin}/api/v1/issues/PRESS-1`,
              responseEnd: 4044,
              startTime: 4031,
            },
            {
              decodedBodySize: 1058,
              encodedBodySize: 499,
              name: `${origin}${readiness}`,
              responseEnd: 4038,
              startTime: 4030,
            },
          ],
          responses: [
            { timingId: null, url: `${origin}/api/v1/issues/PRESS-1` },
            { timingId: null, url: `${origin}${readiness}` },
          ],
          userAgent,
        },
      },
    ]
  );

  const rows = rowsOf(causeTables([candidate]));

  expect(rows.get("candidate at `d2cef9db9d36`, profile parts, first presses")).toEqual([
    ["desktop", "decision", "1", "92", "90 (1)", "none", "92", ...Array(12).fill("-")],
  ]);
  expect(
    rows.get(
      "candidate at `d2cef9db9d36`, profile reads of the kinds with no own read, first presses"
    )
  ).toEqual([
    ["desktop", "decision", "`/api/v1/issues/{key}`", "1", "31", "44", "11385", "2096", "11", "0"],
    [
      "desktop",
      "decision",
      "`/api/v2/artifacts/{id}/blocks/{block_id}/readiness`",
      "1",
      "30",
      "38",
      "1058",
      "499",
      "6",
      "1",
    ],
  ]);
});

test("an access line with no database wait or elapsed time gives no figure of it, never 0", () => {
  const clicked = Date.parse("2026-12-17T09:26:40.000Z");
  const origin = "http://127.0.0.1:36907";
  const userAgent = "inbox-open-press/desktop/decision/first/1";
  const candidate = profileDirectory(
    {
      side: "candidate",
      builtCommit: "d2cef9db9d36f35273ee",
      runId: "20261217T092014Z-d2cef9db9d36-9c39",
    },
    [
      {
        access: [
          accessLine({
            time: "2026-12-17T09:26:40.040Z",
            route: "/api/v1/issues/{key}",
            path: "/api/v1/issues/PRESS-1",
            user_agent: userAgent,
            status: 200,
          }),
        ],
        attribution: {
          answeredBytes: null,
          beforeRequestMs: 92.4,
          bodyReadMs: null,
          dbCalls: null,
          dbMs: null,
          drawMs: null,
          index: 1,
          kind: "decision",
          layout: "desktop",
          nativeMs: 90.1,
          networkMs: null,
          ownRead: null,
          parseMs: null,
          pressMs: 92.4,
          reads: [
            {
              bytes: 11385,
              endMs: 44,
              path: "/api/v1/issues/PRESS-1",
              serverMs: null,
              startMs: 31,
            },
          ],
          requestMs: null,
          sequence: "first",
          serverMs: null,
          transferMs: null,
        },
        record: {
          clickedAt: clicked,
          inputAt: 4000,
          prePress: [],
          resources: [
            {
              decodedBodySize: 11385,
              encodedBodySize: 2096,
              name: `${origin}/api/v1/issues/PRESS-1`,
              responseEnd: 4044,
              startTime: 4031,
            },
          ],
          responses: [{ timingId: null, url: `${origin}/api/v1/issues/PRESS-1` }],
          userAgent,
        },
      },
    ]
  );

  expect(
    rowsOf(causeTables([candidate])).get(
      "candidate at `d2cef9db9d36`, profile reads of the kinds with no own read, first presses"
    )
  ).toEqual([
    ["desktop", "decision", "`/api/v1/issues/{key}`", "1", "31", "44", "11385", "2096", "-", "-"],
  ]);
});
