import { expect, type Locator, type Page } from "@playwright/test";
import { issueStatuses } from "../web/src/features/project/board-model";
import type { NativeCheckpoint } from "./foundation-completion";
import { expectNativeBox, nativeBox, type NativePlacement } from "./foundation-native";
import type { HeaderBox, HeaderReading } from "./foundation-state-driver";

export function domainObject(value: unknown, label: string): Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) throw new Error(`${label}: expected an authoritative object`);
  return value as Record<string, unknown>;
}

export interface NativeFrame {
  readonly box: HeaderBox;
  readonly unscrolled: HeaderBox;
  readonly inputs: {
    readonly scrollX: number;
    readonly scrollY: number;
    readonly ancestors: readonly { readonly tag: string; readonly id: string; readonly left: number; readonly top: number }[];
    readonly viewport: { readonly width: number; readonly height: number };
    readonly pointer: { readonly fine: boolean; readonly coarse: boolean };
    readonly font: string;
  };
}

export async function nativeFrame(locator: Locator): Promise<NativeFrame> {
  const box = await nativeBox(locator, "Independent native frame");
  const inputs = await locator.evaluate((element) => {
    let scrollX = window.scrollX;
    let scrollY = window.scrollY;
    const ancestors: { tag: string; id: string; left: number; top: number }[] = [];
    for (let parent = element.parentElement; parent !== null && parent !== document.documentElement; parent = parent.parentElement) {
      scrollX += parent.scrollLeft;
      scrollY += parent.scrollTop;
      ancestors.push({ tag: parent.tagName, id: parent.id, left: parent.scrollLeft, top: parent.scrollTop });
    }
    return { scrollX, scrollY, ancestors, viewport: { width: innerWidth, height: innerHeight }, pointer: { fine: matchMedia("(pointer:fine)").matches, coarse: matchMedia("(pointer:coarse)").matches }, font: getComputedStyle(document.documentElement).fontSize };
  });
  return { box, inputs, unscrolled: { ...box, x: box.x + inputs.scrollX, y: box.y + inputs.scrollY } };
}

export async function holdNativeFrame(locator: Locator, before: NativeFrame, label: string, height = true) {
  const current = await nativeFrame(locator);
  expect(current.inputs.ancestors.map(({ tag, id }) => ({ tag, id })), `${label}: same bound scroll ancestors`).toEqual(before.inputs.ancestors.map(({ tag, id }) => ({ tag, id })));
  expect(current.inputs.pointer, `${label}: actual pointer input unchanged`).toEqual(before.inputs.pointer);
  expect(current.inputs.viewport, `${label}: actual allocated viewport input unchanged`).toEqual(before.inputs.viewport);
  expect(current.inputs.font, `${label}: root font unchanged`).toBe(before.inputs.font);
  expectNativeBox({ ...current.unscrolled, ...(height ? {} : { height: before.unscrolled.height }) }, before.unscrolled, `${label}: independent host-chrome reference`);
  return current;
}

interface FrozenCard { readonly key: string; readonly box: HeaderBox }
interface FrozenColumn { readonly status: string; readonly rail: boolean; readonly minimum: number; readonly header: HeaderBox; readonly cards: readonly FrozenCard[]; readonly emptyHeight: number }
interface FrozenLane { readonly id: string | null; readonly heading: HeaderBox | null; readonly columns: readonly FrozenColumn[]; readonly scrollbar: number }

export async function bindBoardPlacement(page: Page, subject: string, lanes: boolean, expandedEdges: boolean) {
  const board = page.getByRole("region", { name: "Project board", exact: true });
  const panel = page.locator("#project-issues-panel");
  const projectHeader = panel.locator("xpath=preceding-sibling::header");
  const controls = panel.locator('[data-control="control-row"]');
  await expect(controls.getByRole("searchbox", { name: "Search issues", exact: true })).toHaveCount(1);
  await expect(controls.getByRole("button", { name: /^Filters/u })).toHaveCount(1);
  const headerFrame = await nativeFrame(projectHeader);
  const panelFrame = await nativeFrame(panel);
  const controlFrame = await nativeFrame(controls);
  expect(Math.abs(panelFrame.unscrolled.y - headerFrame.unscrolled.y - headerFrame.unscrolled.height - 12), "Board issues-panel source mt-3 chain").toBeLessThanOrEqual(1);
  expect(Math.abs(controlFrame.unscrolled.y - panelFrame.unscrolled.y), "Board controls start at the bound issues-panel origin").toBeLessThanOrEqual(1);
  const laneRoots = lanes ? await board.locator(':scope > [data-testid="board-lanes-container"] > section').all() : [board];
  const frozen: FrozenLane[] = [];
  for (const lane of laneRoots) {
    const scroller = lane.locator('[data-layout-scroll="board"]');
    const laneId = lanes ? await lane.locator("[data-board-column]").first().getAttribute("data-board-lane") : null;
    const heading = lanes ? await nativeBox(lane.locator(":scope > h2"), "Board lane heading") : null;
    const columns: FrozenColumn[] = [];
    const sections = await scroller.locator(":scope > div > [data-board-column]").all();
    expect(sections.length, "Board source lifecycle column count").toBe(issueStatuses.length);
    for (const [index, column] of sections.entries()) {
      const status = await column.getAttribute("data-board-column");
      expect(status, "Board source column order").toBe(issueStatuses[index]);
      if (status === null) throw new Error("Board column has no status");
      const rail = !expandedEdges && (status === "icebox" || status === "done");
      const columnBox = await nativeBox(column, `Board ${status} column`);
      expect(Math.abs(columnBox.width - (rail ? 40 : 288)), `Board ${status}: fixed source width`).toBeLessThanOrEqual(1);
      const header = rail ? columnBox : await nativeBox(column.getByTestId("board-column-header"), `Board ${status} header`);
      let minimum = 52;
      if (rail) {
        const children = await column.getByTestId("board-column-rail").locator(":scope > *").all();
        let content = 0;
        for (const child of children) content += (await nativeBox(child, "Board source rail contents")).height;
        minimum = Math.max(52, content + Math.max(0, children.length - 1) * 12 + 24 + 2);
      }
      if (!rail) {
        expect(header.height, "Board min-height is a lower bound, not a fitted header height").toBeGreaterThanOrEqual(52);
        expect(await column.getByTestId("board-column-header").evaluate((node) => getComputedStyle(node).minHeight), "Board source min-header rule").toBe("52px");
      }
      const cards: FrozenCard[] = [];
      for (const card of await column.locator("article[data-board-card]").all()) {
        const key = await card.getAttribute("data-board-card");
        if (key === null) throw new Error("Board sibling has no native issue identity");
        cards.push({ key, box: await nativeBox(card, `Board original ${key}`) });
      }
      const empty = column.locator(":scope > div").filter({ hasText: /^Nothing here$/u });
      const emptyHeight = !rail && cards.length === 0 ? (await nativeBox(empty, "Board source empty-body extent")).height : 160;
      columns.push({ status, rail, minimum, header, cards, emptyHeight });
    }
    frozen.push({ id: laneId, heading, columns, scrollbar: await scroller.evaluate((node) => node.getBoundingClientRect().height - node.clientHeight) });
  }
  const subjectLane = frozen.find((lane) => lane.columns.some((column) => column.cards.some((card) => card.key === subject)));
  const subjectCard = subjectLane?.columns.flatMap((column) => column.cards).find((card) => card.key === subject);
  if (subjectLane === undefined || subjectCard === undefined) throw new Error("Board subject has no bound original cell");
  const todo = subjectLane.columns.find((column) => column.status === "todo");
  const destination = subjectLane.columns.find((column) => column.status === "in_progress");
  if (todo === undefined || destination === undefined) throw new Error("Board move lacks its exact source and destination");
  expect(todo.cards.map((card) => card.key), "Board original Todo preserves populated rank neighbours").toContain(subject);
  expect(destination.cards.length, "Board destination must be populated").toBeGreaterThan(0);
  const movedCards = (lane: FrozenLane, column: FrozenColumn, moved: boolean): readonly FrozenCard[] => {
    if (!moved || lane !== subjectLane) return column.cards;
    if (column.status === "todo") return column.cards.filter((card) => card.key !== subject);
    if (column.status === "in_progress") return [subjectCard, ...column.cards];
    return column.cards;
  };
  const rowHeight = (lane: FrozenLane, moved: boolean): number => Math.max(...lane.columns.map((column) => {
    if (column.rail) return column.minimum;
    const cards = movedCards(lane, column, moved);
    return column.header.height + 12 + (cards.length === 0 ? column.emptyHeight : cards.reduce((height, card) => height + card.box.height, 0) + (cards.length - 1) * 12);
  }));
  return async (checkpoint: NativeCheckpoint, idle: HeaderReading): Promise<NativePlacement> => {
    await holdNativeFrame(projectHeader, headerFrame, "Board project header");
    await holdNativeFrame(panel, panelFrame, "Board issues-panel", false);
    const control = await holdNativeFrame(controls, controlFrame, "Board external control row");
    const moved = checkpoint === "pending" || checkpoint === "retry" || checkpoint === "done";
    let laneTop = control.box.y + control.box.height + 16;
    let expectedRoot: HeaderBox | undefined;
    const observations: unknown[] = [];
    for (const [index, lane] of frozen.entries()) {
      const laneRoot = lanes ? board.locator(':scope > [data-testid="board-lanes-container"] > section').nth(index) : board;
      const scroller = laneRoot.locator('[data-layout-scroll="board"]');
      const scroll = await scroller.evaluate((node) => ({ left: node.scrollLeft, top: node.scrollTop, scrollbar: node.getBoundingClientRect().height - node.clientHeight }));
      expect(scroll.top, "Board only the declared horizontal scroller moves").toBe(0);
      expect(Math.abs(scroll.scrollbar - lane.scrollbar), "Board bound scrollbar extent").toBeLessThanOrEqual(1);
      if (lane.heading !== null) {
        expectNativeBox(await nativeBox(laneRoot.locator(":scope > h2"), "Board actual lane heading"), { ...lane.heading, x: control.box.x, y: laneTop }, "Board source-derived lane heading flow");
        laneTop += lane.heading.height + 8;
      }
      let prefix = 0;
      for (const column of lane.columns) {
        const columnRoot = laneRoot.locator(`[data-board-column="${column.status}"]`);
        const x = control.box.x + prefix - scroll.left;
        const cards = movedCards(lane, column, moved);
        expect(await columnRoot.locator("article[data-board-card]").evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-board-card"))), "Board complete relevant cell order and membership").toEqual(cards.map((card) => card.key));
        const columnBox = await nativeBox(columnRoot, "Board actual destination column");
        expect(Math.abs(columnBox.x - x), "Board independent column start rejects shared-container translation").toBeLessThanOrEqual(1);
        expect(Math.abs(columnBox.y - laneTop), "Board independent column top rejects banner translation").toBeLessThanOrEqual(1);
        if (!column.rail) {
          expectNativeBox(await nativeBox(columnRoot.getByTestId("board-column-header"), "Board actual column header"), { ...column.header, x, y: laneTop }, "Board fixed pre-action header footprint");
          let y = laneTop + column.header.height + 12;
          for (const card of cards) {
            const expected = { x, y, width: 288, height: card.key === subject ? idle.absoluteRoot.height : card.box.height };
            expectNativeBox(await nativeBox(columnRoot.locator(`[data-board-card="${card.key}"]`), "Board actual subject/sibling root"), expected, `Board source arrival/departure ${card.key}`);
            if (card.key === subject) expectedRoot = expected;
            y += expected.height + 12;
          }
        }
        observations.push({ lane: lane.id, status: column.status, x, y: laneTop, scroll, order: cards.map((card) => card.key) });
        prefix += (column.rail ? 40 : 288) + 16;
      }
      laneTop += rowHeight(lane, moved) + lane.scrollbar + 12 + (lanes ? 24 : 0);
    }
    if (expectedRoot === undefined) throw new Error("Board subject missing from its source-derived destination");
    const alert = board.getByRole("alert");
    if (checkpoint === "failed" || checkpoint === "rollback" || checkpoint === "retry") {
      await nativeBox(alert, "Board actual refusal");
      await expect(alert, "Board refusal must be visible in the actual reader frame, not merely CSS-visible offscreen").toBeInViewport();
      expect(await alert.evaluate((element) => {
        for (let node: Element | null = element; node !== null; node = node.parentElement) {
          const style = getComputedStyle(node);
          if (style.visibility !== "visible" || Number(style.opacity) === 0) return false;
        }
        const box = element.getBoundingClientRect();
        const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
        return hit !== null && element.contains(hit);
      }), "Board refusal is readable and not covered").toBe(true);
    }
    return { expectedRoot, inputs: { host: { lanes, expandedEdges, allocatedFrame: panelFrame, pointer: control.inputs.pointer }, source: { fullWidth: 288, railWidth: 40, columnGap: 16, controlMargin: 16, listGap: 12, laneGap: 24, headingMargin: 8 }, observations } };
  };
}
