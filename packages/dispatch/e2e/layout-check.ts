import { readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Page } from "@playwright/test";

import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";
import { expectTimeout } from "./expect-timeout";
import {
  type CheckedEditorBoxCap,
  installEditorBoxProbe,
  judgeEditorBoxCaps,
  readEditorBoxCaps,
} from "./layout-editor-box";
import {
  compareIssueBoxes,
  type IssueBox,
  type IssueGeometry,
  type IssueSnapshot,
  measureIssueGeometry,
} from "./layout-issue-measure";
import {
  LAYOUT_WIDTHS,
  type LayoutBreachKind,
  type LayoutReading,
  measureLayout,
} from "./layout-measure";
import {
  exerciseContentsSwitch,
  exerciseSidebar,
  expectContentsFit,
  expectWholeRenderedText,
  installBodyProof,
  nextBodyInput,
  prepareWholeText,
  preserveDocumentComments,
  readBodyInput,
  resizeBodyInput,
} from "./layout-proof";
import {
  BODY_FRAME_TUPLES,
  ISSUE_DETAILS_GROUPS,
  type LayoutCase,
  type LayoutRoute,
  type LayoutSeed,
  type LayoutState,
  LIVE_BODY_WIDTHS,
} from "./layout-routes";
import { armWrites, disarmWrites } from "./layout-sockets";
import { fixLayoutTime } from "./layout-time";
import { type FrameReading, measureWidths, type WidthReading } from "./layout-width-measure";
import {
  type RouteAnsweredRequests,
  trackDocumentRequests,
  waitForRouteSettled,
} from "./review-routes";
import { stubRecording } from "./stub/selection";

/** The fewest elements a page's own region (`[data-testid="main-content"]`) holds once it has
 *  drawn, unless the route names a floor of its own (`minElements`) with why. */
export const MIN_ELEMENTS = 100;

const HEIGHT = 900;

/** The faces the rows draw the app's font stacks in, from the files committed under `e2e/fonts/`
 *  (each directory holds its licence), in the faces CI's Chromium resolves today (read with
 *  `CSS.getPlatformFontsForNode`). The pages load no font file for these stacks, so each machine
 *  draws them in what it holds, and the list's exact counts follow the text's width. Each face is
 *  declared under the first family its stack names, and an installed font of that name loses to
 *  it on any browser. A stack whose first family is a keyword some browser resolves itself
 *  (`ui-monospace`, `-apple-system`) cannot be won that way, since `@font-face` does not override
 *  a keyword, so the two stacks that open with one, which are Tailwind's variables, are set below
 *  to open with their pinned face:
 *  - `Inter`, the root's first family, written on `:root` in `web/src/styles.css` (every page but
 *    the new issue page, which ships its own face): DejaVu Sans 2.37.
 *  - `--font-mono`, Tailwind's `font-mono`, which `code`, `kbd`, `samp` and `pre` take through
 *    `--default-mono-font-family`: set to open with `Liberation Mono`, Liberation Mono 2.1.5, the
 *    face its `"Liberation Mono"` gives on Linux.
 *  - `--font-sans`, Tailwind's `font-sans`: set to open with `Liberation Sans`, Liberation Sans
 *    2.1.5, the face its `Arial` gives on Linux. The new issue page sets its own `--font-sans` on
 *    `html:has([data-issue-page])`, which outranks this sheet's `:root`.
 *  - `SF Mono`, the first family of the document editor's code stack (`.milkdown code`, in the
 *    editor's own sheet), and `JetBrains Mono`, the diagrams' (`.mono` in a Mermaid picture):
 *    DejaVu Sans Mono 2.37.
 *  Each is a Book and a Bold face. A weight between is matched to them as the browser matches it
 *  to the installed fonts, and italic is drawn slanted from Book; a monospace face's advances do
 *  not change with its slant, and that machine holds no DejaVu Sans Oblique. */
const PINNED_FACES = [
  ...["Inter"].flatMap((family) => [
    { dir: "dejavu", family, file: "DejaVuSans.ttf", weight: 400 },
    { dir: "dejavu", family, file: "DejaVuSans-Bold.ttf", weight: 700 },
  ]),
  ...["Liberation Mono"].flatMap((family) => [
    { dir: "liberation", family, file: "LiberationMono-Regular.ttf", weight: 400 },
    { dir: "liberation", family, file: "LiberationMono-Bold.ttf", weight: 700 },
  ]),
  ...["Liberation Sans"].flatMap((family) => [
    { dir: "liberation", family, file: "LiberationSans-Regular.ttf", weight: 400 },
    { dir: "liberation", family, file: "LiberationSans-Bold.ttf", weight: 700 },
  ]),
  ...["SF Mono", "JetBrains Mono"].flatMap((family) => [
    { dir: "dejavu", family, file: "DejaVuSansMono.ttf", weight: 400 },
    { dir: "dejavu", family, file: "DejaVuSansMono-Bold.ttf", weight: 700 },
  ]),
];
/** The family names those faces are declared under, which every stack a row reads opens with
 *  (`e2e/layout-measure.stub.e2e.ts` holds the app's stacks to it). */
export const PINNED_FAMILIES: readonly string[] = [
  ...new Set(PINNED_FACES.map((face) => face.family)),
];
const PINNED_FACE_PATH = "/__layout-fonts/";
/** The faces, and Tailwind's two font variables opened with their pinned face. */
export const PINNED_FACE_SHEET = [
  ...PINNED_FACES.map(
    ({ dir, family, file, weight }) =>
      `@font-face { font-family: ${JSON.stringify(family)}; font-style: normal; font-weight: ${weight}; src: url("${PINNED_FACE_PATH}${dir}/${file}") format("truetype"); }`
  ),
  ':root { --font-mono: "Liberation Mono", monospace; --font-sans: "Liberation Sans", sans-serif; }',
].join("\n");

/** The sheet every document a layout row loads gets before it draws: no transitions, so a width
 *  change is read settled (as `e2e/accessibility.e2e.ts` says of colours), and the pinned faces. */
const LAYOUT_SHEET = `*, *::before, *::after { transition: none !important; }\n${PINNED_FACE_SHEET}`;
/** The id of that sheet's `style` element, so it is added to a document once. */
const LAYOUT_SHEET_ID = "layout-pinned-sheet";

const pinnedPages = new WeakSet<Page>();

/** Adds the layout sheet to every document the page loads from now on, before its first frame,
 *  and answers the faces' requests from `e2e/fonts/`; once per page. An init script, not a style
 *  tag added after the load: a page can replace its document after `page.goto` returns - a
 *  reload for a chunk that failed to download (`features/shell/DeploymentResilience.tsx`),
 *  which a loaded box can provoke - and a tag added then lands in the old document, or fails
 *  with "Execution context was destroyed". The script runs before the document's own scripts,
 *  when it may hold no root element yet, so it waits for the root element if it has to. */
async function installLayoutSheet(page: Page): Promise<void> {
  if (pinnedPages.has(page)) return;
  pinnedPages.add(page);
  await page.route(`**${PINNED_FACE_PATH}**`, async (route) => {
    const asked = new URL(route.request().url()).pathname.slice(PINNED_FACE_PATH.length);
    const face = PINNED_FACES.find((candidate) => `${candidate.dir}/${candidate.file}` === asked);
    if (face === undefined) {
      await route.fulfill({ body: `no pinned face ${asked}`, status: 404 });
      return;
    }
    await route.fulfill({
      body: readFileSync(new URL(`./fonts/${face.dir}/${face.file}`, import.meta.url)),
      contentType: "font/ttf",
    });
  });
  await page.addInitScript(addLayoutSheet, { id: LAYOUT_SHEET_ID, sheet: LAYOUT_SHEET });
}

/** Adds the sheet to the document it runs in, once: now when the document has a root element,
 *  else as soon as it has one. Runs in the page, so it closes over nothing. */
function addLayoutSheet({ id, sheet }: { id: string; sheet: string }): void {
  const add = (): boolean => {
    if (document.getElementById(id) !== null) return true;
    const root = document.documentElement;
    if (root === null) return false;
    const style = document.createElement("style");
    style.id = id;
    style.textContent = sheet;
    root.appendChild(style);
    return true;
  };
  if (add()) return;
  const observer = new MutationObserver(() => {
    if (add()) observer.disconnect();
  });
  observer.observe(document, { childList: true });
}

/** Fails unless every pinned face loaded in the page's current document. A route that stopped
 *  answering, or a sheet that never reached the page, would leave the text in the host's own
 *  faces, which only a host with other fonts than CI's would show; `document.fonts.ready`
 *  resolves either way. Load and check the declared faces themselves, including both families
 *  that share each DejaVu Mono source, rather than relying on a family query's matched faces. */
async function expectPinnedFacesLoaded(page: Page): Promise<void> {
  const wanted = PINNED_FACES.map(({ family, weight }) => ({ family, weight }));
  const unloaded = await page.evaluate(async (faces) => {
    const missing: string[] = [];
    const declared = Array.from(document.fonts);
    for (const { family, weight } of faces) {
      const matching = declared.filter(
        (face) =>
          face.family.replace(/^["']|["']$/g, "") === family && face.weight === String(weight)
      );
      if (matching.length === 0) {
        missing.push(`${family} ${weight}`);
        continue;
      }
      try {
        await Promise.all(matching.map((face) => face.load()));
        if (matching.some((face) => face.status !== "loaded")) {
          missing.push(`${family} ${weight}`);
        }
      } catch {
        missing.push(`${family} ${weight} (load rejected)`);
      }
    }
    return missing;
  }, wanted);
  expect(unloaded, "pinned faces that did not load: the font route or the sheet is broken").toEqual(
    []
  );
}

/** Draws the page's text in the pinned faces, and waits until each has loaded in the current
 *  document. From the first call on, every document the page loads gets the sheet before it
 *  draws; the current one gets it now if it has not. Call it before reading anything whose size
 *  follows its text: the layout rows do, and so may any row that measures text, such as a
 *  header's height. */
export async function pinFontFaces(page: Page): Promise<void> {
  await installLayoutSheet(page);
  await page.evaluate(addLayoutSheet, { id: LAYOUT_SHEET_ID, sheet: LAYOUT_SHEET });
  await expectPinnedFacesLoaded(page);
}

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

function placeText(place: ReadingPlace): string {
  return `${place.route} in ${place.state ?? "plain load"} at ${place.width} px`;
}

function roundHundredths(value: number): number {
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

/** Reads the elements of the list the reader sets in their place, in the load of `place` that
 *  `load` names (`measureWidths`' `parts`), and judges them (`judgeListParts`). */
async function readListParts(
  page: Page,
  place: ReadingPlace,
  list: NonNullable<LayoutRoute["readerSetList"]>,
  load: string
): Promise<LayoutFailure[]> {
  const reading = await page.evaluate(measureWidths, {
    parts: { row: list.row, within: list.list },
  });
  return judgeListParts(place, load, reading, list.row);
}

/** The prefix of the keys the Inbox keeps the list's width under, one per reader
 *  (`useListWidth` in `PaneDivider.tsx`, `userPreferenceStorageKey`). */
const LIST_WIDTH_KEY_PREFIX = userPreferenceStorageKey("", "inbox.list-width");

/**
 * The second load of the width rule's `c-width` reading of the list the reader sets: the row
 * drags the divider, as a reader does, to its widest position (`aria-valuemax`), then reads that
 * the list stands at that position and the pane beside it at `paneWidth`, each within 1 px, and
 * that the browser kept the width for the reader as that one value, which makes no server write.
 * The list's margin box is the grid track the divider sets: its box bleeds 20 px into the inset
 * beside it (`-ml-5`), so its border box is wider than the track. Then it reads the list's own
 * elements as the first load does (`readListParts`), and clears the kept width, so the next load
 * opens the list at the width it opens at again.
 */
async function readWidestList(
  page: Page,
  place: ReadingPlace,
  list: NonNullable<LayoutRoute["readerSetList"]>
): Promise<LayoutFailure[]> {
  const fail = (message: string): LayoutFailure => ({
    message: `${placeText(place)}, with the list dragged to its widest: ${message}`,
    place,
    type: "width-rule",
  });
  const divider = page.locator(list.divider);
  try {
    const valueMax = await divider.getAttribute("aria-valuemax");
    const valueNow = await divider.getAttribute("aria-valuenow");
    const [max, now] = [valueMax, valueNow].map((value) =>
      value === null || value.trim() === "" ? Number.NaN : Number(value)
    );
    if (!Number.isFinite(max) || !Number.isFinite(now))
      return [
        fail(
          `${list.divider} has aria-valuemax ${JSON.stringify(valueMax)} and aria-valuenow ${JSON.stringify(valueNow)}, not two numbers`
        ),
      ];
    // One read is enough: the line was just found with both its aria values, so it stands drawn.
    const line = await divider.boundingBox();
    if (line === null) return [fail(`${list.divider} has no box`)];
    const x = line.x + line.width / 2;
    const y = line.y + Math.min(line.height / 2, 200);
    await page.mouse.move(x, y);
    await page.mouse.down();
    // Past the widest position, where the line stops, as a reader's drag overshoots it.
    await page.mouse.move(x + max - now + 40, y, { steps: 8 });
    await page.mouse.up();
    // The drag is done when the line says so (`PaneDivider`'s `aria-valuenow`); whether the list
    // and the pane follow it is read after, so a list that ignores the reader's width is named.
    await expect(
      divider,
      `the divider drag moves the line to its widest, ${max} px`
    ).toHaveAttribute("aria-valuenow", String(max), { timeout: expectTimeout });
    await boxesStill(page, "main *", "the Inbox stopped moving after the drag", false);
    // One read is enough: `boxesStill` saw two frames in which no box in the page moved.
    const drawn = await page.evaluate(
      ({ divider, list, prefix }) => {
        const listElement = document.querySelector(list);
        const pane = document.querySelector(divider)?.nextElementSibling;
        if (listElement === null || pane == null) return undefined;
        const style = getComputedStyle(listElement);
        return {
          list:
            listElement.getBoundingClientRect().width +
            (Number.parseFloat(style.marginLeft) || 0) +
            (Number.parseFloat(style.marginRight) || 0),
          pane: pane.getBoundingClientRect().width,
          stored: Object.keys(localStorage)
            .filter((key) => key.startsWith(prefix))
            .map((key) => localStorage.getItem(key) ?? ""),
        };
      },
      { divider: list.divider, list: list.list, prefix: LIST_WIDTH_KEY_PREFIX }
    );
    if (drawn === undefined)
      return [fail(`${list.list} or the pane beside ${list.divider} is not drawn`)];
    const failures: LayoutFailure[] = [];
    if (Math.abs(drawn.list - max) > 1)
      failures.push(
        fail(
          `${list.list} is ${roundHundredths(drawn.list)} px wide with its margins, where the divider stands at ${max} px`
        )
      );
    if (Math.abs(drawn.pane - list.paneWidth) > 1)
      failures.push(
        fail(
          `the pane beside ${list.divider} is ${roundHundredths(drawn.pane)} px wide, not ${list.paneWidth} px`
        )
      );
    if (drawn.stored.length !== 1 || drawn.stored[0] !== String(max))
      failures.push(
        fail(`the browser kept the list width as ${JSON.stringify(drawn.stored)}, not one "${max}"`)
      );
    failures.push(
      ...(await readListParts(page, place, list, `with the list dragged to its widest, ${max} px`))
    );
    return failures;
  } finally {
    await page.evaluate((prefix) => {
      for (const key of Object.keys(localStorage))
        if (key.startsWith(prefix)) localStorage.removeItem(key);
    }, LIST_WIDTH_KEY_PREFIX);
  }
}

/** Polls until two animation frames pass in which no element `selector` matches moves, changes
 *  size, appears or disappears; with `withVisibility`, nor changes its `visibility`. */
async function boxesStill(
  page: Page,
  selector: string,
  message: string,
  withVisibility: boolean
): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(
          ({ selector, withVisibility }) => {
            const boxes = () =>
              [...document.querySelectorAll(selector)]
                .map((element) => {
                  const { height, width, x, y } = element.getBoundingClientRect();
                  const box = `${x},${y},${width},${height}`;
                  return withVisibility ? `${box},${getComputedStyle(element).visibility}` : box;
                })
                .join(";");
            const before = boxes();
            const still = Promise.withResolvers<boolean>();
            requestAnimationFrame(() =>
              requestAnimationFrame(() => still.resolve(boxes() === before))
            );
            return still.promise;
          },
          { selector, withVisibility }
        ),
      { intervals: [50], message, timeout: expectTimeout }
    )
    .toBe(true);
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

/** How many times a load is issued again after the browser cancels it with
 *  `net::ERR_NETWORK_CHANGED`. Chromium cancels every request in flight when it sees the host's
 *  network addresses change, which a busy host does as other jobs start containers: a lazy chunk
 *  it cancels makes the app reload itself (`features/shell/DeploymentResilience.tsx`), and a
 *  document it cancels fails `page.goto` before anything is drawn (both seen in traces of the
 *  agents row under load). Nothing was committed then, so loading again is the same load. */
const NETWORK_CHANGE_RETRIES = 2;

const NETWORK_CHANGED = "net::ERR_NETWORK_CHANGED";

/** Runs `load` until it does not fail for a network change, at most `NETWORK_CHANGE_RETRIES`
 *  times more; any other failure, or the last of those, is thrown. A failure is a network change
 *  when its message says `net::ERR_NETWORK_CHANGED`, or when `documentFailure` - the failure of
 *  the load's own document request - does: Playwright reports some such loads only as a
 *  navigation to Chromium's error page that interrupted them (seen in dispatch://INFRA-5200's
 *  reproduction under address changes). */
export async function loadRetryingNetworkChange(
  load: () => Promise<unknown>,
  documentFailure: () => Promise<string | undefined> = async () => undefined
): Promise<void> {
  for (let retries = 0; ; retries += 1) {
    try {
      await load();
      return;
    } catch (error) {
      const changed =
        (error instanceof Error && error.message.includes(NETWORK_CHANGED)) ||
        (await documentFailure()) === NETWORK_CHANGED;
      if (!changed || retries >= NETWORK_CHANGE_RETRIES) throw error;
    }
  }
}

/** Loads `address` fresh and waits until `route` has settled, reading the page's requests from
 *  `requests`. The layout sheet is already in every document the page loads
 *  (`installLayoutSheet`), so a document the page replaces on its own after the load has it too,
 *  and the settle wait follows the page to that document. */
async function loadSettled(
  page: Page,
  route: LayoutRoute,
  address: string,
  requests: RouteAnsweredRequests
): Promise<void> {
  await loadRetryingNetworkChange(
    () => page.goto(address),
    async () =>
      (await page.requests())
        .filter((request) => request.isNavigationRequest() && request.frame() === page.mainFrame())
        .at(-1)
        ?.failure()?.errorText
  );
  await waitForRouteSettled(page, route, requests);
}

/** A document's reads must stay quiet this long to allow requests chained on earlier answers
 *  (a pull request's check runs, then its workflow runs, `GitHubLink.tsx`) to start. */
const READS_QUIET_MS = 250;

/** Returns when no reads from the current document have been in flight for `READS_QUIET_MS`,
 *  or at `timeout`. The CDP tracker counts a read until loadingFinished or loadingFailed,
 *  not just until its headers arrive, and leaves out replaced documents' reads. */
export async function waitForQuietRequests(
  inFlight: RouteAnsweredRequests["inFlight"],
  timeout = expectTimeout
): Promise<void> {
  const deadline = performance.now() + timeout;
  let quietSince: number | undefined;
  for (;;) {
    const now = performance.now();
    if ((await inFlight()).length > 0) {
      quietSince = undefined;
    } else {
      quietSince ??= now;
      if (now - quietSince >= READS_QUIET_MS) return;
    }
    const remaining = deadline - performance.now();
    if (remaining <= 0) return;
    // Pace the checks, without sleeping past the deadline.
    await sleep(Math.min(50, remaining));
  }
}

/** Before a recording row leaves a document, gives its reads time to finish their bodies for
 *  the HAR recorder. Replay does not write a recording and skips this wait. */
async function drainLayoutRequests(inFlight: RouteAnsweredRequests["inFlight"]): Promise<void> {
  if (stubRecording()) await waitForQuietRequests(inFlight);
}

/** A web font that lands after the wait widens every line it sets. */
async function waitForLayoutFonts(page: Page): Promise<void> {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await expectPinnedFacesLoaded(page);
}

/** Lets reads finish before waiting for boxes inside `[data-issue-page]` to stop moving,
 *  appearing or disappearing over two frames. The read wait gives up at its bound. The box wait
 *  fails the reading at its bound. Equal-B comparisons read two documents; late header reads,
 *  pull-request checks and label reflow must finish before either body's snapshot is taken.
 *  Settling the page is separate from comparing its body subtree. */
async function settleForComparison(
  page: Page,
  inFlight: RouteAnsweredRequests["inFlight"]
): Promise<void> {
  await waitForQuietRequests(inFlight);
  await boxesStill(page, "[data-issue-page] *", "the issue page stopped moving", true);
}

/** The groups a reading of `route` must mark: the route's own, and in a state the state's too,
 *  since a state draws on the page its route loads. */
export function requiredGroupsOf(
  route: Pick<LayoutRoute, "requiredGroups">,
  state?: Pick<LayoutState, "requiredGroups">
): string[] {
  return [...(route.requiredGroups ?? []), ...(state?.requiredGroups ?? [])];
}

/** Both the time budget and the readings use this sorted union. */
export function layoutWidthsOf(route: Pick<LayoutRoute, "extraWidths">): number[] {
  return [...new Set([...LAYOUT_WIDTHS, ...(route.extraWidths ?? [])])].sort((a, b) => a - b);
}

/** Supply the candidate's rail allocation below the shell's navigation breakpoint. */
const WITH_RAIL_ROOM = `
  [data-page-frame] > div { --issue-rail-width: 3.5rem !important; }
  [data-issue-page] [aria-label="Open navigation"] { display: none !important; }
`;

// Mirror the box-changing declarations of the touch floor: styles.css's
// `@media (width < 80rem) and (any-pointer: coarse)` blocks, the classes of its `touch-floor`
// variant, and a `max-xl:` class a control carries that sizes it for touch. The first two hold
// only where a pointer of the device is coarse, which a desktop row's browser reports as fine, so
// there they take nothing off; they hold the reading wherever a row's browser does report a coarse
// pointer. The touch floor belongs to the shell, so compare without it when only the reference
// window has it. Keep every other window rule in the comparison. The growing text box
// keeps its own min-h-24 without the floor. The badge trigger's existing 6 px overhang
// is a viewport touch target at either pointer, so its margins are normalized too.
const WITHOUT_TOUCH_FLOOR = `
  input, select, textarea,
  [data-issue-page] [data-issue-header] :is(select, textarea):not([role="menu"] *):not([role="dialog"] *) {
    font-size: revert-layer;
  }
  button, a:not(.prose a):not(.dispatch-inline-link),
  input:not([type="checkbox"]):not([type="radio"]), select, textarea,
  [data-filter-row] :is(button, a, input, select):not([role="menu"] *):not([role="dialog"] *),
  [data-issue-page] [data-issue-header] :is(button, a, select, textarea):not([role="menu"] *):not([role="dialog"] *) {
    min-width: revert-layer;
    min-height: revert-layer;
  }
  button, a:not(.prose a):not(.dispatch-inline-link) {
    display: revert-layer;
    align-items: revert-layer;
  }
  .prose a, .dispatch-inline-link { padding-block: revert-layer; }
  label:has(input[type="checkbox"]), label:has(input[type="radio"]) { min-height: revert-layer; }
  @layer utilities {
    [class~="min-h-24"][class~="touch-floor:min-h-[calc(2lh+1rem+2px)]!"] { min-height: 6rem !important; }
    [class~="layout-md:max-xl:-my-1.5"] { margin-block: 0; }
  }
`;

type LayoutRead =
  | { readonly kind: "route"; readonly width: number; readonly state?: LayoutState }
  | {
      readonly kind: "pair";
      readonly width: number;
      readonly body?: number;
      readonly state: LayoutState;
    }
  | {
      readonly kind: "inset" | "contents-switch" | "text-resize";
      readonly width: number;
      readonly body: number;
    };

/** The case descriptor partitions comparisons and counts only the loads this mode executes. */
export function layoutReadsOf({ route, mode }: LayoutCase): LayoutRead[] {
  const reads: LayoutRead[] = [];
  if (mode !== "pairs") {
    for (const width of layoutWidthsOf(route)) {
      reads.push({ kind: "route", width });
      for (const state of route.states ?? []) {
        if (state.widths === undefined || state.widths.includes(width))
          reads.push({ kind: "route", state, width });
      }
    }
  }
  if (mode !== "unmodified" && route.newIssuePage === true) {
    for (const state of route.bodyStates ?? []) {
      for (const width of LIVE_BODY_WIDTHS) reads.push({ kind: "pair", state, width });
      for (const { viewport, body } of BODY_FRAME_TUPLES)
        reads.push({ kind: "pair", state, width: viewport, body });
    }
    reads.push({ kind: "inset", width: 896, body: 544 });
    if (route.issueView === "conversation")
      reads.push({ kind: "contents-switch", width: 1440, body: 1056 });
    if (["conversation", "decisions", "verification"].includes(route.issueView ?? ""))
      reads.push({ kind: "text-resize", width: 1440, body: 1056 });
  }
  return reads;
}

/** The widths at which a plain route read of a route with document comments holds them through
 *  every sidebar disclosure (`preserveDocumentComments`): a phone, the middle band, a desktop. */
const COMMENT_PRESERVATION_WIDTHS: readonly number[] = [390, 900, 1440];

/** The steps of `preserveDocumentComments` at `width` that wait on the page, in the bands it
 *  reads from the viewport. Each list of the stress issue's sidebar drawn past its cap takes one
 *  press of its "+N"; `ISSUE_DETAILS_GROUPS` names those lists, so their count is that list's
 *  length. History and the collaborators are one disclosure each. A phone first exercises the
 *  sidebar with the sheet closed, then reopens the sheet and proves the page under it inert
 *  (`expectSheetInert`); the middle band folds the sidebar by press and by Shift+M, and opens it
 *  again where it is shut. */
function commentPreservationSteps(width: number): number {
  const disclosures = ISSUE_DETAILS_GROUPS.length + 2;
  if (width <= 761) return 2 + disclosures;
  if (width < 1280) return 3 + disclosures;
  return disclosures;
}

/** The reads one `read` of `route` counts toward its row's time: each fresh load, a pair's
 *  reference among them. A route with document comments counts its real work as reads too: the
 *  document's opening on each load (Enter on the anchored block's row and the draw), a route
 *  read's press on the mark that opens the drawer or the phone's sheet, and, on a plain route
 *  read at a preservation width, each step of `preserveDocumentComments` that waits on the
 *  page. A route read at 3840 px in the state that holds open a list the reader sets
 *  (`readerSetList`) counts two more: its second load and the drag of the divider in it, which
 *  puts the list at its widest (`readWidestList`). */
export function countedReadsOf(
  route: Pick<LayoutRoute, "documentComments" | "newIssuePage" | "readerSetList">,
  read: LayoutRead
): number {
  const loads = read.kind === "pair" ? 2 : 1;
  const widest =
    read.kind === "route" &&
    read.width === 3840 &&
    route.readerSetList !== undefined &&
    read.state?.name === route.readerSetList.state
      ? 2
      : 0;
  if (route.documentComments !== true) return loads + widest;
  if (read.kind !== "route") return loads * 2;
  const preserved =
    route.newIssuePage === true &&
    read.state === undefined &&
    COMMENT_PRESERVATION_WIDTHS.includes(read.width);
  return 3 + widest + (preserved ? commentPreservationSteps(read.width) : 0);
}

/** Six seconds per counted read (`countedReadsOf`), each pair's reference among them, never
 *  under 60 s; no duplicated route cost. */
export function layoutRowTimeoutMs(layoutCase: LayoutCase): number {
  const counted = layoutReadsOf(layoutCase).reduce(
    (total, read) => total + countedReadsOf(layoutCase.route, read),
    0
  );
  return Math.max(60_000, counted * 6_000);
}

/** Only checked shell inputs may differ between equal-B drawings: the shared inset, the rail,
 *  the touch floor, and two heights that come from the window and from the identity band laid
 *  out at P, not from B: the staged editor box's cap (`holdBoxInRow`) and the Contents pane's
 *  height (`IssueContentsPane`). */
export function bodyReferenceStyle(
  candidate: FrameReading,
  referenceViewport: number,
  editorBox?: CheckedEditorBoxCap,
  contentsPane?: number
): string {
  const inset = candidate.page.right - candidate.page.left >= 48 * candidate.rem ? 24 : 14;
  return (
    `[data-page-frame] > div { --page-inset: ${inset}px !important; }\n` +
    (referenceViewport < 768 && candidate.rail === 56 ? WITH_RAIL_ROOM : "") +
    (candidate.viewport >= 1280 && referenceViewport < 1280 ? WITHOUT_TOUCH_FLOOR : "") +
    (editorBox === undefined
      ? ""
      : `[data-node-row][data-row-key=${JSON.stringify(editorBox.rowKey)}] [data-editor-box] { max-height: ${editorBox.cap}px !important; }\n`) +
    (contentsPane === undefined
      ? ""
      : `[data-testid="issue-contents"] { height: ${contentsPane}px !important; }\n`)
  );
}

/** Executes the same reading list that emission, recording readers and the timeout model use. */
export async function checkLayout(
  page: Page,
  layoutCase: LayoutCase,
  seed: LayoutSeed
): Promise<void> {
  const { route } = layoutCase;
  await route.prepare?.(page.context());
  await route.setup?.(page);
  await installLayoutSheet(page);
  await installBodyProof(page);
  await installEditorBoxProbe(page);
  const requests = await trackDocumentRequests(page);
  const { inFlight } = requests;
  await fixLayoutTime(page, Date.parse(seed.seededAt) + 60_000);
  const address = route.path(seed);
  const failures: LayoutFailure[] = [];
  // Keyed by the reading's state name (`ReadingPlace.state`), so each sidebar disclosure and the
  // comment-preservation reading keep their own baselines beside the plain load's.
  const overlaysAt1440 = new Map<string | undefined, WidthReading["overlays"]>();
  const widthsAt2560 = new Map<string | undefined, WidthReading>();
  // Set before each navigation is attempted, so a load whose ready wait fails still drains.
  let documentNeedsDrain = false;
  // The writes the current reading's held documents made (`armWrites`), each named by its load
  // on a body-only input, where the reading loads a candidate and a reference.
  let readingWrites: string[] = [];
  let heldLoad: string | undefined;
  const takeHeldWrites = () => {
    for (const write of disarmWrites(page))
      readingWrites.push(heldLoad === undefined ? write : `${heldLoad}: ${write}`);
  };
  const load = async (width: number, body?: number) => {
    await page.mouse.move(0, 0);
    await nextBodyInput(page, body);
    await page.setViewportSize({ height: HEIGHT, width });
    // One drain covers reads the left document started before and after this resize.
    if (documentNeedsDrain) await drainLayoutRequests(inFlight);
    documentNeedsDrain = true;
    // A held document stays held until this navigation leaves it, and its writes stay with the
    // reading. The next document's own load, its issue read mark among it, precedes its `open`.
    takeHeldWrites();
    await loadSettled(page, route, address, requests);
    await waitForLayoutFonts(page);
  };
  // From the reader's way in until the next navigation or the reading's end the page writes
  // nothing: no HTTP write and no document update, only presence (`armWrites`).
  const openRoute = async (bodyOnly: boolean, loadName?: string) => {
    if (route.open === undefined) return;
    heldLoad = loadName;
    armWrites(page);
    await route.open(page, seed, { bodyOnly });
  };
  const unmodified = async (place: ReadingPlace, state?: LayoutState) => {
    failures.push(
      ...judgeReading(place, await page.evaluate(measureLayout), {
        groups: requiredGroupsOf(route, state),
        minElements: route.minElements?.count,
      })
    );
    const baseline = place.width === 3840 ? widthsAt2560.get(place.state) : undefined;
    const widths = await page.evaluate(measureWidths, {
      expectColumn: route.noColumn === undefined,
      grownFrom:
        baseline === undefined
          ? undefined
          : Object.fromEntries(baseline.blocks.map(({ key, width }) => [key, width])),
    });
    if (place.width === 1440) overlaysAt1440.set(place.state, widths.overlays);
    failures.push(...judgeWidths(place, widths, overlaysAt1440.get(place.state)));
    if (place.width === 2560) widthsAt2560.set(place.state, widths);
    if (baseline !== undefined) failures.push(...judgeGrowth(place, baseline, widths));
    if (route.newIssuePage === true) {
      failures.push(
        ...judgeIssueGeometry(place, await page.evaluate(measureIssueGeometry, { controls: true }))
      );
      if (layoutCase.scrollbar === "classic" && [1280, 1440].includes(place.width)) {
        expect(
          widths.frames?.clientWidth,
          "the unmodified row requires a classic scrollbar"
        ).toBeLessThan(place.width);
        if (route.documentComments === true) {
          const frames = widths.frames;
          expect(frames, "simultaneous sidebar/comment inputs").toBeDefined();
          if (frames === undefined) throw new Error("No simultaneous P/B reading");
          expect(frames.comment, "the real comment drawer remains open").toBeGreaterThan(0);
          expect(
            frames.page.right - frames.page.left,
            "the retained drawer must leave P >= 768"
          ).toBeGreaterThanOrEqual(768);
        }
      }
    }
  };
  for (const read of layoutReadsOf(layoutCase)) {
    const state = "state" in read ? read.state : undefined;
    const place: ReadingPlace = {
      route: route.name,
      state: state?.name ?? (read.kind === "route" ? undefined : read.kind),
      width: read.width,
    };
    try {
      if (read.kind === "route") {
        await load(read.width);
        await openRoute(false);
        await state?.act(page, seed);
        await waitForRouteSettled(page, route, requests);
        if (route.newIssuePage === true) await settleForComparison(page, inFlight);
        await unmodified(place, state);
        // The list the reader sets is read in its own elements in two loads of its state at
        // 3840 px: this one, at the width it opens at, and a fresh one with it dragged to its
        // widest (the width rule's `c-width` reading).
        const list = route.readerSetList;
        if (list !== undefined && state?.name === list.state && read.width === 3840) {
          failures.push(
            ...(await readListParts(page, place, list, "with the list at the width it opens at"))
          );
          await load(read.width);
          await openRoute(false);
          await state.act(page, seed);
          await waitForRouteSettled(page, route, requests);
          failures.push(...(await readWidestList(page, place, list)));
        }
        if (route.newIssuePage === true && state === undefined) {
          // A phone's marked comment is a modal, so its disclosure ordering is handled below.
          if (!(route.documentComments === true && read.width <= 761)) {
            await exerciseSidebar(page, async (name) => {
              await settleForComparison(page, inFlight);
              await unmodified({ ...place, state: name });
            });
          }
          if (route.documentComments === true && COMMENT_PRESERVATION_WIDTHS.includes(read.width)) {
            await preserveDocumentComments(page, seed);
            await settleForComparison(page, inFlight);
            await unmodified({ ...place, state: "comments-preserved" });
          }
        }
        continue;
      }
      await load(read.width, read.body);
      // Every body-only load takes the route's way in, with the external panels left closed.
      await openRoute(true, "candidate");
      await state?.act(page, seed);
      await settleForComparison(page, inFlight);
      const candidate = await readBodyInput(page, read.width, read.body);
      // These checks must pass on BOTH original loads, before any normalization can mask a fault.
      expect(
        judgeWidths(place, candidate).map(({ message }) => message),
        "unmodified candidate P/B/font/rail/inset"
      ).toEqual([]);
      const frames = candidate.frames;
      if (frames === undefined) throw new Error("The candidate has no measured P/B inputs");
      const body = frames.body.right - frames.body.left;
      // The original candidate is settled; validate Referenced by before any shell normalization.
      const originalCandidate = await page.evaluate(measureIssueGeometry, {
        snapshot: true,
        comparisonViewport: read.kind === "pair" ? body : undefined,
      });
      expect(
        judgeIssueGeometry(place, originalCandidate).map(({ message }) => message),
        "unmodified candidate geometry and Referenced by placement/inset edges"
      ).toEqual([]);
      const candidateBox = judgeEditorBoxCaps(
        `${placeText(place)}, unmodified candidate`,
        await page.evaluate(readEditorBoxCaps)
      );
      expect(candidateBox.failures, "unmodified candidate staged editor box cap").toEqual([]);
      if (read.kind === "inset") {
        expect(frames.page.right - frames.page.left, "declared P").toBe(896);
        expect(frames.body.right - frames.body.left, "declared B").toBe(544);
        expect(candidate.column?.inset, "P, not B, chooses the inset").toBe(24);
        continue;
      }
      if (read.kind === "contents-switch") {
        await exerciseContentsSwitch(page);
        continue;
      }
      if (read.kind === "text-resize") {
        const expectedNode = await prepareWholeText(page, seed, route.issueView);
        await settleForComparison(page, inFlight);
        await expectWholeRenderedText(page, expectedNode);
        await resizeBodyInput(page, 640);
        await settleForComparison(page, inFlight);
        await expectWholeRenderedText(page, expectedNode);
        await resizeBodyInput(page, 1056);
        await settleForComparison(page, inFlight);
        await expectWholeRenderedText(page, expectedNode);
        continue;
      }
      if (route.issueView === "conversation" && read.body !== undefined && !state?.pinnedFoot)
        await expectContentsFit(page, true);
      const open = originalCandidate;
      // The candidate's Contents pane height, which its own rule checked above.
      const candidatePane = open.snapshot?.elements.find(
        (entry) => entry.contentsHeight !== undefined
      )?.box.height;
      expect(Number.isInteger(body), "the live measured B must be an exact viewport input").toBe(
        true
      );
      await load(body, read.body === undefined ? undefined : body);
      await openRoute(true, `reference at ${body} px`);
      await state?.act(page, seed);
      await settleForComparison(page, inFlight);
      const reference = await readBodyInput(page, body, read.body === undefined ? undefined : body);
      expect(
        judgeWidths({ ...place, width: body }, reference).map(({ message }) => message),
        "unmodified reference P/B/font/rail/inset"
      ).toEqual([]);
      expect(
        reference.frames === undefined
          ? undefined
          : reference.frames.body.right - reference.frames.body.left,
        "measured reference B equals candidate B"
      ).toBe(body);
      // The original reference is settled; its independent edges must pass before normalization.
      const originalReference = await page.evaluate(measureIssueGeometry, {
        snapshot: true,
        comparisonViewport: read.width,
      });
      expect(
        judgeIssueGeometry({ ...place, width: body }, originalReference).map(
          ({ message }) => message
        ),
        "unmodified reference geometry and Referenced by placement/inset edges"
      ).toEqual([]);
      expect(
        judgeEditorBoxCaps(
          `${placeText({ ...place, width: body })}, unmodified reference`,
          await page.evaluate(readEditorBoxCaps)
        ).failures,
        "unmodified reference staged editor box cap"
      ).toEqual([]);
      await page.addStyleTag({
        content: bodyReferenceStyle(frames, body, candidateBox.checked, candidatePane),
      });
      await settleForComparison(page, inFlight);
      expect(
        await page.locator("[data-body-frame]").evaluate((el) => el.getBoundingClientRect().width),
        "shell normalization must not change B"
      ).toBe(body);
      // The normalized reference is settled; retain its actual B without reapplying original insets.
      const closed = await page.evaluate(measureIssueGeometry, {
        snapshot: true,
        originalInsets: false,
        comparisonViewport: read.width,
        contentsHeight: candidatePane,
      });
      expect(
        judgeIssueGeometry({ ...place, width: body }, closed).map(({ message }) => message),
        "normalized reference geometry and restored measurement probe"
      ).toEqual([]);
      if (open.snapshot === undefined || closed.snapshot === undefined)
        throw new Error("A real body snapshot is missing");
      failures.push(...judgeIssuePair(place, body, open.snapshot, closed.snapshot));
    } catch (error) {
      failures.push({
        message: `${placeText(place)}: ${String(error)}`,
        place,
        type: "read-error",
      });
    } finally {
      state?.after?.(page);
      takeHeldWrites();
      const writes = readingWrites;
      readingWrites = [];
      if (writes.length > 0) {
        failures.push({
          message: `${placeText(place)}: the page wrote while the route held it to none: ${writes.join("; ")}`,
          place,
          type: "write",
        });
      }
    }
  }
  // The last document is left when the row ends; its reads finish before the HAR is kept.
  if (documentNeedsDrain) await drainLayoutRequests(inFlight);
  expect(
    failures.map(({ message }) => message),
    "layout breaches and readings that did not complete"
  ).toEqual([]);
}
