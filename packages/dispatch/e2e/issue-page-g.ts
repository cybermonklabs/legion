import type { Actor } from "@legion/contracts";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
} from "@playwright/test";
import { TREE_WORDS } from "../web/src/features/conversation-tree/tree-words";
import {
  BLOCK_TYPE_NAMES,
  CONTROL_LABELS,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  type NodeType,
} from "../web/src/features/issue-page/page-words";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "../web/src/features/issue-page/tree-focus";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getIssue,
} from "./api";
import { withIssuePage } from "./issue-page-option";
import type { Box } from "./layout";
import { asUser } from "./users";

export const DESKTOP = { height: 900, width: 1440 } as const;
export const PHONE = { height: 844, width: 390 } as const;

export const READER = "alice";

const SELECTORS = {
  answerAuthor: "[data-answer-author]",
  answerLine: "[data-node-answer]",
  answerText: "[data-answer-text]",
  branchMore: "[data-branch-more] button",
  gap: "[data-gap]",
  issuePage: "[data-issue-page]",
  nodeAuthor: "[data-node-author]",
  nodeBody: "[data-node-body]",
  nodeChip: "[data-node-chip]",
  nodeFirstLine: "[data-node-first-line]",
  nodeGlyph: "svg[data-glyph]",
  nodeMargin: "[data-node-margin]",
  nodeRow: "[data-node-row]",
  nodeState: "[data-node-state]",
  nodeTag: "[data-node-tag]",
  nodeUnsure: "[data-node-unsure]",
  nodeWords: "[data-node-words]",
  parentLine: "[data-node-parent-line]",
} as const;

export async function phase<T>(
  browser: Browser,
  seed: () => Promise<T>,
  body: (page: Page, seeded: T) => Promise<void>
): Promise<void> {
  const seeded = await seed();
  const context: BrowserContext = await asUser(browser, READER);
  try {
    await withIssuePage(context, READER);
    const page = await context.newPage();
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await body(page, seeded);
  } finally {
    await context.close();
  }
}

export async function openIssue(page: Page, key: string): Promise<void> {
  await page.goto(`/issues/${key}/conversation`);
  await expectIssuePageDrawn(page);
  await expectOpeningLanded(page);
}

const CONVERSATION_PANEL = "#issue-conversation-panel";

const PAGE_ROW = [
  "[data-tree-row]",
  '[role="tree"] [role="treeitem"]',
  '[data-testid="verification-check"]',
  `${CONVERSATION_PANEL} [data-turn]`,
].join(", ");

export function shownView(page: Page): Locator {
  return issuePage(page).locator('[role="tabpanel"]:not([hidden])');
}

export async function expectIssuePageDrawn(page: Page): Promise<void> {
  await expect(issuePage(page), "the page draws no [data-issue-page] root").toHaveCount(1);
  const shown = shownView(page);
  await expect(shown, "the page shows no view").toHaveCount(1);
  if ((await shown.getAttribute("id")) !== CONVERSATION_PANEL.slice(1)) return;
  await expect(
    shown
      .getByRole("tree", { exact: true, name: TREE_WORDS.treeLabel })
      .or(shown.locator('section[aria-label="Conversation"]')),
    "Conversation draws neither its tree nor today's conversation"
  ).toBeVisible();
}

export function issuePage(page: Page): Locator {
  return page.locator(SELECTORS.issuePage);
}

export function tree(page: Page): Locator {
  return issuePage(page).getByRole("tree", { name: CONTROL_LABELS.tree });
}

export function nodeRows(page: Page): Locator {
  return issuePage(page).locator(SELECTORS.nodeRow);
}

export function nodeRow(page: Page, id: string): Locator {
  return nodeRows(page).filter({ has: page.locator(`:scope[data-node-id="${cssValue(id)}"]`) });
}

export function rowBody(row: Locator): Locator {
  return row.locator(SELECTORS.nodeBody);
}

export function rowWords(row: Locator): Locator {
  return row.locator(SELECTORS.nodeWords).first();
}

export function rowMore(row: Locator): Locator {
  return row.locator("[data-node-more]");
}

export function rowAct(row: Locator, act: "answer" | "change-answer" | "reply"): Locator {
  return row.locator(`[data-row-act="${act}"]`);
}

export async function focusRow(page: Page, id: string): Promise<Locator> {
  const row = nodeRow(page, id).first();
  await row.focus();
  await expect(row).toBeFocused();
  await expect(rowBody(row)).toHaveCount(1);
  return row;
}

const LANDED_ON_A_ROW = "a row of the page";

export async function expectOpeningLanded(page: Page, { timeout = 0 } = {}): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(
          ({ landed, page: root, row }) => {
            const active = document.activeElement;
            if (active?.closest(row) && active.closest(root)) return landed;
            if (active === null) return "nothing";
            const id = active.id === "" ? "" : `#${active.id}`;
            const testId = active.getAttribute("data-testid");
            const label = active.getAttribute("aria-label");
            return [
              `${active.tagName.toLowerCase()}${id}`,
              testId === null ? "" : `[data-testid=${testId}]`,
              label === null ? "" : `[aria-label=${label}]`,
            ].join("");
          },
          { landed: LANDED_ON_A_ROW, page: SELECTORS.issuePage, row: PAGE_ROW }
        ),
      { message: "the page opened with the focus on no row of its own", timeout }
    )
    .toBe(LANDED_ON_A_ROW);
}

export async function expectViewTookFocus(page: Page): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(
          ({ nodeRow, retry, row }) => {
            const active = document.activeElement;
            return (
              active !== null &&
              (active.matches(row) || active.matches(retry) || active.closest(nodeRow) !== null)
            );
          },
          { nodeRow: SELECTORS.nodeRow, retry: FAILED_READ_RETRY, row: TAB_STOP_ROW }
        ),
      { message: "the view took no focus onto its row or its Retry", timeout: 0 }
    )
    .toBe(true);
}

export async function focusThePage(page: Page, expectedCommentId?: string): Promise<void> {
  const holder = await page.evaluate(async (commentId) => {
    const twoFrames = () => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      return frames.promise;
    };
    await twoFrames();
    const left = document.activeElement;
    if (
      commentId !== undefined &&
      (!(left instanceof HTMLElement) ||
        !left.matches('[data-node-row][data-node-type="comment"]') ||
        left.getAttribute("data-node-id") !== commentId ||
        !left.checkVisibility({ visibilityProperty: true }))
    ) {
      throw new Error("the addressed comment lost focus before blur");
    }
    if (left instanceof HTMLElement || left instanceof SVGElement) left.blur();
    await twoFrames();
    const active = document.activeElement;
    if (active === null || active === document.body) return null;
    const role = active.getAttribute("role");
    const words = (active.getAttribute("aria-label") ?? active.textContent ?? "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 60);
    return `${active.tagName.toLowerCase()}${role === null ? "" : ` role="${role}"`} "${words}"`;
  }, expectedCommentId);
  expect(holder, `the focus left for the page itself, and ${holder} took it back`).toBeNull();
}

function cssValue(value: string): string {
  expect(value, `${value} cannot be written into a selector`).not.toContain('"');
  return value;
}

export interface LineBox {
  readonly client: number;
  readonly nowrap: boolean;
  readonly scroll: number;
}

export interface DrawnRow {
  readonly answerAuthor: string | null;
  readonly answerLine: string | null;
  readonly answerText: string | null;
  readonly author: string | null;
  readonly authorShape: string | null;
  readonly body: boolean;
  readonly box: Box | null;
  readonly chips: readonly string[];
  readonly context: boolean;
  readonly expanded: string | null;
  readonly firstLine: string | null;
  readonly firstLineBox: LineBox | null;
  readonly foldedCount: string | null;
  readonly gapKinds: readonly string[];
  readonly glyphs: readonly { readonly name: string; readonly token: string }[];
  readonly id: string | null;
  readonly level: string | null;
  readonly parent: { readonly id: string; readonly line: string; readonly type: string } | null;
  readonly pinned: boolean;
  readonly role: string | null;
  readonly state: string | null;
  readonly stateWord: string | null;
  readonly tabIndex: number;
  readonly text: string;
  readonly type: string | null;
  readonly unsure: string | null;
  readonly visible: boolean;
  readonly words: string | null;
  readonly wordsBox: LineBox | null;
}

export function drawnRows(page: Page): Promise<DrawnRow[]> {
  return page.evaluate((selectors) => {
    const text = (element: Element | null): string | null =>
      element === null ? null : (element.textContent ?? "").replace(/\s+/g, " ").trim();
    const box = (element: Element) => {
      const rect = element.getBoundingClientRect();
      if (rect.width === 0 && rect.height === 0) return null;
      return { height: rect.height, width: rect.width, x: rect.x, y: rect.y };
    };
    const answerWords = (element: Element | null): string | null => {
      if (element === null) return null;
      const paragraphs = [...element.querySelectorAll("p")];
      return paragraphs.length === 0
        ? element.textContent
        : paragraphs.map((paragraph) => paragraph.textContent ?? "").join("\n\n");
    };
    const lineBox = (element: Element | null | undefined) =>
      element === null || element === undefined
        ? null
        : {
            client: element.clientWidth,
            nowrap: window.getComputedStyle(element).whiteSpace === "nowrap",
            scroll: element.scrollWidth,
          };
    const rows = [...document.querySelectorAll(`${selectors.issuePage} ${selectors.nodeRow}`)];
    return rows.map((row) => {
      const firstLine = row.querySelector(selectors.nodeFirstLine);
      const answerLine = row.querySelector(selectors.answerLine);
      const parentLine = row.querySelector(`[data-node-content] > ${selectors.parentLine}`);
      return {
        answerAuthor: text(answerLine?.querySelector(selectors.answerAuthor) ?? null),
        answerLine: text(answerLine),
        answerText: answerWords(row.querySelector(selectors.answerText)),
        author: text(row.querySelector(`${selectors.nodeMargin} ${selectors.nodeAuthor}`)),
        authorShape:
          row
            .querySelector(`${selectors.nodeMargin} ${selectors.nodeAuthor} ${selectors.nodeGlyph}`)
            ?.getAttribute("data-glyph") ?? null,
        body: row.querySelector(selectors.nodeBody) !== null,
        box: box(row),
        chips: [...row.querySelectorAll(selectors.nodeChip)].map((chip) => text(chip) ?? ""),
        context: row.hasAttribute("data-node-context"),
        expanded: row.getAttribute("aria-expanded"),
        firstLine: text(firstLine),
        firstLineBox: lineBox(firstLine),
        foldedCount: row.getAttribute("data-folded-count"),
        gapKinds: [...row.querySelectorAll(selectors.gap)].map(
          (gap) => gap.getAttribute("data-gap-kind") ?? ""
        ),
        glyphs: [...row.querySelectorAll(selectors.nodeGlyph)].map((glyph) => ({
          name: glyph.getAttribute("aria-label") ?? text(glyph.querySelector("title")) ?? "",
          token: glyph.getAttribute("data-glyph") ?? "",
        })),
        id: row.getAttribute("data-node-id"),
        level: row.getAttribute("aria-level"),
        parent:
          parentLine === null
            ? null
            : {
                id: parentLine.getAttribute("data-parent-id") ?? "",
                line: text(parentLine.querySelector("[data-author-text]")) ?? "",
                type: parentLine.getAttribute("data-parent-type") ?? "",
              },
        pinned: row.querySelector(`${selectors.nodeBody}[data-pinned]`) !== null,
        role: row.getAttribute("role"),
        state: row.getAttribute("data-node-state"),
        stateWord: text(row.querySelector(selectors.nodeState)),
        tabIndex: (row as HTMLElement).tabIndex,
        text: text(row) ?? "",
        type: row.getAttribute("data-node-type"),
        unsure: text(row.querySelector(selectors.nodeUnsure)),
        visible: row.getClientRects().length > 0,
        words: text(row.querySelector(selectors.nodeWords)),
        wordsBox: lineBox(firstLine?.parentElement),
      };
    });
  }, SELECTORS);
}

export function rowOf(rows: readonly DrawnRow[], id: string): DrawnRow | undefined {
  return rows.find((row) => row.id === id);
}

export async function parentOfRow(page: Page, id: string): Promise<string | null | undefined> {
  const rows = await drawnRows(page);
  const index = rows.findIndex((row) => row.id === id);
  if (index === -1) return undefined;
  const level = Number(rows[index]?.level ?? "");
  if (!Number.isFinite(level)) return null;
  for (let before = index - 1; before >= 0; before -= 1) {
    const candidate = rows[before];
    if (candidate !== undefined && Number(candidate.level ?? "") === level - 1) {
      return candidate.id;
    }
  }
  return null;
}

export interface RowLayout {
  readonly author: { readonly color: string; readonly name: string } | null;
  readonly byline: { readonly left: number; readonly top: number } | null;
  readonly bylineColor: string | null;
  readonly bullet: { readonly fill: string; readonly kindFill: string; readonly left: number };
  readonly height: number;
  readonly context: boolean;
  readonly fold: { readonly isBullet: boolean; readonly name: string } | null;
  readonly id: string;
  readonly line: { readonly bottom: number; readonly right: number; readonly top: number };
  readonly more: string | null;
  readonly own: boolean;
  readonly quiet: string;
  readonly rule: boolean;
  readonly statement: boolean;
  readonly tag: {
    readonly glyph: string | null;
    readonly left: number;
    readonly right: number;
    readonly text: string;
    readonly top: number;
  } | null;
  readonly time: string | null;
  readonly type: string;
  readonly wordsFirst: boolean;
  readonly wordsHidden: number;
  readonly wordsLeft: number;
}

export function rowLayouts(page: Page, spec: string): Promise<RowLayout[]> {
  const given = { selectors: SELECTORS, spec };
  return page.evaluate(({ selectors, spec }) => {
    const computed = (property: "backgroundColor" | "color", token: string): string => {
      const probe = document.createElement("i");
      probe.style[property] = `var(--color-${token})`;
      document.body.append(probe);
      const value = getComputedStyle(probe)[property];
      probe.remove();
      return value;
    };
    const quiet = computed("color", "page-quiet");
    const KIND: Record<string, string> = {
      ask: "page-question",
      callout: "page-issue",
      check: "page-check",
      child_issue: "page-child",
      decision: "page-decision",
      issue: "page-issue",
      plan_task: "page-step",
      requirement: "page-statement",
      result: "page-check",
    };
    const rows = [...document.querySelectorAll(`${selectors.issuePage} ${selectors.nodeRow}`)];
    return rows
      .filter((row) => row.getClientRects().length > 0)
      .map((row) => {
        const type = row.getAttribute("data-node-type") ?? "";
        const id = row.getAttribute("data-node-id") ?? "";
        const statement = type === "requirement" && id.startsWith(`${spec}#`);
        const author = row.querySelector(selectors.nodeAuthor);
        const kindToken =
          type === "requirement" && !statement
            ? "page-issue"
            : (KIND[type] ??
              (author?.getAttribute("data-author-kind") === "person"
                ? "page-person"
                : "page-bullet"));
        const content = row.querySelector("[data-node-content]");
        const words =
          row.querySelector(selectors.nodeWords) ??
          row.querySelector(selectors.nodeFirstLine)?.parentElement ??
          null;
        const bullet = row.querySelector("[data-node-bullet]");
        const dot = bullet?.querySelector("i") ?? null;
        const rects: DOMRect[] = [];
        if (words !== null) {
          const walker = document.createTreeWalker(words, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const range = document.createRange();
            range.selectNodeContents(node);
            rects.push(...[...range.getClientRects()].filter((rect) => rect.width > 0));
          }
        }
        const top = rects[0]?.top ?? 0;
        const first = rects.filter((rect) => Math.abs(rect.top - top) < 4);
        const tag = row.querySelector(selectors.nodeTag);
        const tagBox = tag?.getBoundingClientRect();
        const bylineBox = row.querySelector("[data-node-byline]")?.getBoundingClientRect();
        const time = row.querySelector("[data-node-time]");
        const name = author?.querySelector("[data-author-text], [data-page-chrome]") ?? null;
        const fold = bullet?.matches("button") === true ? bullet : null;
        const card = row.querySelector("[data-node-card]") ?? row;
        return {
          author:
            name === null
              ? null
              : { color: getComputedStyle(name).color, name: (name.textContent ?? "").trim() },
          bullet: {
            fill: dot === null ? "" : getComputedStyle(dot).backgroundColor,
            kindFill: computed("backgroundColor", kindToken),
            left: (dot ?? bullet)?.getBoundingClientRect().left ?? -1,
          },
          byline: bylineBox === undefined ? null : { left: bylineBox.left, top: bylineBox.top },
          bylineColor: time === null ? null : getComputedStyle(time).color,
          context: row.hasAttribute("data-node-context"),
          fold:
            row.getAttribute("aria-expanded") === null
              ? null
              : {
                  isBullet: fold !== null,
                  name:
                    (fold ?? row.querySelector("button[aria-label]"))?.getAttribute("aria-label") ??
                    "",
                },
          height: card.getBoundingClientRect().height,
          id,
          line: {
            bottom: Math.max(...first.map((rect) => rect.bottom), top),
            right: Math.max(...first.map((rect) => rect.right), 0),
            top,
          },
          more:
            row.querySelector("[data-node-more]")?.textContent?.replace(/\s+/g, " ").trim() ?? null,
          own: content?.hasAttribute("data-node-own") === true,
          quiet,
          rule: content !== null && getComputedStyle(content).boxShadow.includes("inset"),
          statement,
          tag:
            tag === null || tagBox === undefined
              ? null
              : {
                  glyph: tag.querySelector("svg[data-glyph]")?.getAttribute("data-glyph") ?? null,
                  left: tagBox.left,
                  right: tagBox.right,
                  text: (tag.textContent ?? "").trim(),
                  top: tagBox.top,
                },
          time: time?.textContent ?? null,
          type,
          wordsFirst: content?.firstElementChild === words,
          wordsHidden: words === null ? 0 : Math.max(0, words.scrollHeight - words.clientHeight),
          wordsLeft: words?.getBoundingClientRect().left ?? -1,
        };
      });
  }, given);
}

const UNTYPED_KINDS: readonly string[] = ["comment", "message"];

export function expectRowLayouts(
  layouts: readonly RowLayout[],
  where: string,
  ownDrawn: boolean,
  width: number
): void {
  expect(layouts.length, `${where} draws no row`).toBeGreaterThan(0);
  const edge = (row: RowLayout) => Math.round(row.wordsLeft - row.bullet.left);
  const others = [...new Set(layouts.filter((row) => !row.own).map(edge))];
  const own = [...new Set(layouts.filter((row) => row.own).map(edge))];
  expect(
    others,
    `${where}: the words of the nodes but the reader's start at more than one edge from their bullet`
  ).toHaveLength(1);
  expect(own.length, `${where}: the reader's own words start at more than one edge`).toBeLessThan(
    2
  );
  if (ownDrawn) {
    expect(own, `${where} draws none of the reader's own words`).toHaveLength(1);
    expect(
      own[0] ?? 0,
      `${where}: the reader's own words do not stand at their own edge, inside every other node's`
    ).toBeGreaterThan(others[0] ?? 0);
  }
  for (const row of layouts) {
    const at = `the ${row.type} ${row.id} on ${where}`;
    expect(row.wordsFirst, `${at} draws something between its bullet and its words`).toBe(true);
    expect(row.rule, `${at} draws the ink rule on words that are not the reader's`).toBe(row.own);
    expect(row.bullet.left, `${at} draws its bullet right of its words`).toBeLessThan(
      row.wordsLeft
    );
    if (row.fold !== null) {
      expect(row.fold.isBullet, `${at} holds nodes and its bullet is not its fold control`).toBe(
        true
      );
      expect([CONTROL_LABELS.fold, CONTROL_LABELS.unfold], `${at}'s fold control`).toContain(
        row.fold.name
      );
    }
    if (!row.context) {
      expect(row.bullet.fill, `${at}'s bullet is not its kind's colour`).toBe(row.bullet.kindFill);
    }
    if (UNTYPED_KINDS.includes(row.type)) {
      expect(row.tag, `${at} draws a tag, which a turn of the conversation has none of`).toBeNull();
    } else {
      expect(row.tag?.text, `${at} does not name its kind on one tag`).toBe(
        row.type === "child_issue"
          ? row.id
          : row.type === "requirement" && !row.statement
            ? BLOCK_TYPE_NAMES.requirement
            : NODE_TYPE_NAMES[row.type as NodeType]
      );
      if (row.type === "requirement") {
        expect(
          row.tag?.glyph ?? null,
          row.statement
            ? `${at} draws no statement's shape on its tag`
            : `${at} draws a statement's shape on its tag, and it is no statement`
        ).toBe(row.statement ? GLYPH_TOKENS.types.requirement : null);
      }
      if (row.line.right > 0 && width > 760) {
        expect(
          row.tag?.left ?? -1,
          `${at} draws its tag before the end of its words' first line`
        ).toBeGreaterThanOrEqual(row.line.right - 1);
        expect(
          row.tag?.top ?? -1,
          `${at} draws its tag above its first line`
        ).toBeGreaterThanOrEqual(row.line.top - 8);
        expect(row.tag?.top ?? 1e6, `${at} draws its tag under its first line`).toBeLessThan(
          row.line.bottom
        );
      }
      if (row.byline !== null) {
        const after =
          row.byline.left >= (row.tag?.right ?? 0) - 1 || row.byline.top > (row.tag?.top ?? 0) + 1;
        expect(after, `${at} draws its author and its time before its tag`).toBe(true);
      }
    }
    if (row.author !== null && row.author.name !== READER) {
      expect(row.author.color, `${at} draws its author other than in grey`).toBe(row.quiet);
    }
    if (row.time !== null) {
      expect(row.bylineColor, `${at} draws its time other than in grey`).toBe(row.quiet);
    }
  }
}

export interface RowGroup {
  readonly author: string | null;
  readonly chips: readonly {
    readonly inWords: boolean;
    readonly name: string;
    readonly text: string;
  }[];
  readonly contentBottom: number;
  readonly cut: boolean;
  readonly fold: { readonly height: number; readonly width: number } | null;
  readonly grey: string;
  readonly ink: string;
  readonly group: { readonly lines: number; readonly top: number } | null;
  readonly id: string;
  readonly links: readonly {
    readonly color: string;
    readonly facts: boolean;
    readonly underline: string;
    readonly words: string;
  }[];
  readonly open: boolean;
  readonly stateTop: number | null;
  readonly type: string;
}

export function rowGroups(page: Page): Promise<RowGroup[]> {
  return nodeRows(page).evaluateAll((rows) => {
    const text = (element: Element | null | undefined): string | null =>
      element == null ? null : (element.textContent ?? "").replace(/\s+/g, " ").trim();
    const computed = (token: string): string => {
      const probe = document.createElement("i");
      probe.style.color = `var(--color-${token})`;
      document.body.append(probe);
      const color = getComputedStyle(probe).color;
      probe.remove();
      return color;
    };
    const grey = computed("page-bullet");
    const ink = computed("page-ink");
    return rows
      .filter((row) => row.getClientRects().length > 0)
      .map((row) => {
        const words = row.querySelector("[data-node-words]");
        const margin = row.querySelector("[data-node-margin]");
        const line = margin?.firstElementChild ?? null;
        const lineBox = line?.getBoundingClientRect();
        const pitch = line === null ? 0 : Number.parseFloat(getComputedStyle(line).lineHeight);
        const fold = row.querySelector("button[data-node-bullet]")?.getBoundingClientRect();
        return {
          author: text(margin?.querySelector("[data-node-author]")),
          chips: [...row.querySelectorAll("[data-node-chip]")].map((chip) => ({
            inWords: words?.contains(chip) === true,
            name: text(chip.querySelector("[data-chip-name]")) ?? "",
            text: text(chip) ?? "",
          })),
          contentBottom:
            row.querySelector("[data-node-content]")?.getBoundingClientRect().bottom ?? 0,
          cut: row.querySelector("[data-node-more]") !== null,
          fold: fold === undefined ? null : { height: fold.height, width: fold.width },
          grey,
          group:
            lineBox === undefined || lineBox.height === 0
              ? null
              : {
                  lines: Math.round(lineBox.height / (Number.isFinite(pitch) ? pitch : 16)),
                  top: lineBox.top,
                },
          id: row.getAttribute("data-node-id") ?? "",
          ink,
          links: [...(words?.querySelectorAll("a[href]") ?? [])]
            .filter(
              (link) =>
                link.closest("[data-node-trail]") === null && !link.hasAttribute("data-row-chip")
            )
            .map((link) => ({
              color: getComputedStyle(link).color,
              facts: link.closest("[data-child-facts]") !== null,
              underline: getComputedStyle(link).textDecorationColor,
              words: link.parentElement === null ? "" : getComputedStyle(link.parentElement).color,
            })),
          open: row.querySelector("[data-node-body]") !== null,
          stateTop: margin?.querySelector("[data-node-state]")?.getBoundingClientRect().top ?? null,
          type: row.getAttribute("data-node-type") ?? "",
        };
      });
  });
}

export function expectRowGroups(
  groups: readonly RowGroup[],
  where: string,
  width: number,
  addresses: RegExp
): void {
  for (const row of groups) {
    const at = `the ${row.type} ${row.id} on ${where}`;
    expect(
      row.author,
      `${at} draws the page's words for an author nobody recorded on its row`
    ).not.toBe(CONTROL_LABELS.unknown_author);
    if (row.group !== null && width > 760) {
      if (!row.open) {
        expect(
          row.group.lines,
          `${at} draws its kind, its author and its time on more than one line`
        ).toBe(1);
      }
      if (row.stateTop !== null) {
        expect(
          row.stateTop,
          `${at} draws its state on the line of its kind, its author and its time`
        ).toBeGreaterThan(row.group.top + 8);
      }
    }
    if (row.group !== null && width <= 760) {
      expect(
        row.group.lines,
        `${at} draws its kind, its author and its time on more than one line`
      ).toBe(1);
      expect(
        row.group.top,
        `${at} draws its kind, its author and its time beside its words and not under them`
      ).toBeGreaterThanOrEqual(row.contentBottom - 1);
    }
    for (const chip of row.chips) {
      expect(
        chip.name.length,
        `${at} names a target by more than 32 characters: "${chip.name}"`
      ).toBeLessThanOrEqual(32);
      expect(
        addresses.test(chip.text),
        `${at} draws an address or a slug on a chip: "${chip.text}"`
      ).toBe(false);
      if (!row.cut) {
        expect(chip.inWords, `${at} draws the chip "${chip.text}" on a line under its words`).toBe(
          true
        );
      }
    }
    for (const link of row.links) {
      expect(
        link.color,
        link.facts
          ? `${at} draws a key that blocks it in another colour than the ink`
          : `${at} draws a link in its words in another colour than the words'`
      ).toBe(link.facts ? row.ink : link.words);
      expect(
        link.underline,
        `${at} underlines a link in its words in another colour than the bullets' grey`
      ).toBe(row.grey);
    }
    if (width <= 760 && row.fold !== null) {
      expect(
        Math.min(row.fold.width, row.fold.height),
        `${at}'s fold control is smaller than 24 px at ${width} px`
      ).toBeGreaterThanOrEqual(24);
    }
  }
}

const PROJECT = "ROW";

export const PLANNER_TITLE = "Planner (issue layout)";
export const plannerActor: Actor = {
  id: "issue-page-g-planner",
  kind: "session",
  origin: { session_title: PLANNER_TITLE },
};
const asPlanner = { actor: plannerActor, as: "agent" as const };

export const recorderActor: Actor = {
  id: "019a1c0a-6d4b-7e8a-bf39-4a1b5c8d9e07",
  kind: "session",
};

export function longWords(lead: string, count: number): string {
  const words = Array.from({ length: count }, (_unused, at) => `${lead}${at + 1}`);
  const paragraphs: string[] = [];
  for (let at = 0; at < words.length; at += 40) {
    paragraphs.push(`${words.slice(at, at + 40).join(" ")}.`);
  }
  return paragraphs.join("\n\n");
}

export function blockNode(slug: string, block: string): string {
  return `${slug}#b-${block}`;
}

const _CHANGED_DECISION_WORDS = "One read names every node the rows draw.";

const _ONE_LINE_WORDS = "The page draws one row per node.";

export const LONG_ROWS = 60;

const ROWS_ABOVE_OWN = 20;

const OWN_ROWS = 6;

export interface LongRowsSeed {
  readonly key: string;
  readonly rows: readonly string[];
  readonly own: readonly string[];
  readonly aboveOwn: string;
  readonly statement: string;
}

export async function seedLongRows(): Promise<LongRowsSeed> {
  await createProject({ key: PROJECT, name: "Rows" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    title: "A conversation of long rows",
  });
  const key = issue.key;
  const body = longWords("w", 160);
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "end", markdown: `:::requirement{#r-long}\n${body}\n:::\n`, op: "insert" }] },
    asPlanner
  );
  const serves = buildDispatchReference({ block: { id: "r-long" }, key, kind: "spec" });
  await createIssueArtifact(key, {
    content:
      `:::check{#c-long serves="${serves}" surface="browser" run="bun run e2e" ` +
      `when="before_merge"}\nThe long statement holds.\n:::\n`,
    name: "verification.md",
  });
  const specSlug =
    ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary)?.slug ?? "";
  await createAsk(key, { question: "At which width is the cut read?", urgency: "high" }, asPlanner);
  const head = await createComment(key, { body: "Each reply under this one is long." });
  const rows: string[] = [];
  const own: string[] = [];
  for (let at = 0; at < LONG_ROWS; at += 1) {
    if (at === ROWS_ABOVE_OWN) {
      for (let mine = 0; mine < OWN_ROWS; mine += 1) {
        own.push((await createComment(key, { body, reply_to: head.id })).id);
      }
    }
    rows.push((await createComment(key, { body, reply_to: head.id }, asPlanner)).id);
  }
  return {
    aboveOwn: rows[ROWS_ABOVE_OWN - 1] ?? "",
    key,
    own,
    rows,
    statement: blockNode(specSlug, "r-long"),
  };
}

export const WIDE_NOTE_COLUMNS = 16;

export function wideNoteTable(first = "value1"): string {
  const line = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  const columns = Array.from({ length: WIDE_NOTE_COLUMNS }, (_unused, at) => at + 1);
  return [
    line(columns.map((column) => `column${column}`)),
    line(columns.map(() => "---")),
    line(columns.map((column) => (column === 1 ? first : `value${column}`))),
  ].join("\n");
}

export interface WideNoteSeed {
  readonly key: string;
  readonly note: string;
}

export async function seedWideNote(): Promise<WideNoteSeed> {
  await createProject({ key: PROJECT, name: "Rows" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    title: "A note holds a table wider than a phone",
  });
  const note = await createComment(issue.key, {
    body: wideNoteTable(),
    under: `dispatch://${issue.key}`,
  });
  return { key: issue.key, note: `comment/${note.id}` };
}
