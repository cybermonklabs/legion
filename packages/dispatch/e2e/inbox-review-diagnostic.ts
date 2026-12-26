import { appendFileSync } from "node:fs";

import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools";
import { getArtifact, getAsk, reviewArtifact } from "./api";
import { bodyOf } from "./bodies";
import {
  afterPress,
  captureControl,
  expectFocus,
  expectRetainedFocus,
  holdRequests,
} from "./held-press";
import { inboxRow, paneScroller, selectedRow } from "./inbox-pane";
import { expect, type Page, type Request, type Route, type TestInfo } from "./test";

export const inboxReviewDiagnostic = process.env.INBOX_REVIEW_DIAGNOSTIC;

interface InboxReviewRecord {
  mark(kind: string, detail?: unknown): Promise<void>;
  attach(): Promise<void>;
}

declare global {
  interface Window {
    __inboxReviewRecord: (event: unknown) => Promise<void>;
    __inboxReviewMark: (kind: string, detail?: unknown) => void;
    __inboxReviewCommit: number;
    __inboxReviewDiagnostic?: (kind: string, detail?: unknown) => void;
  }
}

export async function recordInboxReview(
  page: Page,
  testInfo: TestInfo
): Promise<InboxReviewRecord> {
  const path = testInfo.outputPath("inbox-review-timeline.jsonl");
  let sequence = 0;
  const write = (event: unknown) => {
    const entry = { sequence: ++sequence, nodeAt: Date.now(), event };
    appendFileSync(path, `${JSON.stringify(entry)}\n`);
    process.stdout.write(`INBOX_REVIEW ${JSON.stringify(entry)}\n`);
  };
  write({
    kind: "binding",
    scenario: inboxReviewDiagnostic,
    title: testInfo.title,
    source: process.env.INBOX_REVIEW_SOURCE_SHA,
    patch: process.env.INBOX_REVIEW_PATCH_SHA,
  });
  await page.exposeBinding("__inboxReviewRecord", (_source, event: unknown) => write(event));
  await page.addInitScript(() => {
    const ids = new WeakMap<Node, number>();
    let next = 0;
    let order = 0;
    window.__inboxReviewCommit = 0;
    const describe = (value: unknown): unknown => {
      if (value instanceof Node) {
        let id = ids.get(value);
        if (id === undefined) {
          id = ++next;
          ids.set(value, id);
        }
        return {
          node: id,
          connected: value.isConnected,
          tag: value.nodeName,
          ...(value instanceof Element
            ? {
                id: value.id,
                label: value.getAttribute("aria-label"),
                role: value.getAttribute("role"),
                testId: value.getAttribute("data-testid"),
                row: value.closest("[data-inbox-row]")?.getAttribute("data-inbox-row"),
              }
            : {}),
        };
      }
      if (Array.isArray(value)) return value.map(describe);
      if (value !== null && typeof value === "object") {
        return Object.fromEntries(
          Object.entries(value).map(([key, at]) => [key, describe(at)])
        );
      }
      return value;
    };
    const record = (kind: string, detail?: unknown) => {
      if (kind === "inbox-commit") window.__inboxReviewCommit += 1;
      const event = describe({
        order: ++order,
        browserAt: performance.now(),
        kind,
        detail,
        active: document.activeElement,
        rows: [...document.querySelectorAll("[data-inbox-row]")].map((at) => ({
          id: at.getAttribute("data-inbox-row"),
          element: at,
        })),
        selected: document.querySelector('[data-inbox-selected="true"]'),
        pane: document.querySelector('[data-testid="inbox-pane"]'),
        paneScroller: document.querySelector('[data-testid="inbox-pane-scroller"]'),
        dialogs: [...document.querySelectorAll('[role="dialog"]')],
        destination: document.querySelector('[role="region"][aria-label="Inbox list"]'),
        address: location.href,
      });
      void window.__inboxReviewRecord(event);
    };
    window.__inboxReviewMark = record;
    window.__inboxReviewDiagnostic = record;
    for (const type of ["focusin", "focusout", "keydown", "pointerdown", "blur"]) {
      document.addEventListener(
        type,
        (event) =>
          record(type, {
            target: event.target,
            related: event instanceof FocusEvent ? event.relatedTarget : null,
            key: event instanceof KeyboardEvent ? event.key : null,
          }),
        true
      );
    }
    const start = () => {
      const observer = new MutationObserver(() => record("dom-commit"));
      observer.observe(document.documentElement, {
        subtree: true,
        childList: true,
        attributes: true,
        attributeFilter: ["data-inbox-selected", "data-inbox-reading-row", "data-inbox-row"],
      });
      record("document-ready");
    };
    if (document.documentElement === null) {
      document.addEventListener("DOMContentLoaded", start, { once: true });
    } else {
      start();
    }
  });
  const requests = new WeakMap<Request, number>();
  let requestId = 0;
  page.on("request", (request) => {
    if (!/\/api\/v1\/(?:inbox(?:\?|$)|artifacts\/[^/]+\/reviews(?:\?|$)|asks\/)/.test(request.url())) return;
    const id = ++requestId;
    requests.set(request, id);
    write({ kind: "request", id, method: request.method(), url: request.url() });
  });
  page.on("response", (response) => {
    const id = requests.get(response.request());
    if (id !== undefined) {
      write({ kind: "response", id, status: response.status(), url: response.url() });
    }
  });
  page.on("requestfinished", (request) => {
    const id = requests.get(request);
    if (id !== undefined) write({ kind: "request-finished", id });
  });
  page.on("requestfailed", (request) => {
    const id = requests.get(request);
    if (id !== undefined) write({ kind: "request-failed", id, failure: request.failure() });
  });
  return {
    mark: async (kind, detail) => {
      write({ kind, detail });
      await page.evaluate(
        ({ kind, detail }) => window.__inboxReviewMark(kind, detail),
        { kind, detail }
      );
    },
    attach: async () => {
      await testInfo.attach("inbox-review-timeline", {
        path,
        contentType: "application/x-ndjson",
      });
    },
  };
}

export async function diagnoseInboxReview(
  page: Page,
  artifact: string,
  askId: string,
  nextId: string | undefined,
  record: InboxReviewRecord,
  landing: () => Promise<void>
) {
  const scenario = inboxReviewDiagnostic;
  if (!["split", "fast", "reader", "external", "refused"].includes(scenario ?? "")) {
    throw new Error(`Unknown INBOX_REVIEW_DIAGNOSTIC: ${scenario}`);
  }
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  const submit = dialog.getByRole("button", { exact: true, name: "Request changes" });
  const reviewPath = new RegExp(`/api/v1/artifacts/${artifact}/reviews$`);
  const inboxPath = /\/api\/v1\/inbox(?:\?|$)/;
  if (scenario === "external") {
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    const opener = page
      .getByTestId("inbox-pane")
      .getByRole("button", { exact: true, name: "Request changes" });
    await expect(opener).toBeFocused();
    await page.mouse.move(0, 0);
    const listRegion = page.getByRole("region", { name: "Inbox list", exact: true });
    const read = await holdRequests(page, "GET", inboxPath);
    try {
      await record.mark("external-review-start");
      const review = await reviewArtifact(
        artifact,
        { reason: "Name the rollback step.", state: "changes_requested" },
        { login: "bob" }
      );
      await record.mark("external-review-completed", review);
      await expect.poll(read.count).toBeGreaterThan(0);
    } finally {
      await read.release();
    }
    await expect(inboxRow(page, askId)).toHaveCount(0);
    await expect(paneScroller(page)).toHaveCount(0);
    await afterPress(page);
    await expect(
      listRegion,
      "external removal does not trigger reader-owned Inbox list focus"
    ).not.toBeFocused();
    await record.mark("external-removal-settled");
    const commit = await page.evaluate(() => {
      const before = window.__inboxReviewCommit;
      window.dispatchEvent(new Event("inbox-review-render"));
      return before;
    });
    await expect.poll(() => page.evaluate(() => window.__inboxReviewCommit)).toBeGreaterThan(commit);
    await afterPress(page);
    await expect(
      listRegion,
      "external removal still does not steal focus on the next render"
    ).not.toBeFocused();
    await record.mark("external-removal-subsequent-render");
    return;
  }
  if (scenario === "refused") {
    await dialog.getByRole("textbox").fill(`${bodyOf(DISPATCH_EVENT_BODY_MAX)}x`);
  }
  const read = await holdRequests(page, "GET", inboxPath);
  const responseGate = Promise.withResolvers<void>();
  let completed: { status: number; body: string } | undefined;
  let sent = 0;
  const responseHold = async (route: Route) => {
    if (route.request().method() !== "POST") return route.fallback();
    sent += 1;
    const response = await route.fetch({ maxRetries: 0 });
    const result = { status: response.status(), body: await response.text() };
    completed = result;
    await record.mark("review-server-completed", result);
    await responseGate.promise;
    await route.fulfill({ response, body: result.body });
  };
  await page.route(reviewPath, responseHold);
  const requestGate = await holdRequests(page, "POST", reviewPath);
  const pressed = await captureControl(submit, "Request changes before the write");
  const response = page.waitForResponse(
    (at) => at.request().method() === "POST" && reviewPath.test(at.url())
  );
  try {
    await pressed.focus();
    await expect(submit).toBeFocused();
    await page.keyboard.press("Enter");
    await expect.poll(requestGate.count, { message: "Enter sends one write" }).toBe(1);
    await afterPress(page);
    await expectRetainedFocus(pressed, "while the write is held");
    await requestGate.release();
    await expect.poll(() => completed?.status).toBe(scenario === "refused" ? 400 : 201);
    expect(sent, "the real server receives one review").toBe(1);
    await record.mark("held-review-response", { askId, nextId });
    let retainedReader;
    if (scenario === "reader") {
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await page.keyboard.press("f");
      const search = page.getByRole("searchbox", { name: "Search asks", exact: true });
      await expect(search).toBeFocused();
      retainedReader = await captureControl(search, "reader movement before response release");
      await record.mark("reader-moved-before-release");
    }
    if (scenario === "fast") {
      await expect.poll(read.count, { message: "the real review event starts an early Inbox read" }).toBeGreaterThan(0);
      const emptyRead = page.waitForResponse(
        (at) => at.request().method() === "GET" && inboxPath.test(at.url())
      );
      await record.mark("fast-empty-read-release-before-review-response");
      await read.release();
      const empty = await emptyRead;
      const body = await empty.json();
      expect(empty.status()).toBe(200);
      expect(JSON.stringify(body), "the early read excludes the reviewed ask").not.toContain(askId);
      await afterPress(page);
      await record.mark("fast-empty-read-answered-before-review-response", body);
    }
    await record.mark("review-response-release");
    responseGate.resolve();
    await response;
    if (scenario === "refused") {
      await expect(dialog.getByRole("alert")).toHaveText(
        `reason is 1 characters over the ${DISPATCH_EVENT_BODY_MAX}-character limit ` +
          `(${DISPATCH_EVENT_BODY_MAX + 1}/${DISPATCH_EVENT_BODY_MAX})`
      );
      await expect(inboxRow(page, askId)).toHaveCount(1);
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
      expect((await getArtifact(artifact, { login: "alice" })).approval?.state).toBe("awaiting");
      await record.mark("review-refused-row-remains", await getAsk(askId));
      await read.release();
      await afterPress(page);
      await expect(dialog).toBeVisible();
      await expect(inboxRow(page, askId)).toHaveCount(1);
      await expect(
        page.getByRole("region", { name: "Inbox list", exact: true }),
        "a refused review does not land focus on the Inbox list"
      ).not.toBeFocused();
      const commit = await page.evaluate(() => {
        const before = window.__inboxReviewCommit;
        window.dispatchEvent(new Event("inbox-review-render"));
        return before;
      });
      await expect.poll(() => page.evaluate(() => window.__inboxReviewCommit)).toBeGreaterThan(commit);
      await afterPress(page);
      await expect(dialog).toBeVisible();
      await expect(inboxRow(page, askId)).toHaveCount(1);
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
      await expect(
        page.getByRole("region", { name: "Inbox list", exact: true }),
        "a refused review still does not land focus on the Inbox list after the next render"
      ).not.toBeFocused();
      await record.mark("refused-review-subsequent-render-row-remains");
      return;
    }
    if (scenario !== "fast") {
      await expect.poll(read.count).toBeGreaterThan(0);
      await expect(dialog).toHaveCount(0);
      if (nextId === undefined) {
        await record.mark("held-read-pane-state", { count: await paneScroller(page).count() });
      }
      await expect(
        inboxRow(page, askId),
        "the separately held read still lists the reviewed ask"
      ).toHaveCount(1);
      await record.mark("dialog-ended-old-row-present");
      await record.mark("inbox-read-release");
      await read.release();
    }
    if (retainedReader !== undefined) {
      await expect(inboxRow(page, askId)).toHaveCount(0);
      await afterPress(page);
      await expectFocus(retainedReader, {
        expected: "the reader's search",
        message: "review completion does not undo explicit reader movement",
      });
      const commit = await page.evaluate(() => {
        const before = window.__inboxReviewCommit;
        window.dispatchEvent(new Event("inbox-review-render"));
        return before;
      });
      await expect.poll(() => page.evaluate(() => window.__inboxReviewCommit)).toBeGreaterThan(commit);
      await afterPress(page);
      await expectFocus(retainedReader, {
        expected: "the reader's search",
        message: "the next render does not renew removal permission after reader movement",
      });
      return;
    }
    await landing();
    const destination = nextId === undefined
      ? page.getByRole("region", { name: "Inbox list", exact: true })
      : paneScroller(page);
    const retained = await captureControl(destination, "stable review destination");
    await record.mark("stable-destination");
    const commit = await page.evaluate(() => {
      const before = window.__inboxReviewCommit;
      window.dispatchEvent(new Event("inbox-review-render"));
      return before;
    });
    await expect.poll(() => page.evaluate(() => window.__inboxReviewCommit)).toBeGreaterThan(commit);
    await afterPress(page);
    expect(await retained.evaluate((at) => at.isConnected)).toBe(true);
    await expectFocus(retained, {
      expected: "the same stable destination",
      message: "review focus stays on its connected destination through the next render",
    });
    await record.mark("subsequent-render-focus");
  } finally {
    responseGate.resolve();
    await requestGate.release();
    await read.release();
    await page.unroute(reviewPath, responseHold);
  }
}
