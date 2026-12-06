/** @stack real
 *  Check row k21 on the four evals' own documents (dispatch://INFRA-2918/artifact/plan-md, D10,
 *  D21): each declared chart of the four evals the documents in EVALS_K21_DIR declare, drawn
 *  from the readings those documents hold, compared with the readings alone, and a step chart's
 *  readings bounded by the read rule. The documents are private and this public repository never
 *  holds them: a build-farm Job stages them for its run. So this file is the `chromium-k21`
 *  project's alone, which no CI leg runs (`k21SpecNames`, e2e/configurations.ts), and the rest of
 *  k21, on readings of its own, is e2e/evals-declared.e2e.ts, in `chromium`. */
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import type { EvalItemRow } from "../web/src/api/types";
import { DAY_MS, MAX_WINDOW_DAYS } from "../web/src/features/delivery/lib/window";
import type { ChartRead } from "../web/src/features/evals/charts/kind";
import { stepReads } from "../web/src/features/evals/charts/plot";
import { chartKinds } from "../web/src/features/evals/charts/registry";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { registerEval } from "./api";
import {
  boundedView,
  DECLARED,
  listReadings,
  logReadings,
  openTab,
  type ReadingInput,
  recordLive,
  seedDeclared,
  showChart,
  windowQuery,
} from "./evals-seed";
import { graphValues, paintedSection, tableValues } from "./evals-tab";
import { expect, test } from "./test";

// ---------------------------------------------------------------------------------------------
// The documents k21 reads at run time.

/** How many evals the documents of EVALS_K21_DIR hold: the four check k21 names. */
const K21_EVALS = 4;

/** One chart declaration as the register write takes it. */
type ChartSpec = { [key: string]: unknown };

/** One eval's documents as the Job stages them: its charts (a list of declarations, or the
 *  register body that holds one as `charts`, with the eval's name and answer), and its readings
 *  (a list, the readings write's body, or the items route's answer), each read from its file. */
interface StagedEval {
  readonly slug: string;
  readonly register: {
    readonly charts: ChartSpec[];
    readonly name?: string;
    readonly answer?: string;
  };
  readonly readings: ReadingInput[];
}

/** The fields of a reading the readings write takes. */
const READING_FIELDS = [
  "attributes",
  "ci_high",
  "ci_level",
  "ci_low",
  "col",
  "links",
  "measured_at",
  "n",
  "n_unit",
  "note",
  "row_key",
  "row_kind",
  "series",
  "source",
  "unit",
  "value",
  "value_absent_reason",
] as const;

/** The fields of a reading that hold a number. */
const NUMBER_FIELDS: Readonly<Record<string, true>> = {
  ci_high: true,
  ci_level: true,
  ci_low: true,
  n: true,
  value: true,
};

/** A staged reading's fields: its own, and, where it is an items row, those under its `cols`. The
 *  eval platform names a reading's row `row` and the reason it has no value `no_value_reason`,
 *  which Dispatch's readings write names `row_key` and `value_absent_reason`; a reading that names
 *  no row kind is a point of its series. */
function fieldsOf(row: unknown): { readonly [key: string]: unknown } {
  if (typeof row !== "object" || row === null) return {};
  const cols = "cols" in row && typeof row.cols === "object" && row.cols !== null ? row.cols : {};
  const fields: { readonly [key: string]: unknown } = { ...cols, ...row };
  return {
    row_key: fields.row,
    row_kind: "point",
    value_absent_reason: fields.no_value_reason,
    ...fields,
  };
}

/** A staged link as the readings write takes it, or nothing where it is none. */
function linkOf(link: unknown): { href: string; label?: string; rel: string }[] {
  if (typeof link !== "object" || link === null || !("href" in link) || !("rel" in link)) return [];
  const { href, rel } = link;
  if (typeof href !== "string" || typeof rel !== "string") return [];
  const label = "label" in link && typeof link.label === "string" ? link.label : undefined;
  return [{ href, label, rel }];
}

/** A staged reading as the readings write takes it, the id it was recorded under and the id it
 *  replaces, where it names them, and whether it is recorded as superseded. */
function readingOf(row: unknown): {
  input: ReadingInput;
  id: string;
  replaces: string;
  superseded: boolean;
} {
  const fields = fieldsOf(row);
  // The fields are the staged reading's own, unread here: the readings write reads each and
  // refuses the batch naming the first it cannot take, which fails the row with its reason.
  const input = Object.fromEntries(
    READING_FIELDS.flatMap((field) => {
      const value = fields[field];
      if (value === undefined) return [];
      // A document may hold a number as its decimal text ("0.25"), which the write refuses.
      const text = NUMBER_FIELDS[field] === true && typeof value === "string" ? value.trim() : null;
      return [
        [
          field,
          text !== null && text !== "" && Number.isFinite(Number(text)) ? Number(text) : value,
        ],
      ];
    })
  ) as unknown as ReadingInput;
  return {
    id: typeof fields.id === "string" ? fields.id : "",
    input: {
      ...input,
      links: Array.isArray(fields.links) ? fields.links.flatMap(linkOf) : undefined,
    },
    replaces: typeof fields.replaces === "string" ? fields.replaces : "",
    superseded: fields.superseded_at !== undefined && fields.superseded_at !== null,
  };
}

/** The list a staged document holds under `key`, the document itself where it is a list. */
function listOf(document: unknown, ...keys: readonly string[]): unknown[] | undefined {
  if (Array.isArray(document)) return document;
  if (typeof document !== "object" || document === null) return undefined;
  for (const key of keys) {
    const list: unknown = Reflect.get(document, key);
    if (Array.isArray(list)) return list;
  }
  return undefined;
}

/** The readings of one staged document that still stand: none another names as the one it
 *  replaced, and none recorded as superseded. Only standing readings are drawn, and a replace
 *  names an id of the project the documents came from, so the writes here carry none. */
function standingReadings(document: unknown, file: string): ReadingInput[] {
  const rows = listOf(document, "readings", "items");
  if (rows === undefined) throw new Error(`${file} holds no list of readings`);
  const readings = rows.map(readingOf);
  const replaced = new Set(readings.map((reading) => reading.replaces).filter((id) => id !== ""));
  return readings.flatMap((reading) =>
    reading.superseded || replaced.has(reading.id) ? [] : [reading.input]
  );
}

/** The four evals of EVALS_K21_DIR, each named by its files, `charts-<slug>.json` and
 *  `readings-<slug>.json`: the slugs are read from the names, so none is written here. The
 *  directory unset, or missing a document, fails the row by name: it never passes unread. */
function stagedEvals(): StagedEval[] {
  const directory = process.env.EVALS_K21_DIR ?? "";
  if (directory === "") {
    throw new Error(
      "EVALS_K21_DIR is unset: k21 reads the four evals' chart and reading documents the Job stages there (charts-<slug>.json and readings-<slug>.json)"
    );
  }
  const files = readdirSync(directory);
  const slugs = files.flatMap((file) => /^charts-(.+)\.json$/u.exec(file)?.slice(1, 2) ?? []);
  expect(slugs, `the chart documents of EVALS_K21_DIR among ${files.length} files`).toHaveLength(
    K21_EVALS
  );
  return slugs.map((slug) => {
    const chartsFile = `charts-${slug}.json`;
    const readingsFile = `readings-${slug}.json`;
    const document: unknown = JSON.parse(readFileSync(join(directory, chartsFile), "utf8"));
    const charts = listOf(document, "charts");
    if (charts === undefined) throw new Error(`${chartsFile} declares no list of charts`);
    const { answer, name } = fieldsOf(Array.isArray(document) ? {} : document);
    return {
      readings: standingReadings(
        JSON.parse(readFileSync(join(directory, readingsFile), "utf8")),
        readingsFile
      ),
      register: {
        answer: typeof answer === "string" ? answer : undefined,
        charts: charts.flatMap((chart) =>
          typeof chart === "object" && chart !== null ? [{ ...chart }] : []
        ),
        name: typeof name === "string" ? name : undefined,
      },
      slug,
    };
  });
}

/** The window of whole UTC days that holds `readings`, at most MAX_WINDOW_DAYS ending the day
 *  after the newest. */
function windowOf(readings: readonly ReadingInput[]): { from: string; to: string } {
  const times = readings.map((reading) => Date.parse(reading.measured_at));
  const newest = Math.max(...times);
  const to = Math.floor(newest / DAY_MS) * DAY_MS + DAY_MS;
  const from = Math.max(
    Math.floor(Math.min(...times) / DAY_MS) * DAY_MS,
    to - MAX_WINDOW_DAYS * DAY_MS
  );
  return { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
}

/** Writes `readings` of `slug` a batch at a time, each batch under a key of its own. */
async function writeReadings(slug: string, readings: readonly ReadingInput[]): Promise<void> {
  for (let start = 0; start < readings.length; start += 100) {
    await logReadings(DECLARED, slug, readings.slice(start, start + 100));
  }
}

// ---------------------------------------------------------------------------------------------
// The reference: what the readings alone say each chart draws.

/** Every reading the items route answers of `slug`'s `read` over `window` (every reading where it
 *  names neither a series nor a row kind), readings alone, page by page: the window's, and each
 *  group's newest before it that a step chart starts at (`before_window`, plan D20). */
async function readingsOf(
  slug: string,
  window: { from: string; to: string },
  read: ChartRead
): Promise<EvalItemRow[]> {
  const narrowing = [
    read.series === undefined ? "" : `&series=${encodeURIComponent(read.series)}`,
    read.rowKind === undefined ? "" : `&row_kind=${encodeURIComponent(read.rowKind)}`,
  ].join("");
  const rows: EvalItemRow[] = [];
  for (let offset = 0; ; ) {
    const page = await listReadings(
      DECLARED,
      slug,
      window,
      `limit=200&offset=${offset}${narrowing}`
    );
    const items = page.items ?? [];
    rows.push(...items);
    offset += items.filter((row) => row.before_window !== true).length;
    if (items.length === 0 || offset >= page.total) return rows;
  }
}

/** A number column of an items row, null where it holds none. */
function numberOf(row: EvalItemRow, column: string): number | null {
  const value = row.cols?.[column];
  return typeof value === "number" ? value : null;
}

/** Every number the readings `rows` hold: each one's value, count, interval, and each number of
 *  its attributes. A declared chart draws nothing a reading does not hold. */
function numbersOf(rows: readonly EvalItemRow[]): Set<string> {
  const numbers = new Set<string>();
  for (const row of rows) {
    for (const column of ["value", "n", "ci_low", "ci_high"]) {
      const value = numberOf(row, column);
      if (value !== null) numbers.add(String(value));
    }
    const attributes = row.cols?.attributes;
    if (typeof attributes === "object" && attributes !== null) {
      for (const value of Object.values(attributes)) {
        if (typeof value === "number") numbers.add(String(value));
      }
    }
  }
  return numbers;
}

/** The group of a step chart's reading (plan D20 (a)), as the bounded read partitions it
 *  (`evals_items.go`): its `col`, and with `row` or `row_group` its row or its row's group too. */
function groupOf(row: EvalItemRow, group: string): string {
  const col = String(row.cols?.col ?? "");
  if (group === "row") return `${col}\n${row.row_key}`;
  if (group === "row_group") {
    const attributes: unknown = row.cols?.attributes;
    const rowGroup =
      typeof attributes === "object" && attributes !== null
        ? String(Reflect.get(attributes, "row_group") ?? "")
        : "";
    return `${col}\n${rowGroup}`;
  }
  return col;
}

/** The values the read rule keeps of a step series' window readings (plan D21, M4): the window
 *  split into `buckets` equal spans of time, and of each span's readings of one group, ordered by
 *  their time then id, the first and the last, the smallest and the largest value, the first with
 *  no value, and for a band the smallest `ci_low` and the largest `ci_high`; with each group's
 *  reading before the window, where the line starts. Each kept value, as the line draws it. */
function keptValues(
  rows: readonly EvalItemRow[],
  window: { from: string; to: string },
  buckets: number,
  group: string,
  band: boolean
): string[] {
  const from = Date.parse(window.from);
  const width = (Date.parse(window.to) - from) / buckets;
  const spans = new Map<string, EvalItemRow[]>();
  for (const row of rows) {
    if (row.before_window === true) continue;
    const span = Math.min(buckets - 1, Math.floor((Date.parse(row.measured_at) - from) / width));
    const key = `${groupOf(row, group)}\n${span}`;
    const held = spans.get(key);
    if (held === undefined) spans.set(key, [row]);
    else held.push(row);
  }
  const kept = new Set<EvalItemRow>(rows.filter((row) => row.before_window === true));
  // As the server orders them (`order by measured_at, id`): to the microsecond, then by id's code
  // points.
  const order = (a: EvalItemRow, b: EvalItemRow) => {
    const aId = String(a.cols?.id ?? "");
    const bId = String(b.cols?.id ?? "");
    return compareTimestamps(a.measured_at, b.measured_at) || (aId < bId ? -1 : aId > bId ? 1 : 0);
  };
  const extreme = (span: readonly EvalItemRow[], column: string, sign: 1 | -1) =>
    span
      .filter((row) => numberOf(row, column) !== null)
      .reduce<EvalItemRow | undefined>(
        (best, row) =>
          best === undefined ||
          sign * ((numberOf(row, column) ?? 0) - (numberOf(best, column) ?? 0)) > 0
            ? row
            : best,
        undefined
      );
  for (const span of spans.values()) {
    const ordered = [...span].sort(order);
    const picks = [
      ordered[0],
      ordered.at(-1),
      extreme(ordered, "value", -1),
      extreme(ordered, "value", 1),
      ordered.find((row) => numberOf(row, "value") === null),
      ...(band ? [extreme(ordered, "ci_low", -1), extreme(ordered, "ci_high", 1)] : []),
    ];
    for (const pick of picks) if (pick !== undefined) kept.add(pick);
  }
  return [
    ...new Set(
      [...kept].flatMap((row) => {
        const value = numberOf(row, "value");
        return value === null ? [] : [String(value)];
      })
    ),
  ].sort();
}

/** The items views the tab reads for `spec`: its kind's `reads`, as `DeclaredEval.tsx`'s `readsOf`
 *  subscribes them through `chartKinds`, and none for a kind the tab does not draw. */
function chartReads(spec: ChartSpec): readonly ChartRead[] {
  const kind = typeof spec.kind === "string" ? spec.kind : "";
  return Object.hasOwn(chartKinds, kind) ? chartKinds[kind].reads(spec) : [];
}

// SLOW(>=2s): writes four evals' charts and readings and compares every chart with its readings.
test("each declared chart of the four evals draws what their readings hold @evals k21", async ({
  page,
}) => {
  // Four evals' readings are written and every chart of each is read in its graph and its table.
  test.setTimeout(300_000);
  const evals = stagedEvals();
  await seedDeclared();
  for (const staged of evals) {
    await writeReadings(staged.slug, staged.readings);
    await registerEval(DECLARED, { ...staged.register, slug: staged.slug });
  }

  for (const staged of evals) {
    const window = windowOf(staged.readings);
    // Each items read of this eval, read once and kept: nothing writes its readings after the
    // writes above, and no reader below changes the rows it answers.
    const cached = new Map<string, Promise<EvalItemRow[]>>();
    const readingsOfRead = (read: ChartRead): Promise<EvalItemRow[]> => {
      const key = `${read.series ?? ""}\n${read.rowKind ?? ""}`;
      let rows = cached.get(key);
      if (rows === undefined) {
        rows = readingsOf(staged.slug, window, read);
        cached.set(key, rows);
      }
      return rows;
    };
    const record = recordLive(page);
    try {
      await openTab(page, DECLARED, `${windowQuery(window)}&compare=off`);
      const logged = await paintedSection(page, "logged");
      const declared = logged.locator(`[data-declared="${staged.slug}"]`);
      await expect(declared, staged.slug).toBeVisible();
      const every = numbersOf(await readingsOfRead({}));
      // The eval's answer, the read's `answer_so_far` the Job stages with its charts, draws above
      // its charts (k21): the paragraph holds it, and comes before the first chart in the page.
      const answer = staged.register.answer;
      expect(answer, `${staged.slug} is staged with its answer`).toBeDefined();
      const answerText = declared.locator("[data-answer]");
      await expect(answerText, `${staged.slug}'s answer`).toHaveText(answer ?? "");
      const firstChart = declared.locator("section[data-declared-chart]").first();
      expect(
        await answerText.evaluate(
          (paragraph, chart) =>
            chart !== null &&
            (paragraph.compareDocumentPosition(chart) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
          await firstChart.elementHandle()
        ),
        `${staged.slug}'s answer comes before its first chart`
      ).toBe(true);

      for (const spec of staged.register.charts) {
        const id = String(spec.id ?? "");
        const what = `${staged.slug}/${id}`;
        const section = declared.locator(`section[data-declared-chart="${id}"]`);
        await expect(section, `${what} is drawn by its kind`).toBeVisible();
        await expect(section.getByRole("status"), what).toHaveCount(0);
        const figure = section.locator("figure[data-chart]").first();
        await expect(figure, what).toBeVisible();
        const graph = await graphValues(figure);
        // A chart whose reads hold a value in the window draws one, else it would pass every check
        // of what it draws below; one whose reads hold none there rightly draws none. Its reads
        // are the items views the tab subscribes for it (`chartReads`), whatever spec keys name
        // their series and row kinds.
        const held: EvalItemRow[] = [];
        for (const read of chartReads(spec)) {
          held.push(...(await readingsOfRead(read)));
        }
        if (numbersOf(held.filter((row) => row.before_window !== true)).size > 0) {
          expect(graph.length, `${what}: draws a value`).toBeGreaterThan(0);
        }
        expect(
          graph.filter((value) => !every.has(value)),
          `${what}: drawn, held by no reading`
        ).toEqual([]);
        await showChart(figure, "Table");
        const table = await tableValues(figure.locator("table"), "window");
        expect(
          table.filter((value) => !every.has(value)),
          `${what}: tabled, held by no reading`
        ).toEqual([]);
        expect(
          graph.filter((value) => !table.includes(value)),
          `${what}: drawn, not tabled`
        ).toEqual([]);
        await showChart(figure, "Graph");

        // A step chart draws, of each series, the readings its one bounded view keeps, at the
        // `buckets` its drawn width names, and each group's reading before the window (plan
        // D21). With `y_options` it draws one option's series at a time, the one its button picks
        // (`PlotRenderer`); else its `y`'s.
        if (stepReads(spec).length === 0) continue;
        const options = Array.isArray(spec.y_options) ? spec.y_options : [];
        const views = options.length === 0 ? [spec.y] : options;
        for (const [index, view] of views.entries()) {
          const series: unknown =
            typeof view === "object" && view !== null ? Reflect.get(view, "series") : undefined;
          let drawn = graph;
          if (options.length > 0) {
            const button = figure
              .getByRole("group", { name: "Value on y" })
              .getByRole("button")
              .nth(index);
            await button.click();
            await expect(button, `${what}: option ${index + 1}`).toHaveAttribute(
              "aria-pressed",
              "true"
            );
            drawn = await graphValues(figure);
          }
          let kept: string[] = [];
          if (typeof series === "string") {
            await expect
              .poll(
                () => boundedView(record, staged.slug, series) !== undefined,
                `${what}: ${series}'s bounded view`
              )
              .toBe(true);
            const bounded = boundedView(record, staged.slug, series);
            kept = keptValues(
              await readingsOfRead({ series }),
              window,
              Number(bounded?.query.get("buckets")),
              bounded?.query.get("group") ?? "col",
              spec.kind === "band"
            );
          }
          expect(
            [...new Set(drawn)].sort(),
            `${what}: ${String(series)}: the step rule's values`
          ).toEqual(kept);
        }
      }
    } finally {
      record.stop();
    }
  }
});
