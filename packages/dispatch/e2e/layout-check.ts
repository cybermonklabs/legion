import { readFileSync } from "node:fs";

import { expect, type Page } from "@playwright/test";

import {
  LAYOUT_WIDTHS,
  type LayoutBreachKind,
  type LayoutReading,
  measureLayout,
  WIDE_WIDTHS,
} from "./layout-measure";
import type { LayoutRoute, LayoutSeed, LayoutState } from "./layout-routes";
import {
  type RouteAnsweredRequests,
  trackDocumentRequests,
  WIDE_LAYOUT_MIN_PX,
  waitForRouteSettled,
} from "./review-routes";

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
 *  (`ui-monospace`, `-apple-system`) cannot be won that way, since a declared face does not
 *  override a keyword, so the two stacks that open with one, which are Tailwind's variables, are
 *  set below to open with their pinned face:
 *  - `Inter`, the root's first family, written on `:root` in `web/src/styles.css` (every page but
 *    the new issue page, which ships its own face): DejaVu Sans 2.37.
 *  - `--font-mono`, Tailwind's `font-mono`, which `code`, `kbd`, `samp` and `pre` take through
 *    `--default-mono-font-family`: set to open with `Liberation Mono`, Liberation Mono 2.1.5, the
 *    face its `"Liberation Mono"` gives on Linux.
 *  - `--font-sans`, Tailwind's `font-sans`: set to open with `Liberation Sans`, Liberation Sans
 *    2.1.5, the face its `Arial` gives on Linux. The new issue page sets its own `--font-sans` on
 *    `html[data-issue-page-drawn]`, which outranks this sheet's `:root`.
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
/** Each pinned face by the family and weight a page asks for it and finds it under. */
const PINNED_FACE_NAMES = PINNED_FACES.map(({ family, weight }) => ({ family, weight }));
/** Tailwind's two font variables, opened with their pinned face. */
export const PINNED_STACK_SHEET =
  ':root { --font-mono: "Liberation Mono", monospace; --font-sans: "Liberation Sans", sans-serif; }';

/** The sheet every document a layout row loads gets before it draws: no transitions, so a width
 *  change is read settled (as `e2e/accessibility.e2e.ts` says of colours), and the pinned stacks. */
const LAYOUT_SHEET = `*, *::before, *::after { transition: none !important; }\n${PINNED_STACK_SHEET}`;
/** The id of that sheet's `style` element, so it is added to a document once. */
const LAYOUT_SHEET_ID = "layout-pinned-sheet";

/** A diagnostic field is absent if its read failed. */
type LayoutSheetInstall = {
  count?: number;
  installedAt?: number;
  timeOrigin?: number;
  token?: string;
};
type LayoutSheetWindow = Window & {
  __layoutPinnedFaces?: true;
  __layoutPinnedSheetInstall?: LayoutSheetInstall;
};

/** What `addLayoutSheet` gives a document: the sheet under its id, and each pinned face, made from
 *  its file's bytes, which `files` holds base64 by the file's path under `e2e/fonts/`. */
interface LayoutSheetInit {
  readonly faces: readonly {
    readonly family: string;
    readonly file: string;
    readonly weight: number;
  }[];
  readonly files: Readonly<Record<string, string>>;
  readonly id: string;
  readonly sheet: string;
}

let sheetInit: LayoutSheetInit | undefined;

/** This worker's `LayoutSheetInit`, its files read from `e2e/fonts/` the first time a page pins
 *  its faces: the files are committed and do not change during a run. */
function layoutSheetInit(): LayoutSheetInit {
  if (sheetInit === undefined) {
    const files: Record<string, string> = {};
    for (const { dir, file } of PINNED_FACES) {
      const path = `${dir}/${file}`;
      files[path] ??= readFileSync(new URL(`./fonts/${path}`, import.meta.url)).toString("base64");
    }
    sheetInit = {
      faces: PINNED_FACES.map(({ dir, family, file, weight }) => ({
        family,
        file: `${dir}/${file}`,
        weight,
      })),
      files,
      id: LAYOUT_SHEET_ID,
      sheet: LAYOUT_SHEET,
    };
  }
  return sheetInit;
}

const pinnedPages = new WeakSet<Page>();

/** Adds the layout sheet and the pinned faces to every document the page loads from now on,
 *  before its first frame; once per page. The faces are `FontFace`s each document makes from
 *  their files' bytes (`addLayoutSheet`), so no document requests a font file. A route that
 *  answered such requests would cost every load of the page: Playwright has Chromium pause each
 *  request of a routed page for the worker to answer or pass on, and keep none in its cache, so
 *  each document would download and compile the app's scripts again. An init script, not a style
 *  tag added after the load: a page can replace its document after `page.goto` returns - a
 *  reload for a chunk that failed to download (`features/shell/DeploymentResilience.tsx`),
 *  which a loaded box can provoke - and a tag added then lands in the old document, or fails
 *  with "Execution context was destroyed". The script runs before the document's own scripts,
 *  when it may hold no root element yet, so it waits for the root element if it has to. */
async function installLayoutSheet(page: Page): Promise<void> {
  if (pinnedPages.has(page)) return;
  pinnedPages.add(page);
  await page.addInitScript(addLayoutSheet, layoutSheetInit());
}

/** Adds the pinned faces to the document it runs in, once and at once, and the sheet, once: now
 *  when the document has a root element, else as soon as it has one. A face made from bytes the
 *  browser cannot read is `error`, which `expectPinnedFaces` fails on. Each insertion of the sheet
 *  is recorded on `window.__layoutPinnedSheetInstall`, which `expectPinnedFaces` reports when a
 *  face or the sheet is missing. Runs in the page, so it closes over nothing. */
function addLayoutSheet({ faces, files, id, sheet }: LayoutSheetInit): void {
  const pinned = window as LayoutSheetWindow;
  if (pinned.__layoutPinnedFaces !== true) {
    pinned.__layoutPinnedFaces = true;
    // The browser's own decoder (Chromium, Firefox and WebKit all ship it): a loop over atob's
    // characters cost each document about 70 ms of its load for the faces' 3.6 MB. The cast:
    // TypeScript's lib does not declare Uint8Array.fromBase64 yet.
    const Bytes = Uint8Array as unknown as { fromBase64(data: string): Uint8Array<ArrayBuffer> };
    const bytes = new Map<string, Uint8Array<ArrayBuffer>>();
    for (const [path, data] of Object.entries(files)) bytes.set(path, Bytes.fromBase64(data));
    for (const { family, file, weight } of faces) {
      const data = bytes.get(file) ?? new Uint8Array();
      document.fonts.add(new FontFace(family, data, { style: "normal", weight: String(weight) }));
    }
  }
  const add = (): boolean => {
    if (document.getElementById(id) !== null) return true;
    const root = document.documentElement;
    if (root === null) return false;
    const style = document.createElement("style");
    style.id = id;
    style.textContent = sheet;
    root.appendChild(style);
    const install: LayoutSheetInstall = {};
    try {
      install.count = ((window as LayoutSheetWindow).__layoutPinnedSheetInstall?.count ?? 0) + 1;
    } catch {}
    try {
      install.installedAt = performance.now();
    } catch {}
    try {
      install.timeOrigin = performance.timeOrigin;
    } catch {}
    try {
      install.token = Math.random().toString(36).slice(2, 10);
    } catch {}
    try {
      (window as LayoutSheetWindow).__layoutPinnedSheetInstall = install;
    } catch {}
    return true;
  };
  if (add()) return;
  const observer = new MutationObserver(() => {
    if (add()) observer.disconnect();
  });
  observer.observe(document, { childList: true });
}

/** Fails unless the page's current document holds the layout sheet and each pinned face as a
 *  `FontFace` that is `loaded`. A sheet or a face that never reached the document, or a face whose
 *  bytes the browser could not read, would leave its text in the host's own faces, which only a
 *  host with other fonts than CI's would show, so each is named, in `PINNED_FACES`' order.
 *  A row that pinned its faces (`pinFontFaces`) holds it once its `goto` has loaded the document,
 *  before its text is read, and a layout reading (`measureSettledPage`) once the page has
 *  settled, in the document current then. A failure's message carries what the
 *  document holds of the sheet's install and of its faces. */
export async function expectPinnedFaces(page: Page): Promise<void> {
  // This read waits inside the document until its font set is ready.
  const { diagnostics, problems } = await page.evaluate(
    async ({ faces, sheetId }) => {
      // A web font of the page's own that lands after the wait widens every line it sets. The
      // pinned faces, made from bytes, are `loaded` or `error` from the start.
      await document.fonts.ready;
      // The browser may write a family name in quotes.
      const unquoted = (family: string): string => family.trim().replace(/^(["'])(.*)\1$/s, "$2");
      const found: string[] = [];
      if (document.getElementById(sheetId) === null) found.push("no layout sheet");
      const fontFaces = [...document.fonts];
      for (const { family, weight } of faces) {
        const name = `${family} ${weight}`;
        const statuses = fontFaces
          .filter((face) => unquoted(face.family) === family && Number(face.weight) === weight)
          .map((face) => face.status);
        if (statuses.length === 0) found.push(`${name} (no FontFace)`);
        for (const status of statuses) if (status !== "loaded") found.push(`${name} (${status})`);
      }
      if (found.length === 0) return { diagnostics: null, problems: found };
      const pinned = window as LayoutSheetWindow;
      return {
        diagnostics: {
          facesMade: pinned.__layoutPinnedFaces === true,
          fontSetSize: document.fonts.size,
          fontSetStatus: document.fonts.status,
          install: pinned.__layoutPinnedSheetInstall ?? null,
          styleSheetCount: document.styleSheets.length,
          timeOrigin: performance.timeOrigin,
        },
        problems: found,
      };
    },
    { faces: PINNED_FACE_NAMES, sheetId: LAYOUT_SHEET_ID }
  );
  expect(
    problems,
    "the pinned faces or the layout sheet did not reach the document" +
      (diagnostics === null ? "" : `\nfont diagnostics: ${JSON.stringify(diagnostics)}`)
  ).toEqual([]);
}

/** Draws every document the page loads from now on in the pinned faces, from its first frame, for
 *  a row that reads anything whose size follows its text, such as a table's columns or a header's
 *  height. Call it before the page's first `goto`, then hold that the loaded document has its faces
 *  with `expectPinnedFaces`. A page that loaded a document before its first pin is refused: that
 *  document drew in other faces, and a width the page measured then stays. A face made from bytes
 *  is loaded when it is added, so the browser fires no `loadingdone` for it (Chromium), and
 *  `loadingdone` is what the app's text measures run again on, `@legion/proof-editor`'s
 *  `cell-line-widths.ts` and `nesting-room.ts` among them. A layout
 *  reading pins its faces itself (`checkLayout`). */
export async function pinFontFaces(page: Page): Promise<void> {
  if (!pinnedPages.has(page) && page.url() !== "about:blank") {
    throw new Error(
      `pinFontFaces comes before the page's first goto: the page already holds ${page.url()}, ` +
        "which drew in other faces than the pinned ones"
    );
  }
  await installLayoutSheet(page);
}

/** One reading: a route, in one of its states or as it loads, at one width. */
export interface ReadingPlace {
  readonly route: string;
  readonly state?: string;
  readonly width: number;
}

/** How a failure message names `place`: `<route> at <width>`, or `<route> in <state> at <width>`
 *  for a state. */
function placeText(place: ReadingPlace): string {
  return `${place.route}${place.state === undefined ? "" : ` in ${place.state}`} at ${place.width}`;
}

/** One failure of a reading, with the fields that name it and the message a row prints. */
export type LayoutFailure = { readonly message: string } & (
  | {
      /** The viewport was not the width asked for, the page's own region drew too little, a
       *  reading held to the column rule compared no column, one of its columns ran past the
       *  region's room, or the page loaded another count of documents before the reading than its
       *  place in `checkLayout`'s order makes (`judgeDocumentLoads`). */
      readonly type: "viewport" | "too-few-elements" | "no-column" | "past-room" | "document-loads";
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

/** Whether a reading held to the column rule compared no column at all: it compared none of the
 *  page's columns with its room, reported none stopping short and found none past it. A capped
 *  region, or a column past the room, leaves the walk below it unread and is no such reading. */
export function comparedNoColumn(reading: LayoutReading): boolean {
  return (
    reading.columns === 0 &&
    (reading.pastRoom ?? []).length === 0 &&
    !reading.breaches.some((breach) => breach.kind === "capped-column")
  );
}

/** Judges one reading of `place`. Failures, in this order: a viewport of another width, a page
 *  whose own region drew too little, a reading held to the column rule that compared no column,
 *  each of its columns that runs past the region's room (`pastRoom`), and each breach and each
 *  missing required group, those of one kind on one element counted as one failure. Nothing is
 *  accepted: every breach fails. */
export function judgeReading(
  place: ReadingPlace,
  reading: LayoutReading,
  { groups = [], minElements = MIN_ELEMENTS }: ReadingNeeds = {}
): LayoutFailure[] {
  const where = placeText(place);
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
  if (comparedNoColumn(reading)) {
    failures.push({
      message:
        `${where}: the column rule compared no column of the page's own region, so it read ` +
        "nothing and reads as no pass",
      place,
      type: "no-column",
    });
  }
  for (const past of reading.pastRoom ?? []) {
    failures.push({
      message: `${where}: ${past}: remove the margin that pulls it past the page's padding`,
      place,
      type: "past-room",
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
      `elements=${reading.elements} content=${reading.contentElements} ` +
      `columns=${reading.columns ?? "-"} breaches=${found.length}`
  );
  return failures;
}

/** How many times a load is issued again after the browser cancels it with
 *  `net::ERR_NETWORK_CHANGED`. Chromium cancels every request in flight when it sees the host's
 *  network addresses change, which a busy host does as other jobs start containers: a lazy chunk
 *  it cancels makes the app reload itself (`features/shell/DeploymentResilience.tsx`), and a
 *  document it cancels fails `page.goto` before anything is drawn (both seen in traces of the
 *  agents row under load). The try that failed drew nothing, so loading again draws the same
 *  page, but it committed Chromium's error page, which `countDocumentLoads` counts as a document. */
const NETWORK_CHANGE_RETRIES = 2;

const NETWORK_CHANGED = "net::ERR_NETWORK_CHANGED";

/** Runs `load` until it does not fail for a network change, at most `NETWORK_CHANGE_RETRIES`
 *  times more; any other failure, or the last of those, is thrown. A failure is a network change
 *  when its message says `net::ERR_NETWORK_CHANGED`, or when `documentFailure` - the failure of
 *  the load's own document request - does: Playwright reports some such loads only as a
 *  navigation to Chromium's error page that interrupted them. */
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

/** Puts the pointer on a point of the page that holds no link, chosen in the document drawn now,
 *  and fails when no candidate point is free of one. A state is acted on with the pointer, which
 *  would otherwise rest where it clicked through every later load and width: a reference link
 *  drawn under it opens the hover card (`RefPreview.tsx`), whose prefetch the next load cuts off,
 *  so the recording keeps an answer with no body, and the reading measures the card with the
 *  page. It moves the pointer only at a load, so a state's reading keeps the pointer where the
 *  state's own action left it. */
async function parkPointer(page: Page): Promise<void> {
  // One read of the document as drawn now is enough: the load before it has settled, and nothing
  // moves a link under a corner or an edge until the next load or the state's own action.
  const point = await page.evaluate(() => {
    const width = document.documentElement.clientWidth;
    const height = document.documentElement.clientHeight;
    const candidates: readonly (readonly [number, number])[] = [
      [0, 0],
      [width - 1, 0],
      [0, height - 1],
      [width - 1, height - 1],
      [Math.floor(width / 2), height - 1],
      [Math.floor(width / 2), 0],
    ];
    for (const [x, y] of candidates) {
      const element = document.elementFromPoint(x, y);
      if (element === null || element.closest("a[href]") === null) return { x, y };
    }
    return undefined;
  });
  if (point === undefined) {
    throw new Error("no corner or edge point of the page is free of a link to rest the pointer on");
  }
  await page.mouse.move(point.x, point.y);
}

/** Loads `address` fresh and waits until `route` has settled, reading the page's requests from
 *  `requests`, with the pointer off every link of the document before the load and of the one
 *  after it (`parkPointer`). The layout sheet is already in every document the page loads
 *  (`installLayoutSheet`), so a document the page replaces on its own after the load has it too,
 *  and the settle wait follows the page to that document. */
async function loadSettled(
  page: Page,
  route: LayoutRoute,
  address: string,
  requests: RouteAnsweredRequests
): Promise<void> {
  await parkPointer(page);
  await loadRetryingNetworkChange(
    () => page.goto(address),
    async () =>
      (await page.requests())
        .filter((request) => request.isNavigationRequest() && request.frame() === page.mainFrame())
        .at(-1)
        ?.failure()?.errorText
  );
  await waitForRouteSettled(page, route, requests);
  await parkPointer(page);
}

type LayoutWidth = (typeof LAYOUT_WIDTHS)[number] | (typeof WIDE_WIDTHS)[number];

export function layoutWidthsOf(route: Pick<LayoutRoute, "fillsWidth">): readonly LayoutWidth[] {
  return route.fillsWidth === true ? [...LAYOUT_WIDTHS, ...WIDE_WIDTHS] : LAYOUT_WIDTHS;
}

/** The widths a route marked `reuseWide` reads by resizing the page it read at the width before,
 *  rather than by loading it fresh: those past the wide layout's first width, 1280 px
 *  (`WIDE_LAYOUT_MIN_PX` in `e2e/review-routes.ts`). Every width query the app reads switches at
 *  1280 px or below (`web/src/features/shell/useDialog.ts`, `issue-page/IssuePresets.tsx`,
 *  `issue-page/contents-frame.tsx`, `issue-page/identity-block.ts`,
 *  `web/src/components/SelectionBar.tsx`), and so does the one read of the document's width
 *  `doc/ProofDocument.tsx` makes as it opens an editor, so 1280 px and every width above it stand
 *  on one side of each of them. 360, 900 and 1280 px load fresh on every route: the two compact
 *  widths and the first wide one are each read on a cold load. */
const RESIZED_WIDTHS: ReadonlySet<LayoutWidth> = new Set<LayoutWidth>([1440, 1920, ...WIDE_WIDTHS]);

/**
 * Waits until the page has drawn a resize to `width` and done what drawing it starts: the first
 * rendering step at the new width, which delivers every size observer's and `resize` listener's
 * callback, and then one animation frame, which runs every frame callback those callbacks queued.
 * The step is read through a size observer of this wait's own, made after the page's, so in that
 * step its callback runs after theirs; the frame is asked for after it, so its callback runs after
 * every one they asked for. Under the clock `checkLayout` pins (`setFixedTime`) the page's
 * `requestAnimationFrame` is Playwright's own timer, which runs frame callbacks in the order they
 * were asked for, so the frame keeps that order without being a frame the browser draws.
 * `e2e/__tests__/resize-drawn.test.ts` holds both waits.
 */
export async function resizeDrawn(page: Page, width: number): Promise<void> {
  await page.evaluate(async (width) => {
    const drawn = Promise.withResolvers<void>();
    const observer = new ResizeObserver(() => {
      if (window.innerWidth !== width) return;
      observer.disconnect();
      drawn.resolve();
    });
    observer.observe(document.documentElement);
    await drawn.promise;
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
  }, width);
}

/** Reads the settled page: the pinned faces and the layout sheet in the document that is current
 *  now (`expectPinnedFaces`), then `measureLayout`. */
async function measureSettledPage(page: Page, column: boolean): Promise<LayoutReading> {
  await expectPinnedFaces(page);
  return await page.evaluate(measureLayout, { column });
}

/** Holds the page as it is drawn now to the column rule at every width from the wide layout's
 *  first, 1280 px, to 3840 px, then puts the viewport back: no column that stops short of its room
 *  (`capped-column`), a reading that compared some column, and no column running past the room
 *  beside navigation (`pastRoom`). A real-stack row calls it on a state the layout rows'
 *  recordings do not draw, such as a form shown only before a setting is saved or a lookup's
 *  answer. Of the layout rule's breaches only `capped-column` is judged: such a row draws in the
 *  host's own faces, which the other kinds are not read in. */
export async function expectColumnFills(page: Page): Promise<void> {
  const before = page.viewportSize();
  const found: string[] = [];
  try {
    for (const width of [
      ...LAYOUT_WIDTHS.filter((layout) => layout >= WIDE_LAYOUT_MIN_PX),
      ...WIDE_WIDTHS,
    ]) {
      await page.setViewportSize({ height: before?.height ?? HEIGHT, width });
      await resizeDrawn(page, width);
      // One reading after `resizeDrawn` is what this check reads: the page has drawn this width,
      // and the state it reads was settled by the row before it called the check.
      const reading = await page.evaluate(measureLayout, { column: true });
      if (comparedNoColumn(reading)) found.push(`at ${width}: the column rule compared no column`);
      found.push(
        ...reading.breaches
          .filter((breach) => breach.kind === "capped-column")
          .map((breach) => `at ${width}: capped-column ${breach.where}: ${breach.detail}`),
        ...(reading.pastRoom ?? []).map((past) => `at ${width}: ${past}`)
      );
    }
  } finally {
    if (before !== null) {
      await page.setViewportSize(before);
      await resizeDrawn(page, before.width);
    }
  }
  expect(found, "content columns narrower than the room beside navigation, or past it").toEqual([]);
}

/** The groups a reading of `route` must mark: the route's own, and in a state the state's too,
 *  since a state draws on the page its route loads. */
export function requiredGroupsOf(
  route: Pick<LayoutRoute, "requiredGroups">,
  state?: Pick<LayoutState, "requiredGroups">
): string[] {
  return [...(route.requiredGroups ?? []), ...(state?.requiredGroups ?? [])];
}

/** A route row's time budget, which follows `checkLayout`'s readings: one per width of the plain
 *  page, and one per width in each of its states. Six seconds a reading is twice what one cost
 *  on CI (2.9 s on the agents row of D's branch, run 45301444362, whose 20 readings ran out of
 *  Playwright's 60 s); a route of few readings keeps that 60 s. */
export function layoutRowTimeoutMs(route: Pick<LayoutRoute, "fillsWidth" | "states">): number {
  const readings = layoutWidthsOf(route).length * (1 + (route.states?.length ?? 0));
  return Math.max(60_000, readings * 6_000);
}

/** Throws unless every state of `route` that continues another (`LayoutState.after`) continues
 *  the state just before it in the route's list, naming the route and the state. `checkLayout`
 *  runs a continuing state's `act` on the page the state just before it has just read, so an
 *  `after` that names any other state - one further back, one later, one the route does not
 *  hold, or any at all on the route's first state - would run that `act` on a page the state it
 *  names never drew. */
function refuseMisplacedContinuation(route: Pick<LayoutRoute, "name" | "states">): void {
  const states = route.states ?? [];
  for (const [index, state] of states.entries()) {
    if (state.after === undefined) continue;
    const before = states[index - 1]?.name;
    if (state.after === before) continue;
    throw new Error(
      `${route.name}'s state ${state.name} continues ${state.after}, and ` +
        (before === undefined
          ? "it is the route's first state"
          : `the state before it in the route's list is ${before}`) +
        ": a continuing state is read on the page the state just before it has just read, so " +
        "its after names that state"
    );
  }
}

/** Where a reading stands in `checkLayout`'s order, which alone says how many documents the page
 *  loads before it: a width's plain reading, `resized` where a `reuseWide` route reads that width
 *  by resizing the page it read at the width before; or a state, by its index in its route's list
 *  and whether it continues the state before it. */
type ReadingStep =
  | { readonly resized: boolean }
  | { readonly index: number; readonly state: Pick<LayoutState, "after"> };

/** Whether the page loads a document before the reading at `step`, or before the act of a state,
 *  and the rule that says so, as a failure names it. A width's plain reading follows a fresh load,
 *  and one read by resizing follows none. A route's first state follows none, since it acts on
 *  the page the plain reading has just read, and so does a state that continues the state before
 *  it (`LayoutState.after`), read on the page that state's reading has just read; every other
 *  state follows a fresh load. A fresh load is at least one document and may be more, for two
 *  reasons: the app reloads its own document when a lazy chunk fails to download
 *  (`features/shell/DeploymentResilience.tsx`), which a network change on a busy host provokes,
 *  and the settle wait follows the page to the document it shows (`trackDocumentRequests` of
 *  `e2e/review-routes.ts`); and a load `loadRetryingNetworkChange` issues again first commits
 *  Chromium's error page for the try that failed. A place that loads none takes no reload: a
 *  reload there would read a page the state before it, or the state's own act, never drew. */
function expectedDocumentLoads(step: ReadingStep): {
  readonly fresh: boolean;
  readonly rule: string;
} {
  if ("resized" in step) {
    return step.resized
      ? { fresh: false, rule: "a width a reuseWide route reads by resizing loads none" }
      : { fresh: true, rule: "a width's plain reading loads the page fresh" };
  }
  if (step.state.after !== undefined) {
    return { fresh: false, rule: "a state that continues the state before it loads none" };
  }
  if (step.index === 0) {
    return {
      fresh: false,
      rule: "a route's first state acts on the page its plain reading read and loads none",
    };
  }
  return {
    fresh: true,
    rule: "a state that does not continue the state before it loads the page fresh",
  };
}

/** Judges `seen`, the documents the page loaded from the previous `documentLoads()` call to the
 *  point `moment` names, against the rule `expectedDocumentLoads` gives `step` of `place`. */
function judgeDocumentLoads(
  place: ReadingPlace,
  step: ReadingStep,
  seen: number,
  moment: "before this reading" | "before its act" = "before this reading"
): LayoutFailure[] {
  const { fresh, rule } = expectedDocumentLoads(step);
  if (fresh ? seen > 0 : seen === 0) return [];
  return [
    {
      message: `${placeText(place)}: ${seen} document load${seen === 1 ? "" : "s"} ${moment}, where ${rule}`,
      place,
      type: "document-loads",
    },
  ];
}

/** Starts counting the documents the page's main frame loads, and answers how many it loaded
 *  since the answer before, or since this call for the first answer; call it before the page's
 *  first load. A document counts as Chromium commits it in the main frame (`Page.frameNavigated`
 *  of a frame with no parent), whatever loaded it: a `page.goto`, the page itself, or a load that
 *  failed, whose commit is Chromium's error page. A history-API navigation keeps its document,
 *  and Chromium reports it apart (`Page.navigatedWithinDocument`), so it is not counted.
 *  Chromium only: it opens a CDP session on the page, as `trackDocumentRequests` does. */
async function countDocumentLoads(page: Page): Promise<() => number> {
  const cdp = await page.context().newCDPSession(page);
  let loads = 0;
  cdp.on("Page.frameNavigated", (event) => {
    if (event.frame.parentId === undefined) loads += 1;
  });
  await cdp.send("Page.enable");
  return () => {
    const since = loads;
    loads = 0;
    return since;
  };
}

/** Reads `route` at every width `layoutWidthsOf` gives it: the page loaded fresh and settled, and
 *  then each of its states acted on and settled again. A reading changes nothing a state draws:
 *  `measureLayout` and `expectPinnedFaces` only read. So the first state acts on the page the
 *  plain reading has just read, and a later state that continues the state just before it in the
 *  route's list (`LayoutState.after`) acts on the page that state's reading has just read. Every
 *  other later state acts on the page loaded fresh again, so it draws over nothing an earlier
 *  state opened. A state whose `after` names any state but the one just before it is refused
 *  before the first load (`refuseMisplacedContinuation`).
 *
 *  Each place is also held to the documents the page loaded since the place before it
 *  (`expectedDocumentLoads`): a width's plain reading after its reading, and a state before its
 *  act, once the loop has loaded or not, so a branch below that loads where the place makes no
 *  load, or skips a load it makes, is caught there whatever the page then drew. A state that loads
 *  none is held to none again after its act; one that loaded fresh is not, since the app may
 *  reload itself there, but that count is read and dropped so it falls into no later place. A
 *  `document-loads` failure ends the row at once, as a later act on a page it was not written for
 *  would throw its own error and hide it. Fails once, after every reading or at that failure,
 *  with every failure `judgeDocumentLoads` and `judgeReading` found.
 *
 *  A route marked `reuseWide` reads each width of `RESIZED_WIDTHS` on the page it read at the
 *  width before, resized and settled again, where that reading's viewport was its width: the
 *  document's width (`LayoutReading.viewport`, `document.documentElement.clientWidth`) is the
 *  width `ProofDocument.tsx` read as it opened its editor, so a page that read another width at
 *  1280 px may have decided on the compact side, and the next width loads fresh instead. A
 *  route with states is refused the mark, since a state leaves a drawer or a selection open on
 *  the page the next width would resize. Every reading is taken and judged the same either way. */
export async function checkLayout(page: Page, route: LayoutRoute, seed: LayoutSeed): Promise<void> {
  if (route.reuseWide === true && (route.states?.length ?? 0) > 0) {
    throw new Error(
      `${route.name} is marked reuseWide and has states: a state leaves a drawer or a selection ` +
        "open, so a route with states loads fresh at every width"
    );
  }
  refuseMisplacedContinuation(route);
  await route.prepare?.(page.context());
  await installLayoutSheet(page);
  // The page answers from routes, so its settle wait reads requests by the document that sent
  // them (`trackDocumentRequests` says why), from before the first load.
  const requests = await trackDocumentRequests(page);
  // Counted from before the first load too, so the first reading's count holds that load.
  const documentLoads = await countDocumentLoads(page);
  // A minute after the seed, held there: a relative time ("just now", "2 minutes ago", "3 weeks
  // ago") widens its column with the gap between the seed and the read, which moves with the
  // run's pace on the stack and with the recording's age in a replay. `setFixedTime` keeps the
  // page's timers running while `Date` reads the one moment for the whole row.
  await page.clock.setFixedTime(new Date(Date.parse(seed.seededAt) + 60_000));
  const address = route.path(seed);
  const minElements = route.minElements?.count;
  const column = route.fillsWidth === true;
  const failures: LayoutFailure[] = [];
  // Whether the plain reading just taken read the width the viewport was set to, which a resize
  // to the next width needs.
  let readItsWidth = false;
  widths: for (const width of layoutWidthsOf(route)) {
    const resized = route.reuseWide === true && RESIZED_WIDTHS.has(width) && readItsWidth;
    // This reading starts at a new width. Do not resize under the pointer left by the last click.
    await page.mouse.move(0, 0);
    await page.setViewportSize({ height: HEIGHT, width });
    if (resized) {
      // The page draws the new width, and what its observers and listeners draw for it
      // (`resizeDrawn`), before it settles again.
      await resizeDrawn(page, width);
      await waitForRouteSettled(page, route, requests);
    } else {
      await loadSettled(page, route, address, requests);
    }
    const plain = { route: route.name, width };
    const reading = await measureSettledPage(page, column);
    readItsWidth = reading.viewport === width;
    const plainLoads = judgeDocumentLoads(plain, { resized }, documentLoads());
    failures.push(
      ...plainLoads,
      ...judgeReading(plain, reading, {
        groups: requiredGroupsOf(route),
        minElements,
      })
    );
    if (plainLoads.length > 0) break;
    for (const [index, state] of (route.states ?? []).entries()) {
      const acted = { route: route.name, state: state.name, width };
      const step = { index, state };
      if (index > 0 && state.after === undefined) await loadSettled(page, route, address, requests);
      const beforeAct = judgeDocumentLoads(acted, step, documentLoads(), "before its act");
      if (beforeAct.length > 0) {
        failures.push(...beforeAct);
        break widths;
      }
      await state.act(page, seed);
      await waitForRouteSettled(page, route, requests);
      const actedReading = await measureSettledPage(page, column);
      // Read after every act, so a load a fresh state's act permits falls into no later place.
      const sinceAct = documentLoads();
      const afterAct = expectedDocumentLoads(step).fresh
        ? []
        : judgeDocumentLoads(acted, step, sinceAct);
      failures.push(
        ...afterAct,
        ...judgeReading(acted, actedReading, {
          groups: requiredGroupsOf(route, state),
          minElements,
        })
      );
      if (afterAct.length > 0) break widths;
    }
  }
  expect(
    failures.map((failure) => failure.message),
    "layout breaches, missing required groups, pages that drew too little, and readings or a " +
      "state's act after another count of document loads than their place makes"
  ).toEqual([]);
}
