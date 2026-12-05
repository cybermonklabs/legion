import { readFileSync } from "node:fs";

import { expect, type Page } from "@playwright/test";

import {
  LAYOUT_WIDTHS,
  type LayoutBreachKind,
  type LayoutReading,
  measureLayout,
} from "./layout-measure";
import type { LayoutRoute, LayoutSeed, LayoutState } from "./layout-routes";
import { type InFlightRequests, trackDocumentRequests, waitForRouteSettled } from "./review-routes";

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

/** Each pinned face's file by its path under `e2e/fonts/`, read the first time a page of this
 *  worker asks for it and answered from here after that: the files are committed and do not
 *  change during a run. Only the read is kept: each request a document sends still reaches the
 *  page's routes, so one registered after this (the 404 for one face in
 *  `e2e/layout-measure.stub.e2e.ts`) still answers it first. */
const faceFiles = new Map<string, Buffer>();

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
    let body = faceFiles.get(asked);
    if (body === undefined) {
      body = readFileSync(new URL(`./fonts/${asked}`, import.meta.url));
      faceFiles.set(asked, body);
    }
    await route.fulfill({ body, contentType: "font/ttf" });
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
 *  resolves either way, so each face is asked for by its family and weight. The faces are asked
 *  for together, since no load waits on another, and each that did not load is named in
 *  `PINNED_FACES`' order. */
async function expectPinnedFacesLoaded(page: Page): Promise<void> {
  const wanted = PINNED_FACES.map(({ family, weight }) => ({ family, weight }));
  const unloaded = await page.evaluate(async (faces) => {
    const missing = await Promise.all(
      faces.map(async ({ family, weight }) => {
        try {
          const loaded = await document.fonts.load(`${weight} 16px ${JSON.stringify(family)}`);
          if (loaded.length === 0 || loaded.some((face) => face.status !== "loaded")) {
            return `${family} ${weight}`;
          }
          return null;
        } catch {
          return `${family} ${weight} (load rejected)`;
        }
      })
    );
    return missing.filter((face): face is string => face !== null);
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
      /** The viewport was not the width asked for, or the page's own region drew too little. */
      readonly type: "viewport" | "too-few-elements";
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
  | {
      /** The page loaded `seen` documents before the reading, where its place in `checkLayout`'s
       *  order loads the page fresh (`at least one`) or loads none (`judgeDocumentLoads`). */
      readonly type: "document-loads";
      readonly place: ReadingPlace;
      readonly expected: "at least one" | "none";
      readonly seen: number;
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

/** Loads `address` fresh and waits until `route` has settled, reading requests in flight from
 *  `inFlight`. The layout sheet is already in every document the page loads
 *  (`installLayoutSheet`), so a document the page replaces on its own after the load has it too,
 *  and the settle wait follows the page to that document. */
async function loadSettled(
  page: Page,
  route: LayoutRoute,
  address: string,
  inFlight: InFlightRequests
): Promise<void> {
  await loadRetryingNetworkChange(
    () => page.goto(address),
    async () =>
      (await page.requests())
        .filter((request) => request.isNavigationRequest() && request.frame() === page.mainFrame())
        .at(-1)
        ?.failure()?.errorText
  );
  await waitForRouteSettled(page, route, inFlight);
}

/** One width of `LAYOUT_WIDTHS`. */
type LayoutWidth = (typeof LAYOUT_WIDTHS)[number];

/** The widths a route marked `reuseWide` reads by resizing the page it read at the width before,
 *  rather than by loading it fresh: the two past the wide layout's first width, 1280 px
 *  (`WIDE_LAYOUT_MIN_PX` in `e2e/review-routes.ts`). Every width query the app reads switches at
 *  1280 px or below (`web/src/features/shell/useDialog.ts`, `issue-page/IssuePresets.tsx`,
 *  `issue-page/contents-frame.tsx`, `issue-page/identity-block.ts`,
 *  `web/src/components/SelectionBar.tsx`), and so does the one read of the document's width
 *  `doc/ProofDocument.tsx` makes as it opens an editor, so 1280, 1440 and 1920 px stand on one
 *  side of each of them. 360, 900 and 1280 px load fresh on every route: the two compact widths
 *  and the first wide one are each read on a cold load. */
const RESIZED_WIDTHS: ReadonlySet<LayoutWidth> = new Set<LayoutWidth>([1440, 1920]);

/** Reads the settled page: the pinned faces loaded in the document that is current now, then
 *  `measureLayout`. */
async function measureSettledPage(page: Page): Promise<LayoutReading> {
  // A web font that lands after the wait widens every line it sets.
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await expectPinnedFacesLoaded(page);
  return await page.evaluate(measureLayout);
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
export function layoutRowTimeoutMs(route: Pick<LayoutRoute, "states">): number {
  const readings = LAYOUT_WIDTHS.length * (1 + (route.states?.length ?? 0));
  return Math.max(60_000, readings * 6_000);
}

/** Throws unless every state of `route` that continues another (`LayoutState.after`) continues
 *  the state just before it in the route's list, naming the route and the state. `checkLayout`
 *  runs a continuing state's `rest` on the page the state just before it has just read, so an
 *  `after` that names any other state - one further back, one later, one the route does not
 *  hold, or any at all on the route's first state - would run `rest` on a page the state it
 *  names never drew. */
export function refuseMisplacedContinuation(route: Pick<LayoutRoute, "name" | "states">): void {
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
export type ReadingStep =
  | { readonly resized: boolean }
  | { readonly index: number; readonly state: Pick<LayoutState, "after"> };

/** Whether the page loads a document between the reading before and the reading at `step`, and
 *  the rule that says so, as a failure names it. A width's plain reading follows a fresh load, and
 *  one read by resizing follows none. A route's first state follows none, since it acts on the
 *  page the plain reading has just read, and so does a state that continues the state before it
 *  (`LayoutState.after`), read on the page that state's reading has just read; every other state
 *  follows a fresh load. A fresh load is at least one document and may be more: the app reloads
 *  its own document when a lazy chunk fails to download (`features/shell/DeploymentResilience.tsx`),
 *  which a network change on a busy host provokes, and the settle wait follows the page to the
 *  document it shows (`trackDocumentRequests` of `e2e/review-routes.ts`), so the reading still
 *  reads the page loaded fresh. A place that loads none takes no reload: a reload there would
 *  read a page the state before it, or the state's own act, never drew. */
export function expectedDocumentLoads(step: ReadingStep): {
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

/** Judges the `seen` documents the page loaded before the reading of `place` at `step`: since the
 *  reading before, or, for the first reading - the plain one at the first width - since
 *  `checkLayout` began. No document where `expectedDocumentLoads` gives a fresh load, or any
 *  where it gives none, is one failure, which names the route, the state or the plain reading,
 *  the width, the count seen, and the rule. */
export function judgeDocumentLoads(
  place: ReadingPlace,
  step: ReadingStep,
  seen: number
): LayoutFailure[] {
  const { fresh, rule } = expectedDocumentLoads(step);
  if (fresh ? seen > 0 : seen === 0) return [];
  const reading = place.state === undefined ? "the plain reading" : `state ${place.state}`;
  const since =
    place.state === undefined && place.width === LAYOUT_WIDTHS[0]
      ? "since the check began"
      : "since the reading before";
  return [
    {
      expected: fresh ? "at least one" : "none",
      message:
        `${place.route} at ${place.width} px, ${reading}: ${seen} document ` +
        `load${seen === 1 ? "" : "s"} ${since}, where ${rule}`,
      place,
      seen,
      type: "document-loads",
    },
  ];
}

/** Starts counting the documents the page's main frame loads, and answers how many it loaded
 *  since the answer before, or since this call for the first answer; call it before the page's
 *  first load. A document counts as Chromium commits it in the main frame (`Page.frameNavigated`
 *  of a frame with no parent), whatever loaded it: a `page.goto`, or the page itself. A
 *  history-API navigation keeps its document, and Chromium reports it apart
 *  (`Page.navigatedWithinDocument`), so it is not counted. Nor is a load that failed: what it
 *  commits is Chromium's error page, which carries the address it could not load
 *  (`unreachableUrl`), so a load `loadRetryingNetworkChange` issues again after a network change
 *  counts once. Chromium only: it opens a CDP session on the page, as `trackDocumentRequests`
 *  does. */
async function countDocumentLoads(page: Page): Promise<() => number> {
  const cdp = await page.context().newCDPSession(page);
  let loads = 0;
  cdp.on("Page.frameNavigated", (event) => {
    if (event.frame.parentId === undefined && event.frame.unreachableUrl === undefined) loads += 1;
  });
  await cdp.send("Page.enable");
  return () => {
    const since = loads;
    loads = 0;
    return since;
  };
}

/** Reads `route` at every width of `LAYOUT_WIDTHS`: the page loaded fresh and settled, and then
 *  each of its states reached and settled again. A reading changes nothing a state draws:
 *  `measureLayout` only reads, and the faces `expectPinnedFacesLoaded` loads are the ones the
 *  state's own reading requires anyway. So the first state acts on the page the plain reading
 *  has just read; and a later state that continues the state just before it in the route's list
 *  (`LayoutState.after`) runs only `rest` on the page that state's reading has just read, which
 *  is the page the later state's whole act reaches at its first step. `rest` leaves the earlier
 *  state's act out: where that act toggles - a Details control that a second press closes -
 *  running it again would read another page. Every other later state acts on the page loaded
 *  fresh again, so it draws over nothing an earlier state opened. A state whose `after` names any
 *  state but the one just before it is refused before the first load
 *  (`refuseMisplacedContinuation`).
 *
 *  Each reading is also held to the documents the page loaded before it, since the reading before
 *  or, for the first, since the check began: Chromium's own count of the documents it committed
 *  in the main frame (`countDocumentLoads`), taken whichever branch below read the page, must fit
 *  the reading's place in this order (`expectedDocumentLoads`) - a fresh load, one document or
 *  more, before a width's plain reading and none before one read by resizing, none before the
 *  first state and before a state that continues the state before it, and a fresh load before
 *  every other state. So a branch that loads where the reading's place makes no load, or skips a
 *  load its place makes, fails the row whatever the page then drew, and every layout row holds
 *  where each of its states is read. Fails once, after every reading, with every failure
 *  `judgeDocumentLoads` and `judgeReading` found.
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
  const inFlight = await trackDocumentRequests(page);
  // Counted from before the first load too, so the first reading's count holds that load.
  const documentLoads = await countDocumentLoads(page);
  // A minute after the seed, held there: a relative time ("just now", "2 minutes ago", "3 weeks
  // ago") widens its column with the gap between the seed and the read, which moves with the
  // run's pace on the stack and with the recording's age in a replay. `setFixedTime` keeps the
  // page's timers running while `Date` reads the one moment for the whole row.
  await page.clock.setFixedTime(new Date(Date.parse(seed.seededAt) + 60_000));
  const address = route.path(seed);
  const minElements = route.minElements?.count;
  const failures: LayoutFailure[] = [];
  // Whether the plain reading just taken read the width the viewport was set to, which a resize
  // to the next width needs.
  let readItsWidth = false;
  for (const width of LAYOUT_WIDTHS) {
    const resized = route.reuseWide === true && RESIZED_WIDTHS.has(width) && readItsWidth;
    await page.setViewportSize({ height: HEIGHT, width });
    if (resized) {
      // The same wait a load gets: the route's ready locators on the screen, and the Inbox
      // number holding one value for its whole window, at least 500 ms, again. That window is
      // the time a page that redraws for the new width - in a size observer or a `resize`
      // listener - has to draw before the reading. Not `resizeSettled` of `e2e/frames.ts`, which
      // waits out the new issue page's resize, nor any wait on animation frames: under the clock
      // pinned above (`setFixedTime`), the page's `requestAnimationFrame` is Playwright's own
      // timer, which fires every 16 ms, so a frame wait counts its ticks and no frame the browser
      // draws. The row "checkLayout reads a resized width only once the
      // page has redrawn for it" of `e2e/layout-measure.stub.e2e.ts` holds this wait: its page's
      // size observer redraws 250 ms after a resize, and with this wait taken out the row reads
      // each resized width before that redraw and fails.
      await waitForRouteSettled(page, route, inFlight);
    } else {
      await loadSettled(page, route, address, inFlight);
    }
    const plain = { route: route.name, width };
    const reading = await measureSettledPage(page);
    readItsWidth = reading.viewport === width;
    failures.push(
      ...judgeDocumentLoads(plain, { resized }, documentLoads()),
      ...judgeReading(plain, reading, {
        groups: requiredGroupsOf(route),
        minElements,
      })
    );
    for (const [index, state] of (route.states ?? []).entries()) {
      if (state.after !== undefined) {
        // The page the state just before it has just read, which `refuseMisplacedContinuation`
        // held `after` to name.
        await state.rest(page, seed);
      } else {
        if (index > 0) await loadSettled(page, route, address, inFlight);
        await state.act(page, seed);
      }
      await waitForRouteSettled(page, route, inFlight);
      const acted = { route: route.name, state: state.name, width };
      const actedReading = await measureSettledPage(page);
      failures.push(
        ...judgeDocumentLoads(acted, { index, state }, documentLoads()),
        ...judgeReading(acted, actedReading, {
          groups: requiredGroupsOf(route, state),
          minElements,
        })
      );
    }
  }
  expect(
    failures.map((failure) => failure.message),
    "layout breaches, missing required groups, pages that drew too little, and readings after " +
      "another count of document loads than their place makes"
  ).toEqual([]);
}
