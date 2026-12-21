// The one reader of an ask header's geometry, which every row of `ask-header-sweep.e2e.ts` and
// `ask-header-at-width.e2e.ts` reads its headers through.
// `readHeader` (`ask-header-geometry.ts`) reads, in the page and in one call for all of a row's
// widths and every header the row reads at once, what each header draws at each; a sweep is that
// reading at every width from `NARROWEST` up - or from the width its host draws it, where a row
// holds that host's widths alone - `STEP` px at a time, the way a host of that width would draw
// it, and headers a page draws side by side are swept together (`holdsTogether`); a switch-width
// row is that reading at the widths a layout switches at alone; and a host-width row is one
// reading at its host's width.
// Each reading fails on the shared geometry and card-only ordered-group checks
// `ask-header-sweep.e2e.ts`'s head names, and on the kind/question/bullet guard where
// `Drawn.kindAboveQuestion` is set. A place naming a part on a line of its own (`Drawn.alone`)
// also holds that line. What each place draws (`Drawn`) and what each row holds it to stay beside
// the rows, in those two files and in `ask-header-rows.ts`, which holds what both share: this
// module is what they read with, and holds no row.
import { type ElementHandle, expect, type Locator } from "@playwright/test";

import {
  type Drawn,
  type FieldReading,
  type Reading,
  type Rect,
  readHeader,
} from "./ask-header-geometry";

/** The width the sweep starts from: just under the narrowest header a host draws, which is the
 *  Inbox's reading pane at 1280 px dragged to its 30% - about 218 px of a card's header there,
 *  and 217 px of a decision block's. */
export const NARROWEST = 216;
/** The width every header is swept to at least: past the widest layout switch (the block's
 *  `ASK_BLOCK_LINE`, `ask-header-rows.ts`), and the width of a tablet's widest header. A
 *  header its host draws wider is swept to its own width. */
export const WIDEST = 960;
const STEP = 4;

/** A field a row reads, which the header must draw: a reading without it fails the row, naming
 *  it. */
export function drawnField(reading: Reading, name: string): FieldReading & { readonly span: Rect } {
  const field = reading.fields[name];
  if (field?.span == null) {
    throw new Error(`the header draws no ${name}: ${reading.failures.join("; ")}`);
  }
  return { ...field, span: field.span };
}

/** A card's ordered groups, using drawn spans and line bands rather than its layout flags.
 *  Kind/state/copy stay on the top line. The one-line asker/session group follows the kind on a
 *  shared wide line, or starts at the left edge below state/copy. Time stays on the asker's line
 *  or its single next line, with no extra group before the asker or after the time. */
function cardGroupFailures(reading: Reading, narrow: boolean): string[] {
  const failures: string[] = [];
  const check = (holds: boolean, message: string) => {
    if (!holds) failures.push(message);
  };
  const asked = drawnField(reading, "asked");
  const asker = drawnField(reading, "asker");
  const named = drawnField(reading, "asker group");
  const time = drawnField(reading, "time");
  const label = drawnField(reading, "label");
  const copy = drawnField(reading, "copy");
  const nameLine = firstLine(asker);
  const timeLine = firstLine(time);
  for (const [name, field] of [
    ["label", label],
    ["copy", copy],
  ] as const) {
    check(
      field.lines.length === 1 && firstLine(field) === 0,
      `the ${name} is not on the first line`
    );
  }
  check(copy.span.left >= label.span.right - 1, "the copy control does not follow the label");
  check(
    nameLine === 1 || (!narrow && nameLine === 0),
    "the asker does not start the provenance line after kind/state/copy, or share their wide line"
  );
  check(
    lastLine(asker) === nameLine && asker.textLines === 1,
    "the asker's name wraps instead of staying on one line"
  );
  check(
    firstLine(named) === nameLine && lastLine(named) === nameLine,
    "the asker/session group does not stay on the asker's line"
  );
  const live = reading.fields["live link"];
  if (live !== undefined) {
    check(
      firstLine(live) === nameLine && lastLine(live) === nameLine,
      "the live link does not stay on the asker's line"
    );
  }
  check(
    time.textLines === 1 &&
      lastLine(time) === timeLine &&
      (timeLine === nameLine || timeLine === nameLine + 1),
    "the time is not on the asker's line or its single next line"
  );
  check(
    firstLine(asked) === nameLine && lastLine(asked) === timeLine,
    "provenance draws a group before the asker or after the time"
  );
  check(reading.lines === timeLine + 1, "the header draws an extra group after provenance");
  if (nameLine === 1) {
    check(
      named.span.top >= Math.max(label.span.bottom, copy.span.bottom) - 1,
      "the asker stands beside the first line instead of under it"
    );
    check(
      reading.row !== null && Math.abs(asked.span.left - reading.row.left) <= 1,
      "provenance does not start at the header's left edge"
    );
  }
  if (nameLine === 0) {
    check(
      Math.max(named.span.right, timeLine === 0 ? time.span.right : named.span.right) <=
        label.span.left + 1,
      "wide provenance does not precede the state/copy group"
    );
  }
  if (timeLine === nameLine) {
    check(
      time.span.left >= named.span.right - 1,
      "the time does not follow the asker and session controls"
    );
  } else {
    check(time.span.top >= named.span.bottom - 1, "the time overlaps the asker/session group");
    check(
      Math.abs(time.span.left - asked.span.left) <= 1,
      "the time's next line does not start at provenance's left edge"
    );
  }
  return failures;
}

/** A narrow card keeps kind/state/copy first, then the asker, then at most one time line. */
export function expectNarrowCard(reading: Reading, what: string): void {
  expect.soft(cardGroupFailures(reading, true), `${what}: the narrow header's groups`).toEqual([]);
}

/** The first and the last line of its row a field stands on. */
export function firstLine(field: FieldReading): number {
  return Math.min(...field.lines);
}

export function lastLine(field: FieldReading): number {
  return Math.max(...field.lines);
}

/** The widths a reading is taken at: a sweep's, from `from` up by `step`, to `widest` or the
 *  header's own width, whichever is wider; or the widths `at` alone. */
type ReadWidths =
  | { readonly from: number; readonly step: number; readonly widest: number }
  | { readonly at: readonly number[] };

/** One header `readAll` reads: what it draws, and the widths it is read at (`ReadWidths`), or
 *  null for one reading at the width its host draws it. */
interface HeaderSweep {
  readonly drawn: Drawn;
  readonly header: Locator;
  readonly widths: ReadWidths | null;
}

/** Reads every header of `sweeps`, all on one page, at once, in one page call (`readHeader`), and
 *  holds each card's readings to its ordered groups (`cardGroupFailures`): the readings of each
 *  sweep, in the order of `sweeps`. */
async function readAll(sweeps: readonly HeaderSweep[]): Promise<Reading[][]> {
  const [first] = sweeps;
  if (first === undefined) return [];
  const reads: {
    card: boolean;
    drawn: Drawn;
    header: ElementHandle<HTMLElement | SVGElement>;
    widths: number[] | null;
    waitsForLayout: boolean;
  }[] = [];
  try {
    for (const { drawn, header, widths } of sweeps) {
      let swept: number[] | null = null;
      if (widths !== null && "at" in widths) {
        swept = [...widths.at];
      } else if (widths !== null) {
        // The host's current width bounds this sweep, read before the page call sizes any box;
        // every requested width is measured separately.
        const own = await hostWidth(header, drawn);
        swept = [];
        for (let width = widths.from; width < Math.max(widths.widest, own); width += widths.step) {
          swept.push(width);
        }
        swept.push(Math.max(widths.widest, Math.round(own)));
      }
      reads.push({
        card: drawn.row === "[data-ask-card-end]",
        drawn,
        header: await header.elementHandle(),
        widths: swept,
        waitsForLayout: drawn.row === "[data-ask-card-end]" || drawn.sized === "[data-ask-card]",
      });
    }
    const readings = await first.header.page().evaluate(readHeader, reads);
    return reads.map(({ card, drawn }, at) => {
      const read = readings[at] ?? [];
      if (!card) return read;
      return read.map((reading) => {
        const band = drawn.lines?.find(([from]) => reading.width >= from);
        return {
          ...reading,
          failures: [...reading.failures, ...cardGroupFailures(reading, band?.[1] === 2)],
        };
      });
    });
  } finally {
    await Promise.all(reads.map(({ header }) => header.dispose()));
  }
}

/** Reads `header` at the width its host draws it: the one reading of a host-width row. */
export async function readAtHostWidth(header: Locator, drawn: Drawn): Promise<Reading> {
  // With no widths `readAll` returns the one reading at the host's width, so this is never
  // undefined and the check below only narrows the type.
  const [[reading] = []] = await readAll([{ drawn, header, widths: null }]);
  if (reading === undefined) throw new Error("the header was read at no width");
  return reading;
}

/** One failure, at the width it was read at. */
interface Failure {
  readonly message: string;
  readonly width: number;
}

/** Every failure of the checks `ask-header-sweep.e2e.ts`'s head names, and of `Drawn.alone`, in
 *  `readings`, with the width it was read at. */
function failuresOf(readings: readonly Reading[]): Failure[] {
  return readings.flatMap(({ failures, width }) => failures.map((message) => ({ message, width })));
}

/** A sweep's failures as the row reports them: each failure once, with the widths it was read
 *  at as runs, so a control's report says where it reddened. */
function byWidth(failures: readonly Failure[]): string[] {
  const widths = new Map<string, number[]>();
  for (const { message, width } of failures) {
    const read = widths.get(message) ?? [];
    if (read.at(-1) !== width) read.push(width);
    widths.set(message, read);
  }
  return [...widths].map(([message, read]) => {
    const runs: string[] = [];
    let start = read[0] ?? 0;
    for (const [index, width] of read.entries()) {
      const next = read[index + 1];
      if (next === undefined || next - width > STEP) {
        runs.push(start === width ? `${width}` : `${start}-${width}`);
        if (next !== undefined) start = next;
      }
    }
    return `${runs.join(", ")} px: ${message}`;
  });
}

/** The count a row's "no failure at any width" is read over: `readings` holds a reading at each
 *  of the `least` widths, at the fewest, the row reads the header named `what` at. A header read
 *  at no width draws no failure, so a row whose widths came to nothing would go green holding
 *  its header to nothing; a row that asks for no width (`least` under 1) is refused with an
 *  error, and a row read at fewer widths than it asks for fails softly. */
function readAtEach(readings: readonly Reading[], least: number, what: string): void {
  if (least < 1) {
    throw new Error(
      `${what} is read at no width, which holds its header to nothing: name the widths it is ` +
        "read at."
    );
  }
  expect
    .soft(readings.length, `${what}: the widths its header was read at`)
    .toBeGreaterThanOrEqual(least);
}

/** One header a row sweeps (`holdsTogether`): what it draws, the name its check is reported
 *  under, and the width it is swept from - the narrowest a host draws any header, unless the row
 *  names its own host's width. */
export interface Sweep {
  readonly drawn: Drawn;
  readonly from?: number;
  readonly header: Locator;
  readonly what: string;
}

/** Sweeps one header from `from` - the narrowest a host draws any header, unless the row names
 *  its own host's width - and holds it to its place, as one reported check of the row. */
export function holds(
  header: Locator,
  drawn: Drawn,
  what: string,
  from = NARROWEST
): Promise<void> {
  return holdsTogether([{ drawn, from, header, what }]);
}

/** Sweeps every header of `sweeps` at once, each from its own `from`, in the one page call that
 *  sizes them all at each step (`readHeader`), and holds each to its place, as one reported check
 *  of the row for each: headers a page draws side by side are read in the frames one sweep
 *  takes. Each header is in a card or block of its own, none inside another's sized box. */
export async function holdsTogether(sweeps: readonly Sweep[]): Promise<void> {
  for (const { header } of sweeps) await expect(header).toBeVisible();
  const readings = await readAll(
    sweeps.map(({ drawn, from = NARROWEST, header }) => ({
      drawn,
      header,
      widths: { from, step: STEP, widest: WIDEST },
    }))
  );
  for (const [at, { from = NARROWEST, what }] of sweeps.entries()) {
    const read = readings[at] ?? [];
    // The fewest widths that is: every `STEP` from `from` while under `WIDEST`, and `WIDEST`
    // itself. A header its host draws wider is read at more.
    readAtEach(read, Math.max(Math.ceil((WIDEST - from) / STEP), 0) + 1, what);
    expect.soft(byWidth(failuresOf(read)), what).toEqual([]);
  }
}

/** The width of the box a sweep sizes for `header` (`Drawn.sized`, else the header's own), as
 *  its host draws it: where a row sweeps from its host's width rather than from the narrowest. */
export async function hostWidth(header: Locator, drawn: Drawn): Promise<number> {
  return header.evaluate(
    (node, sized) =>
      ((sized === null ? null : node.closest(sized)) ?? node).getBoundingClientRect().width,
    drawn.sized ?? null
  );
}

/** Reads `header` at each of `widths` alone, as a sweep reads it at each of its own, and holds it
 *  to its place there, as one reported check of the row: a switch-width row's reading, which
 *  names the widths a layout switches at rather than every width. The readings, one for each
 *  width in order, are the row's to hold to more. */
export async function holdsAt(
  header: Locator,
  drawn: Drawn,
  widths: readonly number[],
  what: string
): Promise<readonly Reading[]> {
  await expect(header).toBeVisible();
  const [readings = []] = await readAll([{ drawn, header, widths: { at: widths } }]);
  readAtEach(readings, widths.length, what);
  expect.soft(byWidth(failuresOf(readings)), what).toEqual([]);
  return readings;
}
