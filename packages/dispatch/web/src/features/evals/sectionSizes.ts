// The heights of the Evals tab's sections below the target cards, as their parts lay them out at
// the tab's width (dispatch://INFRA-2918/comment/507a422f-1677-45c9-aa32-4be4ed45b6d1, the
// architect's (c)): a section's box (`SectionBox`, `sectionBoxes.tsx`) is one element of the
// height these give for its views, so it is the height the section draws at. A part whose height
// never depends on its words takes the height its classes set, in rem (a graph, a disclosure's
// button, the Legion pick, a job list's table); every part with words wraps them as it does
// anywhere, and its lines are counted here from its words measured in its own face at the width
// its box gives it (`textLayout.ts`). Every length is in CSS pixels at the page's root font size
// (`BoxLayout`'s `rem`). Pure.
import type { UseQueryResult } from "@tanstack/react-query";

import type { EvalItemsResponse, EvalListItem } from "../../api/types";
import {
  type ChartModel,
  type ChartRenderer,
  type ChartSeries,
  compareLegend,
  evalName,
  NO_DATA,
  seriesFigures,
} from "./chart-model";
import {
  CategoryBars,
  categoryValueTexts,
  PerDayBars,
  PerDayLine,
  PerDaySpread,
  phaseSegmentsOf,
  Timing,
} from "./chart-renderers";
import { CONTROL_WORDS } from "./EvalChart";
import { openWords } from "./issue-links";
import type { JobListId } from "./jobLists";
import { type Narrowing, narrowingWords } from "./narrowing";
import {
  type Cut,
  ciChartBegun,
  type DayChart,
  type DeployChart,
  evalFacts,
  JOB_LIST_TITLES,
  jobListEmpty,
  jobListNote,
  jobListRefused,
  jobTableHeight,
  legionHeadline,
  legionRenderer,
  type RoleChart,
} from "./sectionCharts";
import {
  type FlexItem,
  fixedItem,
  floorUnit,
  lineAround,
  rowItem,
  type TextKind,
  type TextLayout,
  textHeight,
  textItem,
  wrapRow,
} from "./textLayout";

/** The sizes the page's style sheet gives its controls whatever their classes (`styles.css`,
 *  below 1280px: every button and every label holding a checkbox at least 44px tall, a button
 *  at least 44px wide and laid out as an inline flex box that centres its words), as the
 *  computed style of a bare button and label says: 0, 0, false and 0 where it gives none. */
export interface Controls {
  readonly buttonMinHeight: number;
  readonly buttonMinWidth: number;
  readonly buttonFlex: boolean;
  readonly checkLabelMinHeight: number;
}

/** What a section's box is laid out at: one rem in CSS pixels (the root's font size), the width
 *  of the tab's column, which every section takes, the words measured in the page's faces, and
 *  the sizes the page gives its controls. */
export interface BoxLayout {
  readonly rem: number;
  readonly width: number;
  readonly text: TextLayout;
  readonly controls: Controls;
}

/** One part's figure a box was laid out with, by its kind (and its eval or job list). */
export interface TracedPart {
  readonly part: string;
  readonly height: number;
}

/** Where the page holds `__evalsBoxParts` (the browser row's init script, `e2e/evals-tab.e2e.ts`),
 *  the parts of the section whose box is being laid out, in the order they are laid out: the row
 *  reads them beside the parts the section draws. Null on every other page. */
let tracing: TracedPart[] | null = null;

/** Starts the trace of section `id`'s box (`tracing`), for its next layout. */
export function traceSection(id: string): void {
  const page: object = globalThis;
  const holder = "__evalsBoxParts" in page ? page.__evalsBoxParts : undefined;
  if (typeof holder !== "object" || holder === null) {
    tracing = null;
    return;
  }
  tracing = [];
  Reflect.set(holder, id, tracing);
}

/** `height`, the figure of `part`, written to the trace where one is kept. */
function traced(part: string, height: number): number {
  tracing?.push({ height, part });
  return height;
}

/** The height the Legion measures' pick of the issues takes (its field is 30px tall, or 34px
 *  below `xl`, where the page writes a field's words at 1rem), in rem. */
export const CUT_PICKER_REM = 2.25;
/** A disclosure's button while closed (`min-h-11`), a chart's method's and a logged eval's rows':
 *  in rem. */
export const TOGGLE_REM = 2.75;

/** The sizes the parts' classes set in rem. */
const REM = {
  /** A box's padding above and below its parts (`py-2`). */
  boxBlock: 1,
  /** A box's padding beside its parts (`px-2.5`). */
  boxInline: 1.25,
  /** The gap between the parts of a box, a chart, a figure and a job list (`gap-1`). */
  partGap: 0.25,
  /** The gap between a section's parts and between a grid's boxes (`gap-2`), and between the
   *  parts of a chart's caption row. */
  gridGap: 0.5,
  /** The gap between CI health's charts and its job lists, and in a refusal (`gap-3`). */
  ciGap: 0.75,
  /** The gap between a chart's figures, and between a legend's entries (`gap-x-3`). */
  figureGap: 0.75,
  /** The gap between the lines of a chart's figures (`gap-y-0.5`). */
  figureLineGap: 0.125,
  /** The width from which a grid draws two boxes a row (`@min-[42rem]`). */
  twoColumns: 42,
  /** A per-day bar chart's or line's graph (`h-7`). */
  dayGraph: 1.75,
  /** A per-day spread's graph (`h-9`). */
  spreadGraph: 2.25,
  /** A category chart's bar (`h-3`), its label's column and its value's
   *  (`grid-cols-[8rem_minmax(0,1fr)_4rem]`), and a legend's swatch (`h-2 w-2`). */
  categoryBar: 0.75,
  categoryLabel: 8,
  categoryValue: 4,
  swatch: 0.5,
  /** The Graph | Table buttons' height (`h-6`) and padding beside their words (`px-2`). */
  modeButton: 1.5,
  modeInline: 0.5,
} as const;

/** A box's border, and the Graph | Table toggle's and its divider's, a side (`border`, `w-px`). */
const BORDER = 1;
/** A checkbox's side, as Chromium draws one. */
const CHECKBOX = 13;

/** The heights of `parts` laid one under another `gap` apart. */
export function stackHeight(parts: readonly number[], gap: number): number {
  return parts.length === 0
    ? 0
    : parts.reduce((sum, part) => sum + part, 0) + gap * (parts.length - 1);
}

/** A box's height (`TILE`) around `parts`, each a child of the box, an empty one too: its border,
 *  its padding, and its parts `gap-1` apart. */
export function tileHeight(layout: BoxLayout, parts: readonly number[], slug: string): number {
  return traced(
    `tile ${slug}`,
    2 * BORDER + REM.boxBlock * layout.rem + stackHeight(parts, REM.partGap * layout.rem)
  );
}

/**
 * A button of `text` in face `kind` as a flex item, or as the inline box a block holds, laid
 * out at a width: below 1280px the page gives every button a floor of 44px each way and lays its
 * words out as an inline flex box, centred in it (`styles.css`, `BoxLayout`'s `controls`); at
 * and above it, as tall and as wide as its words. Its baseline is its first line's.
 */
function buttonItem(layout: BoxLayout, kind: TextKind, text: string): FlexItem {
  const { controls } = layout;
  const font = layout.text.fonts[kind];
  return {
    at: (width) => {
      const words = layout.text.lines(kind, text, width) * font.lineHeight;
      const height = Math.max(controls.buttonMinHeight, words);
      const top = controls.buttonFlex ? (height - words) / 2 : 0;
      return { above: top + font.above, height };
    },
    max: Math.max(controls.buttonMinWidth, layout.text.width(kind, text)),
    min: () => Math.max(controls.buttonMinWidth, layout.text.minWidth(kind, text)),
  };
}

/** A block in face `strut` that holds one button of `text` in face `kind` (`buttonItem`) and
 *  nothing else, as a flex item: an eval's title in its caption or its "no data" line. */
function buttonLine(layout: BoxLayout, strut: TextKind, kind: TextKind, text: string): FlexItem {
  const button = buttonItem(layout, kind, text);
  return {
    ...button,
    at: (width) => ({
      above: 0,
      height: lineAround(layout.text.fonts[strut], button.at(width)),
    }),
  };
}

/**
 * A grid of boxes (`TileGrid`) `width` wide, each box's height that of `tiles` at the width its
 * parts get inside it: one box a row below 42rem and two from it, each row as tall as its
 * tallest, `gap-2` apart, and each box's parts as wide as the box less its border and padding.
 */
export function gridHeight(
  layout: BoxLayout,
  width: number,
  tiles: readonly ((inner: number) => number)[]
): number {
  const { rem } = layout;
  const gap = REM.gridGap * rem;
  const columns = width >= REM.twoColumns * rem ? 2 : 1;
  const tile = columns === 2 ? floorUnit((width - gap) / 2) : width;
  const inner = tile - 2 * BORDER - REM.boxInline * rem;
  const heights = tiles.map((height) => height(inner));
  const rows: number[] = [];
  for (let at = 0; at < heights.length; at += columns) {
    rows.push(Math.max(...heights.slice(at, at + columns)));
  }
  return stackHeight(rows, gap);
}

/** What a box draws where its eval holds no series the chart draws (`NoData`): its title (a
 *  button that opens the eval's panel, where `button`), "no data", and, where it has one, what
 *  its series says of its input (`note`), `width` wide. */
export function noDataHeight(
  layout: BoxLayout,
  title: string,
  note: string | null,
  width: number,
  button = false
): number {
  const { text } = layout;
  return traced(
    "nodata",
    stackHeight(
      [
        button
          ? buttonLine(layout, "xs", "xs", title).at(width).height
          : textHeight(text, "xs", title, width),
        textHeight(text, "sm", NO_DATA, width),
        ...(note === null ? [] : [textHeight(text, "xs", note, width)]),
      ],
      REM.partGap * layout.rem
    )
  );
}

/** What a section with no chart to draw says (`SectionNoData`), `width` wide. */
export function sectionNoDataHeight(layout: BoxLayout, width: number): number {
  return textHeight(layout.text, "sm", NO_DATA, width);
}

/** A chart's caption row (`EvalChart`), `width` wide: its title, a button that opens the eval's
 *  panel and may wrap, then its Graph | Table toggle and its Compare box, which do not, as one
 *  row that wraps, its parts `gap-2` apart and centred on each line. Below 1280px each button,
 *  and the label that holds the checkbox, takes the page's floor (`BoxLayout`'s `controls`). */
function captionHeight(layout: BoxLayout, model: ChartModel, width: number): number {
  const { controls, rem, text } = layout;
  const mode = (word: string) =>
    Math.max(controls.buttonMinWidth, 2 * REM.modeInline * rem + text.width("xsMedium", word));
  const toggle = 3 * BORDER + mode(CONTROL_WORDS.graph) + mode(CONTROL_WORDS.table);
  const items: FlexItem[] = [
    buttonLine(layout, "xs", "xs", model.title),
    fixedItem(toggle, Math.max(controls.buttonMinHeight, REM.modeButton * rem) + 2 * BORDER),
    ...(model.comparable
      ? [
          fixedItem(
            CHECKBOX + REM.partGap * rem + text.width("xs", CONTROL_WORDS.compare),
            Math.max(controls.checkLabelMinHeight, CHECKBOX, text.fonts.xs.lineHeight)
          ),
        ]
      : []),
  ];
  return traced(
    "caption",
    wrapRow(items, width, {
      align: "center",
      gapX: REM.gridGap * rem,
      gapY: REM.gridGap * rem,
    }).height
  );
}

/** One series' window figures (`SeriesFigures`), `width` wide: each figure its value, label and
 *  change on a line of their own that shrinks where it is wider than the row, then the series'
 *  notes, as one row that wraps, aligned by their baselines, so a line holding a series' first
 *  figure (`text-lg`) is taller than a line of notes. */
function figuresHeight(
  layout: BoxLayout,
  series: ChartSeries,
  compare: boolean,
  width: number
): number {
  const { rem, text } = layout;
  const items: FlexItem[] = [
    ...seriesFigures(series, compare).map((figure) =>
      rowItem(
        [
          textItem(text, figure.lead ? "lgBold" : "smBold", figure.value.label),
          textItem(text, "xs", figure.label),
          ...(figure.change === null ? [] : [textItem(text, "xs", figure.change)]),
        ],
        REM.partGap * rem,
        "baseline"
      )
    ),
    ...[series.dataNote, series.repositoryNote].flatMap((note) =>
      note === null ? [] : [textItem(text, "xs", note)]
    ),
  ];
  return traced(
    "figures",
    wrapRow(items, width, {
      align: "baseline",
      gapX: REM.figureGap * rem,
      gapY: REM.figureLineGap * rem,
    }).height
  );
}

/** A category chart's bars of `series` (`CategoryBars`), `width` wide: each place's row, as tall
 *  as its label, its bar or its value, each in its column; then the legend of its segments, one
 *  row that wraps, each entry its swatch and words. */
function categoryHeight(layout: BoxLayout, series: ChartSeries, width: number): number {
  const { rem, text } = layout;
  const written = categoryValueTexts(series);
  const rows = series.points.map((point, index) =>
    Math.max(
      textHeight(text, "xs", point.label, REM.categoryLabel * rem),
      REM.categoryBar * rem,
      textHeight(text, "xs", written[index] ?? "", REM.categoryValue * rem)
    )
  );
  const segments = phaseSegmentsOf(series);
  const legend =
    segments.length === 0
      ? []
      : [
          wrapRow(
            segments.map((segment) =>
              rowItem(
                [
                  fixedItem(REM.swatch * rem, REM.swatch * rem),
                  textItem(text, "tiny", segment.label),
                ],
                REM.partGap * rem,
                "center"
              )
            ),
            width,
            { align: "stretch", gapX: REM.figureGap * rem, gapY: 0 }
          ).height,
        ];
  return stackHeight([...rows, ...legend], REM.partGap * rem);
}

/** Whether a series draws a per-day graph: a series with no statistic draws none. */
const charted = (series: ChartSeries) => series.statistics[0] !== undefined;

/** The heights of the graph each renderer of the sections draws of a model, a part a series. */
const GRAPHS = new Map<
  ChartRenderer,
  (layout: BoxLayout, model: ChartModel, width: number) => number[]
>([
  [
    PerDayBars,
    (layout, model) => model.series.filter(charted).map(() => REM.dayGraph * layout.rem),
  ],
  [
    PerDayLine,
    (layout, model) => model.series.filter(charted).map(() => REM.dayGraph * layout.rem),
  ],
  [PerDaySpread, (layout, model) => model.series.map(() => REM.spreadGraph * layout.rem)],
  [
    Timing,
    (layout, model) =>
      model.series.map(() => (REM.spreadGraph + REM.partGap + REM.dayGraph) * layout.rem),
  ],
  [
    CategoryBars,
    (layout, model, width) =>
      model.series.filter(charted).map((series) => categoryHeight(layout, series, width)),
  ],
]);

/**
 * The height of `model`'s chart drawn by `renderer` as it first draws (`EvalChart`), `width`
 * wide, its compare range shown wherever the header names one: its caption row, each series'
 * figures, the compare legend, and each part of its graph, `gap-1` apart. A renderer no section
 * draws adds no graph.
 */
export function figureHeight(
  layout: BoxLayout,
  model: ChartModel,
  renderer: ChartRenderer,
  width: number
): number {
  const { rem, text } = layout;
  const compare = model.comparable && model.compareRange !== null;
  const legend = compareLegend(model, compare);
  return traced(
    `figure ${model.name}`,
    stackHeight(
      [
        captionHeight(layout, model, width),
        ...model.series.map((series) => figuresHeight(layout, series, compare, width)),
        ...(legend === null ? [] : [traced("legend", textHeight(text, "tiny", legend, width))]),
        ...(GRAPHS.get(renderer)?.(layout, model, width) ?? []).map((graph) =>
          traced("graph", graph)
        ),
      ],
      REM.partGap * rem
    )
  );
}

/** A Legion chart's headline link to the `count` issues it counts (`IssuesLink`, a button of
 *  `text-xs` words in a line of the page's own face), `width` wide: none where it counts none. */
function headlineHeight(layout: BoxLayout, count: number, width: number): number {
  return traced(
    "headline",
    count === 0 ? 0 : buttonLine(layout, "base", "xs", openWords(count)).at(width).height
  );
}

/** One Legion chart's box (`LegionChart`), its parts `width` wide: its chart, or "no data", and
 *  its headline's link where it has one. */
export function legionTileHeight(
  layout: BoxLayout,
  chart: DayChart | RoleChart,
  model: ChartModel | null,
  cut: Cut,
  width: number
): number {
  const headline = model === null || chart.by === "role" ? null : legionHeadline(chart, model, cut);
  return tileHeight(
    layout,
    [
      model === null
        ? noDataHeight(layout, chart.title, null, width)
        : figureHeight(layout, model, legionRenderer(chart), width),
      ...(headline === null ? [] : [headlineHeight(layout, headline.count, width)]),
    ],
    chart.slug
  );
}

/** One CI eval's box (`CiChart`), its parts `width` wide: its timing chart, or "no data" with
 *  what its series says of its input where its input has not begun. */
export function ciTileHeight(
  layout: BoxLayout,
  item: EvalListItem,
  model: ChartModel | null,
  title: string,
  width: number
): number {
  return tileHeight(
    layout,
    [
      model === null || !ciChartBegun(item)
        ? noDataHeight(layout, title, model?.series[0]?.dataNote ?? null, width)
        : figureHeight(layout, model, Timing, width),
    ],
    item.definition.slug
  );
}

/** One delivery chart's box (`DeployChartBox`), its parts `width` wide: its chart, or "no data",
 *  what it says of the facets set, and its method's button. */
export function deployTileHeight(
  layout: BoxLayout,
  chart: DeployChart,
  model: ChartModel | null,
  narrowing: Narrowing | null,
  width: number
): number {
  return tileHeight(
    layout,
    [
      model === null
        ? noDataHeight(layout, chart.title, null, width)
        : figureHeight(layout, model, chart.renderer, width),
      ...(narrowing === null
        ? []
        : [traced("narrowing", textHeight(layout.text, "tiny", narrowingWords(narrowing), width))]),
      traced("toggle", TOGGLE_REM * layout.rem),
    ],
    chart.slug
  );
}

/** One box of an eval no section draws by name (`EvalBox`), its parts `width` wide: its per-day
 *  line, or "no data", its facts and, where `rows`, its rows' button. */
export function evalTileHeight(
  layout: BoxLayout,
  item: EvalListItem,
  model: ChartModel | null,
  rows: boolean,
  width: number
): number {
  return tileHeight(
    layout,
    [
      model === null
        ? noDataHeight(layout, evalName(item), null, width, true)
        : figureHeight(layout, model, PerDayLine, width),
      traced("facts", textHeight(layout.text, "tiny", evalFacts(item), width)),
      ...(rows ? [traced("toggle", TOGGLE_REM * layout.rem)] : []),
    ],
    item.definition.slug
  );
}

/** One CI job list (`JobListContent`), `width` wide: its heading and its words, then its refusal
 *  with a retry (a row that wraps, `gap-3`), its line while it reads or where it lists no job, or
 *  its table, as tall as its rows say (`jobTableHeight`). */
export function jobListHeight(
  layout: BoxLayout,
  id: JobListId,
  items: UseQueryResult<EvalItemsResponse>,
  windowTo: string,
  width: number
): number {
  const { rem, text } = layout;
  const title = JOB_LIST_TITLES[id];
  const rows = items.data?.items ?? [];
  const body = items.isError
    ? wrapRow(
        // QueryError's words and its Retry.
        [textItem(text, "sm", jobListRefused(id)), buttonItem(layout, "smMedium", "Retry")],
        width,
        { align: "center", gapX: REM.ciGap * rem, gapY: REM.ciGap * rem }
      ).height
    : items.data === undefined
      ? textHeight(text, "xs", `${title}: loading\u2026`, width)
      : rows.length === 0
        ? textHeight(text, "xs", jobListEmpty(id, items.data), width)
        : jobTableHeight(rows.length);
  return traced(
    `jobs ${id}`,
    stackHeight(
      [
        traced("heading", textHeight(text, "smBold", title, width)),
        traced("note", textHeight(text, "xs", jobListNote(id, items.data, windowTo), width)),
        traced("body", body),
      ],
      REM.partGap * rem
    )
  );
}

/** The gap between a section's parts, and between the Legion pick and its charts (`gap-2`). */
export function sectionGap(layout: BoxLayout): number {
  return REM.gridGap * layout.rem;
}

/** The gap between CI health's charts and its job lists (`gap-3`). */
export function ciGap(layout: BoxLayout): number {
  return REM.ciGap * layout.rem;
}
