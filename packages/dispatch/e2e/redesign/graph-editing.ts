import { expect, type Locator, type Page, type Request } from "@playwright/test";
import { baseUrl } from "../api";
import { HELD_OUTCOMES } from "../fixtures/redesign/held-outcomes";
import { withIssuePage } from "../issue-page-option";
import { settledValue } from "../settled";
import { signIn } from "../users";
import {
  drawnIds,
  holdRequest,
  onScreen,
  openView,
  parentOf,
  press,
  readProperty,
  recordInput,
  requireCapability,
  requireIsolatedStack,
  root,
  row,
  rows,
  watchRequests,
} from "./page";
import type {
  GraphEditingFixture,
  OutlineNode,
  ProductEndpoint,
  ProductWrite,
  Scenario,
  ScenarioCase,
  ScenarioSource,
} from "./scenario-types";

const ACTIONS = [
  "New node below",
  "New node under",
  "Retype",
  "Indent",
  "Outdent",
  "Move up",
  "Move down",
  "Delete",
  "Lens",
] as const;

function menu(page: Page): Locator {
  return page.getByRole("menu").first();
}

function item(page: Page, name: string): Locator {
  return menu(page).getByRole("menuitem", { name: new RegExp(`^${name}(?:\\s|$)`) });
}

function matches(request: Request, endpoint: ProductEndpoint): boolean {
  const url = new URL(request.url());
  return request.method() === endpoint.method && `${url.pathname}${url.search}` === endpoint.path;
}

function log(page: Page, endpoint: ProductEndpoint): Request[] {
  return watchRequests(page, (request) => matches(request, endpoint));
}

async function prepare(source: ScenarioSource, writes: readonly ProductWrite[]): Promise<void> {
  for (const write of writes) await source.request(write.method, write.path, write.body);
}

async function native(page: Page, source: ScenarioSource) {
  await requireCapability(page, source, 2);
  await requireCapability(page, source, 3);
  const fixture = await source.load("native");
  expect(fixture.mode).toBe("node");
  const graph = fixture.graphEditing;
  if (graph === undefined) throw new Error("native capture has no structural fixture and routes");
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  await expect(row(page, graph.target.id)).toHaveCount(1);
  return { fixture, graph };
}

async function openMenu(page: Page, id: string): Promise<void> {
  await row(page, id).first().focus();
  await page.keyboard.press("m");
  await expect(menu(page)).toBeVisible();
}

async function nodes(source: ScenarioSource, graph: GraphEditingFixture): Promise<OutlineNode[]> {
  const answer = await readProperty(source, graph.nodes);
  if (!Array.isArray(answer)) throw new Error("native nodes read is not an array");
  return answer as OutlineNode[];
}

async function state(source: ScenarioSource, graph: GraphEditingFixture) {
  return {
    nodes: await nodes(source, graph),
    placements: await readProperty(source, graph.placements),
    version: await readProperty(source, graph.version),
  };
}

async function pick(page: Page, source: ScenarioSource, id: string, name: string) {
  await openMenu(page, id);
  await press(source, item(page, name));
}

async function confirm(page: Page, source: ScenarioSource) {
  const dialog = page.getByRole("dialog");
  await expect(dialog).toHaveCount(1);
  await press(source, dialog.getByRole("button", { name: /^(Confirm|Delete)(?: |$)/ }));
}

function placement(request: Request): unknown {
  const body: unknown = request.postData() === null ? {} : request.postDataJSON();
  const value =
    typeof body === "object" && body !== null ? Reflect.get(body, "placement_seq") : undefined;
  return request.headers()["if-match"] ?? value;
}

async function precondition(request: Request, expected: unknown): Promise<void> {
  expect(placement(request), "write retains the placement read for this intent").toBeDefined();
  expect(String(placement(request)).replaceAll('"', "")).toBe(String(expected));
}

async function treeMatches(
  page: Page,
  source: ScenarioSource,
  graph: GraphEditingFixture,
  expectedIds: readonly (string | null)[] = []
) {
  const stored = await nodes(source, graph);
  const drawn = await settledValue("native Graph placements", () => drawnIds(page));
  for (const id of expectedIds) {
    if (stored.some((node) => node.id === id && node.state !== "gone")) expect(drawn).toContain(id);
  }
  for (const node of stored.filter((entry) => entry.state !== "gone")) {
    if (drawn.includes(node.id)) {
      await expect
        .poll(() => parentOf(page, node.id))
        .toBe(node.parent?.kind === "issue" ? null : (node.parent?.id ?? null));
    }
  }
  for (const id of drawn) {
    expect(
      stored.some((node) => node.id === id && node.state !== "gone"),
      `${id} is stored`
    ).toBe(true);
  }
}

export const ge01: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const target = row(page, graph.target.id);
  await press(source, target.getByRole("button", { name: /node menu|node actions/i }));
  await expect(menu(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(target).toBeFocused();
  await openMenu(page, graph.target.id);
  await page.keyboard.press("Escape");
  await page.keyboard.press("Enter");
  await expect(target.locator('[contenteditable="true"]')).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect(target).toBeFocused();
  await expect(menu(page)).toHaveCount(0);
  await page.keyboard.press("m");
  await expect(menu(page)).toBeVisible();
};

export const ge02: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  await openMenu(page, graph.prose.id);
  for (const [key, label] of [
    ["Home", "New node below"],
    ["ArrowDown", "New node under"],
    ["ArrowUp", "New node below"],
    ["End", "Lens"],
    ["Home", "New node below"],
  ] as const) {
    await page.keyboard.press(key);
    await expect(item(page, label)).toBeFocused();
  }
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("menu")).toHaveCount(2);
  await page.keyboard.press("ArrowLeft");
  await expect(page.getByRole("menu")).toHaveCount(1);
  await expect(item(page, "Retype")).toBeFocused();
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("menu")).toHaveCount(2);
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(row(page, graph.prose.id)).toBeFocused();
};

export const ge03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  expect(fixture.mode).toBe("document");
  await source.record("D5", HELD_OUTCOMES.D5);
  await openView(page, fixture, "graph");
  const statement = fixture.statements[0];
  if (!statement) throw new Error("document menu fixture has no statement");
  const writes = watchRequests(
    page,
    (request, url) =>
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(nodes|operations|edits)(\/|$)/.test(url.pathname)
  );
  await openMenu(page, statement.id);
  await expect(menu(page).getByRole("menuitem")).toHaveText(["Lens"]);
  await page.keyboard.press("Escape");
  await row(page, statement.id).press("Enter");
  await expect(page.locator('[contenteditable="true"], [data-staged-document]')).toHaveCount(0);
  expect(writes).toHaveLength(0);
  const { graph } = await native(page, source);
  await openMenu(page, graph.target.id);
  const labels = await menu(page).getByRole("menuitem").allTextContents();
  expect(labels.map((label) => label.replace(/\s+/g, " ").trim())).toEqual(
    ACTIONS.map((name) => (name === "Delete" ? expect.stringMatching(/^Delete/) : name))
  );
};

export const ge04: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
    await openMenu(page, graph.prose.id);
    await press(source, item(page, "Retype"));
    await expect(page.getByRole("menu")).toHaveCount(2);
    // Both menus are mounted; enumerate these settled panels for the viewport assertions.
    for (const panel of await page.getByRole("menu").all()) {
      const box = await panel.boundingBox();
      expect(box).not.toBeNull();
      expect(box?.x).toBeGreaterThanOrEqual(0);
      expect((box?.x ?? Infinity) + (box?.width ?? 0)).toBeLessThanOrEqual(width + 1);
      expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(
      width
    );
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
  }
};

export const ge05: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const writes = watchRequests(
    page,
    (request, url) =>
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(nodes|operations|edits)(\/|$)/.test(url.pathname)
  );
  for (const node of graph.menuNodes) {
    await openMenu(page, node.id);
    for (const name of ACTIONS.slice(2, 8)) {
      const control = menu(page).getByRole("menuitem", { name: new RegExp(`^${name}`) });
      if (node.reason) {
        await expect(control).toHaveAttribute("aria-disabled", "true");
        await expect(control).toContainText(node.reason);
        await control.focus();
        await expect(control).toBeFocused();
        await page.keyboard.press("Enter");
        await expect(menu(page)).toBeVisible();
      } else if (name !== "Retype") {
        await expect(control).not.toHaveAttribute("aria-disabled", "true");
      }
    }
    await page.keyboard.press("Escape");
  }
  expect(graph.menuNodes.some((node) => node.author !== graph.target.author && !node.reason)).toBe(
    true
  );
  expect(graph.menuNodes.some((node) => node.reason === "edited on its own issue")).toBe(true);
  expect(writes).toHaveLength(0);
};

export const ge06: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  for (const node of graph.menuNodes) {
    await openMenu(page, node.id);
    if (node.under) {
      await expect(item(page, "New node under")).not.toHaveAttribute("aria-disabled", "true");
    } else {
      await expect(item(page, "New node under")).toHaveAttribute("aria-disabled", "true");
    }
    const below =
      ["criterion", "requirement", "check", "plan_task", "block"].includes(node.kind) &&
      node.reason === undefined;
    if (below)
      await expect(item(page, "New node below")).not.toHaveAttribute("aria-disabled", "true");
    else await expect(item(page, "New node below")).toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("Escape");
  }
  for (const kind of ["ask", "comment", "message"]) {
    expect(graph.menuNodes.some((node) => node.kind === kind && node.under)).toBe(true);
  }
  await prepare(source, [graph.preparations.close]);
  await page.reload();
  await openMenu(page, graph.target.id);
  for (const name of ["New node below", "New node under"]) {
    await expect(item(page, name)).toHaveAttribute("aria-disabled", "true");
  }
};

export const ge07: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  await expect(row(page, graph.shared.id)).toHaveCount(graph.shared.serves.length);
  expect(graph.shared.serves.length).toBeGreaterThan(1);
  const writes = log(page, graph.move);
  await row(page, graph.shared.id).nth(1).focus();
  await page.keyboard.press("m");
  for (const name of ["Indent", "Outdent", "Move up", "Move down"]) {
    await expect(item(page, name)).toHaveAttribute("aria-disabled", "true");
    await expect(item(page, name)).toContainText("moves from its own row");
  }
  await page.keyboard.press("Escape");
  for (const key of ["Tab", "Shift+Tab", "Alt+Shift+ArrowUp", "Alt+Shift+ArrowDown"]) {
    await row(page, graph.shared.id).nth(1).focus();
    await page.keyboard.press(key);
  }
  expect(writes).toHaveLength(0);
};

export const ge08EmptyCancel: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const before = await state(source, graph);
  const writes = log(page, graph.create);
  for (const action of ["New node below", "New node under"]) {
    await pick(page, source, graph.target.id, action);
    const editor = page.locator('[data-node-editor] [contenteditable="true"]');
    await expect(editor).toHaveCount(1);
    await expect(editor).toBeFocused();
    expect(writes).toHaveLength(0);
    expect(await state(source, graph)).toEqual(before);
    await page.keyboard.press("Escape");
    await expect(editor).toHaveCount(0);
    expect(await state(source, graph)).toEqual(before);
  }
  await pick(page, source, graph.target.id, "New node below");
  await row(page, graph.parent.id).focus();
  await expect(page.locator("[data-transient-node]")).toHaveCount(0);
  expect(writes).toHaveLength(0);
};

export const ge08FirstCharacter: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const writes = watchRequests(
    page,
    (request, url) =>
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(nodes|operations|edits)(\/|$)/.test(url.pathname)
  );
  for (const action of ["New node under", "New node below", "Enter at end"]) {
    const before = await nodes(source, graph);
    const writeCount = writes.length;
    const held = await holdRequest(page, `**${graph.create.path}`, graph.create.method);
    try {
      if (action === "Enter at end") {
        await row(page, graph.target.id).press("Enter");
        const prior = row(page, graph.target.id).locator('[contenteditable="true"]');
        await prior.press("ControlOrMeta+End");
        await prior.press("Enter");
      } else {
        await pick(page, source, graph.target.id, action);
      }
      const editor = page.locator('[data-node-editor] [contenteditable="true"]');
      await editor.pressSequentially("A");
      const sent = await held.arrived;
      expect(sent.postData()).toContain("A");
      expect(await nodes(source, graph)).toEqual(before);
      held.release();
      await expect.poll(async () => (await nodes(source, graph)).length).toBe(before.length + 1);
      const after = await nodes(source, graph);
      const created = after.find((node) => !before.some((old) => old.id === node.id));
      if (!created) throw new Error("atomic create made no node");
      const parent =
        action === "New node under"
          ? graph.target.id
          : before.find((node) => node.id === graph.target.id)?.parent?.id;
      expect(created.parent?.id).toBe(parent);
      const siblings = after.filter((node) => node.parent?.id === parent);
      if (action === "New node under") expect(siblings[0]?.id).toBe(created.id);
      else
        expect(siblings[siblings.findIndex((node) => node.id === graph.target.id) + 1]?.id).toBe(
          created.id
        );
      expect(created.author.map((author) => author.id)).toContain("alice");
      expect(created.text).toContain("A");
      await expect(row(page, created.id)).toBeVisible();
      expect(held.requests).toHaveLength(1);
      expect(writes).toHaveLength(writeCount + 1);
      await page.keyboard.press("Escape");
    } finally {
      await held.dispose();
    }
  }
};

export const ge08: Scenario = async (page, source) => {
  await ge08EmptyCancel(page, source);
  await ge08FirstCharacter(page, source);
  const fixture = await source.load("native");
  const graph = fixture.graphEditing;
  if (!graph) throw new Error("native create fixture is absent");
  const before = await nodes(source, graph);
  await row(page, graph.prose.id).focus();
  await page.keyboard.press("Enter");
  const editor = page.locator('[data-node-editor] [contenteditable="true"]');
  await editor.press("ControlOrMeta+Home");
  await editor.press("ArrowRight");
  await editor.press("Enter");
  expect(await nodes(source, graph)).toEqual(before);
  await editor.press("ControlOrMeta+End");
  await editor.press("Enter");
  await expect(page.locator("[data-transient-node]")).toHaveCount(1);
  expect(await nodes(source, graph)).toEqual(before);
};

export const ge09: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  await openMenu(page, graph.multiParagraph.id);
  await expect(item(page, "Retype")).toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");
  expect(new Set(graph.retypes.map((entry) => entry.label)).size).toBe(4);
  expect(graph.retypes.some((entry) => entry.label === "Criterion" && !entry.allowed)).toBe(true);
  expect(graph.retypes.some((entry) => entry.label === "Statement" && !entry.allowed)).toBe(true);
  for (const entry of graph.retypes) {
    const before = await nodes(source, graph);
    await pick(page, source, entry.node.id, "Retype");
    const submenu = page.getByRole("menu").last();
    const control = submenu.getByRole("menuitem", { name: new RegExp(`^${entry.label}`) });
    await expect(control).toContainText(entry.attribute.name);
    const writes = log(page, entry.endpoint);
    if (!entry.allowed) {
      await expect(control).toHaveAttribute("aria-disabled", "true");
      await expect(control).toContainText(entry.reason ?? "");
      await control.press("Enter");
      expect(writes).toHaveLength(0);
      await page.keyboard.press("Escape");
      await page.keyboard.press("Escape");
      continue;
    }
    await press(source, control);
    await expect
      .poll(
        async () => (await nodes(source, graph)).find((node) => node.id === entry.node.id)?.supertag
      )
      .toBe(entry.kind);
    const after = await nodes(source, graph);
    expect(after.map((node) => node.id).sort()).toEqual(before.map((node) => node.id).sort());
    const changed = after.find((node) => node.id === entry.node.id);
    expect(changed?.parent).toEqual(before.find((node) => node.id === entry.node.id)?.parent);
    expect(changed?.attributes[entry.attribute.name]).toEqual(entry.attribute.value);
    await expect(row(page, entry.node.id)).toBeFocused();
    expect(writes).toHaveLength(1);
  }
};

export const ge10: Scenario = async (page, source) => {
  const { fixture, graph } = await native(page, source);
  const writes = log(page, graph.move);
  for (const key of ["Tab", "Shift+Tab", "Alt+Shift+ArrowUp", "Alt+Shift+ArrowDown"]) {
    const before = writes.length;
    await row(page, graph.target.id).focus();
    await page.keyboard.press(key);
    await expect.poll(() => writes.length).toBe(before + 1);
  }
  for (const view of ["conversation", "spec", "verification", "decisions"] as const) {
    await openView(page, fixture, view);
    const before = writes.length;
    await rows(page).first().focus();
    await page.keyboard.press("Tab");
    await page.keyboard.press("Alt+Shift+ArrowDown");
    expect(writes).toHaveLength(before);
  }
};

export const ge11: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const before = await state(source, graph);
  const writes = log(page, graph.move);
  const target = row(page, graph.parent.id);
  await target.focus();
  await page.keyboard.press("Shift+Tab");
  await expect(target).toBeFocused();
  await expect(target.getByRole("status")).toContainText(/cannot|first|top|edge/i);
  expect(writes).toHaveLength(0);
  expect(await state(source, graph)).toEqual(before);
};

export const ge12First: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const version = await readProperty(source, graph.placement);
  await row(page, graph.parent.id).focus();
  await page.keyboard.press("ArrowLeft");
  const held = await holdRequest(page, `**${graph.move.path}`, graph.move.method);
  try {
    await row(page, graph.target.id).focus();
    await page.keyboard.press("Tab");
    const sent = await held.arrived;
    await precondition(sent, version);
    expect(held.requests).toHaveLength(1);
    held.release();
    await expect.poll(() => parentOf(page, graph.target.id)).toBe(graph.parent.id);
    await expect(row(page, graph.parent.id)).toHaveAttribute("aria-expanded", "true");
    expect(
      (await nodes(source, graph)).find((node) => node.id === graph.target.id)?.parent?.id
    ).toBe(graph.parent.id);
  } finally {
    await held.dispose();
  }
};

export const ge13: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  requireIsolatedStack(source);
  const original = await readProperty(source, graph.placement);
  let fail = true;
  const held = await holdRequest(page, `**${graph.move.path}`, graph.move.method, async (route) => {
    if (fail) await route.abort("failed");
    else await route.continue();
  });
  try {
    await row(page, graph.target.id).press("Alt+Shift+ArrowDown");
    await held.arrived;
    held.release();
    await expect(
      row(page, graph.target.id).getByRole("button", { name: "Retry", exact: true })
    ).toBeVisible();
    await prepare(source, graph.preparations.changedPlacement);
    expect(await readProperty(source, graph.placement)).not.toEqual(original);
    fail = false;
    await page.reload();
    const answered = page.waitForResponse((response) => matches(response.request(), graph.move));
    await press(
      source,
      row(page, graph.target.id).getByRole("button", { name: "Retry", exact: true })
    );
    const response = await answered;
    await precondition(response.request(), original);
    expect(response.status()).toBe(412);
    await expect(row(page, graph.target.id)).toContainText(/moved since/i);
  } finally {
    await held.dispose();
  }
};

async function moves(page: Page, source: ScenarioSource, mode: "ordered" | "advance" | "refuse") {
  const { graph } = await native(page, source);
  const before = await nodes(source, graph);
  const original = await readProperty(source, graph.placement);
  const oldIndex = before.findIndex((node) => node.id === graph.target.id);
  expect(oldIndex).toBeGreaterThanOrEqual(0);
  const total = mode === "advance" ? 2 : 3;
  const acknowledgments = Array.from({ length: total }, () => Promise.withResolvers<void>());
  const answers: { status: number; placement_seq: number }[] = [];
  const held = await holdRequest(page, `**${graph.move.path}`, graph.move.method, async (route) => {
    const response = await route.fetch();
    const body = (await response.json()) as { placement_seq: number };
    const index = answers.length;
    answers.push({ status: response.status(), placement_seq: body.placement_seq });
    await acknowledgments[index]?.promise;
    await route.fulfill({ response });
  });
  try {
    await row(page, graph.target.id).press("Alt+Shift+ArrowDown");
    const first = await held.arrived;
    await precondition(first, original);
    await page.keyboard.press("Alt+Shift+ArrowDown");
    if (total === 3) await page.keyboard.press("Alt+Shift+ArrowUp");
    await expect(row(page, graph.target.id).getByRole("status")).toContainText(/queued|pending/i);
    expect(held.requests).toHaveLength(1);
    if (mode === "refuse") await prepare(source, graph.preparations.changedPlacement);
    held.release();
    await expect.poll(() => answers.length).toBe(1);
    expect(held.requests, "no queued request starts before the first acknowledgment").toHaveLength(
      1
    );
    if (mode === "refuse") {
      expect(answers[0]?.status).toBe(412);
      acknowledgments[0]?.resolve();
      await expect(row(page, graph.target.id)).toContainText(/2.*(?:dropped|not made)/i);
      await expect(row(page, graph.target.id)).toBeFocused();
      expect(held.requests).toHaveLength(1);
    } else {
      for (let index = 0; index < total; index += 1) {
        await expect.poll(() => answers.length).toBe(index + 1);
        const answer = answers[index];
        const request = held.requests[index];
        if (!answer || !request) throw new Error("queued move has no real request and answer");
        expect(answer.status).toBeGreaterThanOrEqual(200);
        expect(answer.status).toBeLessThan(300);
        if (index > 0) await precondition(request, answers[index - 1]?.placement_seq);
        const stored = await nodes(source, graph);
        expect(stored.findIndex((node) => node.id === graph.target.id)).toBe(
          oldIndex + (index === 2 ? 1 : index + 1)
        );
        expect(held.requests).toHaveLength(index + 1);
        acknowledgments[index]?.resolve();
      }
      await expect(row(page, graph.target.id)).not.toContainText(/queued|pending/i);
      await treeMatches(page, source, graph);
    }
  } finally {
    for (const acknowledgment of acknowledgments) acknowledgment.resolve();
    await held.dispose();
  }
}

export const ge14OrderedQueue: Scenario = (page, source) => moves(page, source, "ordered");
export const ge14RefusalDropsQueue: Scenario = (page, source) => moves(page, source, "refuse");
export const ge14: Scenario = ge14OrderedQueue;
export const ge26QueueAdvance: Scenario = (page, source) => moves(page, source, "advance");
export const ge26: Scenario = ge26QueueAdvance;
export const ge12: Scenario = ge12First;

export const ge15OpenAndCount: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const reads = watchRequests(
    page,
    (request, url) => request.method() === "GET" && url.pathname.startsWith("/api/")
  );
  const held = await holdRequest(page, `**${graph.dryRun.path}`, graph.dryRun.method);
  try {
    await openMenu(page, graph.target.id);
    const sent = await held.arrived;
    await expect(menu(page).getByRole("menuitem", { name: /^Delete/ })).toContainText(/counting/i);
    expect(held.requests).toHaveLength(1);
    expect(reads.filter((request) => request !== sent)).toHaveLength(0);
    const answered = page.waitForResponse((response) => response.request() === sent);
    held.release();
    const response = await answered;
    expect(response.ok()).toBe(true);
    const answer = (await response.json()) as { count: number };
    expect(answer.count).toBeGreaterThan(0);
    await expect(menu(page).getByRole("menuitem", { name: /^Delete/ })).toContainText(
      String(answer.count)
    );
    for (const key of ["ArrowUp", "ArrowDown", "Home", "End"]) await page.keyboard.press(key);
    expect(held.requests).toHaveLength(1);
  } finally {
    await held.dispose();
  }
};

export const ge15: Scenario = async (page, source) => {
  await ge15OpenAndCount(page, source);
  await page.keyboard.press("Escape");
  const fixture = await source.load("native");
  const graph = fixture.graphEditing;
  if (!graph) throw new Error("result-holder fixture is absent");
  await openMenu(page, graph.resultHolder.id);
  const control = menu(page).getByRole("menuitem", { name: /^Delete/ });
  await expect(control).toHaveAttribute("aria-disabled", "true");
  await expect(control).toContainText(/result/i);
};

async function deleteRace(
  page: Page,
  source: ScenarioSource,
  kind: "count" | "placement" | "result" | "container"
) {
  const { graph } = await native(page, source);
  const counted = await source.request<{ count: number }>(graph.dryRun.method, graph.dryRun.path);
  await openMenu(page, graph.target.id);
  const deleteControl = menu(page).getByRole("menuitem", { name: /^Delete \d/ });
  await expect(deleteControl).toBeVisible();
  await press(source, deleteControl);
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText(/\d/);
  const oldCount = await dialog.innerText();
  await prepare(
    source,
    kind === "count"
      ? [graph.preparations.changedCount]
      : kind === "placement"
        ? graph.preparations.changedPlacement
        : kind === "result"
          ? [graph.preparations.addResult]
          : [graph.preparations.emptyContainer]
  );
  if (kind === "count" || kind === "placement") {
    const current = await source.request<{ count: number }>(graph.dryRun.method, graph.dryRun.path);
    if (kind === "placement") expect(current.count).toBe(counted.count);
    else expect(current.count).not.toBe(counted.count);
  }
  const before = await state(source, graph);
  const beforeDrawn = await drawnIds(page);
  const writes = log(page, graph.remove);
  const answered = page.waitForResponse((response) => matches(response.request(), graph.remove));
  await confirm(page, source);
  const response = await answered;
  expect(response.ok()).toBe(false);
  const answer = (await response.json()) as { code: string; count?: number; error: string };
  expect(await state(source, graph)).toEqual(before);
  if (kind === "count") {
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText(String(answer.count));
    expect(await dialog.innerText()).not.toBe(oldCount);
    expect(writes).toHaveLength(1);
    const next = page.waitForResponse((result) => matches(result.request(), graph.remove));
    await confirm(page, source);
    const deleted = await next;
    expect(deleted.ok()).toBe(true);
    expect(deleted.request().postDataJSON().expected_count).toBe(answer.count);
    await expect(row(page, graph.target.id)).toHaveCount(0);
  } else {
    if (kind === "placement") expect(response.status()).toBe(412);
    if (kind === "container") {
      expect(answer.code).toBe("CONTAINER_WOULD_EMPTY");
      await expect(
        root(page).getByRole("link", { name: graph.container.words, exact: true })
      ).toHaveAttribute("href", graph.container.href);
    }
    await expect(row(page, graph.target.id)).toContainText(answer.error);
    await expect(row(page, graph.target.id)).toBeFocused();
    await treeMatches(page, source, graph, beforeDrawn);
  }
}

export const ge16ChangedCount: Scenario = (page, source) => deleteRace(page, source, "count");
export const ge17SameCountNewRevision: Scenario = (page, source) =>
  deleteRace(page, source, "placement");
export const ge20ResultHolder: Scenario = (page, source) => deleteRace(page, source, "result");
export const ge20Container: Scenario = (page, source) => deleteRace(page, source, "container");
export const ge16: Scenario = ge16ChangedCount;
export const ge17: Scenario = ge17SameCountNewRevision;

export const ge18: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const before = await drawnIds(page);
  const at = before.indexOf(graph.target.id);
  await pick(page, source, graph.target.id, "Delete");
  await confirm(page, source);
  await expect(row(page, graph.target.id)).toHaveCount(0);
  expect((await nodes(source, graph)).find((node) => node.id === graph.target.id)?.state).toBe(
    "gone"
  );
  const nearest = before[at + 1] ?? before[at - 1];
  if (!nearest) throw new Error("delete fixture has no neighboring row");
  await onScreen(page, row(page, nearest));
  for (const node of graph.retained)
    await expect(row(page, node.id).first()).toContainText(node.words);
  const fixture = await source.load("native");
  await expect(
    page.locator(`[data-margin-item=${JSON.stringify(fixture.anchored.id)}]`)
  ).toContainText(fixture.anchored.quote);
};

export const ge19: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  await prepare(source, [graph.preparations.gone]);
  await page.reload();
  const reference = root(page).locator(`[data-to=${JSON.stringify(graph.target.id)}]`);
  await expect(reference).toContainText("Deleted");
  await expect(reference.getByRole("link")).toHaveAttribute("href", graph.history.href);
  const response = await page.request.get(graph.history.read, {
    headers: { "Dispatch-Reference-History": "1" },
  });
  expect(response.ok()).toBe(true);
  expect(JSON.stringify(await response.json())).toContain(graph.history.href);
  await page.goto(graph.history.href);
  await expect(root(page)).toContainText(graph.target.words);
  await prepare(source, [graph.history.hide]);
  const browser = page.context().browser();
  if (!browser) throw new Error("authorized history proof requires a second browser context");
  const context = await browser.newContext({
    baseURL: baseUrl,
    viewport: { width: source.surface.width, height: source.surface.height },
    hasTouch: source.surface.hasTouch,
    isMobile: source.surface.hasTouch,
  });
  try {
    await signIn(context, "bob");
    await withIssuePage(context, "bob");
    const other = await context.newPage();
    const denied = await context.request.get(graph.history.hiddenRead, {
      headers: { "Dispatch-Reference-History": "1" },
    });
    expect(denied.ok()).toBe(true);
    const hidden: unknown = await denied.json();
    expect(JSON.stringify(hidden)).not.toContain(graph.history.hiddenNode.words);
    expect(JSON.stringify(hidden)).not.toContain("last_held");
    await other.goto(graph.history.hiddenHref);
    await expect(root(other)).not.toContainText(graph.history.hiddenNode.words);
    await expect(
      root(other).getByRole("link", { name: graph.history.hiddenNode.words })
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
};

export const ge20: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  requireIsolatedStack(source);
  expect(graph.refusals.length).toBeGreaterThan(1);
  const sentences: string[] = [];
  const unknown = await holdRequest(page, `**${graph.move.path}`, graph.move.method, (route) =>
    route.fulfill({
      status: 400,
      contentType: "application/json",
      body: JSON.stringify({ code: "UNRECOGNIZED_OPERATION", error: "Synthetic unknown refusal." }),
    })
  );
  try {
    const before = await state(source, graph);
    await pick(page, source, graph.target.id, "Move down");
    await unknown.arrived;
    unknown.release();
    await expect(row(page, graph.target.id)).toContainText(/not made.*UNRECOGNIZED_OPERATION/i);
    await expect(
      row(page, graph.target.id).getByRole("button", { name: "Retry", exact: true })
    ).toBeVisible();
    expect(await state(source, graph)).toEqual(before);
    await source.record("injected-unknown-structural-refusal", { code: "UNRECOGNIZED_OPERATION" });
  } finally {
    await unknown.dispose();
  }
  for (const refusal of graph.refusals) {
    await page.reload();
    const held = await holdRequest(page, `**${graph.move.path}`, graph.move.method);
    try {
      await pick(page, source, graph.target.id, "Move down");
      const request = await held.arrived;
      await prepare(source, refusal.prepare);
      const before = await state(source, graph);
      const answered = page.waitForResponse((response) => response.request() === request);
      held.release();
      const response = await answered;
      expect(response.ok()).toBe(false);
      expect((await response.json()).code).toBe(refusal.code);
      const status = row(page, graph.target.id).getByRole("status");
      await expect(status).toHaveText(refusal.sentence);
      await expect(row(page, graph.target.id)).toBeFocused();
      sentences.push(await status.innerText());
      expect(await state(source, graph)).toEqual(before);
    } finally {
      await held.dispose();
    }
  }
  expect(new Set(sentences).size).toBe(graph.refusals.length);
};

export const ge21FirstWriteRefused: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const held = await holdRequest(page, `**${graph.create.path}`, graph.create.method);
  try {
    await pick(page, source, graph.target.id, "New node below");
    const editor = page.locator('[data-node-editor] [contenteditable="true"]');
    await editor.pressSequentially("Aspen refused create words.");
    const sent = await held.arrived;
    await prepare(source, [graph.preparations.close]);
    const before = await state(source, graph);
    const answered = page.waitForResponse((response) => response.request() === sent);
    held.release();
    const response = await answered;
    expect(response.ok()).toBe(false);
    const answer = (await response.json()) as { error: string };
    await expect(editor).toContainText("Aspen refused create words.");
    await expect(editor.locator("xpath=..")).toContainText(answer.error);
    expect(await state(source, graph)).toEqual(before);
  } finally {
    await held.dispose();
  }
};

export const ge21: Scenario = async (page, source) => {
  const { fixture, graph } = await native(page, source);
  expect(graph.refusedMoves.some((entry) => entry.status === 412)).toBe(true);
  expect(
    graph.refusedMoves.some((entry) => entry.status === 404 || entry.code === "NODE_GONE")
  ).toBe(true);
  for (const entry of graph.refusedMoves) {
    const held = await holdRequest(page, `**${entry.endpoint.path}`, entry.endpoint.method);
    try {
      await pick(page, source, entry.node.id, "Move down");
      const request = await held.arrived;
      await prepare(source, entry.prepare);
      const reads = watchRequests(
        page,
        (sent, url) =>
          sent.method() === "GET" && url.pathname.endsWith(`/issues/${fixture.key}/tree`)
      );
      const answered = page.waitForResponse((response) => response.request() === request);
      held.release();
      const response = await answered;
      expect(response.status()).toBe(entry.status);
      expect((await response.json()).code).toBe(entry.code);
      await expect.poll(() => reads.length).toBeGreaterThan(0);
      if (entry.status === 412) {
        await expect(row(page, entry.node.id)).toContainText(/moved since/i);
        await expect(row(page, entry.node.id)).toBeFocused();
      } else {
        await expect(row(page, entry.node.id)).toHaveCount(0);
      }
    } finally {
      await held.dispose();
    }
  }
  await ge21FirstWriteRefused(page, source);
};

export const ge22DryRunFailed: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  requireIsolatedStack(source);
  let fail = true;
  const held = await holdRequest(
    page,
    `**${graph.dryRun.path}`,
    graph.dryRun.method,
    async (route) => {
      if (fail) await route.abort("failed");
      else await route.continue();
    }
  );
  try {
    await openMenu(page, graph.target.id);
    await held.arrived;
    held.release();
    const control = menu(page).getByRole("menuitem", { name: /^Delete/ });
    await expect(control).toHaveAttribute("aria-disabled", "true");
    const retry = menu(page).getByRole("button", { name: "Retry", exact: true });
    await expect(retry).toBeVisible();
    const before = await retry.locator("xpath=..").boundingBox();
    fail = false;
    await press(source, retry);
    await expect(control).not.toHaveAttribute("aria-disabled", "true");
    const after = await control.boundingBox();
    expect(Math.abs((before?.y ?? Infinity) - (after?.y ?? 0))).toBeLessThanOrEqual(1);
  } finally {
    await held.dispose();
  }
};
export const ge22: Scenario = ge22DryRunFailed;

export const ge23: Scenario = async (page, source) => {
  const { fixture, graph } = await native(page, source);
  expect(graph.versioned.map((entry) => entry.node.kind).sort()).toEqual([
    "check",
    "criterion",
    "plan_task",
    "requirement",
  ]);
  const more = root(page)
    .getByRole("button", { name: /(?:next 50|50 more).*?(?:left|remain)/i })
    .first();
  await expect(more).toBeVisible();
  await press(source, more);
  const loaded = await drawnIds(page);
  const reads = watchRequests(
    page,
    (request, url) =>
      request.method() === "GET" && url.pathname.endsWith(`/issues/${fixture.key}/tree`)
  );
  let navigations = 0;
  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame()) navigations += 1;
  });
  for (const entry of graph.versioned) {
    const before = await readProperty(source, entry.version);
    const readCount = reads.length;
    await pick(page, source, entry.node.id, "Move down");
    await expect.poll(() => readProperty(source, entry.version)).not.toEqual(before);
    await expect.poll(() => reads.length).toBeGreaterThanOrEqual(readCount + 2);
    await treeMatches(page, source, graph, loaded);
    await expect(root(page).getByRole("button", { name: /approval|approve/i })).toContainText(
      /changed since/i
    );
    expect(JSON.stringify(await readProperty(source, entry.approval))).toMatch(/changed/i);
  }
  expect(navigations).toBe(0);
};

export const ge24: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const reads = watchRequests(
    page,
    (request, url) => request.method() === "GET" && url.pathname.startsWith("/api/")
  );
  await openMenu(page, graph.foreign.id);
  expect(reads).toHaveLength(0);
  await page.keyboard.press("Escape");
  const writes = log(page, graph.move);
  await pick(page, source, graph.target.id, "Move down");
  await expect.poll(() => writes.length).toBe(1);
  await treeMatches(page, source, graph);
  expect(writes).toHaveLength(1);
};

export const ge25DryRunAnswer: Scenario = async (page, source) => {
  const { graph } = await native(page, source);
  const loaded = await drawnIds(page);
  const before = await nodes(source, graph);
  expect(before.length).toBeGreaterThan(loaded.length);
  const held = await holdRequest(page, `**${graph.pagedDryRun.path}`, graph.pagedDryRun.method);
  const writes = log(page, graph.pagedRemove);
  try {
    await openMenu(page, graph.paged.id);
    const sent = await held.arrived;
    const answered = page.waitForResponse((response) => response.request() === sent);
    await expect(menu(page).getByRole("menuitem", { name: /^Delete/ })).toContainText(/counting/i);
    held.release();
    const response = await answered;
    expect(response.ok()).toBe(true);
    const answer = (await response.json()) as { count: number; placement_seq: number };
    expect(answer.count).toBeGreaterThan(50);
    await press(
      source,
      menu(page).getByRole("menuitem", {
        name: new RegExp(`^Delete.*${answer.count}`),
      })
    );
    await expect(page.getByRole("dialog")).toContainText(String(answer.count));
    await confirm(page, source);
    await expect.poll(() => writes.length).toBe(1);
    const write = writes[0];
    if (!write) throw new Error("confirmed delete sent no operation");
    expect(write.postDataJSON().expected_count).toBe(answer.count);
    await precondition(write, answer.placement_seq);
    await expect
      .poll(
        async () => (await nodes(source, graph)).find((node) => node.id === graph.paged.id)?.state
      )
      .toBe("gone");
    await expect(row(page, graph.paged.id)).toHaveCount(0);
  } finally {
    await held.dispose();
  }
};
export const ge25: Scenario = ge25DryRunAnswer;

const PENDING = "pending capability row 2; node-mode owner/editor also requires row 3";

export const graphEditingCases: readonly ScenarioCase[] = [
  { id: "GE-01", run: ge01, base: PENDING },
  { id: "GE-02", run: ge02, base: PENDING },
  {
    id: "GE-03",
    run: ge03,
    base: "document-mode D5 menu asserts Lens alone at base; native order pending rows 2 and 3",
  },
  { id: "GE-04", run: ge04, base: PENDING },
  { id: "GE-05", run: ge05, base: PENDING },
  { id: "GE-06", run: ge06, base: PENDING },
  { id: "GE-07", run: ge07, base: PENDING },
  { id: "GE-08", run: ge08, base: PENDING },
  { id: "GE-08", state: "graph-create/empty-cancel", run: ge08EmptyCancel, base: PENDING },
  { id: "GE-08", state: "graph-create/first-character", run: ge08FirstCharacter, base: PENDING },
  { id: "GE-09", run: ge09, base: PENDING },
  { id: "GE-10", run: ge10, base: PENDING },
  { id: "GE-11", run: ge11, base: PENDING },
  { id: "GE-12", run: ge12, base: PENDING },
  { id: "GE-12", state: "graph-move/first", run: ge12First, base: PENDING },
  { id: "GE-13", run: ge13, base: PENDING },
  { id: "GE-14", run: ge14, base: PENDING },
  { id: "GE-14", state: "graph-move/ordered-queue", run: ge14OrderedQueue, base: PENDING },
  {
    id: "GE-14",
    state: "graph-move/refusal-drops-queue",
    run: ge14RefusalDropsQueue,
    base: PENDING,
  },
  { id: "GE-15", run: ge15, base: PENDING },
  { id: "GE-15", state: "graph-menu/open-and-count", run: ge15OpenAndCount, base: PENDING },
  { id: "GE-16", run: ge16, base: PENDING },
  { id: "GE-16", state: "graph-delete/changed-count", run: ge16ChangedCount, base: PENDING },
  { id: "GE-17", run: ge17, base: PENDING },
  {
    id: "GE-17",
    state: "graph-delete/same-count-new-revision",
    run: ge17SameCountNewRevision,
    base: PENDING,
  },
  { id: "GE-18", run: ge18, base: PENDING },
  { id: "GE-19", run: ge19, base: PENDING },
  { id: "GE-20", run: ge20, base: PENDING },
  {
    id: "GE-20",
    state: "graph-delete/protected-subtree, result holder",
    run: ge20ResultHolder,
    base: PENDING,
  },
  {
    id: "GE-20",
    state: "graph-delete/protected-subtree, container",
    run: ge20Container,
    base: PENDING,
  },
  { id: "GE-21", run: ge21, base: PENDING },
  {
    id: "GE-21",
    state: "graph-create/first-write-refused",
    run: ge21FirstWriteRefused,
    base: PENDING,
  },
  { id: "GE-22", run: ge22, base: PENDING },
  { id: "GE-22", state: "graph-delete/dry-run-failed", run: ge22DryRunFailed, base: PENDING },
  { id: "GE-23", run: ge23, base: PENDING },
  { id: "GE-24", run: ge24, base: PENDING },
  { id: "GE-25", run: ge25, base: PENDING },
  { id: "GE-25", state: "graph-delete/dry-run-answer", run: ge25DryRunAnswer, base: PENDING },
  { id: "GE-26", run: ge26, base: PENDING },
  { id: "GE-26", state: "graph-move/queue-advance", run: ge26QueueAdvance, base: PENDING },
];
