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
