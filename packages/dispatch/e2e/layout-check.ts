import { readFileSync } from "node:fs";

import { expect, type Page } from "@playwright/test";

import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";
import { expectTimeout } from "./expect-timeout";
import { installEditorBoxProbe } from "./layout-editor-box";
import { readEqualFrame } from "./layout-equal-frame";
import { measureHeaderFrame, measureIssueGeometry } from "./layout-issue-measure";
import {
  judgeGrowth,
  judgeHeaderFrame,
  judgeIssueGeometry,
  judgeListParts,
  judgeReading,
  judgeWidths,
  type LayoutFailure,
  placeText,
  type ReadingPlace,
  roundHundredths,
} from "./layout-judges";
import { measureLayout } from "./layout-measure";
import {
  exerciseSidebar,
  installBodyProof,
  nextBodyInput,
  preserveDocumentComments,
} from "./layout-proof";
import { COMMENT_PRESERVATION_WIDTHS, layoutReadsOf, requiredGroupsOf } from "./layout-reads";
import type { LayoutCase, LayoutRoute, LayoutSeed, LayoutState } from "./layout-routes";
import { boxesStill, drainLayoutRequests, settleForComparison } from "./layout-settle";
import { armWrites, disarmWrites } from "./layout-sockets";
import { fixLayoutTime } from "./layout-time";
import { measureWidths, type WidthReading } from "./layout-width-measure";
import {
  type RouteAnsweredRequests,
  trackDocumentRequests,
  waitForRouteSettled,
} from "./review-routes";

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
 *  resolves either way. Load and check the declared `FontFace` objects themselves, including
 *  both families that share each DejaVu Sans Mono source, rather than relying on a family query's
 *  matched faces. This is `pinFontFaces`' check before measured text draws: every face must load,
 *  drawn or not. A layout reading instead uses `expectDrawnInPinnedFaces`, which checks the
 *  current document without loading undrawn faces. */
async function expectPinnedFacesLoaded(page: Page): Promise<void> {
  // One read is enough: the page awaits each face's own load before it answers, and the
  // verdict below is the original assertion.
  const { unloaded, diagnostics } = await page.evaluate(
    async ({ faces, sheetId }) => {
      type MatchedFaceDiagnostic = { family?: string; weight?: string; status?: string };
      type LoadDiagnostic = {
        family: string;
        weight: number;
        matchedLength: number | null;
        matchedFaces: MatchedFaceDiagnostic[];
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
      const declared = Array.from(document.fonts);
      for (const { family, weight } of faces) {
        // The declared faces of this family and weight, which the check loads and reads; none
        // declared is a face missing.
        const matching = declared.filter(
          (face) =>
            face.family.replace(/^["']|["']$/g, "") === family && face.weight === String(weight)
        );
        let matched: FontFace[] | undefined;
        let rejection: unknown;
        if (matching.length === 0) {
          missing.push(`${family} ${weight}`);
          matched = matching;
        } else {
          try {
            await Promise.all(matching.map((face) => face.load()));
            if (matching.some((face) => face.status !== "loaded")) {
              missing.push(`${family} ${weight}`);
            }
            matched = matching;
          } catch (error) {
            missing.push(`${family} ${weight} (load rejected)`);
            rejection = error;
          }
        }

        // Each diagnostic read follows the verdict and cannot prevent another field's read.
        const diagnostic: LoadDiagnostic = {
          family,
          weight,
          matchedLength: null,
          matchedFaces: [],
        };
        if (matched === undefined) {
          try {
            diagnostic.rejection =
              rejection instanceof Error ? rejection.message : String(rejection);
          } catch {}
        } else {
          try {
            diagnostic.matchedLength = matched.length;
          } catch {}
          try {
            for (const face of matched) {
              const matchedFace: MatchedFaceDiagnostic = {};
              try {
                matchedFace.family = face.family;
              } catch {}
              try {
                matchedFace.weight = face.weight;
              } catch {}
              try {
                matchedFace.status = face.status;
              } catch {}
              diagnostic.matchedFaces.push(matchedFace);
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

/** The face the root's stack opens with, which every app page but the new issue page draws its
 *  text in: `Inter` at 400, DejaVu Sans Book. */
const ROOT_FACE = { family: "Inter", weight: 400 } as const;

/** Fails unless the page's current document draws its text in the pinned faces: a layout
 *  reading's check (`checkLayout`), made once the page has settled, when the text it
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

/** Waits for drawn pinned faces in the current document (`expectDrawnInPinnedFaces`). */
async function waitForLayoutFonts(page: Page): Promise<void> {
  await expectDrawnInPinnedFaces(page);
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
            const preserved = { ...place, state: "comments-preserved" };
            await unmodified(preserved);
            // At 900 px the drawer, open at its default width, leaves P below 768 px in a wider
            // window: the header follows P there, not the window.
            if (read.width === 900)
              failures.push(
                ...judgeHeaderFrame(preserved, await page.evaluate(measureHeaderFrame))
              );
          }
        }
        continue;
      }
      await readEqualFrame({
        page,
        seed,
        route,
        place,
        read,
        state,
        inFlight,
        load,
        openRoute,
        failures,
      });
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
