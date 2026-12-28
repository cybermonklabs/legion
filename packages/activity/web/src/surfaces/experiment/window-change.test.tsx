import { expect, test } from "bun:test";
import type { Experiment, ExperimentList } from "../../../../server/surfaces/experiment/contract";
import type { Receipt, Scope, Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import { pause, readsOf, windowPage } from "../../../test/window-change";

const { render, waitFor } = await registerDom("http://activity.test/experiment");
// React DOM and the page must load after the DOM registration.
const { default: experiment } = await import("./index");

const end = Date.parse("2026-01-08T00:00:00.000Z");

function receipt(scope: Scope, hours: number): Receipt {
  const window = {
    from: new Date(end - hours * 3_600_000).toISOString(),
    to: new Date(end).toISOString(),
  };
  return {
    scope,
    window,
    label: "experiment",
    generation: "window-generation",
    publishedAt: window.to,
    refreshError: null,
    coverage: [
      { source: "read model", host: null, through: window.to, state: "complete", detail: null },
    ],
  };
}

/** The chosen experiment over `hours`, with `hours` sessions and nothing else known. */
function chosen(id: string, hours: number): Experiment {
  return {
    receipt: receipt({ kind: "experiments", ids: [id] }, hours),
    graded: {
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: "No grades in the window.",
    },
    delivered: {
      rule: "By title.",
      repositories: [],
      counts: { proof: 0, link: 0, other: 0 },
      days: [],
      pulls: [],
    },
    roles: [],
    total: { sessions: hours, parts: null },
    workPerFunctionMs: null,
    tools: null,
    cost: null,
    others: null,
    notes: [],
  };
}

/** The list of experiments over `hours`: one, named after the window. */
function list(hours: number): ExperimentList {
  return {
    receipt: receipt({ kind: "all" }, hours),
    experiments: [{ id: `listed-${hours}`, sessions: hours, repository: true }],
  };
}

const page = windowPage(render, experiment, (url) => {
  const hours = Number(url.searchParams.get("hours") ?? 0);
  return Response.json(
    url.pathname === "/api/experiment/list"
      ? list(hours)
      : chosen(url.searchParams.get("experiment") ?? "", hours)
  );
});

// Each test reads its own experiment, so a read another test left on its way does not count here.
const at = (id: string, hours: 24 | 168): Selection => ({
  scope: { kind: "experiments", ids: [id] },
  window: { hours },
});
/** The summary's sentence of sessions, which names the window's hours here. */
const sessions = (container: HTMLElement) =>
  container
    .querySelector('main section[aria-label="Summary"]')
    ?.textContent?.match(/\d+ sessions/)?.[0];
const reads = (urls: readonly URL[], id: string, hours: string) =>
  readsOf(urls, "/api/experiment", "experiment", id).filter(
    (url) => url.searchParams.get("hours") === hours
  );
const lists = (urls: readonly URL[], hours: string) =>
  readsOf(urls, "/api/experiment/list", "hours", hours);

// Fails if the page reads the other offered window before its own answer is on the page, never,
// or more than once.
test("after its first answer, the Experiment page reads the 7-day window ahead, once", async () => {
  page.hold((url) => url.searchParams.get("experiment") === "one");
  const view = page.open(at("one", 24));
  await waitFor(() => expect(reads(page.sent, "one", "24")).toHaveLength(1));
  await pause(100);
  expect(reads(page.sent, "one", "168")).toEqual([]);
  page.release();
  await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"));
  await waitFor(() => expect(reads(page.sent, "one", "168")).toHaveLength(1));
  await pause(200);
  expect(reads(page.sent, "one", "168")).toHaveLength(1);
  expect(reads(page.sent, "one", "24")).toHaveLength(1);
});

// Fails if a change to a window read ahead waits for a read, or sends one.
test("a change to the window read ahead shows its data at once, with no read", async () => {
  const view = page.open(at("two", 24));
  await waitFor(() => expect(reads(page.answered, "two", "168")).toHaveLength(1));
  // The answer of the read ahead reaches the cache after its response.
  await pause(100);
  view.change(at("two", 168));
  expect(sessions(view.container)).toBe("168 sessions");
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.querySelector(".loading")).toBeNull();
  await pause(200);
  expect(readsOf(page.sent, "/api/experiment", "experiment", "two")).toHaveLength(2);
});

// Fails if a change whose answer is not ready blanks the page, shows the old window's data as the
// new one, or keeps the pending state after the new data are on the page.
test("a change whose answer is not ready keeps the old content, marked as old, until it comes", async () => {
  page.hold(
    (url) =>
      url.searchParams.get("experiment") === "three" && url.searchParams.get("hours") === "168"
  );
  const view = page.open(at("three", 24));
  await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"));
  await waitFor(() => expect(reads(page.sent, "three", "168")).toHaveLength(1));
  view.change(at("three", 168));
  expect(sessions(view.container)).toBe("24 sessions");
  expect(view.container.querySelector("main")?.getAttribute("aria-busy")).toBe("true");
  expect(view.container.querySelector(".loading")).toBeNull();
  const pending = view.container.querySelector("[data-window-pending]");
  expect(pending?.getAttribute("role")).toBe("status");
  expect(pending?.textContent).toContain("7-day window");
  page.release();
  await waitFor(() => expect(sessions(view.container)).toBe("168 sessions"));
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.querySelector("main")?.hasAttribute("aria-busy")).toBe(false);
});

// Fails if the page keeps the old content when the scope changes: it would show one experiment's
// data under another experiment's name.
test("a change of scope shows the loading state, not the old scope's content", async () => {
  page.hold((url) => url.searchParams.get("experiment") === "five");
  const view = page.open(at("four", 24));
  await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"));
  view.change(at("five", 24));
  expect(sessions(view.container)).toBeUndefined();
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  expect(view.container.querySelector(".loading")?.textContent).toBe("Loading the experiment…");
  page.release();
  await waitFor(() => expect(sessions(view.container)).toBe("24 sessions"));
});

// Fails if the list of experiments, the page's first read when no experiment is chosen, is not
// read ahead, or a change to the window read ahead waits for a read or sends one.
test("with no experiment chosen, a change to the window read ahead shows its list at once", async () => {
  const all: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
  const before = lists(page.sent, "168").length;
  const view = page.open(all);
  await waitFor(() => expect(view.container.textContent).toContain("listed-24"));
  await waitFor(() => expect(lists(page.answered, "168")).toHaveLength(before + 1));
  await pause(100);
  const listReads = () => page.sent.filter(({ pathname }) => pathname === "/api/experiment/list");
  const sent = listReads().length;
  view.change({ ...all, window: { hours: 168 } });
  expect(view.container.textContent).toContain("listed-168");
  expect(view.container.querySelector("[data-window-pending]")).toBeNull();
  await pause(200);
  expect(listReads()).toHaveLength(sent);
  // React runs the unmount's passive work on a later task; it needs the DOM, which the file's
  // afterAll removes, so the test lets that task run first.
  await pause(50);
});
