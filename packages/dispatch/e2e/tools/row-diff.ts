/** `bun e2e/tools/row-diff.ts --base <report.json> --head <report.json> [--row-map <row-map.md>]
 *  [--base-commit <sha>]`:
 *  no browser row is lost between two runs of the suite.
 *
 *  - `--base`: the merged Playwright JSON report of the run before the change (`bunx playwright
 *    merge-reports --reporter=json`), often of other targets than the head's: rows are named by
 *    `e2e/tools/row-identity.ts`, which names no target.
 *  - `--head`: the merged report of the run at the head.
 *  - `--row-map`: a row map `bun e2e/tools/row-map.ts` already printed. Without it the tool runs
 *    `bun e2e/tools/row-map.ts` in this checkout, which lists the suite with Playwright, and reads
 *    the map's first table, the rows that moved to the stubbed layer.
 *
 *  Run it from `packages/dispatch`, in the checkout of the head, since `e2e/row-moves.ts` and the
 *  row map are read from that checkout.
 *
 *  It fails on two things, each named under its own heading:
 *
 *  - a base row the head does not run, with no entry in `e2e/row-moves.ts`. A row the base ran
 *    must run at the head, not only be listed: a row the head skips is as lost as one it dropped.
 *    A row the base only listed as skipped need only be listed. An entry that moves a row to the
 *    stubbed layer passes only where the head runs its new row.
 *  - a moved row that still has a real-stack result at the head: a row `e2e/row-moves.ts` moves
 *    or deletes, or a row of the row map's moved table, that the head ran in a project that is
 *    not a stubbed one (`stubProjects`, e2e/configurations.ts).
 *
 *  A key of `e2e/row-moves.ts` is read as the row identity it names, so a hand-written key that
 *  lost the space after an empty case matches its row; a key that is no identity exits 2. A key
 *  the change adds (one that `e2e/row-moves.ts` at `--base-commit`, by default this checkout's
 *  merge base with origin/main, lacks) must name a row of the base report, or the tool exits 2:
 *  such a key moved nothing; `--base-row-moves <file>` names the base's file instead, for a run
 *  with no git history, and with no key at the head no base is read. A key that neither report
 *  holds is named on stderr. A move to a DOM or a Go test counts as moved without this tool
 *  looking for that test.
 *
 *  Exit 0 when neither holds; 1 when one does, naming each row; 2 when a report or the row map
 *  could not be read, or read as empty, which prints UNKNOWN and what could not be read: a diff
 *  over nothing would otherwise pass. */
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

import { type StubProject, stubProjects } from "../configurations";
import { type RowMove, rowMoves } from "../row-moves";
import {
  IDENTITY_SEPARATOR,
  parseRowIdentity,
  type ReportRow,
  reportRows,
  rowIdentity,
} from "./row-identity";

const usage =
  "usage: bun e2e/tools/row-diff.ts --base <report.json> --head <report.json> [--row-map <row-map.md>] [--base-commit <sha> | --base-row-moves <file>]\n" +
  "  --base     the merged Playwright JSON report of the run before the change\n" +
  "  --head     the merged Playwright JSON report of the run at the head\n" +
  "  --row-map  a row map bun e2e/tools/row-map.ts printed (default: run it in this checkout)\n" +
  "  --base-commit  the commit whose e2e/row-moves.ts the change starts from (default: the merge base with origin/main)\n" +
  "  --base-row-moves  that file itself, for a run with no git history";

export interface MovedTableRow {
  /** From `packages/dispatch`: `e2e/x.stub.e2e.ts`. */
  readonly spec: string;
  /** The title path, its titles joined as an identity joins them. */
  readonly title: string;
}

export interface Finding {
  readonly id: string;
  readonly why: string;
}

export interface RowDiff {
  readonly baseRows: number;
  readonly headRows: number;
  /** Base rows the head runs (or lists, for a row the base only listed). */
  readonly kept: number;
  /** Base rows the head does not run whose entry moves them, and whose new row is found. */
  readonly moved: number;
  readonly deleted: number;
  readonly lost: readonly Finding[];
  readonly stillReal: readonly Finding[];
  /** Keys of `e2e/row-moves.ts` that name no row of either report: a typo, or a move older than
   *  both runs. Named, not failed: an old move stays in the file for the still-real check. */
  readonly unmatchedMoves: readonly string[];
}

/** The rows of the row map's first table, "The rows that moved": its file and row columns. */
export function movedTableOf(rowMap: string): readonly MovedTableRow[] {
  const lines = rowMap.split("\n");
  const start = lines.findIndex((line) => line.startsWith("## The rows that moved"));
  if (start < 0) return [];
  const end = lines.findIndex((line, index) => index > start && line.startsWith("## "));
  const rows: MovedTableRow[] = [];
  // Past the header and its `| --- |` line; row-map.ts writes a cell's own bar as `\|`.
  for (const line of lines
    .slice(start + 1, end < 0 ? undefined : end)
    .filter((l) => l.startsWith("|"))
    .slice(2)) {
    const cells = line
      .slice(1, line.trimEnd().endsWith("|") ? line.trimEnd().length - 1 : undefined)
      .split(/(?<!\\)\|/u)
      .map((cell) => cell.trim().replaceAll("\\|", "|"));
    rows.push({ spec: cells[0].replace(/^`|`$/gu, ""), title: cells[1] });
  }
  return rows;
}

const ran = (rows: readonly ReportRow[]): boolean =>
  rows.some((row) => row.results.some((result) => result.status !== "skipped"));

function byIdentity(rows: readonly ReportRow[]): Map<string, ReportRow[]> {
  const found = new Map<string, ReportRow[]>();
  for (const row of rows) found.set(row.identity, [...(found.get(row.identity) ?? []), row]);
  return found;
}

const whereMoved: Record<RowMove["kind"], string> = {
  deleted: "deletes it",
  dom: "moves it to a DOM test",
  go: "moves it to a Go test",
  stub: "moves it to the stubbed layer",
};

/** `e2e/row-moves.ts`'s entries keyed and pointing by the identity a report gives each row: a
 *  hand-written key often loses the space after an empty case, and such a key would match no row,
 *  so its row would pass the still-real check unread. A key that is no identity, or two keys of
 *  one row, are refused. */
function normalMoves(moves: Readonly<Record<string, RowMove>>): Map<string, RowMove> {
  const normal = new Map<string, RowMove>();
  for (const [key, move] of Object.entries(moves)) {
    const id = rowIdentity(parseRowIdentity(key));
    if (normal.has(id)) {
      throw new Error(`e2e/row-moves.ts names ${id} twice, once as ${JSON.stringify(key)}`);
    }
    if (move.kind === "stub") {
      const to = parseRowIdentity(move.to);
      if (to.project !== move.project) {
        throw new Error(
          `e2e/row-moves.ts moves ${id} to ${move.to} in project ${move.project}, and that row's ` +
            "identity names another project: make the two agree"
        );
      }
      normal.set(id, { ...move, to: rowIdentity(to) });
    } else {
      normal.set(id, move);
    }
  }
  return normal;
}

export function diffRows(input: {
  readonly base: readonly ReportRow[];
  readonly head: readonly ReportRow[];
  readonly moves: Readonly<Record<string, RowMove>>;
  /** `e2e/row-moves.ts` at the base commit: a key the change adds must name a base row, so a key
   *  that lost part of its title is refused; a key carried over from the base may name a row
   *  older than both runs. Without it no key is checked so. */
  readonly baseMoves?: Readonly<Record<string, RowMove>>;
  readonly movedTable: readonly MovedTableRow[];
  readonly stubProjects: Readonly<Record<string, Pick<StubProject, "takes">>>;
}): RowDiff {
  const moves = normalMoves(input.moves);
  for (const [id, move] of moves) {
    if (move.kind !== "stub") continue;
    const from = parseRowIdentity(id).project;
    if (!input.stubProjects[move.project]?.takes.includes(from)) {
      const twins = Object.entries(input.stubProjects)
        .filter(([, project]) => project.takes.includes(from))
        .map(([name]) => name);
      throw new Error(
        `e2e/row-moves.ts moves ${id}, a ${from} row, to ${move.project}, which runs another ` +
          `engine or device: move it to ${twins.join(" or ") || "no stub project, and keep it on the real stack"}`
      );
    }
  }
  const base = byIdentity(input.base);
  const head = byIdentity(input.head);
  if (input.baseMoves !== undefined) {
    const carried = normalMoves(input.baseMoves);
    const strays = [...moves.keys()].filter((id) => !carried.has(id) && !base.has(id));
    if (strays.length > 0) {
      throw new Error(
        `UNKNOWN: e2e/row-moves.ts adds ${strays.length} key${strays.length === 1 ? "" : "s"} that name${strays.length === 1 ? "s" : ""} no row of the base report, so what ${strays.length === 1 ? "it moves is" : "they move is"} not known: ${strays.sort().join(", ")}`
      );
    }
  }
  const lost: Finding[] = [];
  let kept = 0;
  let moved = 0;
  let deleted = 0;
  for (const [id, rows] of base) {
    const atHead = head.get(id) ?? [];
    if (atHead.length > 0 && (!ran(rows) || ran(atHead))) {
      kept += 1;
      continue;
    }
    const move = moves.get(id);
    if (move === undefined) {
      const why =
        atHead.length === 0
          ? "absent at the head, with no move or deletion entry"
          : "the base ran it, and the head skips it";
      lost.push({ id, why });
    } else if (move.kind === "deleted") {
      deleted += 1;
    } else if (move.kind === "stub" && !ran(head.get(move.to) ?? [])) {
      lost.push({
        id,
        why: `e2e/row-moves.ts moves it to ${move.to}, which the head does not run`,
      });
    } else {
      moved += 1;
    }
  }

  const movedRows = new Set(
    input.movedTable.map((row) => `${row.spec}${IDENTITY_SEPARATOR}${row.title}`)
  );
  const stillReal: Finding[] = [];
  for (const [id, rows] of head) {
    const project = rows[0].parts.project;
    if (Object.hasOwn(input.stubProjects, project) || !ran(rows)) continue;
    const move = moves.get(id);
    if (move !== undefined) {
      stillReal.push({
        id,
        why: `e2e/row-moves.ts ${whereMoved[move.kind]}, and the head runs it in ${project}`,
      });
    }
    const { spec, titlePath } = rows[0].parts;
    if (movedRows.has([spec, ...titlePath].join(IDENTITY_SEPARATOR))) {
      stillReal.push({
        id,
        why: `the row map's moved table names it, and the head runs it in ${project}`,
      });
    }
  }
  const byId = (a: Finding, b: Finding): number => a.id.localeCompare(b.id);
  return {
    baseRows: base.size,
    deleted,
    headRows: head.size,
    kept,
    lost: lost.sort(byId),
    moved,
    stillReal: stillReal.sort(byId),
    unmatchedMoves: [...moves.keys()].filter((id) => !base.has(id) && !head.has(id)).sort(),
  };
}

/** A report's rows, or UNKNOWN and exit 2 naming the report: a missing file, a body that is not a
 *  report, and a report of no row all leave nothing to diff. */
function rowsOf(which: "base" | "head", path: string): readonly ReportRow[] {
  let rows: readonly ReportRow[];
  try {
    rows = reportRows(JSON.parse(readFileSync(path, "utf8")));
  } catch (error) {
    console.error(
      `UNKNOWN: could not read the ${which} report ${path}: ${(error as Error).message}`
    );
    process.exit(2);
  }
  if (rows.length === 0) {
    console.error(`UNKNOWN: the ${which} report ${path} holds no row, so no row can be compared`);
    process.exit(2);
  }
  return rows;
}

function rowMapText(path: string | undefined): { text: string; source: string } {
  if (path !== undefined) {
    try {
      return { source: path, text: readFileSync(path, "utf8") };
    } catch (error) {
      console.error(`UNKNOWN: could not read the row map ${path}: ${(error as Error).message}`);
      process.exit(2);
    }
  }
  const map = Bun.spawnSync([process.execPath, new URL("./row-map.ts", import.meta.url).pathname], {
    stderr: "pipe",
    stdout: "pipe",
  });
  if (map.exitCode !== 0) {
    console.error(
      `UNKNOWN: bun e2e/tools/row-map.ts exited ${map.exitCode}, so the row map's moved table could ` +
        `not be read:\n${map.stderr.toString().trimEnd()}`
    );
    process.exit(2);
  }
  return { source: "bun e2e/tools/row-map.ts", text: map.stdout.toString() };
}

function readArguments(): {
  base: string;
  head: string;
  rowMap?: string;
  baseCommit?: string;
  baseRowMoves?: string;
} {
  try {
    const { values } = parseArgs({
      options: {
        base: { type: "string" },
        "base-commit": { type: "string" },
        "base-row-moves": { type: "string" },
        head: { type: "string" },
        "row-map": { type: "string" },
      },
      strict: true,
    });
    if (values.base === undefined || values.head === undefined) throw new Error(usage);
    return {
      base: values.base,
      baseCommit: values["base-commit"],
      baseRowMoves: values["base-row-moves"],
      head: values.head,
      rowMap: values["row-map"],
    };
  } catch {
    console.error(usage);
    process.exit(2);
  }
}

/** The `rowMoves` of a row-moves file at `path`, which exists only at run time, so no static
 *  import can name it. */
async function movesIn(path: string): Promise<Readonly<Record<string, RowMove>>> {
  return (await import(resolve(path))).rowMoves;
}

/** `e2e/row-moves.ts` as the base commit has it (default: this checkout's merge base with
 *  origin/main), so the keys the change adds can be told from the ones it carries over; none
 *  where the base holds no such file. */
async function baseRowMoves(
  commit: string | undefined
): Promise<Readonly<Record<string, RowMove>>> {
  const git = (...args: string[]) =>
    Bun.spawnSync(["git", ...args], { cwd: import.meta.dir, stderr: "pipe", stdout: "pipe" });
  const base = commit ?? git("merge-base", "HEAD", "origin/main").stdout.toString().trim();
  if (base === "") {
    console.error(
      "UNKNOWN: no merge base with origin/main, so the keys this change adds to e2e/row-moves.ts are not known: name one with --base-commit"
    );
    process.exit(2);
  }
  const shown = git("show", `${base}:packages/dispatch/e2e/row-moves.ts`);
  if (shown.exitCode !== 0) {
    if (git("cat-file", "-e", `${base}^{commit}`).exitCode === 0) return {};
    console.error(
      `UNKNOWN: ${base} is no commit of this checkout: ${shown.stderr.toString().trim()}`
    );
    process.exit(2);
  }
  const dir = mkdtempSync(join(tmpdir(), "row-diff-"));
  try {
    writeFileSync(join(dir, "row-moves.ts"), shown.stdout);
    return await movesIn(join(dir, "row-moves.ts"));
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
}

if (import.meta.main) {
  const args = readArguments();
  const base = rowsOf("base", args.base);
  const head = rowsOf("head", args.head);
  const map = rowMapText(args.rowMap);
  const movedTable = movedTableOf(map.text);
  if (movedTable.length === 0) {
    console.error(
      `UNKNOWN: the row map's moved table names no row (${map.source}): a map with no "## The rows ` +
        'that moved" table, or an empty one, leaves no stubbed row to check'
    );
    process.exit(2);
  }
  let diff: RowDiff;
  try {
    diff = diffRows({
      base,
      // With no key at the head the change adds none, so the base's file is not needed.
      baseMoves:
        Object.keys(rowMoves).length === 0
          ? {}
          : args.baseRowMoves !== undefined
            ? await movesIn(args.baseRowMoves)
            : await baseRowMoves(args.baseCommit),
      head,
      movedTable,
      moves: rowMoves,
      stubProjects,
    });
  } catch (error) {
    console.error((error as Error).message);
    process.exit(2);
  }
  if (diff.unmatchedMoves.length > 0) {
    console.error(
      `e2e/row-moves.ts names ${diff.unmatchedMoves.length} rows that neither report holds (a typo, or a move older than both runs):\n  ${diff.unmatchedMoves.join("\n  ")}`
    );
  }
  if (diff.lost.length > 0) {
    console.log(
      "base rows the head does not run, with no entry in e2e/row-moves.ts that accounts for them:"
    );
    for (const row of diff.lost) console.log(`  ${row.id}\n    ${row.why}`);
  }
  if (diff.stillReal.length > 0) {
    console.log("moved rows the head still runs on the real stack:");
    for (const row of diff.stillReal) console.log(`  ${row.id}\n    ${row.why}`);
  }
  console.log(
    `${diff.baseRows} base rows, ${diff.headRows} head rows: ${diff.kept} kept, ${diff.moved} moved, ` +
      `${diff.deleted} deleted, ${diff.lost.length} lost; ${diff.stillReal.length} moved rows still ` +
      `on the real stack; ${movedTable.length} rows in the row map's moved table`
  );
  if (diff.lost.length > 0 || diff.stillReal.length > 0) process.exit(1);
}
