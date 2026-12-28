import { expect, test } from "bun:test";
import type { Selection } from "../../../../shared/contract";
import type { Timeline } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import { pause, readsOf, windowPage } from "../../../test/window-change";

const { render, waitFor } = await registerDom("http://activity.test/timeline");
// React DOM and the page must load after the DOM registration.
const { default: timeline } = await import("./index");

const end = Date.parse("2026-01-08T00:00:00.000Z");

/** The first page of a project's Timeline over `hours`: no rows, and `hours` linked sessions. */
function answer(project: string, hours: number): Timeline {
  const window = {
    from: new Date(end - hours * 3_600_000).toISOString(),
    to: new Date(end).toISOString(),
  };
  return {
    receipt: {
      scope: { kind: "project", project },
      window,
      label: project,
      generation: "window-generation",
      publishedAt: window.to,
      refreshError: null,
      coverage: [
        { source: "read model", host: null, through: window.to, state: "complete", detail: null },
      ],
    },
    totals: {
      issues: 0,
      sessions: hours,
      timeByState: {},
      timeByPart: {
        work: 0,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      partialWorkSessions: 0,
      activityThrough: window.to,
    },
    bucketMs: 3_600_000,
    density: [],
    issues: { rows: [], next: null },
  };
}

const page = windowPage(render, timeline, (url) =>
  Response.json(
    answer(url.searchParams.get("project") ?? "", Number(url.searchParams.get("hours") ?? 0))
  )
);

// Each test reads its own project, so a read another test left on its way does not count here.
const at = (project: string, hours: 24 | 168): Selection => ({
  scope: { kind: "project", project },
  window: { hours },
});
/** The page's sentence of linked sessions, which names the window's hours here. */
const sessions = (container: HTMLElement) =>
  [...container.querySelectorAll("main .scope-summary span")]
    .map(({ textContent }) => textContent)
    .find((text) => text?.endsWith("linked sessions"));
const reads = (urls: readonly URL[], project: string, hours: string) =>
  readsOf(urls, "/api/timeline", "project", project).filter(
    (url) => url.searchParams.get("hours") === hours
  );

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once.
test("after its first answer, the Timeline reads the 7-day window ahead, once", async () => {
  page.hold((url) => url.searchParams.get("project") === "ONE");
  const view = page.open(at("ONE", 24));
  await waitFor(() => expect(reads(page.sent, "ONE", "24")).toHaveLength(1));
  await pause(100);
  expect(reads(page.sent, "ONE", "168")).toEqual([]);
  page.release();
  await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"));
  await waitFor(() => expect(reads(page.sent, "ONE", "168")).toHaveLength(1));
  await pause(200);
  expect(reads(page.sent, "ONE", "168")).toHaveLength(1);
  expect(reads(page.sent, "ONE", "24")).toHaveLength(1);
});

// Fails if a change to a window read ahead waits for a read, or sends one.
test("a change to the window read ahead shows its data at once, with no read", async () => {
  const view = page.open(at("TWO", 24));
  await waitFor(() => expect(reads(page.answered, "TWO", "168")).toHaveLength(1));
  // The answer of the read ahead reaches the cache after its response.
  await pause(100);
  view.change(at("TWO", 168));
  expect(sessions(view.container)).toBe("168 linked sessions");
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.querySelector(".loading")).toBeNull();
  await pause(200);
  expect(readsOf(page.sent, "/api/timeline", "project", "TWO")).toHaveLength(2);
});

// Fails if a change whose answer is not ready blanks the page, shows the old window's data as the
// new one, or keeps the pending state after the new data are on the page.
test("a change whose answer is not ready keeps the old content, marked as old, until it comes", async () => {
  page.hold(
    (url) => url.searchParams.get("project") === "THREE" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("THREE", 24));
  await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"));
  await waitFor(() => expect(reads(page.sent, "THREE", "168")).toHaveLength(1));
  view.change(at("THREE", 168));
  expect(sessions(view.container)).toBe("24 linked sessions");
  expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
  expect(view.container.querySelector(".loading")).toBeNull();
  const pending = view.container.querySelector("[data-window-pending]");
  expect(pending?.getAttribute("role")).toBe("status");
  expect(pending?.textContent).toContain("7-day window");
  page.release();
  await waitFor(() => expect(sessions(view.container)).toBe("168 linked sessions"));
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.querySelector("main")?.hasAttribute("aria-busy")).toBe(false);
});

// Fails if the page keeps the old content when the scope changes: it would show one scope's data
// under another scope's name.
test("a change of scope shows the loading state, not the old scope's content", async () => {
  page.hold((url) => url.searchParams.get("project") === "FIVE");
  const view = page.open(at("FOUR", 24));
  await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"));
  view.change(at("FIVE", 24));
  expect(sessions(view.container)).toBeUndefined();
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.querySelector(".loading")?.textContent).toBe("Loading timeline…");
  page.release();
  await waitFor(() => expect(sessions(view.container)).toBe("24 linked sessions"));
  // React runs the unmount's passive work on a later task; it needs the DOM, which the file's
  // afterAll removes, so the test lets that task run first.
  await pause(50);
});
