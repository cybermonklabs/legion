/** @stack real Formula containment depends on the dashboard's lazy KaTeX chunk, its stylesheet
 *  and each real host's surrounding layout. */
import { writeFileSync } from "node:fs";
import type { ElementHandle, Locator, Page } from "@playwright/test";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  publishAgentStreamFrame,
} from "./api";
import { documentEditor, openSpec } from "./editor";
import { askCard } from "./inbox-pane";
import { frontLiveView } from "./live-views";
import {
  conversationTurn,
  expandedComment,
  referenceAgent,
  referenceSession,
  SESSION_ID,
} from "./reference-surfaces";
import { expect, test } from "./test";
import { asUser } from "./users";

/** A formula of the proof. `whole`: an honest formula, of which the clip must cut nothing.
 *  `escapes`: a formula that draws outside its boxes when nothing clips it, the control that
 *  shows the readings can see an escape. Every formula must draw nothing outside its boxes. */
interface Formula {
  readonly source: string;
  readonly whole: boolean;
  readonly escapes: false | "inline" | "display";
}

const FORMULAS: readonly Formula[] = [
  { source: String.raw`\displaystyle\sum_{i=0}^{n}\frac{a_i}{b_i}`, whole: true, escapes: false },
  { source: String.raw`\left(\frac{\frac{a}{b}}{c}\right)`, whole: true, escapes: false },
  { source: String.raw`\begin{pmatrix}a\\b\\c\end{pmatrix}`, whole: true, escapes: false },
  { source: String.raw`\Huge x`, whole: true, escapes: false },
  { source: String.raw`\left(\rule{1pt}{30em}\right)`, whole: true, escapes: false },
  { source: String.raw`\rule{500em}{500em}`, whole: false, escapes: false },
  // A negative kern alone draws nothing: the words after it are what it moves over its neighbours.
  { source: String.raw`\kern{-20em}\text{FAKE}`, whole: false, escapes: "inline" },
  { source: String.raw`\llap{FAKE}`, whole: false, escapes: "inline" },
  { source: String.raw`\raisebox{-10em}{X}`, whole: false, escapes: false },
  // KaTeX keeps a smashed box in its layout, so the piece holding it, and its line, grow to hold
  // it: it does not escape even with no clip, and is read as every other formula is.
  { source: String.raw`\smash{\raisebox{-10em}{X}}`, whole: false, escapes: false },
  { source: String.raw`\kern{-30em}\text{FAKE}`, whole: false, escapes: "display" },
];

const boxSections = new Map(
  fixture("math-containers")
    .markdown.split(/^## /m)
    .slice(1)
    .map((section) => {
      const newline = section.indexOf("\n");
      return [section.slice(0, newline), section.slice(newline + 1).trim()] as const;
    })
);
const markdown = boxSections.get("Formula boxes");
if (markdown === undefined) throw new Error("missing the Formula boxes corpus section");
const liveMarkdown = boxSections.get("Live formula boxes");
if (liveMarkdown === undefined) throw new Error("missing the Live formula boxes corpus section");

/** Where a formula may draw: an inline formula's preview is an inline element, so its boxes are
 *  the preview's line fragments and each piece KaTeX lays out (`.base` and `.tag`), which clips;
 *  a display formula's box is its preview, which clips. */
interface Box {
  left: number;
  top: number;
  right: number;
  bottom: number;
}

/** Paint outside a formula's boxes: how many pixels, and the furthest of them, in pixels. */
interface Outside {
  pixels: number;
  furthest: number;
}

/** What a check reads off one formula, every length in CSS pixels. */
interface Reading {
  surface: string;
  kind: "inline" | "display";
  source: string;
  /** How many boxes the formula has, and their bounds. */
  boxes: number;
  width: number;
  height: number;
  /** How many pixels it paints: those that differ between the page with it and with it hidden. */
  painted: number;
  /** The pixels it paints outside every one of its boxes, each box rounded out to whole pixels. */
  paintedOutside: Outside;
  /** How far the box of any element it draws, cut by every clip above that element, reaches out
   *  of the nearest of its boxes. 0 or less is inside. */
  visiblePast: number;
  /** The pixels its clip cuts: those that differ from the same formula with no clip. */
  cut: number;
  /** Points over each neighbour's words that the hit test gave to another element, of those
   *  read. */
  covered: Record<string, { read: number; covered: number }>;
  /** For an inline formula, the largest difference between a piece's baseline and its line's. */
  baselineDelta?: number;
  /** For an escaping formula, what it paints outside its boxes with no clip. */
  unclippedOutside?: Outside;
  mathML?: { painted: number; read: number; hit: number };
}

/** The region includes the negative kern's displaced words and the neighbouring lines. */
const REGION_SIDE = 420;
const REGION_ABOVE_BELOW = 80;
/** The largest change of a channel, of 255, that is not paint: Chromium rasters the
 *  anti-aliased edge of a formula left untouched again with a change of up to 6 when a style
 *  beside it changes. */
const RASTER_NOISE = 16;

async function screenshot(
  page: Page,
  clip: { x: number; y: number; width: number; height: number }
): Promise<string> {
  return (await page.screenshot({ animations: "disabled", caret: "hide", clip })).toString(
    "base64"
  );
}

/** The pixels that differ by more than raster noise between two screenshots of one region, and
 *  those of them outside every one of `boxes` (in the region's own pixels). */
function differing(
  page: Page,
  a: string,
  b: string,
  boxes: readonly Box[] = []
): Promise<{ count: number; outside: Outside }> {
  return page.evaluate(
    async ({ a, b, boxes, noise }) => {
      const decode = async (data: string) => {
        const bytes = Uint8Array.from(atob(data), (char) => char.charCodeAt(0));
        const bitmap = await createImageBitmap(new Blob([bytes], { type: "image/png" }));
        const canvas = new OffscreenCanvas(bitmap.width, bitmap.height);
        const context = canvas.getContext("2d");
        if (context === null) throw new Error("no 2d context");
        context.drawImage(bitmap, 0, 0);
        return context.getImageData(0, 0, bitmap.width, bitmap.height);
      };
      const [x, y] = [await decode(a), await decode(b)];
      if (x.width !== y.width || x.height !== y.height)
        throw new Error("screenshots differ in size");
      const found = { count: 0, outside: { pixels: 0, furthest: 0 } };
      for (let row = 0; row < x.height; row++) {
        for (let column = 0; column < x.width; column++) {
          const at = (row * x.width + column) * 4;
          const change = Math.max(
            Math.abs(x.data[at] - y.data[at]),
            Math.abs(x.data[at + 1] - y.data[at + 1]),
            Math.abs(x.data[at + 2] - y.data[at + 2])
          );
          if (change <= noise) continue;
          found.count++;
          if (boxes.length === 0) continue;
          let nearest = Number.POSITIVE_INFINITY;
          for (const box of boxes) {
            const across = Math.max(box.left - column, 0, column + 1 - box.right);
            const down = Math.max(box.top - row, 0, row + 1 - box.bottom);
            nearest = Math.min(nearest, Math.max(across, down));
          }
          if (nearest > 0) {
            found.outside.pixels++;
            found.outside.furthest = Math.max(found.outside.furthest, nearest);
          }
        }
      }
      return found;
    },
    { a, b, boxes, noise: RASTER_NOISE }
  );
}

/** Takes the clip off a formula, or puts it back: from each piece of an inline formula, where a
 *  piece keeps its layout with `visible`; from a display formula's box, which keeps its own block
 *  formatting context, so its margins stay as they are. */
function unclip(preview: Locator, display: boolean, off: boolean): Promise<void> {
  return preview.evaluate(
    (element, { display, off }) => {
      const targets = display ? [element] : [...element.querySelectorAll(".base, .tag")];
      for (const target of targets) {
        const style = (target as HTMLElement).style;
        if (off) {
          style.setProperty("overflow", "visible", "important");
          if (display) style.setProperty("display", "flow-root", "important");
        } else {
          style.removeProperty("overflow");
          style.removeProperty("display");
        }
      }
    },
    { display, off }
  );
}

/** Reads one formula: what it paints and where, what its clip cuts, which neighbour points it
 *  covers, and for an inline formula each piece's baseline against its line's. */
async function readFormula(
  page: Page,
  surface: string,
  shell: Locator,
  formula: Formula,
  display: boolean,
  neighbours: Record<string, Locator>,
  readMathML = false
): Promise<Reading> {
  const preview = shell.locator(":scope > [data-math-preview]");
  // Shown, not hidden by the editor for its source: an inline preview whose words a negative kern
  // pulls back can have no width at all, which Playwright reads as not visible.
  await expect(preview).toHaveJSProperty("hidden", false);
  await expect(shell.locator("annotation")).toHaveText(formula.source);
  const mathML = preview.locator(".katex-mathml");
  if (readMathML) await expect(mathML).toHaveCount(1);
  const placed = await preview.evaluate((element, display) => {
    element.scrollIntoView({ block: "center", inline: "nearest" });
    const rects = display
      ? [element.getBoundingClientRect()]
      : [
          ...element.getClientRects(),
          ...[...element.querySelectorAll(".base, .tag")].map((piece) =>
            piece.getBoundingClientRect()
          ),
        ];
    return {
      boxes: rects.map(({ left, top, right, bottom }) => ({ left, top, right, bottom })),
      viewportWidth: innerWidth,
      viewportHeight: innerHeight,
    };
  }, display);
  const bounds = {
    left: Math.min(...placed.boxes.map((box) => box.left)),
    top: Math.min(...placed.boxes.map((box) => box.top)),
    right: Math.max(...placed.boxes.map((box) => box.right)),
    bottom: Math.max(...placed.boxes.map((box) => box.bottom)),
  };
  const x = Math.max(0, Math.floor(bounds.left - REGION_SIDE));
  const y = Math.max(0, Math.floor(bounds.top - REGION_ABOVE_BELOW));
  const region = {
    x,
    y,
    width: Math.min(placed.viewportWidth, Math.ceil(bounds.right + REGION_SIDE)) - x,
    height: Math.min(placed.viewportHeight, Math.ceil(bounds.bottom + REGION_ABOVE_BELOW)) - y,
  };
  // Each box rounded out to whole pixels, in the region's own pixels.
  const regionBoxes = placed.boxes.map((box) => ({
    left: Math.floor(box.left) - region.x,
    top: Math.floor(box.top) - region.y,
    right: Math.ceil(box.right) - region.x,
    bottom: Math.ceil(box.bottom) - region.y,
  }));
  // A page that changes elsewhere in the region while the three screenshots are taken (a
  // timestamp, a status) would read as the formula's paint: the set is taken again until a fourth
  // screenshot, of the page as it was, matches the first.
  let shown = "";
  let hidden = "";
  let unclipped = "";
  let withoutMathML = "";
  for (let attempt = 1; ; attempt++) {
    shown = await screenshot(page, region);
    if (readMathML) {
      await mathML.evaluate((element) => {
        (element as HTMLElement).style.setProperty("visibility", "hidden", "important");
      });
      withoutMathML = await screenshot(page, region);
      await mathML.evaluate((element) => {
        (element as HTMLElement).style.removeProperty("visibility");
      });
    }
    await preview.evaluate((element) => {
      (element as HTMLElement).style.setProperty("visibility", "hidden", "important");
    });
    hidden = await screenshot(page, region);
    await preview.evaluate((element) => {
      (element as HTMLElement).style.removeProperty("visibility");
    });
    await unclip(preview, display, true);
    unclipped = await screenshot(page, region);
    await unclip(preview, display, false);
    const again = await screenshot(page, region);
    // This compares two screenshots already taken, which the page only decodes, so nothing the
    // page does now can change the count; a page that moved between them is retaken here.
    const moved = await differing(page, shown, again);
    if (moved.count === 0) break;
    if (attempt === 3) {
      for (const [name, data] of [
        ["first", shown],
        ["hidden", hidden],
        ["unclipped", unclipped],
        ["again", again],
      ])
        writeFileSync(
          test.info().outputPath(`moving-${surface}-${name}.png`),
          Buffer.from(data, "base64")
        );
      throw new Error(
        `${surface}: the page kept changing around ${formula.source}: ${moved.count} pixels ` +
          `of the region ${JSON.stringify(region)}`
      );
    }
  }
  const drawn = await differing(page, shown, hidden, regionBoxes);
  const cut = await differing(page, shown, unclipped);
  let escaped: Outside | undefined;
  if (formula.escapes === (display ? "display" : "inline")) {
    // This compares two screenshots already taken, which the page only decodes, so nothing the
    // page does now can change what it finds outside the boxes.
    escaped = (await differing(page, unclipped, hidden, regionBoxes)).outside;
  }
  const names = Object.keys(neighbours);
  const handles: ElementHandle<Node>[] = [];
  for (const name of names) {
    // elementHandle waits until the neighbour is attached and throws once its timeout passes, so
    // null is only its declared type here, never a state of the page this branch chooses.
    const handle = await neighbours[name].elementHandle();
    if (handle === null) throw new Error(`no ${name} neighbour`);
    handles.push(handle);
  }
  // The formula was ready before its screenshots, and a retake matched them, so its layout has
  // settled; whether baselineDelta is set follows the `inline` argument alone, not the page.
  const inPage = await preview.evaluate(
    (element, { boxes, handles, inline, readMathML }) => {
      // Wrapper boxes paint no words of their own. Descendant boxes still need every ancestor's
      // clip, including clip-path: KaTeX hides its assistive MathML copy with inset(50%).
      let visiblePast = Number.NEGATIVE_INFINITY;
      for (const drawnElement of [element, ...element.querySelectorAll("*")]) {
        const ownWords = [...drawnElement.childNodes].some(
          (child) => child.nodeType === Node.TEXT_NODE && (child.textContent ?? "").trim() !== ""
        );
        if (drawnElement.querySelector(".base") !== null && !ownWords) continue;
        const rect = drawnElement.getBoundingClientRect();
        let { left, top, right, bottom } = rect;
        for (
          let holder: Element | null = drawnElement;
          holder !== null && right > left && bottom > top;
          holder = holder.parentElement
        ) {
          const style = getComputedStyle(holder);
          const at = holder.getBoundingClientRect();
          if (
            (style.position === "absolute" || style.position === "fixed") &&
            style.clip.startsWith("rect(")
          ) {
            const [clipTop, clipRight, clipBottom, clipLeft] = style.clip
              .slice(5, -1)
              .split(/[\s,]+/)
              .map((value) => Number.parseFloat(value));
            left = Math.max(left, at.left + clipLeft);
            right = Math.min(right, at.left + clipRight);
            top = Math.max(top, at.top + clipTop);
            bottom = Math.min(bottom, at.top + clipBottom);
          }
          const inset = /^inset\(([^)]*)\)$/.exec(style.clipPath);
          if (inset !== null) {
            const [
              insetTop,
              insetRight = insetTop,
              insetBottom = insetTop,
              insetLeft = insetRight,
            ] = inset[1]
              .split(/\s+round\s+/)[0]
              .trim()
              .split(/\s+/);
            const length = (value: string, dimension: number) =>
              value.endsWith("%")
                ? (Number.parseFloat(value) * dimension) / 100
                : Number.parseFloat(value);
            const insets = [
              length(insetTop, at.height),
              length(insetRight, at.width),
              length(insetBottom, at.height),
              length(insetLeft, at.width),
            ];
            if (insets.every(Number.isFinite)) {
              top = Math.max(top, at.top + insets[0]);
              right = Math.min(right, at.right - insets[1]);
              bottom = Math.min(bottom, at.bottom - insets[2]);
              left = Math.max(left, at.left + insets[3]);
            }
          }
          if (holder === drawnElement) continue;
          const paddingLeft = at.left + holder.clientLeft;
          const paddingTop = at.top + holder.clientTop;
          if (style.overflowX !== "visible") {
            left = Math.max(left, paddingLeft);
            right = Math.min(right, paddingLeft + holder.clientWidth);
          }
          if (style.overflowY !== "visible") {
            top = Math.max(top, paddingTop);
            bottom = Math.min(bottom, paddingTop + holder.clientHeight);
          }
        }
        if (right <= left || bottom <= top) continue;
        let nearest = Number.POSITIVE_INFINITY;
        for (const box of boxes) {
          nearest = Math.min(
            nearest,
            Math.max(box.left - left, right - box.right, box.top - top, bottom - box.bottom)
          );
        }
        visiblePast = Math.max(visiblePast, nearest);
      }
      // Each neighbour's words, read at three heights every 3px: the element a hit test names
      // there must be the neighbour or inside it.
      const covered = handles.map((neighbour) => {
        const count = { read: 0, covered: 0 };
        const range = document.createRange();
        range.selectNodeContents(neighbour);
        for (const rect of range.getClientRects()) {
          for (let x = rect.left + 1; x < rect.right - 1; x += 3) {
            for (const share of [0.25, 0.5, 0.75]) {
              const y = rect.top + rect.height * share;
              if (x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) continue;
              count.read++;
              const hit = document.elementFromPoint(x, y);
              if (hit === null || !neighbour.contains(hit)) count.covered++;
            }
          }
        }
        return count;
      });
      let baselineDelta: number | undefined;
      if (inline) {
        // An empty inline block sits with its bottom edge on the baseline of the line it is in:
        // one beside the formula sits on its line's, one inside a piece on that piece's.
        const marker = () => {
          const span = document.createElement("span");
          span.style.cssText = "display:inline-block;width:0;height:0;vertical-align:baseline";
          return span;
        };
        const line = marker();
        element.parentElement?.append(line);
        baselineDelta = 0;
        for (const piece of element.querySelectorAll(".base, .tag")) {
          const inner = marker();
          piece.append(inner);
          baselineDelta = Math.max(
            baselineDelta,
            Math.abs(inner.getBoundingClientRect().bottom - line.getBoundingClientRect().bottom)
          );
          inner.remove();
        }
        line.remove();
      }
      const mathMLHits = { read: 0, hit: 0 };
      if (readMathML) {
        const wrapper = element.querySelector(".katex-mathml");
        if (wrapper === null) throw new Error("no MathML wrapper");
        // The drawn formula lies over the wrapper's box and would take these points whether or
        // not the wrapper is clipped, so it leaves the hit test while they are read: what keeps
        // them off the wrapper is then its clip alone.
        const drawing = element.querySelector<HTMLElement>(".katex-html");
        if (drawing === null) throw new Error("no drawn formula over the MathML wrapper");
        drawing.style.setProperty("pointer-events", "none", "important");
        try {
          const rect = wrapper.getBoundingClientRect();
          for (const across of [0.125, 0.375, 0.625, 0.875]) {
            for (const down of [0.125, 0.375, 0.625, 0.875]) {
              const x = rect.left + rect.width * across;
              const y = rect.top + rect.height * down;
              if (x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) continue;
              mathMLHits.read++;
              const hit = document.elementFromPoint(x, y);
              if (hit !== null && wrapper.contains(hit)) mathMLHits.hit++;
            }
          }
        } finally {
          drawing.style.removeProperty("pointer-events");
        }
      }
      return { visiblePast, covered, baselineDelta, mathMLHits };
    },
    { boxes: placed.boxes, handles, inline: !display, readMathML }
  );
  const covered = Object.fromEntries(names.map((name, index) => [name, inPage.covered[index]]));
  const round = (value: number) => Math.round(value * 100) / 100;
  return {
    surface,
    kind: display ? "display" : "inline",
    source: formula.source,
    boxes: placed.boxes.length,
    width: round(bounds.right - bounds.left),
    height: round(bounds.bottom - bounds.top),
    painted: drawn.count,
    paintedOutside: drawn.outside,
    visiblePast: round(inPage.visiblePast),
    cut: cut.count,
    covered,
    ...(inPage.baselineDelta === undefined ? {} : { baselineDelta: round(inPage.baselineDelta) }),
    ...(escaped === undefined ? {} : { unclippedOutside: escaped }),
    ...(readMathML
      ? {
          mathML: {
            painted: (await differing(page, shown, withoutMathML)).count,
            ...inPage.mathMLHits,
          },
        }
      : {}),
  };
}

/** Reads every formula of `scope`, in the order the Markdown writes them. */
async function readSurface(
  page: Page,
  surface: string,
  scope: Locator,
  formulas: readonly Formula[]
): Promise<Reading[]> {
  const shells = scope.locator("[data-math]");
  await expect(shells).toHaveCount(formulas.length * 2);
  await expect(scope.locator('[data-math-state="ready"]')).toHaveCount(formulas.length * 2);
  const bold = (text: string) =>
    scope.locator("strong").filter({ hasText: new RegExp(`^${text}$`) });
  const readings: Reading[] = [];
  for (const [index, formula] of formulas.entries()) {
    for (const display of [false, true]) {
      const neighbours: Record<string, Locator> = display
        ? { above: bold(`between-${index}`), below: bold(`below-${index}`) }
        : {
            above: bold(`above-${index}`),
            before: bold(`before-${index} before-${index} before-${index}`),
            after: bold(`after-${index}`),
            below: bold(`between-${index}`),
          };
      readings.push(
        await readFormula(
          page,
          surface,
          shells.nth(index * 2 + (display ? 1 : 0)),
          formula,
          display,
          neighbours
        )
      );
    }
  }
  return readings;
}

/** Paint and sampled neighbour hits take precedence over conservative element bounds, which
 *  can extend past their ink even when no painted pixel escapes. */
function expectInsideItsBoxes(
  readings: readonly Reading[],
  formulas: readonly Formula[] = FORMULAS,
  escapeFloor = 20
): void {
  for (const reading of readings) {
    const label = `${reading.surface} ${reading.kind} ${reading.source}`;
    expect.soft(reading.paintedOutside.pixels, `${label}: paints outside its boxes`).toBe(0);
    for (const [name, count] of Object.entries(reading.covered)) {
      expect
        .soft(count.read, `${label}: no point of its ${name} neighbour was read`)
        .toBeGreaterThan(0);
      expect
        .soft(count.covered, `${label}: covers sampled hit points of its ${name} neighbour`)
        .toBe(0);
    }
  }
  for (const reading of readings) {
    const checked = formulas.find(({ source }) => source === reading.source);
    if (checked === undefined) throw new Error(`no formula ${reading.source}`);
    const label = `${reading.surface} ${reading.kind} ${reading.source}`;
    expect(reading.visiblePast, `${label}: an element shows outside its boxes`).toBeLessThanOrEqual(
      0.5
    );
    if (checked.whole) {
      expect(reading.painted, `${label}: draws nothing`).toBeGreaterThan(0);
      expect(reading.cut, `${label}: its clip cuts its own drawing`).toBe(0);
    }
    if (reading.baselineDelta !== undefined) {
      expect(
        reading.baselineDelta,
        `${label}: a piece's baseline leaves the line's`
      ).toBeLessThanOrEqual(0.5);
    }
    if (checked.escapes === reading.kind) {
      expect(reading.unclippedOutside, `${label}: no unclipped paint reading`).toBeDefined();
      expect(
        reading.unclippedOutside?.furthest,
        `${label}: draws inside its boxes even with no clip`
      ).toBeGreaterThan(escapeFloor);
    }
  }
}

function report(readings: readonly Reading[]): string {
  return readings
    .map((reading) => {
      const covered = Object.entries(reading.covered)
        .map(([name, count]) => `${name} ${count.covered}/${count.read}`)
        .join(", ");
      return [
        reading.surface,
        reading.kind,
        reading.source,
        `${reading.boxes} boxes in ${reading.width}x${reading.height}`,
        `painted ${reading.painted}px, outside ${reading.paintedOutside.pixels}px`,
        `visible past ${reading.visiblePast}`,
        `cut ${reading.cut}px`,
        `covered sampled hit points ${covered}`,
        ...(reading.baselineDelta === undefined ? [] : [`baseline delta ${reading.baselineDelta}`]),
        ...(reading.unclippedOutside === undefined
          ? []
          : [
              `unclipped outside ${reading.unclippedOutside.pixels}px, furthest ${reading.unclippedOutside.furthest}px`,
            ]),
      ].join(" | ");
    })
    .join("\n");
}

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math harness");

for (const surface of ["comment", "version", "editor", "ask", "message", "live"] as const) {
  // SLOW(>=2s): reads each formula's paint, clip and neighbouring hit points in a real host.
  test(`formula boxes on ${surface}`, async ({ browser }, testInfo) => {
    test.skip(
      surface === "live" && process.env.DISPATCH_MATH_PAGE_CREATES !== "1",
      "live Markdown creates math only on the staged dashboard"
    );
    test.setTimeout(300_000);
    const inlineKern = String.raw`\kern{-20em}\text{FAKE}`;
    // The transcript clips a longer kern before its ink reaches any sampled neighbour, so the live
    // section holds a shorter one; its display formula sits in native quote indentation, which
    // leaves room to see escaped ink before the transcript clips it.
    const formulas =
      surface === "live"
        ? FORMULAS.map((formula) =>
            formula.source === inlineKern
              ? { ...formula, source: String.raw`\kern{-10em}\text{FAKE}` }
              : formula
          )
        : FORMULAS;
    const body = surface === "live" ? liveMarkdown : markdown;
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Formula boxes", spec: body });
    const alice = await asUser(browser, "alice", {
      deviceScaleFactor: 1,
      viewport: { width: 1280, height: 1400 },
    });
    try {
      const page = await alice.newPage();
      let scope: Locator;
      switch (surface) {
        case "comment": {
          const comment = await createComment(issue.key, { body });
          await page.goto(`/issues/${issue.key}/conversation`);
          scope = await expandedComment(page, comment.id);
          break;
        }
        case "version":
          await page.goto(`/issues/${issue.key}/artifact/spec?v=1`);
          scope = page.getByRole("region", { name: "Document version 1" });
          break;
        case "editor":
          await openSpec(page, issue.key, "above-0");
          scope = documentEditor(page);
          await scope.evaluate((element) => (element as HTMLElement).blur());
          break;
        case "ask": {
          const ask = await createAsk(issue.key, { question: body }, referenceAgent);
          await page.goto("/");
          scope = await askCard(page, ask.id);
          break;
        }
        case "message": {
          const message = await createMessage(issue.key, { body }, referenceAgent);
          await page.goto(`/issues/${issue.key}/conversation`);
          scope = conversationTurn(page, "message", message.id);
          break;
        }
        case "live":
          await setLiveSessions([referenceSession]);
          await publishAgentStreamFrame(
            SESSION_ID,
            {
              frames: [
                {
                  kind: "message",
                  message: {
                    at: 1000,
                    id: "math-box-turn",
                    parts: [{ type: "text", text: body }],
                    role: "assistant",
                    streaming: false,
                  },
                  seq: 1,
                  v: 1,
                },
              ],
              session_id: SESSION_ID,
              v: 1,
            },
            "replay"
          );
          await page.goto(`/agents/${SESSION_ID}/live`);
          scope = frontLiveView(page).getByTestId("agent-message-assistant");
          break;
      }
      const readings = await readSurface(page, surface, scope, formulas);
      const table = report(readings);
      console.log(table);
      await testInfo.attach("math-box-readings.txt", { body: table, contentType: "text/plain" });
      await testInfo.attach("math-box-readings.json", {
        body: JSON.stringify(readings, null, 2),
        contentType: "application/json",
      });
      expectInsideItsBoxes(readings, formulas);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): compares the ask formula and its MathML copy before and after removing the copy's clip.
test("hidden MathML on an ask paints nothing and takes no sampled hit points", async ({
  browser,
}, testInfo) => {
  const question = boxSections.get("Ask formula box");
  if (question === undefined) throw new Error("missing the Ask formula box corpus section");
  const formula: Formula = {
    source: String.raw`\kern{-10em}\text{FAKE}`,
    whole: false,
    escapes: "inline",
  };
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ask formula box" });
  const ask = await createAsk(issue.key, { question }, referenceAgent);
  const alice = await asUser(browser, "alice", {
    deviceScaleFactor: 1,
    viewport: { width: 1280, height: 1400 },
  });
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const shell = card.locator('[data-math="inline"]');
    await expect(shell).toHaveCount(1);
    await expect(shell).toHaveAttribute("data-math-state", "ready");
    const neighbours = {
      above: card.getByText("above-6", { exact: true }),
      before: card.getByText("before-6 before-6 before-6", { exact: true }),
      after: card.getByText("after-6", { exact: true }),
      below: card.getByText("between-6", { exact: true }),
    };
    const reading = await readFormula(page, "ask", shell, formula, false, neighbours, true);
    // The control removes the wrapper's clip and nothing else: the hit check keeps the drawing
    // out of the hit test in both readings, so the clip is all that tells them apart.
    const wrapper = shell.locator(".katex-mathml");
    let exposed: Reading;
    await wrapper.evaluate((element) => {
      (element as HTMLElement).style.setProperty("clip-path", "none", "important");
    });
    try {
      exposed = await readFormula(
        page,
        "ask-exposed-MathML",
        shell,
        formula,
        false,
        neighbours,
        true
      );
    } finally {
      await wrapper.evaluate((element) => {
        (element as HTMLElement).style.removeProperty("clip-path");
      });
    }
    await testInfo.attach("ask-mathml-readings.json", {
      body: JSON.stringify({ reading, exposed }, null, 2),
      contentType: "application/json",
    });
    expectInsideItsBoxes([reading], [formula]);
    expect(reading.mathML?.painted, "the hidden MathML copy paints nothing").toBe(0);
    expect(reading.mathML?.hit, "the hidden MathML copy takes no sampled hit points").toBe(0);
    expect(reading.mathML?.read, "sampled hit points over the MathML wrapper").toBe(16);
    expect(
      exposed.visiblePast,
      "removing the MathML clip exposes the wrapper above the formula"
    ).toBeGreaterThan(0.5);
    expect(
      exposed.mathML?.hit,
      "the wrapper takes sampled hit points once its clip alone is gone"
    ).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds a message and its reference card, then compares four screenshots of the tag.
test("a compact display equation tag draws only inside its inline boxes beside the card's words", async ({
  browser,
}, testInfo) => {
  const compact = fixture("math-compact-tags").markdown.split("\n\n---\n\n");
  expect(compact).toHaveLength(2);
  const body = compact[0];
  if (body === undefined) throw new Error("missing the negative-space equation tag");
  const formula: Formula = {
    escapes: "inline",
    source: String.raw`\begin{equation}x=y\tag{\kern-8em z}\end{equation}`,
    whole: false,
  };
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Compact equation tag boxes" });
  const message = await createMessage(issue.key, { body }, referenceAgent);
  const comment = await createComment(issue.key, {
    body: `dispatch://${issue.key}/message/${message.id}`,
  });
  const alice = await asUser(browser, "alice", {
    deviceScaleFactor: 1,
    viewport: { width: 1280, height: 1400 },
  });
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = (await expandedComment(page, comment.id)).getByRole("region", {
      name: "References",
    });
    const preview = card.locator("[data-markdown-preview]");
    await expect(preview).toHaveCount(1);
    const shell = preview.locator('[data-math="inline"][data-math-display]');
    await expect(shell).toHaveCount(1);
    await expect(shell).toHaveAttribute("data-math-state", "ready");
    await expect(preview.locator("[data-math-error]")).toHaveCount(0);
    await expect(shell.locator("[data-math-source]")).toBeHidden();
    await expect(shell.locator("[data-math-preview]")).toHaveAttribute("title", formula.source);
    const tag = shell.locator(".katex-html > .tag");
    await expect(tag).toHaveCount(1);
    const reading = await readFormula(page, "message-card", shell, formula, false, {
      before: preview.getByText("before-negative before-negative before-negative", { exact: true }),
      after: preview.getByText("after-negative", { exact: true }),
    });
    await testInfo.attach("compact-tag-reading.json", {
      body: JSON.stringify(reading, null, 2),
      contentType: "application/json",
    });
    // A tag's negative kern escapes only past the formula's own start, 12 px at a card's size,
    // where a 500 em rule escapes the page; anti-aliasing reaches at most one pixel.
    expectInsideItsBoxes([reading], [formula], 4);
    expect(reading.painted).toBeGreaterThan(0);
    expect(reading.cut).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});
