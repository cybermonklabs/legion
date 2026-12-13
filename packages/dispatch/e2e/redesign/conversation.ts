import { expect } from "@playwright/test";
import {
  assertUniqueRendererIds,
  chooseAnswer,
  expectInboxAsk,
  nodeRow,
  openView,
  parentOf,
  press,
  recordInput,
  requireCapability,
  root,
  row,
  rows,
  wholeText,
  words,
} from "./page";
import type { Scenario, ScenarioCase } from "./scenario-types";

export const cv01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "conversation");
  await recordInput(page, source);
  for (const ask of fixture.asks) {
    const packet = row(page, ask.id);
    await expect(
      packet.locator("[data-ask-body]"),
      "each question uses the whole shared ask packet"
    ).toHaveCount(1);
    await expect(packet).toContainText(ask.words);
    if (ask.answer) await expect(packet).toContainText(ask.answer);
  }
};

export const cv02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const canonical = await source.request<
    {
      id: string;
      body: string;
      answers: string | null;
      reply_to: string | null;
      author: { id: string };
      created_at: string;
    }[]
  >("GET", `/api/v1/issues/${fixture.key}/comments`);
  await openView(page, fixture, "conversation");
  for (const comment of fixture.comments) {
    const expected = canonical.find((item) => item.id === comment.id);
    expect(expected, "the comment oracle is the API, not the drawn tree").toBeDefined();
    if (expected === undefined) throw new Error(`missing comment ${comment.id}`);
    await wholeText(words(row(page, comment.id)), expected.body);
    const parent = expected.answers ?? expected.reply_to;
    if (parent !== null) await expect.poll(() => parentOf(page, comment.id)).toBe(parent);
    await expect(row(page, comment.id).locator("[data-node-author]")).toContainText(
      expected.author.id
    );
    await expect(row(page, comment.id).locator("time").first()).toHaveAttribute(
      "datetime",
      expected.created_at
    );
  }
};

export const cv03: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("ordinary");
  expect(fixture.mode).toBe("node");
  const produced = fixture.produced;
  if (produced === undefined) throw new Error("canonical node-mode capture must supply X, A and B");
  for (const view of ["conversation", "graph"] as const) {
    await openView(page, fixture, view);
    await expect(row(page, produced.node.id)).toHaveCount(1);
    await expect.poll(() => parentOf(page, produced.node.id)).toBe(produced.a);
    expect(await parentOf(page, produced.node.id)).not.toBe(produced.b);
    expect(await parentOf(page, produced.node.id)).not.toBe(fixture.key);
  }
};

export const cv04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const ask = fixture.asks.find((item) => !item.answer);
  if (ask === undefined) throw new Error("shared-action fixture has no open question");
  await openView(page, fixture, "conversation");
  await chooseAnswer(page, source, ask);
  await expect
    .poll(
      async () =>
        (
          await source.request<{ ask: { answer: { selected: string[] } | null } }>(
            "GET",
            `/api/v1/asks/${ask.id}`
          )
        ).ask.answer?.selected
    )
    .toEqual(["Amber"]);
  await page.reload();
  await expect(row(page, ask.id)).toContainText("Amber");
  await expectInboxAsk(page, fixture, ask.id, "Amber");
};

export const cv05: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const shaped = fixture.statements[0];
  const decision = fixture.decisions[0];
  if (shaped === undefined || decision === undefined) {
    throw new Error("ordinary fixture requires a shaped statement and its decision");
  }
  assertUniqueRendererIds([...fixture.statements, ...fixture.decisions]);
  await openView(page, fixture, "conversation");
  await expect(
    row(page, fixture.asks[0]?.id ?? ""),
    "the exclusion check also proves an admitted exchange is drawn"
  ).toHaveCount(1);
  for (const statement of fixture.statements)
    await expect(
      nodeRow(page, statement),
      "producer-less statements are no Conversation rows"
    ).toHaveCount(0);
  await expect(
    rows(page).and(
      page.locator(
        '[data-node-type="result"], [data-node-type="artifact"], [data-node-type="plan_task"]'
      )
    )
  ).toHaveCount(0);
  for (const view of ["spec", "verification", "graph"] as const) {
    await openView(page, fixture, view);
    if (view === "graph") {
      const card = nodeRow(page, decision).locator("[data-decision-card]");
      await expect(card, "Graph draws its shaping decision card before checks run").toHaveCount(1);
      const statementLink = card.locator("[data-decision-statements] a").first();
      const expectedLabel = shaped.words.replace(/\s+/g, " ").trim();
      await expect(
        statementLink,
        "Graph decision card resolves its linked statement label before checks run"
      ).toHaveText(expectedLabel, { useInnerText: true });
      await source.record("cv-05-graph-decision-readiness", {
        decision: decision.id,
        resolvedChars: expectedLabel.length,
        statement: shaped.id,
      });
    }
    for (const statement of fixture.statements)
      await expect(nodeRow(page, statement)).toHaveCount(1);
  }
};

export const cv06: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "conversation");
  await expect(
    row(page, fixture.anchored.id),
    "anchored comments never become issue-post rows"
  ).toHaveCount(0);
  const thread = page.locator(`[data-margin-item="${fixture.anchored.id}"]`);
  await expect(thread).toContainText(fixture.anchored.words);
  await expect(thread).toContainText(fixture.anchored.quote);
};

export const cv07: Scenario = async (page, source) => {
  const fixture = await source.load("paging");
  const branch = fixture.branch;
  if (branch === undefined) throw new Error("paging fixture has no wide branch");
  expect(branch.children).toHaveLength(197);
  await openView(page, fixture, "conversation");
  for (let shown = 50; shown < 197; shown += 50) {
    for (const child of branch.children.slice(0, shown))
      await expect(row(page, child.id)).toHaveCount(1);
    for (const child of branch.children.slice(shown))
      await expect(row(page, child.id)).toHaveCount(0);
    const more = root(page).getByRole("button", {
      name: new RegExp(`(?:next 50|50 more).*${197 - shown}.*(?:left|remain)`, "i"),
    });
    await expect(more, "wide branches name the exact unshown child count").toHaveCount(1);
    await press(source, more);
  }
  for (const child of branch.children) {
    await expect(row(page, child.id)).toHaveCount(1);
    await expect.poll(() => parentOf(page, child.id)).toBe(branch.root);
  }
};

export const cv08: Scenario = async (page, source) => {
  const fixture = await source.load("paging");
  const reads: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (
      url.pathname.endsWith("/comments") &&
      (url.searchParams.has("before") || url.searchParams.has("offset"))
    )
      reads.push(url.href);
  });
  await openView(page, fixture, "conversation");
  const older = root(page)
    .getByRole("button", { name: /(?:older|previous).*200/i })
    .first();
  await expect(older, "older comments are reachable above the first row").toBeVisible();
  await press(source, older);
  expect(reads).toHaveLength(1);
  const ids = await rows(page).evaluateAll((nodes) =>
    nodes.map((node) => node.getAttribute("data-node-id"))
  );
  expect(new Set(ids).size).toBe(ids.length);
  const oldest = fixture.comments[0];
  if (oldest === undefined) throw new Error("older-page fixture has no comments");
  await expect(row(page, oldest.id)).toHaveCount(1);
  await expect(
    page.getByTestId("issue-contents").or(page.getByTestId("issue-outline-sheet"))
  ).toHaveCount(1);
};

export const conversationCases: readonly ScenarioCase[] = [
  { id: "CV-01", run: cv01, base: "fails on shared ask packet in Conversation" },
  { id: "CV-02", run: cv02, base: "fails on whole immediate replies without automatic folds" },
  { id: "CV-03", run: cv03, base: "pending capability row 1" },
  { id: "CV-04", run: cv04, base: "fails on real shared Answer options/action in Conversation" },
  { id: "CV-05", run: cv05, base: "fails on producer-less statement exclusion" },
  { id: "CV-06", run: cv06, base: "fails on anchored comment exclusion and margin placement" },
  { id: "CV-07", run: cv07, base: "fails on 50-child paging with exact remainder" },
  { id: "CV-08", run: cv08, base: "fails on older-page control above the first row" },
];
