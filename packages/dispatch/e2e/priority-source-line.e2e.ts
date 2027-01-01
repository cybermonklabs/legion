/** @stack real
 *  The card's head reads the priority the server answers an issue takes from its parent, and
 *  draws the words that name that parent on the line of the priority and the urgency. */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { type FakeSession, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject } from "./api";
import { inboxPane, readingViewOf, selectRow } from "./inbox-pane";
import { asSession, holdReadMarks, THREAD_SESSION } from "./inbox-threads";
import { hasReadingPane } from "./reading-pane";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";

declare global {
  interface Window {
    __prioritySourceHighAt?: WeakMap<Element, number>;
    __prioritySourceRoute?: {
      panelAt?: number;
      paneAt?: number;
      layout: { kind: string; at: number }[];
      urgencyAttachedAt: WeakMap<Element, number>;
    };
  }
}

const ASKER: FakeSession = {
  ...THREAD_SESSION,
  session_id: sessionIds.reviewer,
  title: "Mirror Watcher",
};

const WIDTHS = [390, 1024, 1440, 1728] as const;

const QUIET_SIZE = 14;

interface Word {
  readonly baseline: number;
  readonly size: number;
  readonly text: string;
}

interface LineReading {
  readonly level: Word;
  readonly source: readonly Word[];
  readonly urgency: Word;
}

function readLine(head: Element): LineReading {
  const priority = head.querySelector("[data-ask-head-priority]");
  const urgency = head.querySelector("[data-ask-head-urgency]");
  if (priority === null || urgency === null)
    throw new Error("the head draws no priority or urgency");
  const canvas = document.createElement("canvas").getContext("2d");
  if (canvas === null) throw new Error("no canvas to read the font's descent");
  const wordsOf = (root: Element): { node: Text; parent: HTMLElement }[] => {
    const found: { node: Text; parent: HTMLElement }[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (!node.nodeValue?.trim() || parent === null || !parent.checkVisibility()) continue;
      if (parent.closest(".sr-only") !== null) continue;
      found.push({ node: node as Text, parent });
    }
    return found;
  };
  const word = ({ node, parent }: { node: Text; parent: HTMLElement }): Word => {
    const style = getComputedStyle(parent);
    canvas.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
    const text = node.nodeValue?.trim() ?? "";
    const descent = canvas.measureText(text).fontBoundingBoxDescent;
    const range = document.createRange();
    range.selectNodeContents(node);
    const rects = [...range.getClientRects()].filter((rect) => rect.width > 0);
    const last = rects.at(-1);
    if (last === undefined) throw new Error(`"${text}" draws no box`);
    return { baseline: last.bottom - descent, size: Number.parseFloat(style.fontSize), text };
  };
  const inPriority = wordsOf(priority);
  const level = inPriority.find(({ parent }) => parent.closest("button") !== null);
  const urgencyWord = wordsOf(urgency)[0];
  if (level === undefined || urgencyWord === undefined) {
    throw new Error("the head draws no priority word or no urgency word");
  }
  return {
    level: word(level),
    source: inPriority.filter(({ parent }) => parent.closest("button") === null).map(word),
    urgency: word(urgencyWord),
  };
}

function threadsAt(key: string, record: string): string {
  return `${buildIssuePath({ key, kind: "threads", record })}?threads=1`;
}

for (const width of WIDTHS) {
  // SLOW(>=2s): an issue under a P1 parent and its ask seeded, then the card's head read in the Inbox and the Threads tab.
  test(`the inherited priority's source stands on the line of the priority and High, in the quiet size, in the Inbox and the Threads tab at ${width} px${width === 390 ? " @phone" : ""}`, async ({
    page,
  }) => {
    await page.addInitScript(() => {
      const highAt = new WeakMap<Element, number>();
      window.__prioritySourceHighAt = highAt;
      const route: NonNullable<Window["__prioritySourceRoute"]> = {
        layout: [],
        urgencyAttachedAt: new WeakMap(),
      };
      window.__prioritySourceRoute = route;
      const record = () => {
        const panel = document.getElementById("issue-threads-panel");
        if (panel) {
          const now = Date.now();
          route.panelAt ??= now;
          if (panel.querySelector("[data-testid='inbox-pane']")) route.paneAt ??= now;
          const kind = panel.querySelector("[data-issue-threads]")?.getAttribute("data-issue-threads");
          if (kind && route.layout.at(-1)?.kind !== kind) route.layout.push({ kind, at: now });
        }
        for (const word of document.querySelectorAll("[data-ask-head-urgency]")) {
          if (!route.urgencyAttachedAt.has(word)) route.urgencyAttachedAt.set(word, Date.now());
          if (highAt.has(word) || word.textContent?.trim() !== "High") continue;
          if (!word.closest("[data-ask-card-head]")?.checkVisibility()) continue;
          highAt.set(word, Date.now());
        }
      };
      new MutationObserver(record).observe(document, {
        subtree: true,
        childList: true,
        characterData: true,
        attributes: true,
        attributeFilter: ["class", "style", "hidden", "data-issue-threads"],
      });
      record();
    });
    await holdReadMarks(page);
    await setLiveSessions([ASKER]);
    await createProject({ key: "CORE", name: "Core" });
    const parent = await createIssue({
      priority: 1,
      project: "CORE",
      title: "Rotate every signing key",
    });
    const child = await createIssue({
      parent: parent.key,
      project: "CORE",
      title: "Revoke the leaked deploy token",
    });
    const ask = await createAsk(
      child.key,
      { question: "Revoke the token tonight?", urgency: "high" },
      asSession(ASKER)
    );
    await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
    const readings: Record<string, LineReading> = {};
    for (const place of ["Inbox", "Threads tab"] as const) {
      if (place === "Inbox") {
        await page.goto("/");
        await selectRow(page, ask.id);
      } else {
        await page.goto(threadsAt(child.key, ask.id));
      }
      const scope =
        place === "Threads tab"
          ? page.locator("#issue-threads-panel [data-testid='inbox-pane']")
          : hasReadingPane(page)
            ? inboxPane(page)
            : readingViewOf(page, ask.id);
      const head = scope.locator("[data-ask-card-head]").filter({ visible: true }).first();
      const urgency = head.locator("[data-ask-head-urgency]");
      const waitStartedAt = Date.now();
      await expect(urgency).toHaveText("High");
      const waitFinishedAt = Date.now();
      const diagnostic = await urgency.evaluate((word) => {
        const epoch = (time: number) => Math.round(performance.timeOrigin + time);
        const [nav] = performance.getEntriesByType("navigation") as PerformanceNavigationTiming[];
        const resources = (performance.getEntriesByType("resource") as PerformanceResourceTiming[])
          .flatMap((timing) => {
            const url = new URL(timing.name);
            if (url.origin !== location.origin) return [];
            if (!url.pathname.startsWith("/api/v1/") && !url.pathname.endsWith(".js")) return [];
            return [{
              path: url.pathname,
              start: epoch(timing.startTime),
              firstByte: timing.responseStart === 0 ? null : epoch(timing.responseStart),
              end: epoch(timing.responseEnd),
            }];
          });
        return {
          highAt: window.__prioritySourceHighAt?.get(word) ?? null,
          urgencyAttachedAt: window.__prioritySourceRoute?.urgencyAttachedAt.get(word),
          panelAt: window.__prioritySourceRoute?.panelAt,
          paneAt: window.__prioritySourceRoute?.paneAt,
          layout: window.__prioritySourceRoute?.layout ?? [],
          navigation: nav && {
            start: epoch(nav.startTime),
            domReady: epoch(nav.domContentLoadedEventEnd),
            load: epoch(nav.loadEventEnd),
          },
          resources,
        };
      });
      console.log(`priority source readiness ${JSON.stringify({
        place, width, waitStartedAt, waitFinishedAt, ...diagnostic,
      })}`);
      for (const colorScheme of width === 1440
        ? (["light", "dark"] as const)
        : (["light"] as const)) {
        await page.emulateMedia({ colorScheme });
        const at = `the ${place}'s head at ${width} px, ${colorScheme}`;
        const reading = await head.evaluate(readLine);
        readings[at] = reading;
        expect(reading.source.map(({ text }) => text).join(" "), `${at}: the source's words`).toBe(
          `· from ${parent.key}`
        );
        for (const word of reading.source) {
          expect
            .soft(
              Math.abs(word.baseline - reading.level.baseline),
              `${at}: "${word.text}" off P1's baseline`
            )
            .toBeLessThanOrEqual(1);
          expect.soft(word.size, `${at}: the size of "${word.text}"`).toBe(QUIET_SIZE);
        }
        expect
          .soft(
            Math.abs(reading.urgency.baseline - reading.level.baseline),
            `${at}: High off P1's baseline`
          )
          .toBeLessThanOrEqual(1);
      }
      await page.emulateMedia({ colorScheme: "light" });
    }
    console.log(`line numbers: ${JSON.stringify(readings)}`);
  });
}
