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
/** Each pinned face by the family and weight a page asks for it and finds it under. */
const PINNED_FACE_NAMES = PINNED_FACES.map(({ family, weight }) => ({ family, weight }));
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

/** A diagnostic field is absent if its read failed. */
type LayoutSheetInstall = {
  count?: number;
  installedAt?: number;
  timeOrigin?: number;
  token?: string;
};
type LayoutSheetWindow = Window & { __layoutPinnedSheetInstall?: LayoutSheetInstall };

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
 *  else as soon as it has one. Each insertion is recorded on `window.__layoutPinnedSheetInstall`,
 *  which `expectPinnedFacesLoaded` reports when a face does not load. Runs in the page, so it
 *  closes over nothing. */
function addLayoutSheet({ id, sheet }: { id: string; sheet: string }): void {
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

/** Fails unless every pinned face loaded in the page's current document. A route that stopped
 *  answering, or a sheet that never reached the page, would leave the text in the host's own
 *  faces, which only a host with other fonts than CI's would show; `document.fonts.ready`
 *  resolves either way, so each face is asked for by its family and weight. That downloads every
 *  face, drawn or not, so it is `pinFontFaces`' check, made by a row before its text draws, and
 *  not a layout reading's (`expectDrawnInPinnedFaces`). The faces are asked for together, since
 *  no load waits on another, and each that did not load is named in `PINNED_FACES`' order. */
async function expectPinnedFacesLoaded(page: Page): Promise<void> {
  // One read is enough: the page awaits each face's own load before it answers, and the
  // verdict below is the original assertion.
  const { unloaded, diagnostics } = await page.evaluate(
    async ({ faces, sheetId }) => {
      type ReturnedFaceDiagnostic = { family?: string; weight?: string; status?: string };
      type LoadDiagnostic = {
        family: string;
        weight: number;
        returnedLength: number | null;
        returnedFaces: ReturnedFaceDiagnostic[];
        rejection?: string;
        install?: LayoutSheetInstall | null;
        timeOrigin?: number;
        sheetElementPresent?: boolean;
        sheetIdInStyleSheets?: boolean;
        elementSheetInStyleSheets?: boolean;
        styleSheetCount?: number;
        fontSetSize?: number;
        fontSetStatus?: string;
      };
      const diagnose = (
        family: string,
        weight: number,
        returned: FontFace[] | undefined,
        rejection: unknown
      ): LoadDiagnostic => {
        // Each diagnostic read follows the verdict and cannot prevent another field's read.
        const diagnostic: LoadDiagnostic = {
          family,
          weight,
          returnedLength: null,
          returnedFaces: [],
        };
        if (returned === undefined) {
          try {
            diagnostic.rejection =
              rejection instanceof Error ? rejection.message : String(rejection);
          } catch {}
        } else {
          try {
            diagnostic.returnedLength = returned.length;
          } catch {}
          try {
            for (const face of returned) {
              const returnedFace: ReturnedFaceDiagnostic = {};
              try {
                returnedFace.family = face.family;
              } catch {}
              try {
                returnedFace.weight = face.weight;
              } catch {}
              try {
                returnedFace.status = face.status;
              } catch {}
              diagnostic.returnedFaces.push(returnedFace);
            }
          } catch {}
        }
        let install: LayoutSheetInstall | undefined;
        try {
          install = (window as LayoutSheetWindow).__layoutPinnedSheetInstall;
          if (install === undefined) diagnostic.install = null;
        } catch {}
        if (install !== undefined) {
          const snapshot: LayoutSheetInstall = {};
          diagnostic.install = snapshot;
          try {
            snapshot.count = install.count;
          } catch {}
          try {
            snapshot.installedAt = install.installedAt;
          } catch {}
          try {
            snapshot.timeOrigin = install.timeOrigin;
          } catch {}
          try {
            snapshot.token = install.token;
          } catch {}
        }
        try {
          diagnostic.timeOrigin = performance.timeOrigin;
        } catch {}
        try {
          diagnostic.sheetElementPresent = document.getElementById(sheetId) !== null;
        } catch {}
        try {
          diagnostic.sheetIdInStyleSheets = [...document.styleSheets].some(
            (sheet) => (sheet.ownerNode as Element | null)?.id === sheetId
          );
        } catch {}
        try {
          const elementSheet = (document.getElementById(sheetId) as HTMLStyleElement | null)?.sheet;
          diagnostic.elementSheetInStyleSheets =
            elementSheet != null && [...document.styleSheets].includes(elementSheet);
        } catch {}
        try {
          diagnostic.styleSheetCount = document.styleSheets.length;
        } catch {}
        try {
          diagnostic.fontSetSize = document.fonts.size;
        } catch {}
        try {
          diagnostic.fontSetStatus = document.fonts.status;
        } catch {}
        return diagnostic;
      };
      // The faces load together, since no load waits on another. Each face's verdict, then its
      // diagnostic, is read when its own load settles, and both lists keep the faces' order.
      const results = await Promise.all(
        faces.map(async ({ family, weight }) => {
          let missing: string | null = null;
          let returned: FontFace[] | undefined;
          let rejection: unknown;
          try {
            const loaded = await document.fonts.load(`${weight} 16px ${JSON.stringify(family)}`);
            if (loaded.length === 0 || loaded.some((face) => face.status !== "loaded")) {
              missing = `${family} ${weight}`;
            }
            returned = loaded;
          } catch (error) {
            missing = `${family} ${weight} (load rejected)`;
            rejection = error;
          }
          return { missing, diagnostic: diagnose(family, weight, returned, rejection) };
        })
      );
      const missing: string[] = [];
      for (const result of results) {
        if (result.missing !== null) missing.push(result.missing);
      }
      // Only a failure's message prints the diagnostics, so a pass sends none back.
      return {
        unloaded: missing,
        diagnostics: missing.length > 0 ? results.map((result) => result.diagnostic) : [],
      };
    },
    { faces: PINNED_FACE_NAMES, sheetId: LAYOUT_SHEET_ID }
  );
  let message = "pinned faces that did not load: the font route or the sheet is broken";
  if (unloaded.length > 0) {
    try {
      message += `\nfont load diagnostics: ${JSON.stringify(diagnostics)}`;
    } catch {}
  }
  expect(unloaded, message).toEqual([]);
}

/** The face the root's stack opens with, which every app page but the new issue page draws its
 *  text in: `Inter` at 400, DejaVu Sans Book. */
const ROOT_FACE = { family: "Inter", weight: 400 } as const;

/** Fails unless the page's current document draws its text in the pinned faces: a layout
 *  reading's check (`measureSettledPage`), made once the page has settled, when the text it
 *  measures has drawn. It waits for `document.fonts.ready`, then fails on:
 *  - no layout sheet in the document;
 *  - a pinned face with no `FontFace` in the document, as when the sheet never reached the page;
 *  - a pinned face that is `error`, as when the page drew it and its request failed, or that is
 *    still `loading`;
 *  - `Inter` 400 still `unloaded` where the root's stack opens with `Inter`, so the root's text
 *    is not drawn in DejaVu Sans Book. The new issue page sets its own face on
 *    `html:has([data-issue-page])`, so its root opens with another family, and there no pinned
 *    face has to load unless the page draws one.
 *  Unlike `pinFontFaces`, it asks the browser to load no face: a face no text draws changes no
 *  reading, so loading each face would download, on every reading, the files of faces the page
 *  never draws; and a load by name marks the face loaded, so it would hide an `Inter` 400 the
 *  text is not drawn in. */
export async function expectDrawnInPinnedFaces(page: Page): Promise<void> {
  const problems = await page.evaluate(
    async ({ faces, root, sheetId }) => {
      // A web font that lands after the wait widens every line it sets.
      await document.fonts.ready;
      // The browser may write a family name in quotes.
      const unquoted = (family: string): string => family.trim().replace(/^(["'])(.*)\1$/s, "$2");
      const found: string[] = [];
      if (document.getElementById(sheetId) === null) found.push("no layout sheet");
      const rootFamily = unquoted(
        getComputedStyle(document.documentElement).fontFamily.split(",")[0]
      );
      const fontFaces = [...document.fonts];
      for (const { family, weight } of faces) {
        const name = `${family} ${weight}`;
        const statuses = fontFaces
          .filter((face) => unquoted(face.family) === family && Number(face.weight) === weight)
          .map((face) => face.status);
        if (statuses.length === 0) found.push(`${name} (no FontFace)`);
        for (const status of statuses) {
          if (status !== "unloaded" && status !== "loaded") found.push(`${name} (${status})`);
        }
        // A face that is `error` or `loading` is named above already.
        if (
          rootFamily === root.family &&
          family === root.family &&
          weight === root.weight &&
          statuses.length > 0 &&
          statuses.every((status) => status === "unloaded")
        ) {
          found.push(`${name} (unloaded)`);
        }
      }
      return found;
    },
    {
      faces: PINNED_FACE_NAMES,
      root: ROOT_FACE,
      sheetId: LAYOUT_SHEET_ID,
    }
  );
  expect(
    problems,
    "pinned faces the page does not draw in: the font route or the sheet is broken"
  ).toEqual([]);
}

/** Draws the page's text in the pinned faces, and waits until each has loaded in the current
 *  document. From the first call on, every document the page loads gets the sheet before it
 *  draws; the current one gets it now if it has not. Call it before reading anything whose size
 *  follows its text, as a row that measures text does, such as a header's height. It asks for
 *  every face by name (`expectPinnedFacesLoaded`), not only those the page draws now: such a row
 *  calls it once, after it loads its page and before the text it measures has drawn, so each
 *  face must have loaded before that text draws. A layout reading pins its faces itself
 *  (`checkLayout`) and checks only the faces its page draws (`expectDrawnInPinnedFaces`). */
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
      /** The viewport was not the width asked for, the page's own region drew too little, or a
       *  reading held to the column rule compared no column. */
      readonly type: "viewport" | "too-few-elements" | "no-column";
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
 *  whose own region drew too little, a reading held to the column rule that compared no column,
 *  and each breach and each missing required group, those of one kind on one element counted as
 *  one failure. Nothing is accepted: every breach fails. */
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
  if (reading.columns === 0) {
    failures.push({
      message:
        `${where}: the column rule compared no column of the page's own region, so it read ` +
        "nothing and reads as no pass",
      place,
      type: "no-column",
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
 *  agents row under load). Nothing was committed then, so loading again is the same load. */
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

/** Reads the settled page: the pinned faces it draws loaded in the document that is current now
 *  (`expectDrawnInPinnedFaces`), then `measureLayout`. */
async function measureSettledPage(page: Page, column: boolean): Promise<LayoutReading> {
  await expectDrawnInPinnedFaces(page);
  return await page.evaluate(measureLayout, { column });
}

/** Where a column of the page runs past the room the shell leaves it: the content box of the
 *  page's own region, less its inset. A column is a drawn, in-flow, block-level box of that region
 *  and, in turn, of each such column with no inset of its own, as the column rule walks them
 *  (`capped-column` in `e2e/layout-measure.ts`); a wrapper that draws no box hands its children
 *  on. A column that scrolls is walked too: Delivery's page section scrolls down from 1280 px,
 *  which makes it a sideways scroll box as well, and a column past the room inside it is still
 *  past the room. Only the outermost column past the room is named. Runs in the page, so it
 *  closes over nothing. */
function columnsPastTheRoom(): string[] {
  const main = document.querySelector("[data-testid='main-content']");
  if (main === null) return ["no [data-testid='main-content'] to read the room in"];
  const px = (value: string): number => Number.parseFloat(value);
  const style = getComputedStyle(main);
  const left = main.getBoundingClientRect().left + main.clientLeft + px(style.paddingLeft);
  const right = left + main.clientWidth - px(style.paddingLeft) - px(style.paddingRight);
  const blockLevel = ["block", "flow-root", "list-item", "flex", "grid", "-webkit-box"];
  const past: string[] = [];
  const walk = (children: HTMLCollection, path: string): void => {
    for (const child of children) {
      const own = getComputedStyle(child);
      const where = `${path} > ${child.tagName.toLowerCase()}`;
      if (own.display === "contents") {
        walk(child.children, where);
        continue;
      }
      const inFlow =
        own.float === "none" && own.position !== "absolute" && own.position !== "fixed";
      if (!blockLevel.includes(own.display) || !inFlow || child.getClientRects().length === 0) {
        continue;
      }
      const box = child.getBoundingClientRect();
      if (box.left < left - 1 || box.right > right + 1) {
        past.push(
          `${where} spans ${Math.round(box.left)}-${Math.round(box.right)}px past the room at ${Math.round(left)}-${Math.round(right)}px`
        );
        continue;
      }
      const inset =
        px(own.paddingLeft) +
        px(own.paddingRight) +
        px(own.borderLeftWidth) +
        px(own.borderRightWidth);
      if (inset === 0) walk(child.children, where);
    }
  };
  walk(main.children, "main");
  return past;
}

/** Holds the page as it is drawn now to the column rule at every width from the wide layout's
 *  first, 1280 px, to 3840 px, then puts the viewport back: no column that stops short of its room
 *  (`capped-column`), a reading that compared some column, and no column running past the room
 *  beside navigation (`columnsPastTheRoom`). A real-stack row calls it on a state the layout rows'
 *  recordings do not draw, such as a form shown only before a setting is saved or a lookup's
 *  answer. Of the layout rule's breaches only `capped-column` is judged: such a row draws in the
 *  host's own faces, which the other kinds are not read in. */
export async function expectColumnFills(page: Page): Promise<void> {
  const before = page.viewportSize();
  const found: string[] = [];
  try {
    for (const width of [...LAYOUT_WIDTHS.filter((layout) => layout >= 1280), ...WIDE_WIDTHS]) {
      await page.setViewportSize({ height: before?.height ?? HEIGHT, width });
      await resizeDrawn(page, width);
      // One reading after `resizeDrawn` is what this check reads: the page has drawn this width,
      // and the state it reads was settled by the row before it called the check.
      const reading = await page.evaluate(measureLayout, { column: true });
      if (reading.columns === 0) found.push(`at ${width}: the column rule compared no column`);
      found.push(
        ...reading.breaches
          .filter((breach) => breach.kind === "capped-column")
          .map((breach) => `at ${width}: capped-column ${breach.where}: ${breach.detail}`),
        ...(await page.evaluate(columnsPastTheRoom)).map((past) => `at ${width}: ${past}`)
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

/** Reads `route` at every width `layoutWidthsOf` gives it: the page loaded fresh and settled, and
 *  then each of its states acted on and settled again. The first state acts on the page the plain
 *  reading has just read, since that reading changes nothing the state draws: `measureLayout`
 *  only reads. Each later state acts on the page loaded fresh again, so it draws over nothing an
 *  earlier state opened. Fails once, after every reading, with every failure `judgeReading`
 *  found.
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
  await route.prepare?.(page.context());
  await installLayoutSheet(page);
  // The page answers from routes, so its settle wait reads requests by the document that sent
  // them (`trackDocumentRequests` says why), from before the first load.
  const requests = await trackDocumentRequests(page);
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
  for (const width of layoutWidthsOf(route)) {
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
    failures.push(
      ...judgeReading(plain, reading, {
        groups: requiredGroupsOf(route),
        minElements,
      })
    );
    for (const [index, state] of (route.states ?? []).entries()) {
      if (index > 0) await loadSettled(page, route, address, requests);
      await state.act(page, seed);
      await waitForRouteSettled(page, route, requests);
      const acted = { route: route.name, state: state.name, width };
      failures.push(
        ...judgeReading(acted, await measureSettledPage(page, column), {
          groups: requiredGroupsOf(route, state),
          minElements,
        })
      );
    }
  }
  expect(
    failures.map((failure) => failure.message),
    "layout breaches, missing required groups, and pages that drew too little"
  ).toEqual([]);
}
