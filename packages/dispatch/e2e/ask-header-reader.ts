import { type ElementHandle, expect, type Locator } from "@playwright/test";

import {
  type Drawn,
  type FieldReading,
  type Reading,
  type Rect,
  readHeader,
} from "./ask-header-geometry";

export const NARROWEST = 216;
export const WIDEST = 960;
const STEP = 4;

export function drawnField(reading: Reading, name: string): FieldReading & { readonly span: Rect } {
  const field = reading.fields[name];
  if (field?.span == null) {
    throw new Error(`the header draws no ${name}: ${reading.failures.join("; ")}`);
  }
  return { ...field, span: field.span };
}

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

export function expectNarrowCard(reading: Reading, what: string): void {
  expect.soft(cardGroupFailures(reading, true), `${what}: the narrow header's groups`).toEqual([]);
}

export function firstLine(field: FieldReading): number {
  return Math.min(...field.lines);
}

export function lastLine(field: FieldReading): number {
  return Math.max(...field.lines);
}

type ReadWidths =
  | { readonly from: number; readonly step: number; readonly widest: number }
  | { readonly at: readonly number[] };

interface HeaderSweep {
  readonly drawn: Drawn;
  readonly header: Locator;
  readonly widths: ReadWidths | null;
}

async function readAll(sweeps: readonly HeaderSweep[]): Promise<Reading[][]> {
  const [first] = sweeps;
  if (first === undefined) return [];
  const reads: {
    card: boolean;
    drawn: Drawn;
    header: ElementHandle<HTMLElement | SVGElement>;
    widths: number[] | null;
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

export async function readAtHostWidth(header: Locator, drawn: Drawn): Promise<Reading> {
  const [[reading] = []] = await readAll([{ drawn, header, widths: null }]);
  if (reading === undefined) throw new Error("the header was read at no width");
  return reading;
}

interface Failure {
  readonly message: string;
  readonly width: number;
}

function failuresOf(readings: readonly Reading[]): Failure[] {
  return readings.flatMap(({ failures, width }) => failures.map((message) => ({ message, width })));
}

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

export interface Sweep {
  readonly drawn: Drawn;
  readonly from?: number;
  readonly header: Locator;
  readonly what: string;
}

export function holds(
  header: Locator,
  drawn: Drawn,
  what: string,
  from = NARROWEST
): Promise<void> {
  return holdsTogether([{ drawn, from, header, what }]);
}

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
    readAtEach(read, Math.max(Math.ceil((WIDEST - from) / STEP), 0) + 1, what);
    expect.soft(byWidth(failuresOf(read)), what).toEqual([]);
  }
}

export async function hostWidth(header: Locator, drawn: Drawn): Promise<number> {
  return header.evaluate(
    (node, sized) =>
      ((sized === null ? null : node.closest(sized)) ?? node).getBoundingClientRect().width,
    drawn.sized ?? null
  );
}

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
