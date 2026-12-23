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

export const MIN_ELEMENTS = 100;

const HEIGHT = 900;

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
export const PINNED_FAMILIES: readonly string[] = [
  ...new Set(PINNED_FACES.map((face) => face.family)),
];
const PINNED_FACE_NAMES = PINNED_FACES.map(({ family, weight }) => ({ family, weight }));
export const PINNED_STACK_SHEET =
  ':root { --font-mono: "Liberation Mono", monospace; --font-sans: "Liberation Sans", sans-serif; }';

const LAYOUT_SHEET = `*, *::before, *::after { transition: none !important; }\n${PINNED_STACK_SHEET}`;
const LAYOUT_SHEET_ID = "layout-pinned-sheet";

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

async function installLayoutSheet(page: Page): Promise<void> {
  if (pinnedPages.has(page)) return;
  pinnedPages.add(page);
  await page.addInitScript(addLayoutSheet, layoutSheetInit());
}

function addLayoutSheet({ faces, files, id, sheet }: LayoutSheetInit): void {
  const pinned = window as LayoutSheetWindow;
  if (pinned.__layoutPinnedFaces !== true) {
    pinned.__layoutPinnedFaces = true;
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

export async function expectPinnedFaces(page: Page): Promise<void> {
  // This read waits inside the document until its font set is ready.
  const { diagnostics, problems } = await page.evaluate(
    async ({ faces, sheetId }) => {
      await document.fonts.ready;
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

export async function pinFontFaces(page: Page): Promise<void> {
  if (!pinnedPages.has(page) && page.url() !== "about:blank") {
    throw new Error(
      `pinFontFaces comes before the page's first goto: the page already holds ${page.url()}, ` +
        "which drew in other faces than the pinned ones"
    );
  }
  await installLayoutSheet(page);
}

export interface ReadingPlace {
  readonly route: string;
  readonly state?: string;
  readonly width: number;
}

function placeText(place: ReadingPlace): string {
  return `${place.route}${place.state === undefined ? "" : ` in ${place.state}`} at ${place.width}`;
}

export type LayoutFailure = { readonly message: string } & (
  | {
      readonly type: "viewport" | "too-few-elements" | "no-column" | "past-room" | "document-loads";
      readonly place: ReadingPlace;
    }
  | {
      readonly type: "breach";
      readonly place: ReadingPlace;
      readonly kind: LayoutBreachKind;
      readonly element: string;
      readonly count: number;
    }
);

export interface ReadingNeeds {
  readonly groups?: readonly string[];
  readonly minElements?: number;
}

export function comparedNoColumn(reading: LayoutReading): boolean {
  return (
    reading.columns === 0 &&
    (reading.pastRoom ?? []).length === 0 &&
    !reading.breaches.some((breach) => breach.kind === "capped-column")
  );
}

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

const NETWORK_CHANGE_RETRIES = 2;

const NETWORK_CHANGED = "net::ERR_NETWORK_CHANGED";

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

const RESIZED_WIDTHS: ReadonlySet<LayoutWidth> = new Set<LayoutWidth>([1440, 1920, ...WIDE_WIDTHS]);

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

async function measureSettledPage(page: Page, column: boolean): Promise<LayoutReading> {
  await expectPinnedFaces(page);
  return await page.evaluate(measureLayout, { column });
}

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

export function requiredGroupsOf(
  route: Pick<LayoutRoute, "requiredGroups">,
  state?: Pick<LayoutState, "requiredGroups">
): string[] {
  return [...(route.requiredGroups ?? []), ...(state?.requiredGroups ?? [])];
}

export function layoutRowTimeoutMs(route: Pick<LayoutRoute, "fillsWidth" | "states">): number {
  const readings = layoutWidthsOf(route).length * (1 + (route.states?.length ?? 0));
  return Math.max(60_000, readings * 6_000);
}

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

type ReadingStep =
  | { readonly resized: boolean }
  | { readonly index: number; readonly state: Pick<LayoutState, "after"> };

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
  const requests = await trackDocumentRequests(page);
  const documentLoads = await countDocumentLoads(page);
  await page.clock.setFixedTime(new Date(Date.parse(seed.seededAt) + 60_000));
  const address = route.path(seed);
  const minElements = route.minElements?.count;
  const column = route.fillsWidth === true;
  const failures: LayoutFailure[] = [];
  let readItsWidth = false;
  widths: for (const width of layoutWidthsOf(route)) {
    const resized = route.reuseWide === true && RESIZED_WIDTHS.has(width) && readItsWidth;
    await page.mouse.move(0, 0);
    await page.setViewportSize({ height: HEIGHT, width });
    if (resized) {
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
