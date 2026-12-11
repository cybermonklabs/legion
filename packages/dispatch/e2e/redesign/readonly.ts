import { expect } from "@playwright/test";
import {
  assertUniqueRendererIds,
  nodeRow,
  openActualDocument,
  openView,
  recordInput,
  requireCapability,
  root,
  row,
  words,
} from "./page";
import { type Scenario, type ScenarioCase, VIEWS } from "./scenario-types";

export const ro01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  expect(fixture.mode).toBe("document");
  assertUniqueRendererIds(fixture.statements);
  const before = await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`);
  for (const view of [
    "spec",
    "verification",
    "conversation",
    "plan",
    "decisions",
    "graph",
  ] as const) {
    await openView(page, fixture, view);
    if (view === "spec") {
      await recordInput(page, source);
      const statement = fixture.statements[0];
      if (statement === undefined) throw new Error("read-only fixture has no statement");
      const node = nodeRow(page, statement);
      await expect(node).toHaveCount(1);
      await node.focus();
      await page.keyboard.press("Enter");
      await expect(
        root(page).locator('[contenteditable="true"]'),
        "document-mode body entry mounts no mutable editor"
      ).toHaveCount(0);
      await words(node).dblclick();
      await expect(root(page).locator('[contenteditable="true"]')).toHaveCount(0);
    }
    await expect(
      page.locator("[data-staged-document], [data-node-editor] [data-document]")
    ).toHaveCount(0);
  }
  expect(await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`)).toEqual(before);
  await page.reload();
  expect(await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`)).toEqual(before);
};

export const ro02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const before = await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}`);
  const writes: string[] = [];
  page.on("request", (request) => {
    if (
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(nodes|operations|edits)(\/|$)/.test(new URL(request.url()).pathname)
    )
      writes.push(request.url());
  });
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("structural fixture has no statement");
  await expect(row(page, statement.id), "Graph retains the document-mode statement").toHaveCount(1);
  await row(page, statement.id).focus();
  await page.keyboard.press("m");
  for (const name of [
    "New node below",
    "New node under",
    "Retype",
    "Indent",
    "Outdent",
    "Move up",
    "Move down",
    "Delete",
  ]) {
    await expect(
      page
        .getByRole("menuitem", { exact: true, name })
        .and(page.locator(':not([aria-disabled="true"]):not(:disabled)'))
    ).toHaveCount(0);
  }
  expect(writes).toEqual([]);
  expect(await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}`)).toEqual(before);
  await page.reload();
  expect(await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}`)).toEqual(before);
};

export const ro03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openActualDocument(page, source, fixture);
  const editor = page.locator('[contenteditable="true"]');
  await expect(editor).toContainText("Dune document words.");
  await editor.press("ControlOrMeta+End");
  await editor.press("Enter");
  await editor.pressSequentially("Elm persisted document words.");
  await expect
    .poll(async () =>
      JSON.stringify(await source.request("GET", `/api/v1/artifacts/${fixture.resource.id}/text`))
    )
    .toContain("Elm persisted document words.");
  await page.reload();
  await expect(page.locator('[contenteditable="true"]')).toContainText(
    "Elm persisted document words."
  );
  for (const view of VIEWS.filter((view) => view !== "documents")) {
    await openView(page, fixture, view);
    await expect(root(page).locator('[contenteditable="true"]')).toHaveCount(0);
  }
};

export const ro04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const question = fixture.previewQuestion;
  if (question === undefined)
    throw new Error("the source manifest names no actual preview question");
  const canonical = await source.request<{ ask: { question: string } }>(
    "GET",
    `/api/v1/asks/${question.id}`
  );
  await openView(page, fixture, "conversation");
  await expect(row(page, question.id)).toContainText(canonical.ask.question);
  for (const limit of [
    "one-node editing",
    "node write path",
    "Node operations",
    "node anchors",
    "criterion write",
    "lens v2",
    "size field",
    "folder resource",
    "sliced renderer",
    "page width",
  ])
    expect(canonical.ask.question).toContain(limit);
};

export const ro05: Scenario = async (page, source) => {
  await requireCapability(page, source, 3);
  await ro01(page, source);
  await ro03(page, source);
};

export const readonlyCases: readonly ScenarioCase[] = [
  { id: "RO-01", run: ro01, base: "fails on document-mode body entry mounting a mutable editor" },
  { id: "RO-02", run: ro02, base: "fails on Graph retaining the document-mode statement" },
  { id: "RO-03", run: ro03, base: "fails on Documents listing the actual resource" },
  { id: "RO-04", run: ro04, base: "passes as retained" },
  { id: "RO-05", run: ro05, base: "pending capability row 3" },
];
