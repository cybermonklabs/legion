/** @stack real uploads, version compare, document sockets and a 503 refetch */
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { writeFile } from "node:fs/promises";
import { setTimeout as sleep } from "node:timers/promises";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { QUERY_RETRY_DELAY_MS } from "../web/src/api/query-client";
import { FRAME_WAIT_MS } from "../web/src/components/after-components";

import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createProject,
  dashboardOrigin,
  deleteArtifact,
  documentBase,
  editArtifact,
  getArtifactText,
  listIssueArtifacts,
  requestApproval,
  reviewArtifact,
  uploadIssueFile,
  withOpenedAsk,
} from "./api";
import { expectFieldRow } from "./design-audits";
import { type CliRun, runDispatch } from "./dispatch-cli";
import { countDocumentSockets, documentEditor, documentTransport, typeAtEnd } from "./editor";
import { versionPath } from "./file-kinds";
import { barAction } from "./filters";
import { drawer } from "./inbox-drawer";
import { focusThePage } from "./issue-page-g";
import { openView, viewPanel, viewTab } from "./issue-views";
import { pressChord } from "./keyboard";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { detailRead, openInboxDrawer } from "./pick-writes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { navigateInApp, pasteFile } from "./sends";
import { expandedState, settledValue } from "./settled";
import {
  expect,
  type Locator,
  type Page,
  type Request,
  type Response,
  type TestInfo,
  test,
} from "./test";
import { touchDrag } from "./touch";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

async function diagramFile(testInfo: TestInfo): Promise<string> {
  const path = testInfo.outputPath("diagram.png");
  await writeFile(path, Buffer.from(ONE_PIXEL_PNG, "base64"));
  return path;
}

async function notesFile(testInfo: TestInfo): Promise<string> {
  const path = testInfo.outputPath("notes.md");
  await writeFile(path, "# Review notes\n\nThese notes replace the initial spec.\n");
  return path;
}

function reviewPanelToggle(page: Page): Locator {
  return page.getByRole("button", { name: /review panel/i });
}

async function shutReviewPanel(page: Page): Promise<void> {
  const toggle = reviewPanelToggle(page);
  if ((await expandedState("the review panel", toggle)) === "open") await toggle.click();
}

async function openArtifacts(page: Page, isPhone: boolean) {
  if (isPhone) await shutReviewPanel(page);
  await page.getByRole("tab", { name: "Artifacts" }).click();
}

async function confirmUpload(page: Page): Promise<void> {
  await page.getByRole("button", { exact: true, name: "Upload" }).click();
}

async function expectWithinWindow(page: Page, control: Locator, name: string): Promise<void> {
  await expect(control).toBeVisible();
  const [box, innerWidth] = await Promise.all([
    control.boundingBox(),
    page.evaluate(() => window.innerWidth),
  ]);
  const windowWidth = page.viewportSize()?.width;
  if (box === null || windowWidth === undefined) {
    throw new Error(`expected ${name} to have a box in a window of a set width`);
  }
  const right = box.x + box.width;
  const where = `${name} spans ${box.x}px to ${right}px (${box.width}px wide) in a ${windowWidth}px window (innerWidth ${innerWidth}px)`;
  expect(box.x, where).toBeGreaterThanOrEqual(0);
  expect(right, where).toBeLessThanOrEqual(windowWidth);
}

function postAsPage(page: Page, path: string, data?: object) {
  return page.request.post(path, { data, headers: { Origin: dashboardOrigin } });
}

// SLOW(>=2s): three real uploads with the versions they build, the artifact page's version list
test("artifacts upload, version, references, and phone layout @phone", async ({
  page,
}, testInfo) => {
  const sockets = countDocumentSockets(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Initial spec\n\nThe original document.",
    title: "Artifact review",
  });
  await createAsk(issue.key, { question: "Can this ship?" });

  page.on("filechooser", () => {});
  await page.goto(`/issues/${issue.key}`);
  await openView(page, "Spec");
  await expect(documentEditor(page)).toContainText("The original document.");
  await expect.poll(sockets).toBe(1);
  await openArtifacts(page, testInfo.project.name === "iphone");
  if (testInfo.project.name === "iphone") {
    const newDocument = await barAction(page, "New document");
    const pickFile = await barAction(page, "Upload");
    await expectWithinWindow(page, newDocument, "New document");
    await expectWithinWindow(page, pickFile, "Upload");
    const chooser = page.waitForEvent("filechooser");
    await pickFile.click();
    await chooser;
    await (await barAction(page, "New document")).click();
    const newDocumentForm = page.getByRole("form", { name: "New document" });
    await expectWithinWindow(
      page,
      newDocumentForm.getByRole("textbox", { exact: true, name: "Title" }),
      "the New document form's Title field"
    );
    await expectWithinWindow(
      page,
      newDocumentForm.getByRole("button", { exact: true, name: "Create" }),
      "the New document form's Create"
    );
    await newDocumentForm.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(newDocumentForm).toHaveCount(0);
  }

  const upload = page.getByLabel("Upload artifact");
  const diagramUpload = await diagramFile(testInfo);
  await upload.setInputFiles(diagramUpload);
  if (testInfo.project.name === "iphone") {
    await expectWithinWindow(
      page,
      page.getByRole("textbox", { exact: true, name: "Summary (optional)" }),
      "the staged upload's Summary field"
    );
    await expectWithinWindow(
      page,
      page.getByRole("button", { exact: true, name: "Upload" }),
      "the staged upload's Upload"
    );
    await expectWithinWindow(
      page,
      page.getByRole("button", { exact: true, name: "Cancel" }),
      "the staged upload's Cancel"
    );
  }
  await confirmUpload(page);
  const diagram = page.getByTestId("artifact-diagram-png");
  await expect(diagram).toContainText("diagram.png");
  await expect(diagram).toContainText("1 version");
  await expect(diagram.getByRole("img", { name: "diagram.png version 1" })).toBeVisible();

  await upload.setInputFiles(diagramUpload);
  await confirmUpload(page);
  await expect(diagram).toContainText("2 versions");
  await expect(diagram.getByRole("link", { name: "Download version 2" })).toHaveAttribute(
    "download",
    ""
  );
  await expect(diagram.getByRole("button", { name: "Show all versions" })).toHaveCount(0);
  await expect(page.getByLabel("Filter artifacts")).toBeVisible();

  await navigateInApp(page, `/issues/${issue.key}/artifacts/diagram-png`);
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/diagram-png`);
  await expect(page.getByTestId("artifact-header")).toContainText("diagram.png");
  expect(sockets()).toBe(1);
  await page.getByRole("button", { name: "Show all versions" }).click();
  const versions = page.getByRole("region", { exact: true, name: "Versions for diagram.png" });
  await expect(versions).toContainText("Version 1");
  await expect(versions).toContainText("Version 2");
  await expect(versions).toContainText("SHA-256");
  await expect(versions.getByRole("link", { name: "Download version 2" })).toHaveAttribute(
    "download",
    ""
  );
  const compare = page.getByRole("region", { name: "Compare versions for diagram.png" });
  await expect(compare).toBeVisible();
  await expect(compare).not.toContainText("From · Version");
  await compare.getByRole("button", { name: "Show comparison" }).click();
  await expect(compare).toContainText("From · Version");
  await expect(compare).toContainText("To · Version");

  await navigateInApp(page, `/issues/${issue.key}`);
  await openArtifacts(page, testInfo.project.name === "iphone");

  await upload.setInputFiles(await notesFile(testInfo));
  await confirmUpload(page);
  const notes = page.getByTestId("artifact-notes-md");
  await expect(notes).toContainText("notes.md");
  await expect(notes.getByRole("button", { name: /make primary/i })).toHaveCount(0);
  await openView(page, "Spec");
  await expect(documentEditor(page)).toContainText("The original document.");

  await createComment(issue.key, {
    body: `See dispatch://${issue.key}/artifact/notes-md@v1 before deciding.`,
  });

  await createComment(issue.key, {
    body: `See dispatch://${issue.key}/artifact/diagram-png before deciding.`,
  });
  await openArtifacts(page, testInfo.project.name === "iphone");

  await diagram.getByRole("link", { name: "diagram.png" }).click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/diagram-png`);
  const diagramReferencedBy = page.getByRole("region", { name: "Referenced by" });
  await expect(diagramReferencedBy).toContainText(`Comment · ${issue.key}`);
  const diagramExcerpt = diagramReferencedBy.locator(".dispatch-markdown");
  await expect(diagramExcerpt).toContainText("before deciding.");
  await expect(diagramExcerpt.locator("[data-dispatch-ref]")).toHaveAttribute(
    "data-dispatch-ref",
    `dispatch://${issue.key}/artifact/diagram-png`
  );
  await expect(diagramExcerpt).not.toContainText("dispatch://");
  await diagramReferencedBy.getByRole("link", { name: `Comment · ${issue.key}` }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/comments/`));

  await page.goto(`/issues/${issue.key}`);
  await openArtifacts(page, testInfo.project.name === "iphone");
  await notes.getByRole("link", { name: "notes.md" }).click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/notes-md`);
  const notesReferencedBy = page.getByRole("region", { name: "Referenced by" });
  await expect(notesReferencedBy).toContainText(`Comment · ${issue.key}`);
  const notesExcerpt = notesReferencedBy.locator(".dispatch-markdown");
  await expect(notesExcerpt).toContainText("before deciding.");
  await expect(notesExcerpt.locator("[data-dispatch-ref]")).toHaveAttribute(
    "data-dispatch-ref",
    `dispatch://${issue.key}/artifact/notes-md@v1`
  );
  await expect(notesExcerpt).not.toContainText("dispatch://");
  await navigateInApp(page, `/issues/${issue.key}`);
  await openArtifacts(page, testInfo.project.name === "iphone");
  await page.screenshot({ path: testInfo.outputPath("artifacts-tab.png"), fullPage: true });

  if (testInfo.project.name === "iphone") {
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]").first()).toContainText("Can this ship?");
    await page.screenshot({ path: testInfo.outputPath("iphone-inbox.png"), fullPage: true });

    const openNavigation = page.getByRole("button", { name: "Open navigation" });
    await expect(openNavigation).toBeVisible();
    await openNavigation.click();
    await expect(page.getByRole("navigation", { name: "Navigation" })).toBeVisible();
    await page.getByRole("button", { name: "Close navigation" }).click();
    await navigateInApp(page, `/issues/${issue.key}`);
    const openMargin = reviewPanelToggle(page);
    await shutReviewPanel(page);
    await expectFieldRow(openNavigation);
    const marginBox = await openMargin.boundingBox();
    expect(marginBox?.width).toBeGreaterThanOrEqual(44);
    expect(marginBox?.height).toBeGreaterThanOrEqual(44);
    await openMargin.click();
    await expect(page.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "true");
    await page.screenshot({ path: testInfo.outputPath("iphone-margin-sheet.png"), fullPage: true });
    await assertPageFits(page);
  }
});

function uploadedBase(request: Request): unknown {
  const field = /name="precondition"\r?\n\r?\n([^\r\n]*)/.exec(request.postData() ?? "");
  return field === null ? null : JSON.parse(field[1] ?? "");
}

test("an upload over a document carries the token the page read, and says what a change under it means", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Upload over a document" });
  const notes = await createIssueArtifact(issue.key, {
    content: "# Review notes\n\nThe ledger keeps three leases.\n",
    name: "notes.md",
  });

  const bases: unknown[] = [];
  let changeUnderTheUpload: (() => Promise<unknown>) | null = null;
  await page.route(`**/api/v1/issues/${issue.key}/artifacts`, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    bases.push(uploadedBase(route.request()));
    const change = changeUnderTheUpload;
    changeUnderTheUpload = null;
    if (change !== null) {
      await change();
    }
    return route.fallback();
  });

  await page.goto(`/issues/${issue.key}`);
  await openArtifacts(page, false);
  const upload = page.getByLabel("Upload artifact");
  const row = page.getByTestId("artifact-notes-md");
  await expect(row).toContainText("1 version");

  const base = await documentBase(notes.artifact.id);
  await upload.setInputFiles(await notesFile(testInfo));
  await confirmUpload(page);
  await expect(row).toContainText("2 versions");
  expect(bases).toEqual([base]);
  expect((await getArtifactText(notes.artifact.id)).markdown).toBe(
    "# Review notes\n\nThese notes replace the initial spec.\n"
  );

  const held = await documentBase(notes.artifact.id);
  changeUnderTheUpload = () =>
    editArtifact(
      notes.artifact.id,
      {
        ops: [
          {
            find: "These notes replace the initial spec.",
            op: "replace",
            with: "The reviewer rewrote these notes.",
          },
        ],
        summary: "The reviewer's own words",
      },
      { as: "agent" }
    );
  await upload.setInputFiles(await notesFile(testInfo));
  await confirmUpload(page);

  const refusal = page.getByRole("alert");
  await expect(refusal).toContainText("changed");
  await expect(refusal).not.toContainText("dispatch doc-read");
  await expect(refusal).not.toContainText("--precondition-json");
  expect(bases).toEqual([base, held]);
  expect((await getArtifactText(notes.artifact.id)).markdown).toBe(
    "# Review notes\n\nThe reviewer rewrote these notes.\n"
  );
});

// SLOW(>=2s): the artifacts tab loads, a file is staged and its document is deleted under it.
test("an upload over a document a delete took says to press Upload again, and that stores it", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A delete under an upload" });
  const made = await createIssueArtifact(issue.key, { content: "", name: "notes.md" });
  const stored = async () => (await listIssueArtifacts(issue.key)).map(({ id }) => id);
  await page.goto(`/issues/${issue.key}`);
  await openArtifacts(page, false);
  const read = page.waitForResponse(
    (answer) =>
      answer.request().method() === "GET" &&
      new URL(answer.url()).pathname.endsWith("/artifacts/notes.md/text")
  );
  await page.getByLabel("Upload artifact").setInputFiles(await notesFile(testInfo));
  expect((await read).status(), "the page read the base it would replace").toBe(200);

  await deleteArtifact(made.artifact.id);
  expect(await stored(), "the delete took the document").not.toContain(made.artifact.id);
  const others = (await stored()).length;

  await confirmUpload(page);
  await expect(page.getByRole("alert")).toHaveText(
    'Press Upload again. "notes.md" has no token for an upload to name: ' +
      "send it again naming no token"
  );

  await confirmUpload(page);
  await expect(page.getByRole("button", { exact: true, name: "Cancel" })).toHaveCount(0);
  await expect(page.getByTestId("artifact-notes-md")).toContainText("1 version");
  expect(await stored(), "one document stored").toHaveLength(others + 1);
});

// SLOW(>=2s): two tabs of the issue load, and an upload is refused in each.
test("a long word in an upload's refusal stays inside its line on a phone's width", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A long refusal" });
  const word = "x".repeat(400);
  await page.setViewportSize({ height: 844, width: 390 });
  await page.route(`**/api/v1/issues/${issue.key}/artifacts`, (route) =>
    route.request().method() === "POST"
      ? route.fulfill({ json: { code: "PRECONDITION_FAILED", error: word }, status: 409 })
      : route.fallback()
  );
  const alert = page.getByRole("alert").filter({ hasText: word });
  const expectInside = async () => {
    await expect(alert).toBeVisible();
    const [line, words] = await alert.evaluate((node) => {
      const range = document.createRange();
      range.selectNodeContents(node);
      return [node.getBoundingClientRect().right, range.getBoundingClientRect().right];
    });
    expect(words).toBeLessThanOrEqual(line + 1);
    expect(line).toBeLessThanOrEqual(390);
  };

  await page.goto(`/issues/${issue.key}`);
  await page.getByRole("tab", { name: "Artifacts" }).click();
  await page.getByLabel("Upload artifact").setInputFiles(await diagramFile(testInfo));
  await confirmUpload(page);
  await expectInside();

  await page.getByRole("tab", { exact: true, name: "Conversation" }).click();
  await pasteFile(page.getByRole("textbox", { name: "Comment" }), "data.md", "bytes");
  await expectInside();
});

// SLOW(>=2s): the document loads while the version picker stays open.
test("the version history compares two versions of a document with the change view", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Lease handover\n\nThe spec itself is the primary document.\n",
    title: "Version compare",
  });
  const notes = await createIssueArtifact(issue.key, {
    content: "# Review notes\n\nThe ledger keeps three leases.\n",
    name: "notes.md",
  });
  await editArtifact(
    notes.artifact.id,
    {
      ops: [
        {
          find: "The ledger keeps three leases.",
          op: "replace",
          with: "The ledger keeps seven leases.",
        },
      ],
      summary: "Seven leases",
    },
    { as: "agent" }
  );

  const transport = await documentTransport(page, { holding: true });
  await page.goto(`/issues/${issue.key}/artifacts/notes-md`);
  const compare = page.getByRole("region", { name: "Compare versions for notes.md" });
  await compare.getByRole("button", { name: "Show comparison" }).click();
  const from = compare.getByRole("button", { name: "Compare notes.md from" });
  await from.click();
  const first = page.getByRole("option", { name: /^Version 1(?: — |$)/ });
  await expect(first, "the list did not open while the document loads").toBeInViewport();
  await expect
    .poll(() => transport.clientFrames().length, { message: "the document did not start loading" })
    .toBeGreaterThan(0);
  expect(await transport.release(), "no document connection was held").toBeGreaterThan(0);
  await expect(documentEditor(page)).toContainText("seven leases");
  await expect(from).toBeAttached();
  await expect(from, "the comparison trigger stayed in the window").not.toBeInViewport();
  await expect(first, "the document's draw put the open list outside the window").toBeInViewport();
  await first.click();
  await compare.getByRole("button", { name: "Compare notes.md to" }).click();
  await page.getByRole("option", { name: /^Version 2(?: — |$)/ }).click();
  const changed = compare.getByTestId("change-view").locator('[data-change="changed"]');
  await expect(changed).toHaveCount(1);
  await expect(changed.locator("del")).toHaveText(["three"]);
  await expect(changed.locator("ins")).toHaveText(["seven"]);
});

const planSavedAsJson = '{"markdown":"","number":1,"version":{"number":1},"blocks":[]}';

const corpus = new URL("../../envoy/internal/dispatch/pmdoc/testdata/corpus/", import.meta.url);

async function seedRoleFile(
  issueKey: string,
  name: "plan.md" | "verification.md",
  contentType: string,
  bytes: Buffer,
  hashed: boolean
): Promise<string> {
  const sha256 = hashed ? sqlLiteral(createHash("sha256").update(bytes).digest("hex")) : "NULL";
  return sql(`WITH seeded_artifact AS (
      INSERT INTO artifacts (issue_key, project_key, slug, name, kind, created_by)
      SELECT key, project_key, ${sqlLiteral(name.replace(".", "-"))}, ${sqlLiteral(name)}, 'file',
             '{"kind":"user","id":"alice"}'::jsonb
        FROM issues WHERE key = ${sqlLiteral(issueKey)}
      RETURNING id
    ), seeded_version AS (
      INSERT INTO artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
      SELECT id, 1, decode(${sqlLiteral(bytes.toString("hex"))}, 'hex'), ${sqlLiteral(contentType)},
             ${bytes.length}, ${sha256}, '[{"kind":"user","id":"alice"}]'::jsonb
        FROM seeded_artifact
      RETURNING artifact_id
    )
    SELECT artifact_id::text FROM seeded_version`);
}

function versionRead(page: Page, id: string, number: number): Promise<Response> {
  return page.waitForResponse((response) => {
    const { pathname, searchParams } = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      pathname === `/api/v2/artifacts/${id}` &&
      searchParams.get("version") === String(number)
    );
  });
}

async function openPlanVersion(
  page: Page,
  issueKey: string,
  artifactId: string,
  number: number
): Promise<Response> {
  const served = versionRead(page, artifactId, number);
  await page.goto(`/issues/${issueKey}/artifacts/plan-md?v=${number}`);
  return served;
}

async function expectStoredFile(
  page: Page,
  answer: Response,
  id: string,
  stored: { readonly bytes: Buffer; readonly type: string }
): Promise<void> {
  expect(answer.status()).toBe(200);
  const read: unknown = await answer.json();
  expect(read).toMatchObject({ id, selected_version: { mime: stored.type, number: 1 } });
  expect(read, "a file's version holds no document text").not.toHaveProperty("markdown");
  const file = await page.request.get(versionPath({ id }, 1));
  expect(file.status(), "a GET of the file's bytes").toBe(200);
  expect(file.headers()["content-type"]).toBe(stored.type);
  expect(file.headers()["content-disposition"]).toMatch(/^attachment;/);
  expect(file.headers()["content-length"]).toBe(String(stored.bytes.length));
  expect(await file.body()).toEqual(stored.bytes);
}

function printed(run: CliRun): string {
  return `exit ${run.code}\n${run.stdout}${run.stderr}`;
}

// SLOW(>=2s): three plans seeded and converted, four page loads of a version, the compare on one
test("stored file versions are not document text, and empty Markdown remains text", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const jsonIssue = await createIssue({ project: "CORE", title: "A plan saved as JSON" });
  const textIssue = await createIssue({ project: "CORE", title: "A plan saved as text" });
  const hashless = await createIssue({ project: "CORE", title: "A plan saved with no hash" });
  const storedJson = Buffer.from(planSavedAsJson);
  const storedText = Buffer.from("The plan, typed in an editor and saved as plan.txt.\n");
  const textType = "text/plain; charset=utf-8";
  const jsonPlan = await seedRoleFile(
    jsonIssue.key,
    "plan.md",
    "application/json",
    storedJson,
    true
  );
  const textPlan = await seedRoleFile(textIssue.key, "plan.md", textType, storedText, true);
  const hashlessPlan = await seedRoleFile(
    hashless.key,
    "plan.md",
    "application/json",
    storedJson,
    false
  );
  const markdownPlan = {
    content: readFileSync(new URL("paragraphs.md", corpus), "utf8"),
    name: "plan.md",
  };
  const conversions = [
    [jsonPlan, await createIssueArtifact(jsonIssue.key, markdownPlan)],
    [textPlan, await createIssueArtifact(textIssue.key, markdownPlan)],
    [
      hashlessPlan,
      await uploadIssueFile(hashless.key, {
        bytes: new Uint8Array(readFileSync(new URL("empty.md", corpus))),
        contentType: "text/markdown",
        name: "plan.md",
      }),
    ],
  ] as const;
  for (const [plan, converted] of conversions) {
    expect(converted.artifact).toMatchObject({ id: plan, kind: "doc", role: "plan" });
    expect(converted.version.number).toBe(2);
  }

  const loading = page.getByText("Loading version…", { exact: true });
  const unavailable = page.getByText("Could not load this document version.", { exact: true });
  const firstVersion = page.getByRole("region", { name: "Document version 1" });
  const jsonFile = await openPlanVersion(page, jsonIssue.key, jsonPlan, 1);
  await expectStoredFile(page, jsonFile, jsonPlan, { bytes: storedJson, type: "application/json" });
  await jsonFile.finished();
  await expect(loading, "a version whose answer came is not left loading").toHaveCount(0);
  await expect(unavailable.or(firstVersion)).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath("json-file-version.png") });
  await expect(firstVersion, "a JSON file is not document text").toHaveCount(0);
  await expect(unavailable, "a JSON file is not document text").toBeVisible();

  const compare = page.getByRole("region", { name: "Compare versions for plan.md" });
  const markdownRead = versionRead(page, jsonPlan, 2);
  await compare.getByRole("button", { name: "Show comparison" }).click();
  await compare.getByRole("button", { name: "Compare plan.md from" }).click();
  await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
  await compare.getByRole("button", { name: "Compare plan.md to" }).click();
  await page.getByRole("option", { name: /^Version 2(?: — |$)/ }).click();
  const markdownAnswer = await markdownRead;
  expect(markdownAnswer.headers()["content-disposition"]).toBeUndefined();
  await markdownAnswer.finished();
  await expect(
    compare.getByText("Loading versions to compare…", { exact: true }),
    "a compare whose versions came is not left loading"
  ).toHaveCount(0);
  await expect(
    compare.getByText("Could not load versions to compare.", { exact: true }),
    "a JSON file is no document text to compare"
  ).toBeVisible();
  await expect(compare.getByTestId("change-view")).toHaveCount(0);

  const textFile = await openPlanVersion(page, textIssue.key, textPlan, 1);
  await expectStoredFile(page, textFile, textPlan, { bytes: storedText, type: textType });
  await expect(unavailable).toBeVisible();
  await expect(firstVersion).toHaveCount(0);
  await expect(loading).toHaveCount(0);

  const markdown = await openPlanVersion(page, jsonIssue.key, jsonPlan, 2);
  expect(markdown.headers()["content-disposition"]).toBeUndefined();
  const secondVersion = page.getByRole("region", { name: "Document version 2" });
  const secondEditor = secondVersion.getByRole("textbox", { name: "Document editor" });
  await expect(secondVersion).toContainText("Second paragraph.");
  await expect(secondEditor).toHaveAttribute("contenteditable", "false");
  await page.screenshot({ path: testInfo.outputPath("markdown-version.png") });

  const empty = await openPlanVersion(page, hashless.key, hashlessPlan, 2);
  expect(empty.headers()["content-type"]).toContain("application/json");
  expect(empty.headers()["content-disposition"]).toBeUndefined();
  expect(await empty.json()).toMatchObject({ markdown: "" });
  await expect(secondEditor).toBeVisible();
  await expect(secondEditor).toHaveAttribute("contenteditable", "false");
  await expect(secondEditor).toHaveText("");
  await expect(unavailable).toHaveCount(0);
  await page.screenshot({ path: testInfo.outputPath("empty-markdown-version.png") });

  const home = testInfo.outputPath("dispatch-home");
  mkdirSync(home, { recursive: true });
  const docRead = (issue: string, version: number) =>
    runDispatch(
      ["doc-read", "--issue", issue, "--artifact", "plan-md", "--version", String(version)],
      home
    );
  const file = await docRead(jsonIssue.key, 1);
  expect(file.code, printed(file)).toBe(0);
  expect(file.stdout).toContain(
    `Content: sha256:${createHash("sha256").update(storedJson).digest("hex")}`
  );
  expect(file.stdout.split("\n\n").slice(1).join("\n\n")).toBe(`${planSavedAsJson}\n`);
  const hashlessFile = await docRead(hashless.key, 1);
  expect(hashlessFile.code, printed(hashlessFile)).toBe(1);
  expect(printed(hashlessFile)).toContain("Content-Disposition: attachment");
  const emptyText = await docRead(hashless.key, 2);
  expect(emptyText.code, printed(emptyText)).toBe(0);
  expect(emptyText.stdout.split("\n")[0], printed(emptyText)).toBe("");
});

// SLOW(>=2s): a Verification document seeded and converted, its approval request, the Agents page
test("an approval diff stops loading when a completed version contains no text", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A Verification saved as JSON" });
  const storedJson = Buffer.from(planSavedAsJson);
  const verification = await seedRoleFile(
    issue.key,
    "verification.md",
    "application/json",
    storedJson,
    true
  );
  const converted = await createIssueArtifact(issue.key, {
    content: readFileSync(new URL("paragraphs.md", corpus), "utf8"),
    name: "verification.md",
  });
  expect(converted.artifact).toMatchObject({ id: verification, kind: "doc", role: "verification" });
  expect(converted.version.number).toBe(2);
  expect(
    await sql(`WITH seeded_review AS (
        INSERT INTO artifact_reviews (artifact_id, version, state, actor)
        VALUES (${sqlLiteral(verification)}::uuid, 1, 'approved', '{"kind":"user","id":"alice"}'::jsonb)
        RETURNING version
      )
      SELECT version FROM seeded_review`)
  ).toBe("1");
  const requested = withOpenedAsk(
    await requestApproval(
      verification,
      {},
      { actor: { id: "e2e-approval-diff", kind: "session" }, as: "agent" }
    )
  );
  expect(requested.version).toBe(2);
  expect(requested.ask.approval).toMatchObject({ approved: { version: 1 }, version: 2 });

  await page.goto("/agents");
  await openInboxDrawer(page);
  const card = drawer(page).getByTestId(`ask-${requested.ask.id}`);
  await expect(card.getByText(/^Approved at version 1 on /)).toBeVisible();
  const approvedRead = versionRead(page, verification, 1);
  const requestedRead = versionRead(page, verification, 2);
  await card.getByRole("button", { name: "Show diff" }).click();
  const approvedFile = await approvedRead;
  await expectStoredFile(page, approvedFile, verification, {
    bytes: storedJson,
    type: "application/json",
  });
  const requestedText = await requestedRead;
  expect(requestedText.headers()["content-disposition"]).toBeUndefined();
  expect(await requestedText.json()).toMatchObject({
    markdown: expect.stringContaining("Second paragraph."),
  });
  await approvedFile.finished();
  await expect(
    card.getByText("Loading versions to compare…", { exact: true }),
    "a diff whose versions came is not left loading"
  ).toHaveCount(0);
  await expect(
    card.getByText("Could not load versions to compare.", { exact: true }),
    "a JSON file is no document text to compare"
  ).toBeVisible();
  await expect(card.getByTestId("change-view")).toHaveCount(0);
});

test("the artifacts tab filter narrows rows by name and kind", async ({ page }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Artifact filtering" });
  await page.goto(`/issues/${issue.key}`);
  await openArtifacts(page, false);

  const upload = page.getByLabel("Upload artifact");
  await upload.setInputFiles(await diagramFile(testInfo));
  await confirmUpload(page);
  await expect(page.getByTestId("artifact-diagram-png")).toBeVisible();
  await upload.setInputFiles(await notesFile(testInfo));
  await confirmUpload(page);
  await expect(page.getByTestId("artifact-notes-md")).toBeVisible();

  const filter = page.getByLabel("Filter artifacts");
  await filter.fill("notes");
  await expect(page.getByTestId("artifact-notes-md")).toBeVisible();
  await expect(page.getByTestId("artifact-diagram-png")).toHaveCount(0);

  await filter.fill("image");
  await expect(page.getByTestId("artifact-diagram-png")).toBeVisible();
  await expect(page.getByTestId("artifact-notes-md")).toHaveCount(0);

  await filter.fill("");
  await expect(page.getByTestId("artifact-diagram-png")).toBeVisible();
  await expect(page.getByTestId("artifact-notes-md")).toBeVisible();
});

test.describe("with touch on, as on a phone", () => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): a real upload the live feed counts into the tab, and a keyboard tour of the tabs
  test("an uploaded document is linked from the Activity tab and counted on its own tab", async ({
    page,
  }, testInfo) => {
    await createProject({ key: "OPS", name: "Ops" });
    const issue = await createIssue({ project: "OPS", title: "Customer update" });
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByRole("tab", { exact: true, name: "Artifacts 1" })).toBeVisible();

    const name = "cu-update-2026-09-15.md";
    const upload = await createIssueArtifact(issue.key, {
      content: "# Draft\n\nHi team, here is this week's update.\n",
      name,
    });

    await expect(page.getByRole("tab", { exact: true, name: "Artifacts 2" })).toBeVisible();
    const tablist = page.getByRole("tablist", { name: "Issue detail" });
    const tabs = tablist.getByRole("tab");
    await expect(viewTab(page, "Plan")).toBeVisible();
    await expect(tablist.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
    const tabNames = await tabs.allTextContents();
    const wholeInTablist = (tab: Locator) =>
      expect
        .poll(async () => {
          const [listBox, box, scrolls] = await Promise.all([
            tablist.boundingBox(),
            tab.boundingBox(),
            tablist.evaluate((node) => node.scrollWidth > node.clientWidth + 0.5),
          ]);
          const listLeft = listBox?.x ?? 0;
          const listRight = listLeft + (listBox?.width ?? 0);
          const left = box?.x ?? Number.NEGATIVE_INFINITY;
          const right = left + (box?.width ?? 0);
          return (
            !scrolls &&
            left >= listLeft - 0.5 &&
            right <= listRight + 0.5 &&
            (box?.height ?? Number.POSITIVE_INFINITY) <= 48
          );
        })
        .toBe(true);
    const viewport = page.viewportSize();
    await page.setViewportSize({ height: viewport?.height ?? 800, width: 390 });
    await expect(tabs).toHaveText(tabNames);
    const tops = await tabs.evaluateAll((nodes) =>
      nodes.map((node) => Math.round(node.getBoundingClientRect().top))
    );
    expect(new Set(tops).size).toBeGreaterThan(1);
    const conversationTab = page.getByRole("tab", { exact: true, name: "Conversation" });
    await expect(conversationTab).toHaveAttribute("aria-selected", "true");
    await wholeInTablist(conversationTab);
    await tabs.first().focus();
    for (const tab of (await tabs.all()).slice(1)) {
      await page.keyboard.press("ArrowRight");
      await expect(tab).toBeFocused();
      await wholeInTablist(tab);
      expect((await tab.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);
    }
    await page.keyboard.press("Home");
    const dashboardTab = page.getByRole("tab", { exact: true, name: "Dashboard" });
    await expect(dashboardTab).toBeFocused();
    await wholeInTablist(dashboardTab);
    expect((await dashboardTab.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);
    await page.keyboard.press("End");
    await expect(page.getByRole("tab", { exact: true, name: "Collaborators" })).toBeFocused();
    await page.setViewportSize({ height: viewport?.height ?? 800, width: viewport?.width ?? 1280 });
    await page.getByRole("button", { name: "Hide margin" }).click();
    await expect(page.getByTestId("margin-rail")).toBeVisible();
    const activityTab = page.getByRole("tab", { name: "Activity" });
    await activityTab.click();
    await expect(activityTab).toHaveAttribute("aria-selected", "true");
    await page.getByRole("button", { name: "Show margin" }).click();
    for (const tab of await tabs.all()) {
      await wholeInTablist(tab);
    }

    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    const added = rows.filter({ hasText: `added ${name}` });
    await expect(added).toHaveCount(1);
    await page.screenshot({ path: testInfo.outputPath("activity-added-artifact.png") });

    await createIssueArtifact(issue.key, {
      content: "# Draft\n\nRevised.\n",
      name,
      precondition: await documentBase(upload.artifact.id),
    });
    const saved = rows.filter({ hasText: `saved ${name} v2` });
    await expect(saved).toHaveCount(1);
    await expect(page.getByRole("tab", { exact: true, name: "Artifacts 2" })).toBeVisible();
    await expect(saved.getByRole("link", { name })).toHaveAttribute(
      "href",
      `/issues/${issue.key}/artifacts/${upload.artifact.slug}?v=2`
    );

    await page.getByRole("tab", { name: "Conversation" }).click();
    await expect(
      page.getByRole("list", { name: "Conversation turns" }).getByText(`added ${name}`)
    ).toHaveCount(0);
    await page.getByRole("tab", { name: "Activity" }).click();

    await added.getByRole("link", { name }).click();
    await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/${upload.artifact.slug}`);
    await expect(page.getByTestId("artifact-header")).toContainText(name);
  });
});

// SLOW(>=2s): an issue page loads, then the window is resized and the bar is drawn at its width.
test("a window the reader narrows moves a focused Upload into More and hands the focus to More", async ({
  page,
}) => {
  await createProject({ key: "WIDE", name: "Window narrowing" });
  const issue = await createIssue({ project: "WIDE", title: "An action the window moves" });
  await page.addInitScript(() => {
    localStorage.setItem("dispatch.issue.page:alice", "tabs");
    localStorage.setItem("dispatch.shell.sidebar:alice", "shown");
    localStorage.setItem("dispatch.shell.margin:alice", "shown");
    localStorage.setItem("dispatch.shell.margin-width:alice", "384");
  });
  await page.setViewportSize({ height: 900, width: 1600 });
  await page.goto(`/issues/${issue.key}/artifacts`);
  await expect(page.getByTestId("issue-header")).toContainText("An action the window moves");
  const row = page.locator('[data-control="control-row"]').filter({
    has: page.getByLabel("Filter artifacts", { exact: true }),
  });
  await expect(row).toHaveCount(1);
  const width = () => row.evaluate((element) => element.getBoundingClientRect().width);
  await expect.poll(width).toBeGreaterThanOrEqual(640);
  const upload = row.getByRole("button", { exact: true, name: "Upload" });
  const more = row.getByRole("button", { exact: true, name: "More" });
  await expect(upload).toBeVisible();
  await expect(more).toHaveCount(0);
  await upload.focus();
  await expect(upload).toBeFocused();

  await page.setViewportSize({ height: 900, width: 1280 });
  await expect.poll(width).toBeLessThan(640);
  await expect(upload).toHaveCount(0);
  await expect(more).toBeFocused();
});

// SLOW(>=2s): an issue page loads, then the window is resized and the bar is drawn at its width.
test("a window the reader widens takes More away and hands its focus, or the one in its open menu, to the first action it held", async ({
  page,
}) => {
  await createProject({ key: "WIDER", name: "Window widening" });
  const issue = await createIssue({ project: "WIDER", title: "A menu the window empties" });
  await page.addInitScript(() => {
    localStorage.setItem("dispatch.issue.page:alice", "tabs");
    localStorage.setItem("dispatch.shell.sidebar:alice", "shown");
    localStorage.setItem("dispatch.shell.margin:alice", "shown");
    localStorage.setItem("dispatch.shell.margin-width:alice", "384");
  });
  await page.setViewportSize({ height: 900, width: 1280 });
  await page.goto(`/issues/${issue.key}/artifacts`);
  const row = page.locator('[data-control="control-row"]').filter({
    has: page.getByLabel("Filter artifacts", { exact: true }),
  });
  const more = row.getByRole("button", { exact: true, name: "More" });
  const newDocument = row.getByRole("button", { exact: true, name: "New document" });
  await more.focus();
  await page.setViewportSize({ height: 900, width: 1600 });
  await expect(more).toHaveCount(0);
  await expect(newDocument).toBeFocused();

  await page.setViewportSize({ height: 900, width: 1280 });
  await expect(more).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(page.getByRole("menuitem", { name: "Upload" })).toBeFocused();
  await page.setViewportSize({ height: 900, width: 1600 });
  await expect(more).toHaveCount(0);
  await expect(newDocument).toBeFocused();
});

// SLOW(>=2s): it seeds an issue and loads its Artifacts tab.
test("Space held on New document in More writes no space in the title that the press opens @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "HELD", name: "A held key" });
  const issue = await createIssue({ project: "HELD", title: "A document to name" });
  await page.setViewportSize({ height: 900, width: 1280 });
  await page.goto(`/issues/${issue.key}/artifacts`);
  await page.getByRole("button", { exact: true, name: "More" }).click();
  await expect(page.getByRole("menuitem", { name: "New document" })).toBeFocused();
  const title = page
    .getByRole("form", { name: "New document" })
    .getByRole("textbox", { exact: true, name: "Title" });

  await page.keyboard.down("Space");
  await expect(title).toBeFocused();
  await page.keyboard.down("Space");
  await page.keyboard.down("Space");
  await page.keyboard.up("Space");
  await page.keyboard.type("Test plan");
  await expect(title).toHaveValue("Test plan");
});

// SLOW(>=2s): it seeds an issue with 30 documents and loads its Artifacts tab.
test("More opens on its last item with ArrowUp, Tab leaves it for the control after More, and the open menu stays in the window while the page scrolls More away @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "FAR", name: "A long list" });
  const issue = await createIssue({ project: "FAR", title: "Many documents" });
  for (let number = 1; number <= 30; number += 1) {
    await createIssueArtifact(issue.key, { content: "", name: `notes-${number}.md` });
  }
  await page.setViewportSize({ height: 600, width: 1280 });
  await page.goto(`/issues/${issue.key}/artifacts`);
  await expect(page.getByRole("link", { name: /notes-1\.md/ })).toBeAttached();
  const more = page.getByRole("button", { exact: true, name: "More" });
  const menu = page.getByRole("menu", { exact: true, name: "More" });
  const items = menu.getByRole("menuitem");
  await more.focus();
  await page.keyboard.press("Tab");
  const after = await page.evaluateHandle(() => document.activeElement);
  await page.keyboard.press("Shift+Tab");
  await expect(more, "SETUP: Shift+Tab comes back to More").toBeFocused();

  await page.keyboard.press("ArrowUp");
  await expect(items.last()).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(items.first()).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(menu).toHaveCount(0);
  await expect
    .poll(
      () => after.evaluate((control) => control === document.activeElement),
      "Tab in the menu goes to the control after More"
    )
    .toBe(true);

  await more.focus();
  await page.keyboard.press("ArrowDown");
  await expect(items.first()).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(menu).toHaveCount(0);
  await expect(more).toBeFocused();

  await more.click();
  await expect(items.first()).toBeFocused();
  const { x, y } = await menu.evaluate((element) => {
    const box = element.getBoundingClientRect();
    return { x: box.left - 40, y: box.bottom };
  });
  await page.mouse.move(x, y);
  await expect(async () => {
    await page.mouse.wheel(0, 600);
    await expect(more).not.toBeInViewport({ timeout: 1000 });
  }).toPass();
  await expect(menu).toBeInViewport({ ratio: 1 });
  await expect(items.first()).toBeFocused();

  const inView = page.getByRole("link", { name: /notes-\d+\.md/ }).and(page.locator(":visible"));
  const at = await inView.evaluateAll((links) => {
    const boxes = links.map((link) => link.getBoundingClientRect());
    return boxes.findIndex(({ bottom, top }) => top > 100 && bottom < window.innerHeight - 100);
  });
  expect(at, "SETUP: a document's link stands whole in the window").toBeGreaterThanOrEqual(0);
  const note = inView.nth(at);
  const name = await note.innerText();
  const address = await note.evaluate((link: HTMLAnchorElement) => link.href);
  await note.click();
  await expect(menu).toHaveCount(0);
  await expect(page, `the press opens ${name}, with More scrolled away`).toHaveURL(address);
});

// SLOW(>=2s): it seeds an issue with 30 documents and loads its Artifacts tab.
test("by touch, a swipe shuts a More that the page has scrolled away, gives it the focus, and leaves the page where the swipe took it", async ({
  browser,
}) => {
  await createProject({ key: "FAR", name: "A long list" });
  const issue = await createIssue({ project: "FAR", title: "Many documents" });
  for (let number = 1; number <= 30; number += 1) {
    await createIssueArtifact(issue.key, { content: "", name: `notes-${number}.md` });
  }
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 844, width: 390 },
  });
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/artifacts`);
    await expect(page.getByRole("link", { name: /notes-1\.md/ })).toBeAttached();
    const more = page.getByRole("button", { exact: true, name: "More" });
    const menu = page.getByRole("menu", { exact: true, name: "More" });
    await more.click();
    await expect(menu.getByRole("menuitem").first()).toBeFocused();
    await page.mouse.move(195, 700);
    await expect(async () => {
      await page.mouse.wheel(0, 900);
      await expect(more).not.toBeInViewport({ timeout: 1000 });
    }).toPass();
    const scrolled = () => page.evaluate(() => window.scrollY);
    const before = await settledValue("the page's place before the swipe", scrolled);

    await touchDrag(page, { x: 195, y: 700 }, { x: 195, y: 500 }, 0);
    await expect(menu).toHaveCount(0);
    await expect(more).toBeFocused();
    expect(await settledValue("the page's place after the swipe", scrolled)).toBeGreaterThan(
      before
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an issue and loads its Artifacts tab.
test("Upload pressed with Enter hands the focus to New document when a message queued in the press's frame takes Upload away @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "QUEUE", name: "Queued removal" });
  const issue = await createIssue({ project: "QUEUE", title: "An action a message takes away" });
  await page.setViewportSize({ height: 900, width: 1600 });
  await page.goto(`/issues/${issue.key}/artifacts`);
  const upload = page.getByRole("button", { exact: true, name: "Upload" });
  await expect(upload).toBeEnabled();
  await upload.evaluate((button, frameWait) => {
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => button.remove();
    let clicked = false;
    const queueInThePressFrame = () => {
      const pressedAt = performance.now();
      clicked = false;
      requestAnimationFrame(() => {
        if (clicked && performance.now() - pressedAt < frameWait) port2.postMessage(null);
      });
    };
    const noteClick = (event: Event) => {
      if (event.target instanceof HTMLInputElement) event.preventDefault();
      clicked = true;
    };
    window.addEventListener("keydown", queueInThePressFrame, true);
    window.addEventListener("click", noteClick, true);
  }, FRAME_WAIT_MS);

  await expect(async () => {
    await upload.focus();
    await page.keyboard.press("Enter");
    await expect(upload).toHaveCount(0, { timeout: 1000 });
  }).toPass();
  await expect(page.getByRole("button", { exact: true, name: "New document" })).toBeFocused();
});

test("the Artifacts badge counts the rows the tab lists, and a row's details are not truncated @phone", async ({
  page,
}) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({
    project: "OPS",
    spec: "# Spec\n\nThe issue's own document.\n",
    title: "Counted tab",
  });
  await createIssueArtifact(issue.key, { content: "# Audit\n\nOne more.\n", name: "audit.md" });

  await page.goto(`/issues/${issue.key}/artifacts`);
  const rows = page.locator("[data-testid^='artifact-']");
  await expect(rows).toHaveCount(2);
  await expect(page.getByRole("tab", { exact: true, name: "Artifacts 2" })).toBeVisible();

  for (const row of await rows.all()) {
    const details = row.locator("p").first();
    await expect(details).toContainText("Updated");
    expect(await details.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(
      true
    );
  }
});

// The row is a row of tabs, so a press on the open one changes nothing; the way back to the
// list is the document's own link, where a project document shows its project's.
test("from an open document, the All artifacts link leads back to the list by a press or Enter and Back opens the document again, while the open Artifacts tab, pressed, chosen with Enter or called by its keys, changes nothing", async ({
  page,
}) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({ project: "OPS", title: "Back to the list" });
  await createIssueArtifact(issue.key, {
    content: "# Audit\n\nThe audit's words.\n",
    name: "audit.md",
  });
  const list = `/issues/${issue.key}/artifacts`;
  const opened = `${list}/audit-md`;
  const row = page.getByTestId("artifact-audit-md");
  const artifacts = page.getByRole("tab", { name: /^Artifacts\b/ });
  const allArtifacts = page.getByRole("link", { exact: true, name: "All artifacts" });
  const theDocumentIsOpen = async () => {
    await expect(page).toHaveURL(opened);
    await expect(documentEditor(page)).toContainText("The audit's words.");
    await expect(artifacts).toHaveAttribute("aria-selected", "true");
  };

  await page.goto(list);
  await row.getByRole("link").first().click();
  await theDocumentIsOpen();
  await allArtifacts.click();
  await expect(page).toHaveURL(list);
  await expect(row).toBeVisible();
  await page.goBack();
  await theDocumentIsOpen();

  await allArtifacts.focus();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(list);
  await expect(row).toBeVisible();
  await page.goBack();
  await theDocumentIsOpen();

  const steps = await page.evaluate(() => history.length);
  await artifacts.click();
  await artifacts.focus();
  await page.keyboard.press("Enter");
  await focusThePage(page);
  await pressChord(page, "t", "a");
  await theDocumentIsOpen();
  expect(await page.evaluate(() => history.length)).toBe(steps);
});

test("a cold issue read lists no version of its artifacts, and an image address still draws", async ({
  page,
}) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({
    project: "OPS",
    spec: "# Spec\n\nThe visible issue body.\n",
    title: "Small first issue read",
  });
  const audit = await createIssueArtifact(issue.key, {
    content: "# Audit\n\nRevision 1.\n",
    name: "audit.md",
  });
  for (let version = 2; version <= 4; version++) {
    await createIssueArtifact(issue.key, {
      content: `# Audit\n\nRevision ${version}.\n`,
      name: "audit.md",
      precondition: await documentBase(audit.artifact.id),
    });
  }
  const image = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "diagram.png",
  });
  const isIssueRead = detailRead(issue.key);
  const traffic = watchApiRequests(page);
  const reads: Promise<{ path: string; bytes: number; status: number }>[] = [];
  const readAnswer = (response: Response) => {
    const { pathname, search } = new URL(response.url());
    if (response.request().method() === "GET" && /^\/(api|auth)\//u.test(pathname)) {
      reads.push(
        response.body().then((body) => ({
          path: pathname + search,
          bytes: body.length,
          status: response.status(),
        }))
      );
    }
  };
  page.on("response", readAnswer);
  const issueResponse = page.waitForResponse((response) => isIssueRead(new URL(response.url())));
  await page.goto(`/issues/${issue.key}/spec`);
  await expectQueriesSettled(page, traffic, async () => {
    await expect(documentEditor(page)).toContainText("The visible issue body.");
    await expect(page.getByRole("tab", { exact: true, name: "Artifacts 3" })).toBeVisible();
  });
  const answer = await issueResponse;
  const payload = await answer.json();
  page.off("response", readAnswer);
  const answers = await Promise.all(reads);
  console.log(
    JSON.stringify({
      issue_read: (await answer.body()).length,
      bytes: answers.reduce((sum, read) => sum + read.bytes, 0),
      requests: answers.length,
      reads: answers,
    })
  );
  await page.goto(`/issues/${issue.key}/artifacts/${image.artifact.slug}`);
  await expect(page.getByRole("img", { name: "diagram.png version 1" })).toBeVisible();
  expect(payload.artifacts.map((artifact: { name: string }) => artifact.name)).toEqual([
    "spec.md",
    "audit.md",
    "diagram.png",
  ]);
  for (const artifact of payload.artifacts) expect(artifact).not.toHaveProperty("versions");
  expect(payload.artifacts[1]).toMatchObject({ latest_version: 4, version_count: 4 });
});

test("an image read leaves a mounted Conversation draft intact", async ({ page }) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({ project: "OPS", spec: "# Spec\n", title: "Draft survives" });
  const { artifact } = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "diagram.png",
  });
  const path = `/issues/${issue.key}/artifacts/${artifact.slug}`;
  const release = Promise.withResolvers<void>();
  const requested = Promise.withResolvers<void>();
  await page.route(`**/api/v1${path}`, async (route) => {
    requested.resolve();
    await release.promise;
    await route.continue();
  });
  await page.goto(`/issues/${issue.key}/conversation`);
  await page.getByLabel("Comment", { exact: true }).fill("Draft still here");
  await page.getByRole("tab", { name: "Artifacts 2" }).click();
  await page.getByRole("link", { name: "diagram.png" }).click();
  try {
    await requested.promise;
    await expect(page.getByTestId("issue-header")).toBeVisible();
  } finally {
    release.resolve();
  }
  await expect(page.getByRole("img", { name: "diagram.png version 1" })).toBeVisible();
  await page.getByRole("tab", { name: "Conversation" }).click();
  await expect(page.getByLabel("Comment", { exact: true })).toHaveValue("Draft still here");
});

test("an existing image whose artifact read fails can be retried", async ({ page }) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({ project: "OPS", spec: "# Spec\n", title: "Retry image" });
  const { artifact } = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "diagram.png",
  });
  const path = `/issues/${issue.key}/artifacts/${artifact.slug}`;
  await page.route(`**/api/v1${path}`, (route) =>
    route.fulfill({ json: { error: "Could not read artifact" }, status: 500 })
  );
  await page.goto(path);
  await expect(page.getByText("Could not load this artifact.")).toBeVisible();
  await expect(page.getByText(/^No artifact /u)).toHaveCount(0);
  await page.unroute(`**/api/v1${path}`);
  await page
    .getByRole("tabpanel", { name: "Artifacts 2" })
    .getByRole("button", { name: "Retry" })
    .click();
  await expect(page.getByRole("img", { name: "diagram.png version 1" })).toBeVisible();
});

async function scrollToLastOption(options: Locator): Promise<void> {
  await options.evaluate((list) => {
    const panel = list.parentElement;
    if (panel === null) throw new Error("The option list has no scrolling panel.");
    panel.scrollTop = panel.scrollHeight;
  });
}

test("the Spec version picker fetches its history only on open and as it scrolls", async ({
  page,
}) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({
    project: "OPS",
    spec: "# Spec\n\nInitial approved text.\n",
    title: "A long document history",
  });
  const id = issue.primary_artifact_id;
  expect((await reviewArtifact(id, { state: "approved" })).version).toBe(1);
  // Naming the same text carries the approval forward. Change the text first
  // so version 1 remains the approved version beyond the first page.
  await editArtifact(
    id,
    { ops: [{ op: "replace", find: "Initial approved text.", with: "Revised draft text." }] },
    { as: "agent" }
  );
  for (let number = 3; number <= 53; number++) {
    const saved = await createNamedVersion(id, `Draft ${number}`);
    expect(saved.number).toBe(number);
  }

  const pages: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === `/api/v2/artifacts/${id}/versions`) {
      pages.push(url.searchParams.get("offset") ?? "0");
    }
  });
  const traffic = watchApiRequests(page);
  await page.goto(`/issues/${issue.key}/spec`);
  const picker = viewPanel(page, "Spec").getByLabel("Version", { exact: true });
  await expectQueriesSettled(page, traffic, () => expect(picker).toBeVisible());
  expect(pages).toEqual([]);
  const firstRead = page.waitForResponse(
    (response) => new URL(response.url()).pathname === `/api/v2/artifacts/${id}/versions`
  );
  await picker.click();
  const firstResponse = await firstRead;
  const first = await firstResponse.json();
  expect(firstResponse.ok()).toBe(true);
  expect(first).toMatchObject({ limit: 50, offset: 0, total: 53 });
  expect(first.items.map((item: { number: number }) => item.number)).toEqual(
    Array.from({ length: 50 }, (_, index) => 53 - index)
  );

  const options = page.getByRole("listbox", { name: "Version options" });
  await expect(options.getByRole("option", { name: "Version 4 — Draft 4" })).toBeVisible();
  await expect(options.getByRole("option", { name: "Version 1, Approved" })).toBeVisible();
  await expect(options.getByRole("option", { name: "Version 3 — Draft 3" })).toHaveCount(0);
  expect(pages).toEqual(["0"]);
  await scrollToLastOption(options);
  const older = options.getByRole("option", { name: "Version 3 — Draft 3" });
  await expect(older).toBeVisible();
  expect(pages).toEqual(["0", "50"]);
  await older.click();
  await expect(page).toHaveURL(/\?v=3$/u);
  await expect(viewPanel(page, "Spec")).toContainText("Revised draft text.");
  await expect(
    viewPanel(page, "Spec").getByRole("button", {
      name: "Version Version 3 — Draft 3",
    })
  ).toBeVisible();
});

test("a version that was sent back for changes is reached by scrolling past the newest 50", async ({
  page,
}) => {
  await createProject({ key: "OPS", name: "Ops" });
  const issue = await createIssue({
    project: "OPS",
    spec: "# Spec\n\nReviewed text.\n",
    title: "A document with an old review",
  });
  const id = issue.primary_artifact_id;
  const review = await reviewArtifact(id, {
    reason: "Name the rollback path.",
    state: "changes_requested",
  });
  expect(review.version).toBe(1);
  await editArtifact(
    id,
    { ops: [{ op: "replace", find: "Reviewed text.", with: "Revised text." }] },
    { as: "agent" }
  );
  for (let number = 3; number <= 52; number++) {
    expect((await createNamedVersion(id, `Draft ${number}`)).number).toBe(number);
  }

  await page.goto(`/issues/${issue.key}/spec`);
  await viewPanel(page, "Spec").getByLabel("Version", { exact: true }).click();
  const options = page.getByRole("listbox", { name: "Version options" });
  const reviewed = options.getByRole("option", { exact: true, name: "Version 1" });
  await expect(options.getByRole("option", { name: "Version 3 — Draft 3" })).toBeVisible();
  await expect(reviewed).toHaveCount(0);
  await scrollToLastOption(options);
  await reviewed.click();
  await expect(page).toHaveURL(/\?v=1$/u);
  await expect(viewPanel(page, "Spec")).toContainText("Reviewed text.");
});

test("an out-of-schema document names its repair and uploads replacement markdown", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Repair an unreadable document" });
  const upload = await createIssueArtifact(issue.key, {
    content: "before\n",
    name: "repair.md",
  });
  const corrupted = await postAsPage(
    page,
    `/api/v1/artifacts/${upload.artifact.id}/_test/outside-schema`
  );
  expect(corrupted.status()).toBe(204);

  await page.goto(`/issues/${issue.key}/artifacts/${upload.artifact.slug}`);
  await expect(page.getByText("A person decides whether to replace the document")).toBeVisible();
  await page.getByLabel("Upload artifact").setInputFiles({
    buffer: Buffer.from("repaired\n"),
    mimeType: "text/markdown",
    name: "repair (1).md",
  });
  await confirmUpload(page);
  await expect(documentEditor(page)).toContainText("repaired");
  expect((await getArtifactText(upload.artifact.id)).markdown).toBe("repaired\n");
});

test("an out-of-schema document does not reconnect from cached text", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Do not reconnect from stale text" });
  const upload = await createIssueArtifact(issue.key, {
    content: "before\n",
    name: "cached-repair.md",
  });
  const sockets = countDocumentSockets(page, upload.artifact.id);
  const row = page.getByTestId(`artifact-${upload.artifact.slug}`);
  const openDocument = () => row.getByRole("link", { name: "cached-repair.md" }).click();

  await page.goto(`/issues/${issue.key}`);
  await openArtifacts(page, false);
  await page.evaluate(() => Object.assign(window, { __e2eNavMarker: true }));
  await openDocument();
  await expect(documentEditor(page)).toContainText("before");
  await expect.poll(sockets).toBe(1);

  await page.goBack();
  await expect(row).toBeVisible();
  const corrupted = await postAsPage(
    page,
    `/api/v1/artifacts/${upload.artifact.id}/_test/outside-schema`
  );
  expect(corrupted.status()).toBe(204);
  await openDocument();

  await expect(page.getByText("A person decides whether to replace the document")).toBeVisible();
  await expect(documentEditor(page)).toBeHidden();
  expect(await page.evaluate(() => "__e2eNavMarker" in window)).toBe(true);
  expect(sockets()).toBe(1);
});

test("a mounted editor does not reconnect into a document made unreadable while its socket was down", async ({
  page,
}) => {
  const sockets = countDocumentSockets(page);
  const transport = await documentTransport(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "No reconnect into an unreadable room",
  });
  const upload = await createIssueArtifact(issue.key, {
    content: "before\n",
    name: "reconnect-repair.md",
  });

  await page.clock.install();
  await page.goto(`/issues/${issue.key}/artifacts/${upload.artifact.slug}`);
  await expect(documentEditor(page)).toContainText("before");
  await expect.poll(sockets).toBe(1);

  transport.hold();
  await transport.sever();
  const corrupted = await postAsPage(
    page,
    `/api/v1/artifacts/${upload.artifact.id}/_test/outside-schema`
  );
  expect(corrupted.status()).toBe(204);
  await transport.release();
  await page.clock.fastForward(RECONNECT_SPREAD_MS);

  await expect(page.getByText("A person decides whether to replace the document")).toBeVisible();
  await expect(documentEditor(page)).toBeHidden();
  const text = await page.request.get(`/api/v1/artifacts/${upload.artifact.id}/text`);
  expect(text.status()).toBe(409);
  await expect(text.text()).resolves.toContain(`"code":"DOC_SCHEMA"`);
  expect(sockets()).toBe(2);
});

test("an edit typed while the socket was down survives a text refetch the server answers 503", async ({
  page,
}) => {
  const transport = await documentTransport(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keep an offline edit" });
  const upload = await createIssueArtifact(issue.key, {
    content: "before\n",
    name: "offline-edit.md",
  });

  await page.clock.install();
  await page.goto(`/issues/${issue.key}/artifacts/${upload.artifact.slug}`);
  await expect(documentEditor(page)).toContainText("before");

  transport.hold();
  await transport.sever();
  await typeAtEnd(page, "offline edit");
  let refused = 0;
  const textRoute = `**/api/v1/artifacts/${upload.artifact.id}/text`;
  await page.route(textRoute, async (route) => {
    refused += 1;
    await route.fulfill({
      body: JSON.stringify({
        code: "DOC_SERVICE_UNAVAILABLE",
        error: "document service is unavailable",
      }),
      contentType: "application/json",
      status: 503,
    });
  });
  await createComment(issue.key, {
    anchor: { artifact: upload.artifact.slug, quote: "before" },
    body: "On the text.",
  });
  await expect
    .poll(
      async () => {
        await page.clock.runFor(QUERY_RETRY_DELAY_MS + 50);
        return refused;
      },
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBeGreaterThanOrEqual(3);
  await sleep(250);
  await expect(documentEditor(page)).toBeVisible();
  await expect(documentEditor(page)).toContainText("offline edit");
  await expect(page.getByRole("button", { name: "Rebuild this document" })).toHaveCount(0);
  await expect(page.getByText("This document could not load")).toHaveCount(0);

  await page.unroute(textRoute);
  await transport.release();
  await page.clock.fastForward(RECONNECT_SPREAD_MS);
  await expect
    .poll(async () => (await getArtifactText(upload.artifact.id)).markdown)
    .toBe("before\n\noffline edit\n");
  await expect(documentEditor(page)).toContainText("offline edit");
});

test("a live document refuses a rebuild", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Refuse live rebuild" });
  const upload = await createIssueArtifact(issue.key, {
    content: "before\n",
    name: "live-rebuild.md",
  });

  await page.goto(`/issues/${issue.key}/artifacts/${upload.artifact.slug}`);
  await expect(documentEditor(page)).toContainText("before");
  const rebuilt = await postAsPage(page, `/api/v2/artifacts/${upload.artifact.id}/rebuilds`, {});
  expect(rebuilt.status()).toBe(409);
  await expect(rebuilt.text()).resolves.toContain(`"code":"DOCUMENT_LIVE"`);
  await expect(documentEditor(page)).toContainText("before");
});
