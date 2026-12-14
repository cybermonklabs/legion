import { readFileSync } from "node:fs";
import { expect, type Page } from "@playwright/test";
import { type LayoutBreachKind, type LayoutReading, measureLayout } from "./measure";

/** The fewest elements a page's own region (`[data-testid="main-content"]`) holds once it has
 *  drawn, unless the route names a floor of its own (`minElements`) with why. */
export const MIN_ELEMENTS = 100;

export const HEIGHT = 900;

/** The faces the rows draw the app's font stacks in, from the files committed under `layout-fonts/`
 *  (each directory holds its licence), in the faces CI's Chromium resolves today (read with
 *  `CSS.getPlatformFontsForNode`). The pages load no font file for these stacks, so each machine
 *  draws them in what it holds, and the list's exact counts follow the text's width. Each face is
 *  declared under the first family its stack names, and an installed font of that name loses to
 *  it on any browser. A stack whose first family is a keyword some browser resolves itself
 *  (`ui-monospace`, `-apple-system`) cannot be won that way, since `@font-face` does not override
 *  a keyword, so the two stacks that open with one, which are Tailwind's variables, are set below
 *  to open with their pinned face:
 *  - `Inter`, the first family of the shared root stack: DejaVu Sans 2.37.
 *  - `--font-mono`, Tailwind's `font-mono`, which `code`, `kbd`, `samp` and `pre` take through
 *    `--default-mono-font-family`: set to open with `Liberation Mono`, Liberation Mono 2.1.5, the
 *    face its `"Liberation Mono"` gives on Linux.
 *  - `--font-sans`, Tailwind's `font-sans`: set to open with `Liberation Sans`, Liberation Sans
 *    2.1.5, the face its `Arial` gives on Linux. A scoped font variable in the app's own sheet
 *    still outranks this sheet's `:root`.
 *  - `SF Mono` and `JetBrains Mono`, the editor and diagram stacks: DejaVu Sans Mono 2.37.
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
 *  (each app's layout rows hold its stacks to it). */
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
 *  change is read settled, and the pinned faces. */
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

/** Adds the layout sheet to every document the page loads from now on, before its first frame,
 *  and answers the faces' requests from `layout-fonts/`; once per page. An init script, not a style
 *  tag added after the load: a page can replace its document after `page.goto` returns - a
 *  reload for a chunk that failed to download,
 *  which a loaded box can provoke - and a tag added then lands in the old document, or fails
 *  with "Execution context was destroyed". The script runs before the document's own scripts,
 *  when it may hold no root element yet, so it waits for the root element if it has to. */
export async function installLayoutSheet(page: Page): Promise<void> {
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
      body: readFileSync(new URL(`../../layout-fonts/${face.dir}/${face.file}`, import.meta.url)),
      contentType: "font/ttf",
    });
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
 *  not a layout reading's (`expectDrawnInPinnedFaces`). */
export async function expectPinnedFacesLoaded(page: Page): Promise<void> {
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
      const missing: string[] = [];
      const diagnostics: LoadDiagnostic[] = [];
      for (const { family, weight } of faces) {
        let returned: FontFace[] | undefined;
        let rejection: unknown;
        try {
          const loaded = await document.fonts.load(`${weight} 16px ${JSON.stringify(family)}`);
          if (loaded.length === 0 || loaded.some((face) => face.status !== "loaded")) {
            missing.push(`${family} ${weight}`);
          }
          returned = loaded;
        } catch (error) {
          missing.push(`${family} ${weight} (load rejected)`);
          rejection = error;
        }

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
        diagnostics.push(diagnostic);
      }
      // Only a failure's message prints the diagnostics, so a pass sends none back.
      return { unloaded: missing, diagnostics: missing.length > 0 ? diagnostics : [] };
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

/** The face the shared root stack opens with: `Inter` at 400, DejaVu Sans Book. */
const ROOT_FACE = { family: "Inter", weight: 400 } as const;

/** Fails unless the page's current document draws its text in the pinned faces: a layout
 *  reading's check (`measureSettledPage`), made once the page has settled, when the text it
 *  measures has drawn. It waits for `document.fonts.ready`, then fails on:
 *  - no layout sheet in the document;
 *  - a pinned face with no `FontFace` in the document, as when the sheet never reached the page;
 *  - a pinned face that is `error`, as when the page drew it and its request failed, or that is
 *    still `loading`;
 *  - `Inter` 400 still `unloaded` where the root's stack opens with `Inter`, so the root's text
 *    is not drawn in DejaVu Sans Book. A page that sets another first family on its root needs
 *    no pinned face loaded unless it draws one.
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
 *  face must have loaded before that text draws. A layout reading installs the sheet before its
 *  page loads and checks only the faces its page draws (`expectDrawnInPinnedFaces`). */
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
 *  it cancels makes the app reload itself (`packages/dispatch/web/src/features/shell/DeploymentResilience.tsx`), and a
 *  document it cancels fails `page.goto` before anything is drawn (both seen in traces of the
 *  agents row under load). Nothing was committed then, so loading again is the same load. */
const NETWORK_CHANGE_RETRIES = 2;

const NETWORK_CHANGED = "net::ERR_NETWORK_CHANGED";

/** Runs `load` until it does not fail for a network change, at most `NETWORK_CHANGE_RETRIES`
 *  times more; any other failure, or the last of those, is thrown. A failure is a network change
 *  when its message says `net::ERR_NETWORK_CHANGED`, or when `documentFailure` - the failure of
 *  the load's own document request - does: Playwright reports some such loads only as a
 *  navigation to Chromium's error page that interrupted them (when addresses change). */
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

/** Reads the settled page: the pinned faces it draws loaded in the document that is current now
 *  (`expectDrawnInPinnedFaces`), then `measureLayout`. */
export async function measureSettledPage(page: Page): Promise<LayoutReading> {
  await expectDrawnInPinnedFaces(page);
  return await page.evaluate(measureLayout);
}
