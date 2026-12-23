import { expect, type JSHandle, type Locator, type Page, test } from "@playwright/test";

import { ACTION_WORDS } from "../web/src/features/issue-page/approval-chip-box";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  getIssue,
  patchIssue,
} from "./api";
import { listTrigger } from "./filters";
import { functionInPage } from "./function-in-page";
import { filterRow } from "./issue-page";
import { assertWhole } from "./unclipped";

export { TYPEFACE, typefaceAddress, typefaceStatuses } from "./issue-page-typeface";

declare global {
  interface Window {
    __dispatchHeldClipboard?: {
      held: { reject: (reason: unknown) => void; resolve: () => void }[];
      writes: number;
    };
    __dispatchReleaseFrames?: () => void;
  }
}

export const DESKTOP = { height: 900, width: 1440 } as const;

export const IPHONE_13 = { height: 664, width: 390 } as const;

export function viewportAt(width: number): { readonly height: number; readonly width: number } {
  if (width === IPHONE_13.width) return IPHONE_13;
  return { height: width < 1024 ? 844 : DESKTOP.height, width };
}

export const MEASURED_TITLE =
  "Dispatch's issue page is redesigned from design research: an ordered body and a header that fits, with nothing lost";

export const TWENTY_LABELS = [
  "dispatch",
  "layout",
  "redesign",
  "header",
  "details",
  "keyboard",
  "phone",
  "typeface",
  "accessibility",
  "approval",
  "outline",
  "presets",
  "contents",
  "composer",
  "revisions",
  "verification",
  "plan",
  "children",
  "routing",
  "web",
] as const;

export const HEADER_PROJECT = "HDR";

export const asAgent = {
  actor: { id: "issue-header-agent", kind: "session" as const },
  as: "agent" as const,
};

export interface HeaderSeed {
  readonly childKeys: readonly string[];
  readonly key: string;
  readonly parentKey: string;
  readonly specArtifactId: string;
}

export async function seedHeader(): Promise<HeaderSeed> {
  await createProject({ key: HEADER_PROJECT, name: "Header" });
  const parent = await createIssue({
    force: true,
    project: HEADER_PROJECT,
    spec: "The parent's plan.",
    title: "The parent of the header's issue",
  });
  await patchIssue(parent.key, { route: "role:nobody-holds-this", status: "in_progress" });
  const issue = await createIssue({
    force: true,
    parent: parent.key,
    project: HEADER_PROJECT,
    spec: ":::requirement{#r1}\nThe header fits.\n:::\n",
    title: "The header's issue",
  });
  await patchIssue(issue.key, { assignee: "alice", priority: 1, status: "in_progress" });
  await createIssueArtifact(issue.key, {
    content: `:::check{#c1 serves="dispatch://${issue.key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/issue-page-p.e2e.ts"}\nThe header fits.\n:::\n`,
    name: "verification.md",
  });
  const childKeys: string[] = [];
  for (const [title, status] of [
    ["The child that is done", "done"],
    ["The child in progress", "in_progress"],
    ["The child to do", "todo"],
  ] as const) {
    const child = await createIssue({
      force: true,
      parent: issue.key,
      project: HEADER_PROJECT,
      title,
    });
    await patchIssue(child.key, { status });
    childKeys.push(child.key);
  }
  await createAsk(issue.key, { question: "Which width does it read first?" }, asAgent);
  await createAsk(issue.key, { question: "And which typeface?" }, asAgent);
  return {
    childKeys,
    key: issue.key,
    parentKey: parent.key,
    specArtifactId: issue.primary_artifact_id ?? "",
  };
}

export async function closeOpenChildren(seeded: HeaderSeed): Promise<void> {
  for (const child of seeded.childKeys) {
    if ((await getIssue(child)).status !== "done") await patchIssue(child, { status: "done" });
  }
}

export function issueHeader(page: Page): Locator {
  return page.locator("[data-issue-page] header[data-issue-header]");
}

export function editTitleButton(page: Page): Locator {
  return issueHeader(page).getByRole("button", { exact: true, name: CONTROL_LABELS.edit_title });
}

export function identityBand(page: Page): Locator {
  return issueHeader(page).locator("[data-identity-block]");
}

export function propertiesLine(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-state-actions");
}

export async function expectHeaderDrawn(page: Page): Promise<void> {
  await expect(propertiesLine(page), "the new page draws no properties line").toBeVisible();
}

export function headerLabels(page: Page): Locator {
  return issueHeader(page).locator('[data-testid="issue-header-labels"] > [data-header-label]');
}

export function labelsLeft(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-labels-left");
}

export function timesDrawn(scope: Locator, words: string): Promise<number> {
  return scope.evaluate((element, words) => {
    const text = (element as HTMLElement).innerText.replace(/\s+/g, " ");
    const escaped = words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const whole = new RegExp(`(?<![\\p{L}\\p{N}-])${escaped}(?![\\p{L}\\p{N}])`, "gu");
    return [...text.matchAll(whole)].length;
  }, words);
}

export function firstControlOfRowOne(page: Page): Promise<string | null> {
  return identityBand(page).evaluate((band) => {
    const row = band.firstElementChild;
    const control = [...(row?.querySelectorAll("a, button, select, input, textarea") ?? [])].find(
      (one) => one.checkVisibility()
    );
    if (control === undefined) return null;
    return control.getAttribute("aria-label") ?? (control.textContent ?? "").trim();
  });
}

export interface LinePart {
  readonly name: string;
  readonly selector: string;
  readonly words?: string;
}

export function lineOrder(page: Page, parts: readonly LinePart[]): Promise<string[]> {
  return propertiesLine(page).evaluate((line, parts) => {
    const drawn = parts.flatMap(({ name, selector, words }) =>
      [...line.querySelectorAll(selector)]
        .filter((element) => words === undefined || (element.textContent ?? "").trim() === words)
        .map((element) => ({ element, name }))
    );
    drawn.sort((a, b) =>
      a.element.compareDocumentPosition(b.element) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
    );
    return drawn.map(({ name }) => name).filter((name, at, names) => name !== names[at - 1]);
  }, parts);
}

export const LONGEST_LABEL = "the-longest-label-the-header-never-holds";

export async function labelFillingTheRoom(page: Page, under: number): Promise<string> {
  // The one caller waits for the labels drawn and no count first, so the line has settled; an
  // error only throws.
  const filled = await propertiesLine(page).evaluate((line, under) => {
    const box = line.querySelector('[data-testid="issue-header-labels"]');
    const last = [...(box?.querySelectorAll<HTMLElement>("[data-header-label]") ?? [])].at(-1);
    if (box === null || last === undefined) return { error: "the line draws no label", label: "" };
    if (line.querySelector('[data-testid="issue-labels-left"]') !== null) {
      return { error: "the line draws a count", label: "" };
    }
    const room =
      box.getBoundingClientRect().right -
      last.getBoundingClientRect().right -
      Number.parseFloat(getComputedStyle(box).columnGap) -
      under;
    const probe = last.cloneNode() as HTMLElement;
    probe.removeAttribute("data-header-label");
    probe.style.position = "absolute";
    probe.style.visibility = "hidden";
    line.append(probe);
    const words = "the-label-that-fits-only-with-no-count";
    let label = "";
    for (const letter of words) {
      probe.textContent = label + letter;
      if (probe.getBoundingClientRect().width > room) break;
      label += letter;
    }
    probe.remove();
    if (label === "") return { error: `${room.toFixed(1)} px holds no label`, label };
    if (label === words) return { error: `${room.toFixed(1)} px holds all of "${words}"`, label };
    return { error: null, label };
  }, under);
  if (filled.error !== null) throw new Error(`no label fills the line's room: ${filled.error}`);
  return filled.label;
}

export function waitingCount(page: Page): Locator {
  return issueHeader(page).getByTestId("issue-whose-turn");
}

export function details(page: Page): Locator {
  return page.locator("aside[data-details]");
}

export async function actionsMenuDrop(page: Page): Promise<number> {
  // The one caller waits for the control's `aria-expanded` to read true first, so the menu is
  // open when this reads it; a miss only throws.
  const drop = await issueHeader(page)
    .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions })
    .evaluate((control) => {
      const menu = document.getElementById(control.getAttribute("aria-controls") ?? "");
      if (menu === null || !menu.checkVisibility()) return null;
      return menu.getBoundingClientRect().top - control.getBoundingClientRect().bottom;
    });
  if (drop === null) throw new Error("the actions control names no open menu");
  return drop;
}

function cssValue(value: string): string {
  expect(value, `${value} cannot be written into a selector`).not.toContain('"');
  return value;
}

export function priorityTrigger(page: Page, key: string): Locator {
  return listTrigger(issueHeader(page), `Priority of ${key}`);
}

export function assigneeTrigger(page: Page, key: string): Locator {
  return listTrigger(issueHeader(page), `Assignee of ${key}`);
}

export function approvalChip(page: Page, artifactId: string): Locator {
  return issueHeader(page).locator(`[data-approval-artifact="${cssValue(artifactId)}"]`);
}

export function approvalEntry(page: Page, step: string): Locator {
  return issueHeader(page)
    .getByTestId("issue-approval-steps")
    .locator(`[data-approval-step="${cssValue(step)}"]`);
}

export interface HeldReviewReads {
  hold(): void;
  issueReadsHeld(): number;
  release(): void;
}

export async function holdReviewReads(
  page: Page,
  key: string,
  artifactId: string
): Promise<HeldReviewReads> {
  const issue = `/api/v1/issues/${key}`;
  const artifact = `/api/v1/artifacts/${artifactId}`;
  const released = Promise.withResolvers<void>();
  let holding = false;
  let issueReads = 0;
  await page.route(
    ({ pathname }) =>
      pathname === issue ||
      pathname === `${issue}/artifacts` ||
      pathname === `${issue}/asks` ||
      pathname === artifact ||
      pathname.startsWith(`${artifact}/`),
    async (route) => {
      if (route.request().method() !== "GET" || !holding) return route.fallback();
      if (new URL(route.request().url()).pathname === issue) issueReads += 1;
      await released.promise;
      return route.fallback();
    }
  );
  return {
    hold: () => {
      holding = true;
    },
    issueReadsHeld: () => issueReads,
    release: () => {
      holding = false;
      released.resolve();
    },
  };
}

export function headerParts(page: Page): Promise<string[]> {
  return issueHeader(page).evaluate((header) => {
    const wordsOf = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    const nameOf = (part: Element) => {
      const labelledBy = part.getAttribute("aria-labelledby");
      return (
        part.getAttribute("aria-label") ??
        (labelledBy === null
          ? wordsOf(part)
          : labelledBy
              .split(/\s+/)
              .map((id) => wordsOf(document.getElementById(id)))
              .join(" "))
      );
    };
    const all = [...header.querySelectorAll("a, button, select, h1, textarea, [data-testid]")];
    const leaves = all.filter(
      (part) => !all.some((other) => other !== part && part.contains(other))
    );
    const parts = all
      .filter((part) => part.checkVisibility())
      .map(
        (part) =>
          part.getAttribute("data-testid") ?? `${part.tagName.toLowerCase()} ${nameOf(part)}`
      );
    const texts = [...header.querySelectorAll("*")].filter(
      (element) =>
        [...element.childNodes].some(
          (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
        ) &&
        element.checkVisibility() &&
        !leaves.some((leaf) => leaf.contains(element))
    );
    const words = texts
      .filter((element) => !texts.some((other) => other !== element && other.contains(element)))
      .map((element) => `text ${wordsOf(element)}`);
    return [...parts, ...words];
  });
}

export function undersizedTargets(page: Page): Promise<string[]> {
  return issueHeader(page).evaluate((header) => {
    const targets = [...header.querySelectorAll<HTMLElement>("a, button, select")]
      .filter((target) => target.checkVisibility())
      .map((target) => ({
        box: target.getBoundingClientRect(),
        name: target.getAttribute("aria-label") ?? (target.textContent ?? "").trim(),
      }));
    const overlaps = (centre: { x: number; y: number }, box: DOMRect) => {
      const x = Math.max(box.left, Math.min(centre.x, box.right));
      const y = Math.max(box.top, Math.min(centre.y, box.bottom));
      return (x - centre.x) ** 2 + (y - centre.y) ** 2 < 12 ** 2;
    };
    return targets
      .filter(({ box }, index) => {
        if (box.width >= 24 - 0.5 && box.height >= 24 - 0.5) return false;
        const centre = { x: box.left + box.width / 2, y: box.top + box.height / 2 };
        return targets.some((other, at) => at !== index && overlaps(centre, other.box));
      })
      .map(({ box, name }) => `${name}: ${box.width.toFixed(1)} x ${box.height.toFixed(1)}`);
  });
}

export function shortControls(page: Page, key: string): Promise<string[]> {
  const actionWords = Object.values(ACTION_WORDS).map((pattern) => pattern.source);
  return issueHeader(page).evaluate(
    (header, { actionWords, key }) => {
      const actions = actionWords.map((source) => new RegExp(source));
      const trigger = (name: string) =>
        [...header.querySelectorAll("button[aria-labelledby]")].find(
          (button) =>
            document.getElementById(button.getAttribute("aria-labelledby")?.split(" ")[0] ?? "")
              ?.textContent === name
        ) ?? null;
      const named: [string, Element | null][] = [
        ["the status", header.querySelector('select[aria-label="Status"]')],
        ["the priority", trigger(`Priority of ${key}`)],
        ["the assignee", trigger(`Assignee of ${key}`)],
        ["the count", header.querySelector('button[data-testid="issue-whose-turn"]')],
        ["the labels' count", header.querySelector('[data-testid="issue-labels-left"]')],
        ["Copy issue key", header.querySelector('button[aria-label^="Copy issue key "]')],
        ...[...header.querySelectorAll("button")]
          .map((button): [string, Element] => [(button.textContent ?? "").trim(), button])
          .filter(([words]) => actions.some((action) => action.test(words))),
      ];
      return named
        .filter(([, control]) => control !== null)
        .map(([name, control]) => [name, control?.getBoundingClientRect().height ?? 0] as const)
        .filter(([, height]) => height < 24 - 0.5)
        .map(([name, height]) => `${name}: ${height.toFixed(1)} px`);
    },
    { actionWords, key }
  );
}

interface HeaderReading {
  readonly height: number;
  readonly lines: readonly string[];
}

export function headerReading(page: Page): Promise<HeaderReading | null> {
  return page.evaluate(() => {
    const root = document.querySelector("[data-issue-page]");
    const header = root?.querySelector("header[data-issue-header]") ?? null;
    const row = root?.querySelector("[data-filter-row]") ?? null;
    if (root === null || root === undefined || header === null || row === null) return null;
    const parts = [...header.children].map((part) => part.getBoundingClientRect());
    const column = {
      left: Math.min(...parts.map((part) => part.left)),
      right: Math.max(...parts.map((part) => part.right)),
      top: Math.min(...parts.filter((part) => part.height > 0).map((part) => part.top)),
    };
    const top = column.top;
    const bottom = row.getBoundingClientRect().top;
    interface Box {
      readonly bottom: number;
      readonly left: number;
      readonly right: number;
      readonly top: number;
    }
    const inBand = (box: Box): boolean =>
      box.right > box.left &&
      box.bottom > box.top &&
      box.bottom > top &&
      box.top < bottom &&
      box.right > column.left &&
      box.left < column.right;
    const open: Box = { bottom: Infinity, left: -Infinity, right: Infinity, top: -Infinity };
    const cut = (rect: Box, clip: Box): Box => ({
      bottom: Math.min(rect.bottom, clip.bottom),
      left: Math.max(rect.left, clip.left),
      right: Math.min(rect.right, clip.right),
      top: Math.max(rect.top, clip.top),
    });
    const rootStyle = getComputedStyle(document.documentElement);
    const screenClips = new Set<Element>([document.documentElement]);
    if (rootStyle.overflowX === "visible" && rootStyle.overflowY === "visible") {
      screenClips.add(document.body);
    }
    const holdsFixed = (style: CSSStyleDeclaration): boolean =>
      [
        style.transform,
        style.translate,
        style.rotate,
        style.scale,
        style.perspective,
        style.filter,
        style.backdropFilter,
      ].some((value) => value !== "none") ||
      /layout|paint|strict|content/.test(style.contain) ||
      /size/.test(style.containerType) ||
      /transform|translate|rotate|scale|perspective|filter/.test(style.willChange);
    const rooms = new Map<Element, Box | null>();
    const roomIn = (box: Element): Box | null => {
      if (rooms.has(box)) return rooms.get(box) ?? null;
      const style = getComputedStyle(box);
      const clipsX = style.overflowX !== "visible";
      const clipsY = style.overflowY !== "visible";
      let room = roomOf(box);
      if (
        room !== null &&
        (clipsX || clipsY) &&
        box instanceof HTMLElement &&
        !screenClips.has(box) &&
        !/^(inline|contents)$|^table-(row|column|header|footer)/.test(style.display)
      ) {
        const { height, left, top, width } = box.getBoundingClientRect();
        const x = left + box.clientLeft;
        const y = top + box.clientTop;
        room =
          width <= 1 || height <= 1
            ? null
            : cut(room, {
                bottom: clipsY ? y + box.clientHeight : Infinity,
                left: clipsX ? x : -Infinity,
                right: clipsX ? x + box.clientWidth : Infinity,
                top: clipsY ? y : -Infinity,
              });
      }
      rooms.set(box, room);
      return room;
    };
    const roomOf = (element: Element): Box | null => {
      const { position } = getComputedStyle(element);
      let holder = element.parentElement;
      if (position === "absolute" || position === "fixed") {
        while (holder !== null) {
          const style = getComputedStyle(holder);
          if (holdsFixed(style) || (position === "absolute" && style.position !== "static")) break;
          holder = holder.parentElement;
        }
      }
      return holder === null ? open : roomIn(holder);
    };
    const shown = (element: Element): boolean => {
      if (getComputedStyle(element).visibility !== "visible") return false;
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        if (getComputedStyle(at).opacity === "0") return false;
      }
      return true;
    };
    const pieces: { bottom: number; left: number; text: string; top: number }[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const content = node.textContent ?? "";
      const element = node.parentElement;
      if (content.trim() === "" || element === null || element.closest("select") !== null) continue;
      const room = shown(element) ? roomIn(element) : null;
      if (room === null) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      const rects = [...range.getClientRects()];
      const boxes = rects.map((rect) => cut(rect, room)).filter(inBand);
      if (boxes.length === 0) continue;
      const words = rects.length === 1 ? [content] : boxes.map(() => "");
      for (let at = 0; rects.length > 1 && at < content.length; at += 1) {
        range.setStart(node, at);
        range.setEnd(node, at + 1);
        const rect = range.getClientRects()[0];
        if (rect === undefined) continue;
        const glyph = cut(rect, room);
        if (!inBand(glyph)) continue;
        const line = boxes.findIndex(
          (box) => glyph.top >= box.top - 1 && glyph.bottom <= box.bottom + 1
        );
        if (line >= 0) words[line] += content[at];
      }
      boxes.forEach((box, line) => {
        const text = (words[line] ?? "").replace(/\s+/g, " ").trim();
        pieces.push({ bottom: box.bottom, left: box.left, text, top: box.top });
      });
    }
    for (const control of root.querySelectorAll("select, input:not([type='hidden']), textarea")) {
      const room = shown(control) ? roomIn(control) : null;
      if (room === null) continue;
      const box = control.getBoundingClientRect();
      const size = Number.parseFloat(getComputedStyle(control).fontSize);
      const middle = (box.top + box.bottom) / 2;
      const kept = cut(
        { bottom: middle + size / 2, left: box.left, right: box.right, top: middle - size / 2 },
        room
      );
      if (!inBand(kept)) continue;
      const text =
        control instanceof HTMLSelectElement
          ? (control.selectedOptions[0]?.textContent ?? "").trim()
          : (control as HTMLInputElement).value;
      pieces.push({ bottom: kept.bottom, left: kept.left, text, top: kept.top });
    }
    pieces.sort((a, b) => a.top - b.top);
    const lines: (typeof pieces)[] = [];
    let lineBottom = Number.NEGATIVE_INFINITY;
    for (const piece of pieces) {
      const line = lines.at(-1);
      if (line !== undefined && piece.top < lineBottom - 1) {
        line.push(piece);
        lineBottom = Math.max(lineBottom, piece.bottom);
      } else {
        lines.push([piece]);
        lineBottom = piece.bottom;
      }
    }
    return {
      height: bottom - top,
      lines: lines.map((line) =>
        line
          .sort((a, b) => a.left - b.left)
          .map((piece) => piece.text)
          .join(" ")
      ),
    };
  });
}

export async function attachHeaderLabels(page: Page, name: string): Promise<void> {
  const geometry = await page.evaluate(() => {
    const root = document.querySelector("[data-issue-page]");
    const header = root?.querySelector("header[data-issue-header]") ?? null;
    const row = root?.querySelector("[data-filter-row]") ?? null;
    const labels = header?.querySelector('[data-testid="issue-header-labels"]') ?? null;
    if (header === null || row === null || labels === null) {
      throw new Error("the header draws no labels or no view row");
    }
    const style = getComputedStyle(labels);
    return {
      band: {
        bottom: row.getBoundingClientRect().top,
        parts: [...header.children].map((part) => part.getBoundingClientRect().toJSON()),
      },
      labels: {
        box: labels.getBoundingClientRect().toJSON(),
        chips: [...labels.querySelectorAll("[data-header-label]")].map((chip) => {
          const clips: {
            box: DOMRectInit;
            element: string;
            overflowX: string;
            overflowY: string;
          }[] = [];
          for (let at: Element | null = chip; at !== null; at = at.parentElement) {
            const clipping = getComputedStyle(at);
            if (clipping.overflowX === "visible" && clipping.overflowY === "visible") continue;
            clips.push({
              box: at.getBoundingClientRect().toJSON(),
              element: at.getAttribute("data-testid") ?? at.tagName,
              overflowX: clipping.overflowX,
              overflowY: clipping.overflowY,
            });
          }
          const range = document.createRange();
          range.selectNodeContents(chip);
          return {
            box: chip.getBoundingClientRect().toJSON(),
            clips,
            rects: [...range.getClientRects()].map((rect) => rect.toJSON()),
            text: chip.textContent,
          };
        }),
        overflowX: style.overflowX,
        overflowY: style.overflowY,
      },
    };
  });
  await test.info().attach(`${name}.json`, {
    body: JSON.stringify(
      {
        geometry,
        reading: await headerReading(page),
        labelsAgainstTheCount: await labelsAgainstTheCount(page),
      },
      null,
      2
    ),
    contentType: "application/json",
  });
  await test.info().attach(`${name}.png`, {
    body: await page.screenshot(),
    contentType: "image/png",
  });
}

export function headerLimit(
  width: number,
  requestWaiting: boolean,
  gatedSteps: number
): { readonly height: number; readonly lines: number } | undefined {
  if (width === DESKTOP.width) return { height: 130, lines: gatedSteps >= 2 ? 4 : 3 };
  if (width !== IPHONE_13.width) return undefined;
  return requestWaiting ? { height: 280, lines: 9 } : { height: 250, lines: 8 };
}

export async function expectHeaderWithinItsLimit(
  page: Page,
  width: number,
  requestWaiting: boolean,
  drawnIn: string,
  gatedSteps = 1
): Promise<void> {
  const limit = headerLimit(width, requestWaiting, gatedSteps);
  if (limit === undefined) return;
  const gated = gatedSteps >= 2 ? ` on a project that gates ${gatedSteps} steps` : "";
  const where = `at ${width} px in ${drawnIn} with ${requestWaiting ? "a request" : "no request"} waiting${gated}`;
  await expect(filterRow(page), `the page draws no view row ${where}`).toBeVisible();
  await page.evaluate(() => window.scrollTo(0, 0));
  // The view row was waited visible just above, and every caller waits for the header drawn
  // first; null only throws.
  const reading = await headerReading(page);
  if (reading === null) throw new Error(`the page draws no header or no view row ${where}`);
  const drawnAs = `${reading.lines.length} lines, ${reading.height.toFixed(1)} px`;
  test.info().annotations.push({ description: `${where}: ${drawnAs}`, type: "header" });
  expect
    .soft(
      reading.lines.length,
      `the header takes ${drawnAs} ${where}: ${JSON.stringify(reading.lines)}`
    )
    .toBeLessThanOrEqual(limit.lines);
  expect
    .soft(reading.height, `the header takes ${drawnAs} ${where}`)
    .toBeLessThanOrEqual(limit.height);
  if (width === IPHONE_13.width) {
    await assertWhole(issueHeader(page).getByRole("heading", { level: 1 }));
  }
}

export interface StickyReading {
  readonly block: { readonly bottom: number; readonly height: number; readonly top: number };
  readonly condensed: boolean;
  readonly shadow: string;
  readonly properties: { readonly bottom: number; readonly top: number };
  readonly published: number;
  readonly scrolled: number;
  readonly title: {
    readonly bottom: number;
    readonly clamp: string;
    readonly line: string;
    readonly size: string;
    readonly spacing: string;
    readonly top: number;
    readonly weight: string;
    readonly wordsWidth: number;
  };
}

export function stickyReading(page: Page): Promise<StickyReading | null> {
  return page.evaluate(() => {
    const header = document.querySelector("[data-issue-page] header[data-issue-header]");
    const block = header?.querySelector("[data-identity-block]") ?? null;
    const title = header?.querySelector("h1") ?? null;
    const properties = header?.querySelector('[data-testid="issue-state-actions"]') ?? null;
    if (header === null || header === undefined || block === null || title === null) return null;
    if (properties === null) return null;
    const box = (element: Element) => {
      const rect = element.getBoundingClientRect();
      return { bottom: rect.bottom, height: rect.height, top: rect.top };
    };
    const type = getComputedStyle(title);
    const wordsWidth =
      title.getBoundingClientRect().width -
      Number.parseFloat(type.paddingLeft) -
      Number.parseFloat(type.paddingRight) -
      Number.parseFloat(type.borderLeftWidth) -
      Number.parseFloat(type.borderRightWidth);
    return {
      block: box(block),
      condensed: header.getAttribute("data-condensed") === "true",
      properties: box(properties),
      published: Number.parseFloat(
        getComputedStyle(document.documentElement).getPropertyValue("--issue-identity-height")
      ),
      scrolled: window.scrollY,
      shadow: getComputedStyle(block).boxShadow,
      title: {
        ...box(title),
        clamp: type.webkitLineClamp,
        line: type.lineHeight,
        size: type.fontSize,
        spacing: type.letterSpacing,
        weight: type.fontWeight,
        wordsWidth,
      },
    };
  });
}

export function headerFamilies(page: Page): Promise<string[]> {
  return identityBand(page).evaluate((band) =>
    getComputedStyle(band)
      .fontFamily.split(",")
      .map((family) => family.replace(/["']/g, "").trim())
  );
}

export interface LabelsAgainstTheCount {
  readonly cut: readonly string[];
  readonly left: number;
  readonly whole: number;
}

function readLabelsAgainstTheCount(line: Element): LabelsAgainstTheCount {
  const box = line.querySelector('[data-testid="issue-header-labels"]');
  if (box === null) throw new Error("the header draws no labels' box");
  const outer = box.getBoundingClientRect();
  const edges = (rect: DOMRect) =>
    `${rect.left.toFixed(1)}-${rect.right.toFixed(1)} x ${rect.top.toFixed(1)}-${rect.bottom.toFixed(1)}`;
  const cut: string[] = [];
  let whole = 0;
  for (const chip of box.querySelectorAll("[data-header-label]")) {
    const rect = chip.getBoundingClientRect();
    const inside =
      rect.left >= outer.left - 0.5 &&
      rect.right <= outer.right + 0.5 &&
      rect.top >= outer.top - 0.5 &&
      rect.bottom <= outer.bottom + 0.5;
    const outside =
      rect.right <= outer.left + 0.5 ||
      rect.left >= outer.right - 0.5 ||
      rect.bottom <= outer.top + 0.5 ||
      rect.top >= outer.bottom - 0.5;
    if (inside) whole += 1;
    else if (!outside)
      cut.push(`${(chip.textContent ?? "").trim()}: ${edges(rect)} in ${edges(outer)}`);
  }
  const count = line.querySelector('[data-testid="issue-labels-left"]');
  return { cut, left: Number(/\d+/.exec(count?.textContent ?? "")?.[0] ?? "0"), whole };
}

export function labelsReading(
  page: Page
): Promise<JSHandle<(line: Element) => LabelsAgainstTheCount>> {
  return functionInPage(page, readLabelsAgainstTheCount);
}

export async function labelsAgainstTheCount(
  page: Page,
  narrowBy?: number
): Promise<LabelsAgainstTheCount> {
  const read = await labelsReading(page);
  return propertiesLine(page).evaluate(
    (line, { narrowBy, read }) => {
      if (narrowBy !== undefined) {
        line.style.maxWidth = `${line.getBoundingClientRect().width - narrowBy}px`;
      }
      return read(line);
    },
    { narrowBy, read }
  );
}

export function holdLabelsAtTheirChips(page: Page): Promise<void> {
  return propertiesLine(page).evaluate((line) => {
    const box = line.querySelector<HTMLElement>('[data-testid="issue-header-labels"]');
    const last = [...(box?.querySelectorAll("[data-header-label]") ?? [])].at(-1);
    if (box === null || last === undefined) throw new Error("the header draws no label");
    const width = Math.ceil(last.getBoundingClientRect().right - box.getBoundingClientRect().left);
    box.style.flex = `0 0 ${width}px`;
  });
}

export function titlesOfLines(page: Page, lines: readonly number[]): Promise<string[]> {
  return page.evaluate(async (lines) => {
    await document.fonts.ready;
    const heading = document.querySelector<HTMLElement>("[data-issue-page] [data-issue-header] h1");
    if (heading === null) throw new Error("the header draws no title");
    const words = ["The", "header", "keeps", "the", "press", "that", "ends", "a", "title", "edit"];
    const probe = heading.cloneNode() as HTMLElement;
    probe.style.display = "block";
    probe.style.webkitLineClamp = "unset";
    probe.style.width = `${heading.getBoundingClientRect().width}px`;
    probe.style.position = "absolute";
    probe.style.visibility = "hidden";
    heading.parentElement?.append(probe);
    const wanted = new Set(lines);
    const found = new Map<number, string>();
    try {
      const lineHeight = Number.parseFloat(getComputedStyle(probe).lineHeight);
      let title = "Edit";
      for (let index = 0; index < 400 && found.size < wanted.size; index += 1) {
        title = `${title} ${words[index % words.length]}`;
        probe.textContent = title;
        const drawn = Math.round((probe.getBoundingClientRect().height - 2) / lineHeight);
        if (wanted.has(drawn) && !found.has(drawn)) found.set(drawn, title);
      }
    } finally {
      probe.remove();
    }
    return lines.map((count) => {
      const title = found.get(count);
      if (title === undefined) throw new Error(`no title takes ${count} lines`);
      return title;
    });
  }, lines);
}

export async function titleOfLines(page: Page, lines: number): Promise<string> {
  const [title] = await titlesOfLines(page, [lines]);
  return title;
}

export interface HeldClipboard {
  land(): Promise<void>;
  refuse(): Promise<void>;
  writes(): Promise<number>;
}

export async function holdClipboard(page: Page): Promise<HeldClipboard> {
  await page.addInitScript(() => {
    const state: NonNullable<Window["__dispatchHeldClipboard"]> = { held: [], writes: 0 };
    window.__dispatchHeldClipboard = state;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        writeText: () => {
          state.writes += 1;
          const { promise, reject, resolve } = Promise.withResolvers<void>();
          state.held.push({ reject, resolve });
          return promise;
        },
      },
    });
  });
  return {
    land: () =>
      page.evaluate(() => {
        for (const write of window.__dispatchHeldClipboard?.held.splice(0) ?? []) write.resolve();
      }),
    refuse: () =>
      page.evaluate(() => {
        for (const write of window.__dispatchHeldClipboard?.held.splice(0) ?? []) {
          write.reject(new DOMException("Write permission denied.", "NotAllowedError"));
        }
      }),
    writes: () => page.evaluate(() => window.__dispatchHeldClipboard?.writes ?? 0),
  };
}

export async function holdFrames(page: Page): Promise<{ release: () => Promise<void> }> {
  await page.evaluate(() => {
    const frame = window.requestAnimationFrame.bind(window);
    const cancel = window.cancelAnimationFrame.bind(window);
    const held = new Map<number, FrameRequestCallback>();
    let next = 1_000_000_000;
    window.requestAnimationFrame = (callback) => {
      next += 1;
      held.set(next, callback);
      return next;
    };
    window.cancelAnimationFrame = (id) => {
      if (!held.delete(id)) cancel(id);
    };
    window.__dispatchReleaseFrames = () => {
      window.requestAnimationFrame = frame;
      window.cancelAnimationFrame = cancel;
      for (const callback of held.values()) frame(callback);
      held.clear();
    };
  });
  return {
    release: () =>
      page.evaluate(() => {
        if (window.__dispatchReleaseFrames === undefined) {
          throw new Error("the page holds no frames to let go");
        }
        window.__dispatchReleaseFrames();
      }),
  };
}
