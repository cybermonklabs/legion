import type { components } from "@legion/contracts/dispatch-api";
import { expect, type Locator, type Page, type Route } from "@playwright/test";
import { baseUrl, e2eAgentToken } from "../api";
import { withIssuePage } from "../issue-page-option";
import { signIn } from "../users";
import {
  canonicalFixture,
  decisionReadPattern,
  holdRequest,
  onScreen,
  openView,
  parentOf,
  press,
  readOutline,
  recordInput,
  requireCapability,
  root,
  row,
  rows,
  watchRequests,
  wholeText,
  words,
} from "./page";
import type { Scenario, ScenarioCase, ScenarioFixture } from "./scenario-types";

type DecisionsRead = components["schemas"]["IssueDecisions"];

function states(fixture: ScenarioFixture) {
  if (fixture.nodeStates === undefined)
    throw new Error("state fixture has no controlled lifecycle records");
  return fixture.nodeStates;
}

async function wordAndShape(mark: Locator, label: string): Promise<void> {
  await expect(mark).toContainText(label);
  await expect(mark.locator("svg, [data-state-shape]")).not.toHaveCount(0);
}

export const ns01: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const answer = await readOutline(source, fixture.key, "graph");
  const extra = watchRequests(
    page,
    (request, url) =>
      request.method() === "GET" &&
      /\/(?:state|visibility)$/.test(url.pathname) &&
      url.pathname.includes("/nodes/")
  );
  await openView(page, fixture, "graph");
  for (const node of answer.nodes.filter(
    (node) => node.state !== "live" || node.visibility === "author"
  )) {
    await expect(row(page, node.id).first()).toHaveAttribute("data-node-state", node.state);
    await expect(row(page, node.id).first()).toHaveAttribute(
      "data-node-visibility",
      node.visibility
    );
  }
  expect(extra, "state and visibility require no separate node read").toHaveLength(0);
};

export const ns02: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const block = canonicalFixture(fixture).members.find((node) => node.kind === "ask_block");
  const ask = fixture.asks.find((node) => node.id === block?.parent);
  if (block === undefined || ask === undefined || block.state === ask.state) {
    throw new Error("ask-state capture requires an ask block whose state differs from its ask");
  }
  await openView(page, fixture, "graph");
  await expect(row(page, block.id)).toHaveCount(0);
  await expect(row(page, ask.id)).toHaveAttribute("data-node-state", ask.state ?? "live");
};

export const ns03: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  await openView(page, fixture, "graph");
  for (const node of states(fixture).proposed) {
    const target = row(page, node.id).first();
    await wordAndShape(target.locator("[data-node-state]").first(), "Proposed");
    await expect(words(target)).not.toContainText("Proposed");
    await expect(target.locator("[data-node-bullet]")).not.toContainText("Proposed");
  }
  const placements = root(page).locator(
    '[data-node-chip][data-node-state="proposed"], ' +
      '[data-node-parent-line][data-node-state="proposed"]'
  );
  // Each proposed node's word and shape have settled; inspect the rendered placement marks.
  for (const mark of await placements.all()) await wordAndShape(mark, "Proposed");
};

export const ns04: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const answer = await readOutline(source, fixture.key, "spec", { frame: "1" });
  await openView(page, fixture, "spec");
  const statement = states(fixture).proposed.find((node) => node.kind === "requirement");
  if (statement === undefined) throw new Error("state fixture lacks a proposed requirement");
  await expect(row(page, statement.id).locator("[data-gap]")).toHaveCount(0);
  await expect(root(page).locator('[data-filter-count="spec"]')).toHaveText(
    String(answer.counts?.spec)
  );
  expect(answer.nodes.some((node) => node.state === "proposed")).toBe(true);
};

export const ns05: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const statement = fixture.statements[1];
  if (statement === undefined) throw new Error("proposed-check fixture lacks its live statement");
  await openView(page, fixture, "verification");
  await expect(row(page, statement.id)).toContainText("No check");
  const check = states(fixture).proposed.find((node) => node.kind === "check");
  if (check === undefined) throw new Error("state fixture has no proposed check");
  await expect(row(page, check.id).first()).toContainText("Proposed");
};

export const ns06: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  await openView(page, fixture, "graph");
  for (const node of states(fixture).overtaken) {
    const target = row(page, node.id);
    await expect(target).toContainText("Overtaken");
    await expect(target.locator("[data-gap]")).toHaveCount(0);
    await expect(target.locator("[data-open-count], [data-unproved-count]")).toHaveCount(0);
  }
  const ask = states(fixture).overtaken.find((node) => node.kind === "ask");
  if (ask === undefined) throw new Error("state fixture has no overtaken question");
  await openView(page, fixture, "decisions");
  await expect(
    root(page)
      .locator('[data-decisions-part="open_questions"]')
      .locator(`[data-node-id=${JSON.stringify(ask.id)}]`)
  ).toContainText("Overtaken");
  await expect(row(page, ask.id)).not.toHaveAttribute("data-waiting", "true");
};

export const ns07: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  const proposed = read.entries?.filter((entry) => entry.state === "proposed") ?? [];
  const overtaken = read.entries?.filter((entry) => entry.state === "overtaken") ?? [];
  expect(proposed.length).toBeGreaterThan(0);
  expect(overtaken.length).toBeGreaterThan(0);
  await openView(page, fixture, "decisions");
  for (const entry of overtaken) {
    const target = rows(page).filter({
      hasText: entry.question ?? entry.text.replace(/^:{3,}.*$/gm, "").trim(),
    });
    await expect(target).toHaveCount(1);
    await expect(target).not.toHaveAttribute("data-waiting", "true");
  }
  for (const entry of proposed.filter(
    (entry) => entry.waiting_review || entry.node.kind === "ask"
  )) {
    const target = rows(page).filter({
      hasText: entry.question ?? entry.text.replace(/^:{3,}.*$/gm, "").trim(),
    });
    await expect(target).toHaveAttribute("data-waiting", "true");
  }
};

export const ns08SettlePendingSuccess: Scenario = async (page, source) => {
  const fixture = await source.load("node-states");
  const decision = states(fixture).proposed.find((node) => node.kind === "decision");
  if (decision === undefined) throw new Error("settle fixture requires a proposed decision");
  await openView(page, fixture, "decisions");
  await recordInput(page, source);
  const target = row(page, decision.id);
  await expect(target).toContainText("Proposed");
  const write = await holdRequest(
    page,
    /\/api\/v[12]\/issues\/[^/]+\/nodes\/[^/]+\/settle$/,
    "POST"
  );
  const reread = await holdRequest(page, decisionReadPattern(fixture.key));
  let navigations = 0;
  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame()) navigations += 1;
  });
  try {
    await target.focus();
    await page.keyboard.press("f");
    await write.arrived;
    await expect(target).toContainText("Settling…");
    await expect(target).toContainText("Proposed");
    const before = await source.request<DecisionsRead>(
      "GET",
      `/api/v1/issues/${fixture.key}/decisions`
    );
    expect(before.entries?.find((entry) => entry.text.includes(decision.words))?.state).toBe(
      "proposed"
    );
    write.release();
    await expect
      .poll(() => reread.requests.length, {
        message: "a stored Settle dispatches the open view's re-read",
      })
      .toBe(1);
    await expect(target).toContainText("Proposed");
    reread.release();
    await expect(target).not.toContainText("Proposed");
    await expect(target).not.toContainText("Settling…");
    const after = await source.request<DecisionsRead>(
      "GET",
      `/api/v1/issues/${fixture.key}/decisions`
    );
    expect(after.entries?.find((entry) => entry.text.includes(decision.words))?.state).toBe(
      "settled"
    );
    expect(navigations, "Settle re-reads without reloading the page").toBe(0);
  } finally {
    await write.dispose();
    await reread.dispose();
  }
};

export const ns09SettleRefused: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const lens = fixture.lenses?.records[0];
  if (lens === undefined)
    throw new Error("refusal fixture requires a real lens that can become gone");
  const statePath = `/api/v1/issues/${fixture.key}/nodes/${encodeURIComponent(lens.reference)}/state`;
  const sentences: string[] = [];
  for (const code of [
    "SETTLE_NOT_PERMITTED",
    "NODE_NOT_PROPOSED",
    "INJECTED_SETTLE_FAILURE",
    "NODE_GONE",
  ]) {
    await source.request("POST", statePath, { state: "proposed" });
    await openView(page, fixture, "graph");
    const target = row(page, lens.id);
    await expect(target).toContainText("Proposed");
    let negative: ((route: Route) => Promise<void>) | undefined;
    if (code === "SETTLE_NOT_PERMITTED") {
      negative = async (route) => {
        const request = route.request();
        const response = await route.fetch({
          headers: { ...request.headers(), cookie: "", authorization: `Bearer ${e2eAgentToken}` },
        });
        expect(response.status()).toBe(403);
        expect((await response.json()).code).toBe(code);
        await route.fulfill({ response });
      };
    } else if (code === "INJECTED_SETTLE_FAILURE") {
      negative = (route) =>
        route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ code, error: "Injected settle server failure." }),
        });
    }
    const held = await holdRequest(page, /\/nodes\/[^/]+\/settle$/, "POST", negative);
    try {
      await target.focus();
      await page.keyboard.press("f");
      const request = await held.arrived;
      const answered = page.waitForResponse((response) => response.request() === request);
      await expect(target).toContainText("Settling…");
      if (code === "NODE_NOT_PROPOSED") await source.request("POST", statePath, { state: "live" });
      if (code === "NODE_GONE") await source.request("POST", statePath, { state: "gone" });
      const storedBefore = await source.request(
        "GET",
        `/api/v1/lenses?on=${encodeURIComponent(lens.on)}`
      );
      held.release();
      const response = await answered;
      const status =
        code === "SETTLE_NOT_PERMITTED" ? 403 : code === "INJECTED_SETTLE_FAILURE" ? 500 : 409;
      expect(response.status()).toBe(status);
      expect((await response.json()).code).toBe(code);
      const reason = target
        .locator('[role="alert"], [role="status"]')
        .filter({ hasText: /settle|proposal|gone|try again/i })
        .first();
      await expect(reason).toBeVisible();
      await expect(target).toContainText("Proposed");
      await expect(target).not.toContainText("Settling…");
      await expect(target.locator('[data-node-state="settled"]')).toHaveCount(0);
      sentences.push(await reason.innerText());
      await source.record(`settle-refusal-${code}`, {
        code,
        sentence: sentences.at(-1),
        injected: code === "INJECTED_SETTLE_FAILURE",
      });
      expect(
        await source.request("GET", `/api/v1/lenses?on=${encodeURIComponent(lens.on)}`),
        "a refused Settle changes no stored lens"
      ).toEqual(storedBefore);
    } finally {
      await held.dispose();
    }
  }
  expect(new Set(sentences).size, "each refusal has its own sentence").toBe(4);
};

export const ns08: Scenario = ns08SettlePendingSuccess;
export const ns09: Scenario = ns09SettleRefused;

export const ns10: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const node = states(fixture).overtaken.find((item) => item.kind === "comment");
  const child = fixture.comments.find((item) => item.parent === node?.id);
  if (node === undefined || child === undefined)
    throw new Error("overtaken fixture has no whole subtree");
  await openView(page, fixture, "conversation");
  await wholeText(words(row(page, node.id)), node.words);
  await wholeText(words(row(page, child.id)), child.words);
  await expect(row(page, node.id)).not.toHaveAttribute("aria-expanded", "false");
  await wordAndShape(row(page, node.id).locator("[data-node-state]").first(), "Overtaken");
  await expect(row(page, node.id)).not.toBeFocused();
};

export const ns11: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const statement = fixture.statements[1];
  if (statement === undefined) throw new Error("state fixture has no statement to overtake");
  if (!statement.reference) throw new Error("state fixture statement has no authored reference");
  await source.request(
    "POST",
    `/api/v1/issues/${fixture.key}/nodes/${encodeURIComponent(statement.reference)}/state`,
    { state: "overtaken" }
  );
  for (const view of ["spec", "verification"] as const) {
    await openView(page, fixture, view);
    await wholeText(words(row(page, statement.id)), statement.words);
    await wordAndShape(row(page, statement.id).locator("[data-node-state]").first(), "Overtaken");
    await expect(row(page, statement.id).locator("[data-gap]")).toHaveCount(0);
  }
  await openView(page, fixture, "decisions");
  const decision = states(fixture).overtaken.find((node) => node.kind === "decision");
  if (decision === undefined) throw new Error("state fixture has no overtaken decision");
  await expect(
    row(page, decision.id).locator("xpath=ancestor::*[@data-decisions-part][1]")
  ).toHaveAttribute("data-decisions-part", /review|agents/);
};

export const ns12: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const live = fixture.decisions.find((node) => node.state === "live");
  if (live === undefined) throw new Error("state fixture has no live waiting decision");
  for (const view of ["graph", "decisions"] as const) {
    await openView(page, fixture, view);
    const waitingColour = await row(page, live.id)
      .locator("[data-node-state]")
      .first()
      .evaluate((element) => getComputedStyle(element).color);
    for (const node of states(fixture).overtaken.filter((node) =>
      ["ask", "decision"].includes(node.kind)
    )) {
      const target = row(page, node.id);
      await expect(target).toHaveCount(1);
      await expect(target.getByRole("button", { name: /^(Keep|Change)$/ })).toHaveCount(0);
      await expect(target).not.toHaveAttribute("data-waiting", "true");
      const colour = await target
        .locator("[data-node-state]")
        .first()
        .evaluate((element) => getComputedStyle(element).color);
      expect(colour, "Overtaken carries no waiting colour").not.toBe(waitingColour);
    }
  }
};

export const ns13: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const state = states(fixture);
  const node = state.overtaken.find((item) => item.kind === "comment");
  const question = state.overtaken.find((item) => item.kind === "ask");
  const decision = state.overtaken.find((item) => item.kind === "decision");
  const child = fixture.comments.find((item) => item.parent === node?.id);
  if (!node || !question || !decision || !child) {
    throw new Error("overtaken navigation fixture requires a question, decision and whole subtree");
  }
  for (const target of [node, child]) {
    await page.goto(`/issues/${fixture.key}/comments/${target.id}?issue_page=new`);
    await onScreen(page, row(page, target.id));
  }
  await openView(page, fixture, "graph");
  await press(source, root(page).locator(`[data-node-chip] a[href*="${node.id}"]`).first());
  await onScreen(page, row(page, node.id));
  const contents =
    source.surface.width === 390
      ? page.getByTestId("issue-outline-sheet")
      : page.getByTestId("issue-contents");
  if (source.surface.width === 390) {
    await press(source, root(page).getByRole("button", { name: "Outline", exact: true }));
  }
  await press(source, contents.locator(`[data-to=${JSON.stringify(question.id)}]`));
  await onScreen(page, row(page, question.id));
  await press(source, root(page).getByRole("button", { name: /filter words/i }));
  await root(page).getByRole("textbox", { name: /words/i }).fill("Maple overtaken");
  await expect(row(page, node.id)).toHaveCount(1);
  await openView(page, fixture, "decisions");
  for (const [key, wanted] of [
    ["q", question.id],
    ["w", decision.id],
  ] as const) {
    const visited = new Set<string>();
    await rows(page).first().focus();
    for (let step = 0; step < fixture.asks.length + fixture.decisions.length + 4; step += 1) {
      await page.keyboard.press(key);
      const focused = rows(page).and(page.locator(":focus"));
      await expect(focused).toHaveCount(1);
      // Keyboard navigation settled on one focused row; read that row's stored identity.
      const id = await focused.getAttribute("data-node-id");
      if (id !== null) visited.add(id);
    }
    expect(visited.has(wanted), `${key} reaches the named overtaken node`).toBe(true);
  }
  await page.goto(`/issues/${fixture.key}/asks/${question.id}?view=decisions&issue_page=new`);
  await onScreen(page, row(page, question.id));
};

export const ns14: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const reserved = states(fixture).reserved;
  const answer = await readOutline(source, fixture.key, "graph");
  expect(answer.nodes.find((node) => node.id === reserved.id)?.visibility).toBe("author");
  await openView(page, fixture, "graph");
  const target = row(page, reserved.id);
  await wordAndShape(target.locator("[data-node-visibility]"), "Only you");
  await wordAndShape(target.locator("[data-node-state]").first(), "Proposed");
};

async function otherReader(page: Page, source: Parameters<Scenario>[1]) {
  const browser = page.context().browser();
  if (browser === null) throw new Error("visibility proof requires a second browser context");
  const context = await browser.newContext({
    baseURL: baseUrl,
    viewport: { width: source.surface.width, height: source.surface.height },
    hasTouch: source.surface.hasTouch,
    isMobile: source.surface.hasTouch,
  });
  await signIn(context, "bob");
  await withIssuePage(context, "bob");
  return context;
}

export const ns15: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const reserved = states(fixture).reserved;
  await openView(page, fixture, "graph");
  await expect(row(page, reserved.id)).toHaveCount(1);
  const context = await otherReader(page, source);
  try {
    const other = await context.newPage();
    const answer = await context.request.get(`/api/v2/issues/${fixture.key}/tree?view=graph`);
    expect(answer.ok()).toBe(true);
    const body: unknown = await answer.json();
    expect(JSON.stringify(body)).not.toContain(reserved.id);
    expect(JSON.stringify(body)).not.toContain(reserved.words);
    await openView(other, fixture, "graph");
    await expect(row(other, reserved.id)).toHaveCount(0);
    await expect(root(other)).not.toContainText(reserved.words);
    await expect(other.locator(`[data-to=${JSON.stringify(reserved.id)}]`)).toHaveCount(0);
    if (
      typeof body !== "object" ||
      body === null ||
      !("counts" in body) ||
      typeof body.counts !== "object" ||
      body.counts === null
    ) {
      throw new Error("the other reader's canonical answer has no visible totals");
    }
    const counts = body.counts;
    for (const [view, count] of Object.entries(counts)) {
      if (count !== null) {
        expect(typeof count, `${view} is a numeric visible total`).toBe("number");
        await expect(root(other).locator(`[data-filter-count=${JSON.stringify(view)}]`)).toHaveText(
          String(count)
        );
      }
    }
    await expect(root(other)).not.toContainText("Only you");
    await press(source, root(other).getByRole("button", { name: /filter words/i }));
    await root(other).getByRole("textbox", { name: /words/i }).fill(reserved.words);
    await expect(row(other, reserved.id)).toHaveCount(0);
    await expect(root(other)).not.toContainText(reserved.words);
    await openView(other, fixture, "graph");
    for (const key of ["q", "w"]) {
      await rows(other).first().focus();
      await other.keyboard.press(key);
      await expect(row(other, reserved.id)).toHaveCount(0);
    }
    await other.goto(`/issues/${fixture.key}/comments/${reserved.id}?issue_page=new`);
    await expect(row(other, reserved.id)).toHaveCount(0);
    await expect(root(other)).not.toContainText(reserved.words);
    await source.record("other-reader-visible-outline", body);
  } finally {
    await context.close();
  }
};

export const ns16: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  const state = states(fixture);
  const context = await otherReader(page, source);
  try {
    const other = await context.newPage();
    await openView(other, fixture, "graph");
    await expect(row(other, state.reserved.id)).toHaveCount(0);
    await wholeText(words(row(other, state.visibleChild.id)), state.visibleChild.words);
    await expect.poll(() => parentOf(other, state.visibleChild.id)).toBe(state.visibleAncestor);
    const ids = await rows(other).evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-node-id"))
    );
    for (const sibling of fixture.comments.filter(
      (node) => node.parent === state.visibleAncestor && node.id !== state.reserved.id
    )) {
      expect(ids.indexOf(sibling.id)).toBeGreaterThanOrEqual(0);
      expect(ids.indexOf(state.visibleChild.id)).toBeGreaterThan(ids.indexOf(sibling.id));
    }
    await expect(row(other, state.visibleChild.id)).not.toContainText(/Only you|hidden|reserved/i);
  } finally {
    await context.close();
  }
};

export const ns17: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("node-states");
  await page.emulateMedia({ forcedColors: "active" });
  await openView(page, fixture, "graph");
  for (const node of [
    ...states(fixture).proposed,
    ...states(fixture).overtaken,
    states(fixture).reserved,
  ]) {
    const target = row(page, node.id).first();
    await wordAndShape(
      target.locator("[data-node-state]").first(),
      node.state === "proposed" ? "Proposed" : "Overtaken"
    );
    // The node's state word and shape are visible; inspect its currently rendered labels.
    for (const label of await target
      .locator("[data-node-state], [data-node-visibility]")
      .allTextContents()) {
      expect(label).not.toMatch(/\b(?:proposed|overtaken|author|visibility)\b/);
    }
  }
  await wordAndShape(
    row(page, states(fixture).reserved.id).locator("[data-node-visibility]"),
    "Only you"
  );
};

export const nodeStateCases: readonly ScenarioCase[] = [
  { id: "NS-01", run: ns01, base: "pending capability row 1" },
  { id: "NS-02", run: ns02, base: "pending capability row 1" },
  { id: "NS-03", run: ns03, base: "pending capability row 1" },
  { id: "NS-04", run: ns04, base: "pending capability row 1" },
  { id: "NS-05", run: ns05, base: "pending capability row 1" },
  { id: "NS-06", run: ns06, base: "pending capability row 1" },
  { id: "NS-07", run: ns07, base: "pending capability row 1" },
  { id: "NS-08", run: ns08, base: "fails on document-mode Proposed and Settle UI; route exists" },
  {
    id: "NS-08",
    state: "lifecycle/settle-pending-success",
    run: ns08SettlePendingSuccess,
    base: "fails on held Proposed mark and success re-read",
  },
  { id: "NS-09", run: ns09, base: "fails on code-specific Settle refusal UI; route exists" },
  {
    id: "NS-09",
    state: "lifecycle/settle-refused",
    run: ns09SettleRefused,
    base: "fails on retained Proposed and four refusal sentences",
  },
  { id: "NS-10", run: ns10, base: "pending capability row 1" },
  { id: "NS-11", run: ns11, base: "pending capability row 1" },
  { id: "NS-12", run: ns12, base: "pending capability row 1" },
  { id: "NS-13", run: ns13, base: "pending capability row 1" },
  { id: "NS-14", run: ns14, base: "pending capability row 1" },
  { id: "NS-15", run: ns15, base: "pending capability row 1" },
  { id: "NS-16", run: ns16, base: "pending capability row 1" },
  { id: "NS-17", run: ns17, base: "pending capability row 1" },
];
