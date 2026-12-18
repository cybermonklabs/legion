/** The row identity (e2e/tools/row-identity.ts) and the row diff (e2e/tools/row-diff.ts).
 *
 *  The two reports under fixtures/row-diff are cut from run 50040966273's merged blob reports
 *  (`e2e_full_shard_11` and `e2e_full_shard_101`): `base.json` holds ten rows of three files, one
 *  of them in a describe block, in chromium, iphone and stub. `head.json` is the same report after
 *  a change that dropped four pipeline rows and added one stubbed row in `pipeline.stub.e2e.ts`.
 *  `row-map.md` is a row map in the shape `bun e2e/tools/row-map.ts` prints it. */
import { afterAll, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import type { RowMove } from "../row-moves";
import { diffRows, movedTableOf } from "../tools/row-diff";
import {
  caseOf,
  parseRowIdentity,
  type ReportRow,
  reportRows,
  rowIdentity,
  specPath,
} from "../tools/row-identity";

const fixtures = fileURLToPath(new URL("./fixtures/row-diff/", import.meta.url));
const packageDirectory = fileURLToPath(new URL("../../", import.meta.url));
const tool = fileURLToPath(new URL("../tools/row-diff.ts", import.meta.url));

const read = (name: string): unknown => JSON.parse(readFileSync(join(fixtures, name), "utf8"));
const base = reportRows(read("base.json"));
const head = reportRows(read("head.json"));
const rowMap = readFileSync(join(fixtures, "row-map.md"), "utf8");
const stubProjects = {
  stub: { takes: ["chromium"] },
  "stub-phone": { takes: ["iphone"] },
  "stub-layout": { takes: ["chromium"] },
  "stub-webkit": { takes: ["webkit"] },
};

const pipeline = (title: string, project = "chromium"): string =>
  rowIdentity({ spec: "e2e/pipeline.e2e.ts", titlePath: [title], project });
const railEntry = pipeline("the Pipeline rail entry opens the page");
const noStaging = pipeline("a pipeline with no staging end-to-end gate omits its card");
const pipelineApi = pipeline("the pipeline API gives an agent the same numbers");
const stageTiming = pipeline(
  "the Pipeline page shows each stage's timing and the failing jobs @pr"
);
const phoneColumn = pipeline(
  "the Pipeline page stacks its cards in one column on a phone @phone @phone-only",
  "iphone"
);
const stubStageTiming = rowIdentity({
  spec: "e2e/pipeline.stub.e2e.ts",
  titlePath: ["the Pipeline page shows each stage's timing and the failing jobs @pr"],
  project: "stub",
});

/** The moves the head's change would record: one row to a Go test, one deleted, one to the
 *  stubbed layer, and one to a DOM test that the head still runs on the real stack. */
const moves: Readonly<Record<string, RowMove>> = {
  [pipelineApi]: { kind: "go", test: "TestPipelineAPIGivesTheSameNumbers" },
  [phoneColumn]: {
    kind: "deleted",
    defectClass: "a card wider than the phone's screen",
    caughtBy: rowIdentity({
      spec: "e2e/polish.e2e.ts",
      titlePath: ["the project board's columns stay inside the screen @phone @phone-only"],
      project: "iphone",
    }),
  },
  [stageTiming]: { kind: "stub", to: stubStageTiming, project: "stub" },
  [railEntry]: { kind: "dom", test: "web/src/features/pipeline/rail.test.tsx › opens the page" },
};

function runTool(...args: string[]): { code: number; out: string } {
  const run = Bun.spawnSync([process.execPath, tool, ...args], {
    cwd: packageDirectory,
    stderr: "pipe",
    stdout: "pipe",
  });
  return { code: run.exitCode ?? -1, out: `${run.stdout.toString()}${run.stderr.toString()}` };
}

describe("a row's identity", () => {
  test("a report's rows carry the spec path from packages/dispatch, the titles, the project and an empty case", () => {
    const ids = base.map((row) => row.identity);
    expect(ids).toHaveLength(10);
    expect(ids).toContain(
      "e2e/keyboard-inbox.stub.e2e.ts › inbox selection › keys still work with a pointer-ticked checkbox holding focus @pr › stub › "
    );
    expect(ids).toContain(
      `${"e2e/pipeline.e2e.ts › the Pipeline rail entry opens the page"} › chromium › `
    );
    expect(new Set(ids).size).toBe(ids.length);
  });

  test("a row's results keep each attempt's status, time, retry, start and worker", () => {
    const row = base.find((candidate) => candidate.identity === railEntry) as ReportRow;
    expect(row.status).toBe("expected");
    expect(row.line).toBe(8);
    expect(row.results).toHaveLength(1);
    const [result] = row.results;
    expect(result.status).toBe("passed");
    expect(result.retry).toBe(0);
    expect(result.duration).toBeGreaterThan(0);
    expect(result.startTime).toMatch(/^2026-12-17T/);
    expect(result.workerIndex).toBeGreaterThanOrEqual(0);
    expect(result.parallelIndex).toBeGreaterThanOrEqual(0);
  });

  test("an identity parses back into its parts, with or without the space after an empty case", () => {
    const id = rowIdentity({
      spec: "e2e/keyboard-inbox.stub.e2e.ts",
      titlePath: ["inbox selection", "keys still work"],
      project: "stub-phone",
      case: "390",
    });
    expect(id).toBe(
      "e2e/keyboard-inbox.stub.e2e.ts › inbox selection › keys still work › stub-phone › 390"
    );
    expect(parseRowIdentity(id)).toEqual({
      spec: "e2e/keyboard-inbox.stub.e2e.ts",
      titlePath: ["inbox selection", "keys still work"],
      project: "stub-phone",
      case: "390",
    });
    expect(parseRowIdentity(railEntry).case).toBe("");
    expect(parseRowIdentity(railEntry.trimEnd())).toEqual(parseRowIdentity(railEntry));
    expect(() => parseRowIdentity("e2e/pipeline.e2e.ts › chromium")).toThrow(/four parts/);
  });

  // task-form.e2e.ts puts its rows in describes with no title; Playwright's titlePath() and main's
  // row readers leave such a describe out, so a report row's identity must too.
  test("a describe with no title adds nothing to a row's identity", () => {
    const rows = reportRows({
      config: { rootDir: "/w/legion/packages/dispatch/e2e" },
      suites: [
        {
          file: "task-form.e2e.ts",
          suites: [
            {
              file: "task-form.e2e.ts",
              specs: [
                {
                  file: "task-form.e2e.ts",
                  line: 3,
                  tests: [{ projectName: "chromium", results: [], status: "expected" }],
                  title: "saves the form",
                },
              ],
              suites: [
                {
                  file: "task-form.e2e.ts",
                  specs: [
                    {
                      file: "task-form.e2e.ts",
                      line: 9,
                      tests: [{ projectName: "chromium", results: [], status: "expected" }],
                      title: "keeps the draft",
                    },
                  ],
                  title: "drafts",
                },
              ],
              title: "",
            },
          ],
          title: "task-form.e2e.ts",
        },
      ],
    });
    expect(rows.map((row) => row.identity)).toEqual([
      "e2e/task-form.e2e.ts › saves the form › chromium › ",
      "e2e/task-form.e2e.ts › drafts › keeps the draft › chromium › ",
    ]);
  });

  test("a spec path is the report file under its root, from packages/dispatch", () => {
    expect(specPath("/__w/legion/legion/packages/dispatch/e2e", "pipeline.e2e.ts")).toBe(
      "e2e/pipeline.e2e.ts"
    );
    expect(specPath("/home/a/src/legion/packages/dispatch/e2e/", "stub/x.stub.e2e.ts")).toBe(
      "e2e/stub/x.stub.e2e.ts"
    );
    expect(() => specPath("/somewhere/else", "pipeline.e2e.ts")).toThrow(/\/somewhere\/else/);
  });

  test("the case is the description of the row's case annotation", () => {
    expect(caseOf(undefined)).toBe("");
    expect(caseOf([{ type: "issue", description: "INFRA-1" }])).toBe("");
    expect(caseOf([{ type: "case", description: "390 px" }])).toBe("390 px");
  });

  test("a part that holds the separator, or a report with no root, is refused", () => {
    expect(() => rowIdentity({ spec: "e2e/a.e2e.ts", titlePath: ["t"], project: "a › b" })).toThrow(
      /project/
    );
    expect(() => rowIdentity({ spec: "e2e/a.e2e.ts", titlePath: [], project: "chromium" })).toThrow(
      /title/
    );
    expect(() => reportRows({ suites: [] })).toThrow(/rootDir/);
  });
});

describe("the row diff", () => {
  const movedTable = movedTableOf(rowMap);

  test("the moved table is the row map's first table, with escaped bars read back", () => {
    expect(movedTable).toHaveLength(5);
    expect(movedTable).toContainEqual({
      spec: "e2e/keyboard-inbox.stub.e2e.ts",
      title: "inbox selection › keys still work with a pointer-ticked checkbox holding focus @pr",
    });
  });

  test("a report against itself loses nothing", () => {
    const diff = diffRows({ base, head: base, moves: {}, movedTable, stubProjects });
    expect(diff.lost).toEqual([]);
    expect(diff.stillReal).toEqual([]);
    expect(diff.kept).toBe(10);
  });

  test("a row gone with no entry is lost, and a moved row the head still runs is named", () => {
    const diff = diffRows({ base, head, moves, movedTable, stubProjects });
    expect(diff.lost).toEqual([
      { id: noStaging, why: "absent at the head, with no move or deletion entry" },
    ]);
    expect(diff.stillReal).toEqual([
      {
        id: railEntry,
        why: "e2e/row-moves.ts moves it to a DOM test, and the head runs it in chromium",
      },
    ]);
    expect(diff.moved).toBe(2);
    expect(diff.deleted).toBe(1);
  });

  // A hand-written key often loses the space after an empty case: read verbatim it would match no
  // row, and a moved row the head still runs on the real stack would pass unread.
  test("a row-moves key without the space after its empty case names its row all the same", () => {
    const spelled = diffRows({ base, head, moves, movedTable, stubProjects });
    const trimmed = diffRows({
      base,
      head,
      moves: Object.fromEntries(
        Object.entries(moves).map(([key, move]) => [
          key.trimEnd(),
          move.kind === "stub" ? { ...move, to: move.to.trimEnd() } : move,
        ])
      ),
      movedTable,
      stubProjects,
    });
    expect(trimmed).toEqual(spelled);
    expect(trimmed.stillReal.map((row) => row.id)).toEqual([railEntry]);
  });

  // A key that lost its title's " @pr" names no row: the change's own key must name a base row,
  // while a key the base already carried may name a row older than both runs.
  test("a key the change adds must name a base row; a key carried from the base need not", () => {
    const typo = pipeline("the Pipeline page shows each stage's timing and the failing jobs");
    const added = { ...moves, [typo]: { kind: "go" as const, test: "TestTiming" } };
    expect(() =>
      diffRows({ base, baseMoves: moves, head, moves: added, movedTable, stubProjects })
    ).toThrow(`UNKNOWN: e2e/row-moves.ts adds 1 key that names no row of the base report`);
    const carried = diffRows({
      base,
      baseMoves: added,
      head,
      moves: added,
      movedTable,
      stubProjects,
    });
    expect(carried.unmatchedMoves).toEqual([typo]);
  });

  test("a row-moves key that is no row identity, or two keys of one row, are refused", () => {
    expect(() =>
      diffRows({
        base,
        head,
        moves: { "e2e/pipeline.e2e.ts › chromium": { kind: "go", test: "TestX" } },
        movedTable,
        stubProjects,
      })
    ).toThrow(/a row identity has four parts/);
    expect(() =>
      diffRows({
        base,
        head,
        moves: {
          [pipelineApi]: { kind: "go", test: "TestX" },
          [pipelineApi.trimEnd()]: { kind: "go", test: "TestY" },
        },
        movedTable,
        stubProjects,
      })
    ).toThrow(/names .* twice/);
  });

  test("with no entries at all, every row the head dropped is lost", () => {
    const diff = diffRows({ base, head, moves: {}, movedTable, stubProjects });
    expect(diff.lost.map((row) => row.id).sort()).toEqual(
      [noStaging, pipelineApi, phoneColumn, stageTiming].sort()
    );
  });

  test("a stubbed move whose new row the head does not run is lost", () => {
    const elsewhere = rowIdentity({
      spec: "e2e/pipeline.stub.e2e.ts",
      titlePath: ["a row nobody wrote"],
      project: "stub",
    });
    const diff = diffRows({
      base,
      head,
      moves: { ...moves, [stageTiming]: { kind: "stub", to: elsewhere, project: "stub" } },
      movedTable,
      stubProjects,
    });
    expect(diff.lost).toContainEqual({
      id: stageTiming,
      why: `e2e/row-moves.ts moves it to ${elsewhere}, which the head does not run`,
    });
  });

  test("a stubbed move whose project disagrees with its new row is refused", () => {
    expect(() =>
      diffRows({
        base,
        head,
        moves: { [stageTiming]: { kind: "stub", to: stubStageTiming, project: "stub-phone" } },
        movedTable,
        stubProjects,
      })
    ).toThrow(/stub-phone/);
  });

  test("a stubbed move to a project of another engine is refused, naming the row's twin", () => {
    const webkitRow = pipeline("the stage list scrolls under the pointer @webkit", "webkit");
    const toStub = rowIdentity({
      spec: "e2e/pipeline.stub.e2e.ts",
      titlePath: ["the stage list scrolls under the pointer @webkit @pr"],
      project: "stub",
    });
    expect(() =>
      diffRows({
        base,
        head,
        moves: { [webkitRow]: { kind: "stub", to: toStub, project: "stub" } },
        movedTable,
        stubProjects,
      })
    ).toThrow(/a webkit row, to stub, which runs another engine or device: move it to stub-webkit/);
    const toTwin = rowIdentity({ ...parseRowIdentity(toStub), project: "stub-webkit" });
    expect(() =>
      diffRows({
        base,
        head,
        moves: { [webkitRow]: { kind: "stub", to: toTwin, project: "stub-webkit" } },
        movedTable,
        stubProjects,
      })
    ).not.toThrow();
  });

  test("a row of the moved table that the head runs on the real stack is named", () => {
    const realCopy = head.map((row) =>
      row.identity === stubStageTiming
        ? {
            ...row,
            identity: rowIdentity({ ...row.parts, project: "chromium" }),
            parts: { ...row.parts, project: "chromium" },
          }
        : row
    );
    const diff = diffRows({ base, head: realCopy, moves, movedTable, stubProjects });
    expect(diff.stillReal).toContainEqual({
      id: rowIdentity({ ...parseRowIdentity(stubStageTiming), project: "chromium" }),
      why: "the row map's moved table names it, and the head runs it in chromium",
    });
  });

  test("a row the base ran and the head only lists as skipped is lost", () => {
    const skipped = head.map((row) =>
      row.identity === railEntry
        ? {
            ...row,
            status: "skipped",
            results: row.results.map((result) => ({ ...result, status: "skipped" })),
          }
        : row
    );
    const diff = diffRows({ base, head: skipped, moves: {}, movedTable, stubProjects });
    expect(diff.lost).toContainEqual({
      id: railEntry,
      why: "the base ran it, and the head skips it",
    });
  });
});

describe("the command", () => {
  const scratch = mkdtempSync(join(tmpdir(), "row-diff-"));
  const empty = join(scratch, "empty.json");
  writeFileSync(
    empty,
    JSON.stringify({ config: { rootDir: "/x/packages/dispatch/e2e" }, suites: [] })
  );
  const noMoves = join(scratch, "no-moves.md");
  writeFileSync(noMoves, "# The row map\n\n## The rows that moved\n\nNone.\n");
  const map = join(fixtures, "row-map.md");

  test("exits 0 for a report against itself", () => {
    const run = runTool(
      "--base",
      join(fixtures, "base.json"),
      "--head",
      join(fixtures, "base.json"),
      "--row-map",
      map
    );
    expect(run.out).toContain("10 base rows, 10 head rows: 10 kept, 0 moved, 0 deleted, 0 lost");
    expect(run.code).toBe(0);
  });

  test("exits 1 and names each row the head lost, reading the committed row moves", () => {
    const run = runTool(
      "--base",
      join(fixtures, "base.json"),
      "--head",
      join(fixtures, "head.json"),
      "--row-map",
      map
    );
    for (const id of [noStaging, pipelineApi, phoneColumn, stageTiming])
      expect(run.out).toContain(id);
    expect(run.code).toBe(1);
  });

  test("a head report with no rows prints UNKNOWN and does not pass", () => {
    const run = runTool("--base", join(fixtures, "base.json"), "--head", empty, "--row-map", map);
    expect(run.out).toContain(`UNKNOWN: the head report ${empty} holds no row`);
    expect(run.code).toBe(2);
  });

  test("a base report that cannot be read prints UNKNOWN and does not pass", () => {
    const missing = join(scratch, "missing.json");
    const run = runTool("--base", missing, "--head", join(fixtures, "head.json"), "--row-map", map);
    expect(run.out).toContain(`UNKNOWN: could not read the base report ${missing}`);
    expect(run.code).toBe(2);
  });

  test("a row map whose moved table names no row prints UNKNOWN and does not pass", () => {
    const run = runTool(
      "--base",
      join(fixtures, "base.json"),
      "--head",
      join(fixtures, "head.json"),
      "--row-map",
      noMoves
    );
    expect(run.out).toContain("UNKNOWN: the row map's moved table names no row");
    expect(run.code).toBe(2);
  });

  test("a missing flag prints the usage and exits 2", () => {
    const run = runTool("--base", join(fixtures, "base.json"));
    expect(run.out).toContain("usage: bun e2e/tools/row-diff.ts");
    expect(run.code).toBe(2);
  });

  afterAll(() => rmSync(scratch, { force: true, recursive: true }));
});
