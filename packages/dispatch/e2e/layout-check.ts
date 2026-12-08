import { readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Page } from "@playwright/test";

import { DEFAULT_MARGIN_WIDTH } from "../web/src/features/margin/margin-width";
import { expectTimeout } from "./expect-timeout";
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
  measureWidths,
  type WidthReading,
  type WidthReadingOptions,
} from "./layout-measure";
import {
  type LayoutRoute,
  type LayoutSeed,
  type LayoutState,
  openNewIssueDetails,
} from "./layout-routes";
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
 *  resolves either way, so each face is asked for by its family and weight. */
async function expectPinnedFacesLoaded(page: Page): Promise<void> {
  const wanted = PINNED_FACES.map(({ family, weight }) => ({ family, weight }));
  const unloaded = await page.evaluate(async (faces) => {
    const missing: string[] = [];
    for (const { family, weight } of faces) {
      try {
        const loaded = await document.fonts.load(`${weight} 16px ${JSON.stringify(family)}`);
        if (loaded.length === 0 || loaded.some((face) => face.status !== "loaded")) {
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
        | "read-error";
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

function placeText(place: ReadingPlace, state = place.state ?? "plain load"): string {
  return `${place.route} in ${state} at ${place.width} px`;
}

function roundHundredths(value: number): number {
  return Math.round(value * 100) / 100;
}

/** Judges each width finding separately, even when several come from the same element. */
export function judgeWidths(
  place: ReadingPlace,
  reading: WidthReading,
  overlaysAt1440: WidthReading["overlays"] = []
): LayoutFailure[] {
  const where = placeText(place);
  const failures: LayoutFailure[] = [];
  const report = (detail: string) =>
    failures.push({ message: `${where}: ${detail}`, place, type: "width-rule" });
  const px = (number: number) => `${roundHundredths(number)} px`;
  for (const selector of reading.missing) report(`no visible ${selector} to measure`);
  if (reading.detailsOverlap !== undefined) {
    const { columnRight, detailsLeft } = reading.detailsOverlap;
    report(
      `Details starts at ${px(detailsLeft)} but [data-page-column] ends at ${px(columnRight)}`
    );
  }
  if (reading.column !== undefined) {
    const { content, space } = reading.column;
    const inset = 24;
    const expectedLeft = space.left + inset;
    const expectedRight = space.right - inset;
    if (Math.abs(content.left - expectedLeft) > 1 || Math.abs(content.right - expectedRight) > 1) {
      report(
        `the column [data-page-column] is ${px(content.right - content.left)} wide where the space ` +
          `less the inset is ${px(expectedRight - expectedLeft)}; edges are ${px(content.left)} and ` +
          `${px(content.right)}, expected ${px(expectedLeft)} and ${px(expectedRight)}`
      );
    }
  }
  for (const cap of reading.caps) {
    report(
      `${cap.selector} is capped at ${px(cap.width)} in a parent with ${px(cap.parentWidth)} of content width`
    );
  }
  if (place.width === 3840) {
    const baseline = new Map(overlaysAt1440.map((box) => [box.selector, box.width]));
    for (const box of reading.overlays) {
      const original = baseline.get(box.selector);
      if (original !== undefined && box.width > original) {
        report(
          `${box.selector} is ${px(box.width)} wide, more than its ${px(original)} at 1440 px`
        );
      }
    }
  }
  return failures;
}

/** Judges growth per Verification v20's `c-width` (dispatch://INFRA-6938/artifact/verification-md@v20).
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

function boxText(box: IssueBox): string {
  const [x, y, width, height] = [box.x, box.y, box.width, box.height].map(roundHundredths);
  return `(x=${x}, y=${y}, width=${width}, height=${height} px)`;
}

export function judgeIssueGeometry(place: ReadingPlace, reading: IssueGeometry): LayoutFailure[] {
  // The geometry diagnostics use the state as given, even if it is absent.
  const where = placeText(place, String(place.state));
  const details = reading.missing.map((selector) => `no visible ${selector} to measure`);
  for (const { first, second, kind, width, height } of reading.overlaps) {
    details.push(
      `${first.selector} ${boxText(first.box)} ${kind === "details" ? "reaches under" : "overlaps"} ` +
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
      : `drawn element ${difference.index + 1} moved or changed size`;
  return [
    {
      message:
        `${placeText(place, String(place.state))}: ${how}: ` +
        `${a === undefined ? "no element" : `${a.selector} ${boxText(a.box)}`} at ${place.width} px with Details open, ` +
        `${b === undefined ? "no element" : `${b.selector} ${boxText(b.box)}`} at ${referenceWidth} px with Details closed`,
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
 *  fails the reading at its bound. The Details-closed comparison (`judgeIssuePair`) compares
 *  boxes across two documents. Late reads for header controls or pull request checks can change
 *  those boxes. Resizing, including when Details opens, makes header labels measure and wrap
 *  across frames (`IssuePropertiesRow.tsx`). */
async function settleForComparison(
  page: Page,
  inFlight: RouteAnsweredRequests["inFlight"]
): Promise<void> {
  await waitForQuietRequests(inFlight);
  await expect
    .poll(
      () =>
        page.evaluate(
          () =>
            new Promise<boolean>((resolve) => {
              const boxes = () =>
                [...document.querySelectorAll("[data-issue-page] *")]
                  .map((element) => {
                    const { height, width, x, y } = element.getBoundingClientRect();
                    return `${x},${y},${width},${height},${getComputedStyle(element).visibility}`;
                  })
                  .join(";");
              const before = boxes();
              requestAnimationFrame(() => requestAnimationFrame(() => resolve(boxes() === before)));
            })
        ),
      { intervals: [50], message: "the issue page stopped moving", timeout: expectTimeout }
    )
    .toBe(true);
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

const ISSUE_PAIR_WIDTHS = new Set([768, 900, 1024, 1279, 1280, 1440, 1664, 1920, 2560, 3840]);

/** The shell's navigation under 768 px of window (`MD_VIEWPORT_QUERY`, `app.tsx`): it draws no
 *  icon rail there, so the frame holds no rail's room, and it puts its navigation button into the
 *  page's header. A reference window under 768 px takes both out, so that its frame and its page
 *  are each as wide as beside Details, where the rail stands. */
const WITH_RAIL_ROOM = `
  [data-page-frame] > div { --issue-rail-width: 3.5rem; }
  [data-issue-page] [aria-label="Open navigation"] { display: none !important; }
`;

// Mirror the box-changing declarations of the touch floor: styles.css's
// `@media (width < 80rem) and (any-pointer: coarse)` blocks, the classes of its `touch-floor`
// variant, and a `max-xl:` class a control carries that sizes it for touch. The first two hold
// only where a pointer of the device is coarse, which a desktop row's browser reports as fine, so
// there they take nothing off; they hold the reading wherever a row's browser does report a coarse
// pointer. The touch floor belongs to the shell, so compare without it when only the reference
// window has it. Keep other window rules in the comparison. The floor
// also sets the copy control's height, `--copy-box`, which an ask header's lines take: a
// reference window here is at least 896 px, past `md`, where the page without the floor draws
// that box 2rem tall. And it holds a text box that grows with its text (`growingField`,
// `web/src/theme/classes.ts`) to two of its lines, an `!important` utility that only a later rule
// of its own layer outranks: without the floor the box keeps its own `min-h-24`, 6rem. One member
// is a window class that holds at any pointer, so it is taken off in a desktop row too: the list
// trigger over a badge (`badgeSelectTrigger`, `web/src/features/issue/badge-select.ts`)
// overhangs its 32 px wrapper by 6 px above and below `xl` with `layout-md:max-xl:-my-1.5`, the
// 44 px target a touch needs; without the floor it is its wrapper's height, with no margin.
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
  :root, [data-page-frame] > * { --copy-box: 2rem; }
  @layer utilities {
    [class~="min-h-24"][class~="touch-floor:min-h-[calc(2lh+1rem+2px)]!"] { min-height: 6rem !important; }
    [class~="layout-md:max-xl:-my-1.5"] { margin-block: 0; }
  }
`;

/** The Details-closed window a reading beside Details at `width` is compared with, and the test
 *  style its run adds: always 384 px narrower (Details' default width), so the frame (which holds
 *  the rail's room) and the page beside it are each as wide as beside Details. */
export function issueReferenceOf(width: number): { width: number; style: string } | undefined {
  if (!ISSUE_PAIR_WIDTHS.has(width)) return undefined;
  const narrower = width - DEFAULT_MARGIN_WIDTH;
  if (narrower < 768) return { style: WITH_RAIL_ROOM, width: narrower };
  return { style: width >= 1280 && narrower < 1280 ? WITHOUT_TOUCH_FLOOR : "", width: narrower };
}

/** One entry per state and width, and an extra fresh load for each reference. Use this list
 *  for both execution and the time budget so adding a state cannot leave its references out. */
function layoutReadsOf(route: Pick<LayoutRoute, "states" | "extraWidths">) {
  return layoutWidthsOf(route).flatMap((width) => {
    const reference = issueReferenceOf(width);
    return [undefined, ...(route.states ?? [])].flatMap((state) => {
      if (state?.widths !== undefined && !state.widths.includes(width)) return [];
      const details = state?.details;
      if (details !== undefined && details !== "open" && reference === undefined) return [];
      const compare = details !== undefined && (details !== "open" || state?.act === undefined);
      return [{ reference: compare ? reference : undefined, state, width }];
    });
  });
}

/** Six seconds per fresh load, including the references. A reading cost 2.9 s on the Agents
 *  row of CI run 45301444362. A short row keeps Playwright's 60 s budget. */
export function layoutRowTimeoutMs(route: Pick<LayoutRoute, "states" | "extraWidths">): number {
  const readings = layoutReadsOf(route).reduce(
    (total, read) => total + (read.reference ? 2 : 1),
    0
  );
  return Math.max(60_000, readings * 6_000);
}

/** Reads `route` at every width, first as it loads, then in each state on a fresh load. A failed
 *  reading does not stop the row, so the recording can still collect later reads. */
export async function checkLayout(page: Page, route: LayoutRoute, seed: LayoutSeed): Promise<void> {
  await route.prepare?.(page.context());
  await route.setup?.(page);
  await installLayoutSheet(page);
  // The page answers from routes, so its settle wait reads requests by the document that sent
  // them (`trackDocumentRequests` says why), from before the first load.
  const requests = await trackDocumentRequests(page);
  const { inFlight } = requests;
  // A minute after the seed, held there: a relative time ("just now", "2 minutes ago", "3 weeks
  // ago") widens its column with the gap between the seed and the read, which moves with the
  // run's pace on the stack and with the recording's age in a replay. `setFixedTime` keeps the
  // page's timers running while `Date` reads the one moment for the whole row.
  await page.clock.setFixedTime(new Date(Date.parse(seed.seededAt) + 60_000));
  const address = route.path(seed);
  const minElements = route.minElements?.count;
  const failures: LayoutFailure[] = [];
  const overlaysAt1440 = new Map<LayoutState | undefined, WidthReading["overlays"]>();
  const widthsAt2560 = new Map<LayoutState | undefined, WidthReading>();
  let viewportWidth: number | undefined;
  for (const { width, state, reference } of layoutReadsOf(route)) {
    const place = { route: route.name, state: state?.name, width };
    const detailsOpen = state?.details !== undefined;
    const pinnedFoot = state?.details === "pinned-foot-pair";
    let stage = "the page";
    try {
      if (viewportWidth !== width) {
        // Do not resize under the pointer left by the last click.
        await page.mouse.move(0, 0);
        await page.setViewportSize({ height: HEIGHT, width });
        // A resize can start requests from the current document. In a recording, let those
        // requests finish before the next load. The first resize has no route document yet.
        if (viewportWidth !== undefined) await drainLayoutRequests(inFlight);
        viewportWidth = width;
      }
      await loadSettled(page, route, address, requests);
      if (detailsOpen) {
        // The outline lands on its row a frame after it draws it, and a press in between ends
        // that landing (`landOnRow`, `abortOnReaderAct` in `IssueTree.tsx`): the reference, which
        // nobody presses, would then draw a row the page beside Details does not.
        if (reference !== undefined) await settleForComparison(page, inFlight);
        await openNewIssueDetails(page);
      }
      await state?.act?.(page, seed);
      if (state !== undefined) await waitForRouteSettled(page, route, requests);
      await waitForLayoutFonts(page);
      if (detailsOpen && width > 761) await settleForComparison(page, inFlight);
      failures.push(
        ...judgeReading(place, await page.evaluate(measureLayout), {
          groups: requiredGroupsOf(route, state),
          minElements,
        })
      );
      const baseline = width === 3840 ? widthsAt2560.get(state) : undefined;
      const options: WidthReadingOptions = {
        detailsOpen,
        expectColumn: route.noColumn === undefined,
        grownFrom:
          baseline === undefined
            ? undefined
            : Object.fromEntries(baseline.blocks.map(({ key, width }) => [key, width])),
      };
      const widths = await page.evaluate(measureWidths, options);
      if (width === 1440) overlaysAt1440.set(state, widths.overlays);
      failures.push(...judgeWidths(place, widths, overlaysAt1440.get(state)));
      if (width === 2560) widthsAt2560.set(state, widths);
      if (baseline !== undefined) failures.push(...judgeGrowth(place, baseline, widths));
      if (!detailsOpen || width <= 761) continue;

      // The settle wait above lets reads finish and boxes stop moving before this sample.
      const open = await page.evaluate(measureIssueGeometry, {
        controls: state.details === "open",
        pinnedFoot,
        snapshot: reference !== undefined,
      });
      failures.push(...judgeIssueGeometry(place, open));
      if (reference === undefined || open.snapshot === undefined) continue;

      stage = `the Details-closed reference at ${reference.width} px`;
      await page.mouse.move(0, 0);
      await page.setViewportSize({ height: HEIGHT, width: reference.width });
      viewportWidth = reference.width;
      await drainLayoutRequests(inFlight);
      await loadSettled(page, route, address, requests);
      if (reference.style !== "") await page.addStyleTag({ content: reference.style });
      await expect(page.locator('[data-testid="desktop-margin-shell"][data-details]')).toBeHidden();
      await state.act?.(page, seed);
      if (state.act !== undefined) await waitForRouteSettled(page, route, requests);
      await waitForLayoutFonts(page);
      await settleForComparison(page, inFlight);
      // The comparison wait lets reads and boxes settle before sampling the Details-closed reference.
      const closed = await page.evaluate(measureIssueGeometry, { pinnedFoot, snapshot: true });
      failures.push(...judgeIssueGeometry({ ...place, width: reference.width }, closed));
      if (closed.snapshot !== undefined) {
        failures.push(...judgeIssuePair(place, reference.width, open.snapshot, closed.snapshot));
      }
    } catch (error) {
      failures.push({
        message: `${placeText(place)}: could not read ${stage}: ${String(error)}`,
        place,
        type: "read-error",
      });
    } finally {
      await drainLayoutRequests(inFlight);
      state?.after?.(page);
    }
  }
  expect(
    failures.map((failure) => failure.message),
    "layout breaches and readings that did not complete"
  ).toEqual([]);
}
