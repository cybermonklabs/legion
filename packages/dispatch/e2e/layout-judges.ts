/** The layout rows' judges: each turns one reading the page returned (`measureLayout`,
 *  `measureWidths`, `measureIssueGeometry`, `measureHeaderFrame`) into the failures a row prints.
 *  They touch no page, so the unit tests (`e2e/__tests__/layout-check.test.ts`) and the
 *  instrument's own rows (`e2e/layout-measure.stub.e2e.ts`) judge readings they write as well.
 *  `e2e/layout-check.ts` and `e2e/layout-equal-frame.ts` take the readings in the browser. */
import { DEFAULT_MARGIN_WIDTH } from "../web/src/features/margin/margin-width";
import {
  compareIssueBoxes,
  type HeaderFrameReading,
  type IssueBox,
  type IssueGeometry,
  type IssueSnapshot,
} from "./layout-issue-measure";
import type { LayoutBreachKind, LayoutReading } from "./layout-measure";
import type { WidthReading } from "./layout-width-measure";

/** The fewest elements a page's own region (`[data-testid="main-content"]`) holds once it has
 *  drawn, unless the route names a floor of its own (`minElements`) with why. */
export const MIN_ELEMENTS = 100;

/** One reading: a route, in one of its states or as it loads, at one width. */
export interface ReadingPlace {
  readonly route: string;
  readonly state?: string;
  readonly width: number;
}

/** One failure of a reading, with the fields that name it and the message a row prints. */
export type LayoutFailure = { readonly message: string } & (
  | {
      readonly type:
        | "viewport"
        | "too-few-elements"
        | "width-rule"
        | "issue-geometry"
        | "read-error"
        | "write";
      readonly place: ReadingPlace;
    }
  | {
      /** A breach of the rule, or a group the route must mark and the page does not: `count`
       *  of them of one kind on one element. */
      readonly type: "breach";
      readonly place: ReadingPlace;
      readonly kind: LayoutBreachKind;
      readonly element: string;
      readonly count: number;
    }
);

/** What a reading must hold beyond its breaches: the groups the page must mark, and the fewest
 *  elements its own region holds (`MIN_ELEMENTS` unless the route says why it draws fewer). */
export interface ReadingNeeds {
  readonly groups?: readonly string[];
  readonly minElements?: number;
}

/** Judges one reading of `place`. Failures, in this order: a viewport of another width, a page
 *  whose own region drew too little, and each breach and each missing required group, those of
 *  one kind on one element counted as one failure. Nothing is accepted: every breach fails. */
export function judgeReading(
  place: ReadingPlace,
  reading: LayoutReading,
  { groups = [], minElements = MIN_ELEMENTS }: ReadingNeeds = {}
): LayoutFailure[] {
  const where = `${place.route}${place.state === undefined ? "" : ` in ${place.state}`} at ${place.width}`;
  const failures: LayoutFailure[] = [];
  if (reading.viewport !== place.width) {
    failures.push({
      message: `${where}: the page read a ${reading.viewport}px viewport`,
      place,
      type: "viewport",
    });
  }
  if (reading.contentElements < minElements) {
    failures.push({
      message:
        `${where}: the page's own region drew ${reading.contentElements} elements, fewer than ` +
        `${minElements}, so it is blank, a sign-in page or a skeleton, and reads as no pass`,
      place,
      type: "too-few-elements",
    });
  }
  const found = [
    ...reading.breaches.map((breach) => ({
      kind: breach.kind,
      locator: breach.locator,
      said: `at ${breach.where}: ${breach.detail}; text "${breach.text}"`,
    })),
    ...groups
      .filter((group) => !reading.groups.includes(group))
      .map((group) => ({
        kind: "group-missing" as const,
        locator: group,
        said: `no element shows an entry of a data-layout-group="${group}"`,
      })),
  ];
  const byElement = new Map<
    string,
    { count: number; kind: LayoutBreachKind; element: string; said: string }
  >();
  for (const breach of found) {
    const key = `${breach.kind} ${breach.locator}`;
    const held = byElement.get(key);
    byElement.set(key, {
      count: (held?.count ?? 0) + 1,
      element: breach.locator,
      kind: breach.kind,
      said: held?.said ?? breach.said,
    });
  }
  for (const { count, element, kind, said } of byElement.values()) {
    failures.push({
      count,
      element,
      kind,
      message: `${where}: ${kind} ${element}${count === 1 ? "" : ` (${count} of them)`} ${said}`,
      place,
      type: "breach",
    });
  }
  console.log(
    `LAYOUT route=${place.route} state=${place.state ?? "-"} width=${place.width} ` +
      `elements=${reading.elements} content=${reading.contentElements} breaches=${found.length}`
  );
  return failures;
}

export function placeText(place: ReadingPlace): string {
  return `${place.route} in ${place.state ?? "plain load"} at ${place.width} px`;
}

export function roundHundredths(value: number): number {
  return Math.round(value * 100) / 100;
}

function px(value: number): string {
  return `${roundHundredths(value)} px`;
}

/** Judges independent allocations, both inset edges, caps and retained overlay bounds. */
export function judgeWidths(
  place: ReadingPlace,
  reading: WidthReading,
  overlaysAt1440: WidthReading["overlays"] = []
): LayoutFailure[] {
  const failures: LayoutFailure[] = [];
  const report = (detail: string) =>
    failures.push({ message: `${placeText(place)}: ${detail}`, place, type: "width-rule" });
  for (const selector of reading.missing) report(`no visible ${selector} to measure`);
  for (const error of reading.allocationErrors ?? []) report(error);
  for (const { selector, columnRight, panelLeft } of reading.panelOverlaps ?? [])
    report(
      `${selector} starts at ${px(panelLeft)} but [data-page-column] ends at ${px(columnRight)}`
    );
  const insets = [
    ...(reading.column === undefined
      ? []
      : [
          {
            selector: "[data-page-column]",
            ...reading.column,
            expected: reading.column.inset ?? 24,
          },
        ]),
    ...(reading.insets ?? []),
  ];
  for (const { selector, content, space, expected } of insets) {
    const expectedLeft = space.left + expected;
    const expectedRight = space.right - expected;
    if (Math.abs(content.left - expectedLeft) > 1 || Math.abs(content.right - expectedRight) > 1)
      report(
        `${selector} is ${px(content.right - content.left)} wide where the space less the inset is ` +
          `${px(expectedRight - expectedLeft)}; edges are ${px(content.left)} and ${px(content.right)}, ` +
          `expected ${px(expectedLeft)} and ${px(expectedRight)} (${expected} px inset)`
      );
  }
  for (const cap of reading.caps)
    report(
      `${cap.selector} is capped at ${px(cap.width)} in a parent with ${px(cap.parentWidth)} of content width`
    );
  if (place.width === 3840) {
    const baseline = new Map(overlaysAt1440.map((box) => [box.selector, box.width]));
    for (const box of reading.overlays) {
      const original = baseline.get(box.selector);
      if (original !== undefined && box.width > original)
        report(
          `${box.selector} is ${px(box.width)} wide, more than its ${px(original)} at 1440 px`
        );
    }
  }
  return failures;
}

/** Judges growth from 2560 to 3840 px by the width rule's `c-width` reading.
 *  An in-flow block that gains less than 1 px has no cap if its width matches its content.
 *  A block with auto width and no max-width that fills its measured parent in block flow
 *  takes its width from that parent, so the check judges the parent instead.
 *  A block marked `data-keeps-width` is left out of the readings. */
export function judgeGrowth(
  place: ReadingPlace,
  narrow: WidthReading,
  wide: WidthReading
): LayoutFailure[] {
  // The wider page can draw more of a group, so a matching path must also have the same selector.
  const wideBlocks = new Map(wide.blocks.map((block) => [block.key, block]));
  const failures: LayoutFailure[] = [];
  for (const { key, selector, width } of narrow.blocks) {
    const wider = wideBlocks.get(key);
    // A box can be hidden or replaced at the larger width. Without a match there is no growth to judge.
    if (wider === undefined || wider.selector !== selector || wider.width - width >= 1) continue;
    if (wider.intrinsicError !== undefined) {
      failures.push({
        message: `${placeText(place)}: ${selector}: ${wider.intrinsicError}`,
        place,
        type: "width-rule",
      });
      continue;
    }
    const { contentWidth, fillingParent } = wider;
    if (
      fillingParent?.blockFlow &&
      fillingParent.autoWidth &&
      fillingParent.noMaxWidth &&
      wideBlocks.has(fillingParent.key)
    ) {
      continue;
    }
    if (contentWidth !== undefined && Math.abs(wider.width - contentWidth) <= 1) continue;
    const detail = selector.startsWith("[")
      ? ""
      : `${contentWidth === undefined ? "" : `, content width ${roundHundredths(contentWidth)} px`} (at ${key})`;
    failures.push({
      message:
        `${placeText(place)}: ${selector} is ${roundHundredths(width)} px wide at 2560 px and ` +
        `${roundHundredths(wider.width)} px wide at ${place.width} px${detail}`,
      place,
      type: "width-rule",
    });
  }
  return failures;
}

/**
 * Judges the elements of a part whose width the reader sets, read in their place in one load
 * (`readListParts`), by the width rule's `c-width` reading. The part keeps the width the reader
 * set (`data-keeps-width`), so the 2560-to-3840 px reading leaves it out, and its own elements
 * are held to the rule here instead. An element a fixed length holds is a breach when it is more
 * than 1 px narrower than its own max-content width. Any other element passes only when it fills
 * its parent (`passes: "parent"`), stands within 1 px of its max-content width, or fills its own
 * flex line or grid row (`passes: "line"`). A load that reads no row of the part (`row`) fails
 * too: it read the part empty, or not at all.
 */
export function judgeListParts(
  place: ReadingPlace,
  load: string,
  reading: WidthReading,
  row: string
): LayoutFailure[] {
  const failures: LayoutFailure[] = [];
  const report = (detail: string) =>
    failures.push({
      message: `${placeText(place)}, ${load}: ${detail}`,
      place,
      type: "width-rule",
    });
  for (const selector of reading.missing) report(`no visible ${selector} to measure`);
  const parts = reading.parts ?? [];
  if (!parts.some((part) => part.row)) report(`reads no row of the list (${row})`);
  for (const part of parts) {
    const { contentWidth, fixed, key, selector, width } = part;
    if (part.intrinsicError !== undefined) {
      report(`${selector}: ${part.intrinsicError} (at ${key})`);
      continue;
    }
    const held = fixed !== undefined && contentWidth !== undefined && contentWidth - width > 1;
    const fits = contentWidth !== undefined && Math.abs(contentWidth - width) <= 1;
    if (!held && (part.passes !== undefined || fits)) continue;
    report(
      `${selector} is ${px(width)} wide in a parent with ${px(part.parentWidth)} of content width, ` +
        (contentWidth === undefined
          ? "no content width read"
          : `content width ${px(contentWidth)}`) +
        (fixed === undefined ? "" : `, held by its ${fixed.property} of ${px(fixed.length)}`) +
        ` (at ${key})`
    );
  }
  return failures;
}

function boxText(box: IssueBox): string {
  const [x, y, width, height] = [box.x, box.y, box.width, box.height].map(roundHundredths);
  return `(x=${x}, y=${y}, width=${width}, height=${height} px)`;
}

export function judgeIssueGeometry(place: ReadingPlace, reading: IssueGeometry): LayoutFailure[] {
  const where = placeText(place);
  const details = [
    ...reading.missing.map((selector) => `no visible ${selector} to measure`),
    ...(reading.problems ?? []),
  ];
  for (const { first, second, kind, width, height } of reading.overlaps) {
    details.push(
      `${first.selector} ${boxText(first.box)} ${kind === "controls" ? "overlaps" : "reaches under"} ` +
        `${second.selector} ${boxText(second.box)} by ${roundHundredths(width)} × ` +
        `${roundHundredths(height)} px`
    );
  }
  return details.map((detail) => ({
    message: `${where}: ${detail}`,
    place,
    type: "issue-geometry",
  }));
}

/** Judges the header where the comment drawer, open at its default width, leaves the page frame
 *  P below 768 px in a window wider than that (`measureHeaderFrame`). P comes first: the root's
 *  client width less that drawer, 516 px at 900 px with no classic scrollbar, and no part is
 *  judged against another P. Then each part must take its value below a 768 px frame
 *  (`layout-md:`), not the window's: Pin's and Close issue's words in a 1 px clipped box with
 *  their marks drawn, the identity row's tree on one line, Edit title and the waiting count
 *  36 px tall, and the pull-request line's top padding and the state line's column gap 12 px. */
export function judgeHeaderFrame(
  place: ReadingPlace,
  reading: HeaderFrameReading
): LayoutFailure[] {
  const where = placeText(place);
  const { client, drawer, page } = reading.frame;
  const expectedPage = client - DEFAULT_MARGIN_WIDTH;
  if (Math.abs(page - expectedPage) > 1)
    return [
      {
        message:
          `${where}: [data-page-frame] is ${px(page)} wide beside a ${px(drawer)} drawer, not ` +
          `the ${px(expectedPage)} a ${px(client)} root leaves beside the comment drawer's ` +
          `default ${DEFAULT_MARGIN_WIDTH} px`,
        place,
        type: "issue-geometry",
      },
    ];
  const details = reading.missing.map((selector) => `no ${selector} to read`);
  for (const { markDrawn, name, words } of reading.acts) {
    if (words.width > 1 || words.height > 1 || words.clipPath === "none")
      details.push(
        `${name}'s words are drawn in a ${px(words.width)} × ${px(words.height)} box ` +
          `(clip-path ${words.clipPath}), not hidden in a 1 px clipped box`
      );
    if (!markDrawn) details.push(`${name}'s mark is not drawn`);
  }
  if (reading.treeWrap !== undefined && reading.treeWrap !== "nowrap")
    details.push(`the identity row's tree has flex-wrap ${reading.treeWrap}, not nowrap`);
  for (const [part, value, expected] of [
    ["Edit title's height", reading.editTitleHeight, 36],
    ["the pull-request line's top padding", reading.pullPaddingTop, 12],
    ["the state line's column gap", reading.stateColumnGap, 12],
    ["the waiting count's height", reading.whoseTurnHeight, 36],
  ] as const) {
    if (value !== undefined && roundHundredths(value) !== expected)
      details.push(`${part} is ${px(value)}, not ${expected} px`);
  }
  return details.map((detail) => ({
    message: `${where}: ${detail} (P ${px(page)}, below a 768 px frame)`,
    place,
    type: "issue-geometry",
  }));
}

export function judgeIssuePair(
  place: ReadingPlace,
  referenceWidth: number,
  open: IssueSnapshot,
  reference: IssueSnapshot
): LayoutFailure[] {
  const difference = compareIssueBoxes(open, reference);
  if (difference === undefined) return [];
  const { open: a, reference: b } = difference;
  const how =
    difference.kind === "list"
      ? `drawn element ${difference.index + 1} differs (${open.elements.length} vs ${reference.elements.length} elements)`
      : difference.kind === "invalid"
        ? `drawn element ${difference.index + 1} has invalid measurement: ${difference.reason}`
        : `drawn element ${difference.index + 1} moved or changed size`;
  const descendant = difference.kind === "box" ? difference.descendant : undefined;
  return [
    {
      message:
        `${placeText(place)}: ${how}: ` +
        `${a === undefined ? "no element" : `${a.selector} ${boxText(a.box)}`} at viewport ${open.viewport} px / B=${roundHundredths(open.frameWidth)} px${open.frame === undefined ? "" : ` frame ${boxText(open.frame)}`}, ` +
        `${b === undefined ? "no element" : `${b.selector} ${boxText(b.box)}`} at viewport ${reference.viewport} px (declared ${referenceWidth}) / B=${roundHundredths(reference.frameWidth)} px${reference.frame === undefined ? "" : ` frame ${boxText(reference.frame)}`}` +
        (descendant === undefined
          ? ""
          : `; inside it, drawn element ${descendant.index + 1} differs: ` +
            `${descendant.open.selector} ${boxText(descendant.open.box)} at viewport ${open.viewport} px, ` +
            `${descendant.reference.selector} ${boxText(descendant.reference.box)} at viewport ${reference.viewport} px`),
      place,
      type: "issue-geometry",
    },
  ];
}
