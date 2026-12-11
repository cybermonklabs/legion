import { expect, type Page } from "@playwright/test";
import { DOCUMENT_PAGE_SIZE } from "../fixtures/redesign/documents";
import {
  holdRequest,
  openActualDocument,
  openView,
  press,
  recordInput,
  requireCapability,
  root,
  viewPath,
} from "./page";
import type { Scenario, ScenarioCase, ScenarioFixture, ScenarioSource } from "./scenario-types";

interface FolderRead {
  id: string;
  name: string;
  parent_id: string | null;
}

interface PlacementRead {
  artifact_id: string;
  folder_id: string | null;
}

async function listFolders(source: ScenarioSource, key: string): Promise<FolderRead[]> {
  const answer = await source.request<FolderRead[] | { folders: FolderRead[] }>(
    "GET",
    `/api/v2/issues/${key}/folders`
  );
  return Array.isArray(answer) ? answer : answer.folders;
}

async function folderOfArtifact(
  source: ScenarioSource,
  artifactId: string
): Promise<string | null> {
  const answer = await source.request<PlacementRead>(
    "GET",
    `/api/v2/artifacts/${artifactId}/folder`
  );
  return answer.folder_id ?? null;
}

function folderRow(page: Page, name: string) {
  return root(page)
    .locator("[data-folder-row], [data-document-row]")
    .filter({ hasText: name })
    .first();
}

async function createFolderThroughUI(
  page: Page,
  source: ScenarioSource,
  name: string
): Promise<void> {
  const control = root(page).getByRole("button", { name: /New folder|Create folder/i });
  await expect(control).toBeVisible();
  await press(source, control);
  const input = root(page)
    .getByRole("textbox", { name: /folder name|name/i })
    .last();
  await input.fill(name);
  await press(
    source,
    root(page)
      .getByRole("button", { name: /Create|Save/i })
      .last()
  );
}

async function createFolderViaApi(
  source: ScenarioSource,
  key: string,
  name: string,
  parentId?: string
): Promise<FolderRead> {
  const answer = await source.request<FolderRead | { folder: FolderRead }>(
    "POST",
    `/api/v2/issues/${key}/folders`,
    parentId === undefined ? { name } : { name, parent_id: parentId }
  );
  return "folder" in answer ? answer.folder : answer;
}

async function expectDocumentOpen(page: Page, fixture: ScenarioFixture): Promise<void> {
  await expect(page.locator('[contenteditable="true"]')).toHaveCount(1);
  await expect(root(page).locator("[data-node-editor]")).toHaveCount(0);
  await expect(page.getByText(fixture.resource.name, { exact: false }).first()).toBeVisible();
}

export const dv01: Scenario = async (page, source) => {
  const fixture = await source.load("documents");
  const docs = fixture.documents;
  if (docs === undefined) throw new Error("documents fixture has no resource collection");
  expect(docs.total).toBeGreaterThanOrEqual(704);
  await openView(page, fixture, "documents");
  await recordInput(page, source);
  const entries = root(page).locator("[data-document-row]");
  await expect(entries, "Documents shows 20 resources on the first page").toHaveCount(
    DOCUMENT_PAGE_SIZE
  );
  const firstEntry = entries.first();
  await expect(
    firstEntry.locator("time").first(),
    "resource row carries last change time"
  ).toBeVisible();
  await expect(
    firstEntry.getByRole("link").first(),
    "resource row carries stable link"
  ).toHaveAttribute("href", /.+/);
  const remainder = docs.total - DOCUMENT_PAGE_SIZE;
  const more = root(page).getByRole("button", {
    name: new RegExp(`(?:next 20|20 more|more).*${remainder}`, "i"),
  });
  await expect(more, "pager names the exact remainder past 20").toHaveCount(1);
  await press(source, more);
  await expect(entries).toHaveCount(DOCUMENT_PAGE_SIZE * 2);
};

export const dv02: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  await openView(page, fixture, "documents");
  if (fixture.mode === "document") {
    for (const name of ["spec", "plan.md", "verification.md"]) {
      await expect(
        root(page)
          .getByRole("link", { name: new RegExp(name, "i") })
          .first(),
        `unconverted document-mode issue lists ${name} as an actual document`
      ).toBeVisible();
    }
  } else {
    await expect(
      root(page).locator('[data-document-row][data-query-view="true"]'),
      "converted node-mode issue keeps query views distinct from actual documents"
    ).toHaveCount(0);
    await expect(
      root(page).getByRole("link", { name: fixture.resource.name, exact: true })
    ).toHaveCount(1);
  }
};

export const dv03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openActualDocument(page, source, fixture);
  await expectDocumentOpen(page, fixture);
  await expect(
    page.getByRole("button", { name: /version|history/i }).first(),
    "opened document keeps version controls"
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: /comments/i })
      .or(page.locator("[data-document-comments]"))
      .first(),
    "opened document keeps comments surface"
  ).toBeVisible();
};

export const dv04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openActualDocument(page, source, fixture);
  const directUrl = page.url();
  const back = root(page)
    .getByRole("button", { name: /back|documents/i })
    .or(root(page).getByRole("link", { name: /back|all documents/i }))
    .first();
  await expect(back, "opened document offers a way back to the list").toBeVisible();
  await press(source, back);
  await expect(
    root(page).getByRole("link", { name: fixture.resource.name, exact: true }),
    "way back returns to the Documents list at the same place"
  ).toBeVisible();
  await page.goto(directUrl);
  await expectDocumentOpen(page, fixture);
};

export const dv05: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  await recordInput(page, source);
  await createFolderThroughUI(page, source, "Amber folder");
  await expect
    .poll(async () =>
      (await listFolders(source, fixture.key)).some((f) => f.name === "Amber folder")
    )
    .toBe(true);
  await createFolderThroughUI(page, source, "Birch folder");
  await expect
    .poll(async () =>
      (await listFolders(source, fixture.key)).some((f) => f.name === "Birch folder")
    )
    .toBe(true);

  // Rename Amber folder -> Cedar folder.
  const amber = folderRow(page, "Amber folder");
  await press(source, amber.getByRole("button", { name: /Rename/i }));
  const renameInput = root(page).getByRole("textbox", { name: /name/i }).last();
  await renameInput.fill("Cedar folder");
  await press(
    source,
    root(page)
      .getByRole("button", { name: /Save|Rename/i })
      .last()
  );
  await expect
    .poll(async () =>
      (await listFolders(source, fixture.key)).some((f) => f.name === "Cedar folder")
    )
    .toBe(true);

  // Move Birch folder inside Cedar folder (nested folders).
  const birch = folderRow(page, "Birch folder");
  await press(source, birch.getByRole("button", { name: /Move/i }));
  await press(
    source,
    page
      .getByRole("menuitem", { name: "Cedar folder", exact: true })
      .or(page.getByRole("option", { name: "Cedar folder", exact: true }))
  );
  await expect
    .poll(async () => {
      const folders = await listFolders(source, fixture.key);
      const cedar = folders.find((f) => f.name === "Cedar folder");
      const moved = folders.find((f) => f.name === "Birch folder");
      return cedar !== undefined && moved?.parent_id === cedar.id;
    })
    .toBe(true);

  await page.reload();
  await expect(folderRow(page, "Cedar folder")).toBeVisible();
};

export const dv05WritePending: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const created = await createFolderViaApi(source, fixture.key, "Alder pending");
  await page.reload();
  const held = await holdRequest(page, new RegExp(`/api/v2/folders/${created.id}$`), "PATCH");
  try {
    const target = folderRow(page, "Alder pending");
    await press(source, target.getByRole("button", { name: /Rename/i }));
    const input = root(page).getByRole("textbox", { name: /name/i }).last();
    await input.fill("Aspen renamed");
    const confirm = root(page)
      .getByRole("button", { name: /Save|Rename/i })
      .last();
    await press(source, confirm);
    await held.arrived;
    await expect(
      folderRow(page, "Alder pending"),
      "prior folder name stays while folder write answer is held"
    ).toBeVisible();
    await expect(
      confirm.or(target.locator('[aria-busy="true"], [data-pending="true"]')).first(),
      "folder control shows pending state while held"
    ).toBeVisible();
    held.release();
  } finally {
    await held.dispose();
  }
};

export const dv05WriteSuccess: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const created = await createFolderViaApi(source, fixture.key, "Alder before");
  await page.reload();
  const held = await holdRequest(page, new RegExp(`/api/v2/folders/${created.id}$`), "PATCH");
  try {
    await press(source, folderRow(page, "Alder before").getByRole("button", { name: /Rename/i }));
    await root(page).getByRole("textbox", { name: /name/i }).last().fill("Aspen after");
    await press(
      source,
      root(page)
        .getByRole("button", { name: /Save|Rename/i })
        .last()
    );
    await held.arrived;
    await expect(folderRow(page, "Aspen after")).toHaveCount(0);
    held.release();
    await expect(
      folderRow(page, "Aspen after"),
      "re-read updates list after server answer"
    ).toBeVisible();
  } finally {
    await held.dispose();
  }
  await expect
    .poll(
      async () => (await listFolders(source, fixture.key)).find((f) => f.id === created.id)?.name
    )
    .toBe("Aspen after");
  await page.reload();
  await expect(folderRow(page, "Aspen after")).toBeVisible();
};

export const dv06: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const before = await source.request<{ ref_key: string; versions: { number: number }[] }>(
    "GET",
    `/api/v1/artifacts/${fixture.resource.id}`
  );
  const first = await createFolderViaApi(source, fixture.key, "Folder one");
  const second = await createFolderViaApi(source, fixture.key, "Folder two");
  await source.request("PUT", `/api/v2/artifacts/${fixture.resource.id}/folder`, {
    folder_id: first.id,
  });
  await page.reload();
  await press(source, folderRow(page, "Folder one"));
  const docRow = root(page)
    .locator("[data-document-row]")
    .filter({ hasText: fixture.resource.name });
  await press(source, docRow.getByRole("button", { name: /Move/i }));
  await press(
    source,
    page
      .getByRole("menuitem", { name: "Folder two", exact: true })
      .or(page.getByRole("option", { name: "Folder two", exact: true }))
  );
  await expect.poll(() => folderOfArtifact(source, fixture.resource.id)).toBe(second.id);
  const after = await source.request<{ ref_key: string; versions: { number: number }[] }>(
    "GET",
    `/api/v1/artifacts/${fixture.resource.id}`
  );
  expect(after.ref_key, "moved document keeps its address").toBe(before.ref_key);
  expect(after.versions, "moved document keeps its versions").toEqual(before.versions);
};

export const dv07: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const parent = await createFolderViaApi(source, fixture.key, "Parent folder");
  const doomed = await createFolderViaApi(source, fixture.key, "Middle folder", parent.id);
  const child = await createFolderViaApi(source, fixture.key, "Nested folder", doomed.id);
  const grand = await createFolderViaApi(source, fixture.key, "Deep folder", child.id);
  await source.request("PUT", `/api/v2/artifacts/${fixture.resource.id}/folder`, {
    folder_id: doomed.id,
  });
  await page.reload();
  await press(source, folderRow(page, "Parent folder"));
  await press(source, folderRow(page, "Middle folder").getByRole("button", { name: /Delete/i }));
  await press(source, page.getByRole("button", { name: /Confirm|Delete/i }).last());
  await expect
    .poll(async () => {
      const folders = await listFolders(source, fixture.key);
      return !folders.some((f) => f.id === doomed.id);
    })
    .toBe(true);
  const folders = await listFolders(source, fixture.key);
  expect(
    folders.find((f) => f.id === child.id)?.parent_id,
    "direct child folder moves to parent"
  ).toBe(parent.id);
  expect(folders.find((f) => f.id === grand.id)?.parent_id, "deeper folder keeps its parent").toBe(
    child.id
  );
  expect(
    await folderOfArtifact(source, fixture.resource.id),
    "direct child document moves to parent without deletion"
  ).toBe(parent.id);
};

export const dv07WritePending: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const doomed = await createFolderViaApi(source, fixture.key, "Delete pending folder");
  await page.reload();
  const held = await holdRequest(page, new RegExp(`/api/v2/folders/${doomed.id}$`), "DELETE");
  try {
    await press(
      source,
      folderRow(page, "Delete pending folder").getByRole("button", { name: /Delete/i })
    );
    const confirm = page.getByRole("button", { name: /Confirm|Delete/i }).last();
    await press(source, confirm);
    await held.arrived;
    await expect(
      folderRow(page, "Delete pending folder"),
      "folder keeps prior placement while delete answer is held"
    ).toBeVisible();
    await expect(
      confirm.or(root(page).locator('[aria-busy="true"], [data-pending="true"]')).first()
    ).toBeVisible();
    held.release();
  } finally {
    await held.dispose();
  }
};

export const dv07WriteSuccess: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const doomed = await createFolderViaApi(source, fixture.key, "Delete success folder");
  await source.request("PUT", `/api/v2/artifacts/${fixture.resource.id}/folder`, {
    folder_id: doomed.id,
  });
  await page.reload();
  const held = await holdRequest(page, new RegExp(`/api/v2/folders/${doomed.id}$`), "DELETE");
  try {
    await press(
      source,
      folderRow(page, "Delete success folder").getByRole("button", { name: /Delete/i })
    );
    await press(source, page.getByRole("button", { name: /Confirm|Delete/i }).last());
    await held.arrived;
    await expect(folderRow(page, "Delete success folder")).toBeVisible();
    held.release();
    await expect(folderRow(page, "Delete success folder")).toHaveCount(0);
  } finally {
    await held.dispose();
  }
  expect(await folderOfArtifact(source, fixture.resource.id)).toBeNull();
  await page.reload();
  await expect(folderRow(page, "Delete success folder")).toHaveCount(0);
  await expect(
    root(page).getByRole("link", { name: fixture.resource.name, exact: true })
  ).toBeVisible();
};

export const dv08: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const reader = await page.context().newPage();
  try {
    await reader.goto(viewPath(fixture.key, "documents"));
    await expect(root(reader)).toHaveCount(1);
    const created = await createFolderViaApi(source, fixture.key, "Live event folder");
    await expect(
      folderRow(reader, "Live event folder"),
      "create arrives live with no reload"
    ).toBeVisible();
    await source.request("PATCH", `/api/v2/folders/${created.id}`, { name: "Live renamed folder" });
    await expect(
      folderRow(reader, "Live renamed folder"),
      "rename arrives live with no reload"
    ).toBeVisible();
    await source.request("DELETE", `/api/v2/folders/${created.id}`);
    await expect(
      folderRow(reader, "Live renamed folder"),
      "delete arrives live with no reload"
    ).toHaveCount(0);
  } finally {
    await reader.close();
  }
};

export const dv08LiveEvent: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const reader = await page.context().newPage();
  try {
    await reader.goto(viewPath(fixture.key, "documents"));
    await expect(root(reader)).toHaveCount(1);
    let reloaded = false;
    reader.on("framenavigated", () => {
      reloaded = true;
    });
    await createFolderViaApi(source, fixture.key, "Second reader live folder");
    await expect(folderRow(reader, "Second reader live folder")).toBeVisible();
    expect(reloaded, "second reader updates from the folder event with no reload").toBe(false);
  } finally {
    await reader.close();
  }
};

export const dv09: Scenario = async (page, source) => {
  await requireCapability(page, source, 3);
  const fixture = await source.load("native");
  expect(fixture.mode).toBe("node");
  const writes: string[] = [];
  page.on("request", (request) => {
    if (
      !["GET", "HEAD"].includes(request.method()) &&
      /\/folders?(\/|$)/.test(new URL(request.url()).pathname)
    ) {
      writes.push(`${request.method()} ${request.url()}`);
    }
  });
  await openView(page, fixture, "documents");
  for (const label of ["New folder", "Create folder", "Rename", "Move", "Delete"]) {
    await expect(
      root(page)
        .getByRole("button", { name: new RegExp(label, "i") })
        .and(page.locator(':not([aria-disabled="true"]):not(:disabled)')),
      `node-mode folder control ${label} stays absent or disabled before node-mode binding readiness`
    ).toHaveCount(0);
  }
  expect(writes).toEqual([]);
};

export const dv10: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("address");
  const boundary = fixture.boundary;
  if (boundary === undefined) throw new Error("address fixture has no boundary artifacts");
  await openView(page, fixture, "documents");
  const folder = await createFolderViaApi(source, fixture.key, "Bound target folder");
  const beforeEvents = await source.request<{ events?: unknown[] } | unknown[]>(
    "GET",
    `/api/v1/issues/${fixture.key}/events`
  );
  const beforePlacement = await folderOfArtifact(source, boundary.over);
  const response = await page.request.put(`/api/v2/artifacts/${boundary.over}/folder`, {
    data: { folder_id: folder.id },
    headers: { Origin: new URL(page.url()).origin },
  });
  expect(response.status(), "server refuses move past 1,024-byte address bound").toBe(400);
  const body = await response.text();
  expect(body).toContain("INVALID_FOLDER");
  expect(body).toContain("1024");
  expect(await folderOfArtifact(source, boundary.over)).toBe(beforePlacement);
  expect(await source.request("GET", `/api/v1/issues/${fixture.key}/events`)).toEqual(beforeEvents);
};

export const dv10WriteRefused: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("address");
  const boundary = fixture.boundary;
  if (boundary === undefined) throw new Error("address fixture has no boundary artifacts");
  await openView(page, fixture, "documents");
  await createFolderViaApi(source, fixture.key, "Refusal target folder");
  await page.reload();
  const beforeEvents = await source.request("GET", `/api/v1/issues/${fixture.key}/events`);
  const beforePlacement = await folderOfArtifact(source, boundary.over);
  const held = await holdRequest(
    page,
    new RegExp(`/api/v2/artifacts/${boundary.over}/folder$`),
    "PUT"
  );
  try {
    const docRow = root(page).locator(`[data-document-id=${JSON.stringify(boundary.over)}]`);
    await press(source, docRow.getByRole("button", { name: /Move/i }));
    await press(
      source,
      page
        .getByRole("menuitem", { name: "Refusal target folder", exact: true })
        .or(page.getByRole("option", { name: "Refusal target folder", exact: true }))
    );
    await held.arrived;
    held.release();
    const alert = root(page)
      .locator('[role="alert"], [role="status"]')
      .filter({ hasText: /1,?024/ });
    await expect(alert, "server refusal names the 1,024 bound and the document").toBeVisible();
  } finally {
    await held.dispose();
  }
  expect(await folderOfArtifact(source, boundary.over)).toBe(beforePlacement);
  expect(await source.request("GET", `/api/v1/issues/${fixture.key}/events`)).toEqual(beforeEvents);
};

export const dv11: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "documents");
  const firstBytes = "Amber immutable version one bytes.\n";
  const secondBytes = "Birch second version bytes.\n";
  const created = await source.request<{ artifact: { id: string } }>(
    "POST",
    `/api/v1/issues/${fixture.key}/artifacts`,
    { content: firstBytes, name: "byte-check.md" }
  );
  const artifactId = created.artifact.id;
  await source.request("POST", `/api/v1/artifacts/${artifactId}/edits`, {
    ops: [{ find: firstBytes.trim(), op: "replace", with: secondBytes.trim() }],
  });
  await page.reload();
  await expect(root(page).getByRole("link", { name: "byte-check.md", exact: true })).toBeVisible();
  const v1 = await page.request.get(`/api/v1/artifacts/${artifactId}/versions/1`);
  const v2 = await page.request.get(`/api/v1/artifacts/${artifactId}/versions/2`);
  expect(v1.ok() && v2.ok()).toBe(true);
  expect(await v1.text(), "version 1 bytes remain unchanged after version 2").toContain(
    firstBytes.trim()
  );
  expect(await v2.text(), "version 2 download matches stored version 2").toContain(
    secondBytes.trim()
  );
};

/** Non-browser merge audit record check: fails unless manifest supplies real owner-ready & merger-verified head evidence. */
export const dv12: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  const audit = fixture.folderAudit;
  expect(
    audit,
    "DV-12 merge audit requires explicit owner-ready and merger-compared head records, never a faked pass"
  ).toBeDefined();
  if (audit === undefined) throw new Error("missing folderAudit record");
  expect(audit.readyRecord.trim().length).toBeGreaterThan(0);
  expect(audit.comparisonRecord.trim().length).toBeGreaterThan(0);
  expect(audit.readyHead, "owner ready names exact merging head").toBe(audit.mergingHead);
  expect(audit.comparedHead, "merger repeated comparison on exact head before enqueue").toBe(
    audit.mergingHead
  );
  expect(Date.parse(audit.readyAt), "ready answer comes after latest push").toBeGreaterThanOrEqual(
    Date.parse(audit.lastPushAt)
  );
  expect(Date.parse(audit.comparedAt)).toBeGreaterThanOrEqual(Date.parse(audit.readyAt));
  expect(Date.parse(audit.enqueuedAt)).toBeGreaterThanOrEqual(Date.parse(audit.comparedAt));
  await source.record("dv-12-merge-audit", audit);
};

/** Non-browser use-order record check: parent's largest-issue folder prototype use precedes owner's. */
export const dv13: Scenario = async (page, source) => {
  await requireCapability(page, source, 14);
  const fixture = await source.load("ordinary");
  const use = fixture.folderUse;
  expect(
    use,
    "DV-13 requires explicit parent and owner use records on the largest-issue folder prototype"
  ).toBeDefined();
  if (use === undefined) throw new Error("missing folderUse record");
  expect(use.parentRecord.trim().length).toBeGreaterThan(0);
  expect(use.ownerRecord.trim().length).toBeGreaterThan(0);
  expect(
    use.resources,
    "largest-issue prototype covers at least 704 resources"
  ).toBeGreaterThanOrEqual(704);
  expect(
    Date.parse(use.parentUsedAt),
    "parent use record strictly precedes owner use record"
  ).toBeLessThan(Date.parse(use.ownerUsedAt));
  await source.record("dv-13-folder-use", use);
};

export const documentCases: readonly ScenarioCase[] = [
  { id: "DV-01", run: dv01, base: "fails on 20-resource paging with exact remainder" },
  { id: "DV-02", run: dv02, base: "fails on redesigned Documents listing actual documents" },
  {
    id: "DV-03",
    run: dv03,
    base: "fails on opening actual document in main column with versions and comments",
  },
  { id: "DV-04", run: dv04, base: "fails on returning to Documents list and direct document link" },
  { id: "DV-05", run: dv05, base: "pending capability row 14" },
  {
    id: "DV-05",
    state: "folder/write-pending",
    run: dv05WritePending,
    base: "pending capability row 14",
  },
  {
    id: "DV-05",
    state: "folder/write-success",
    run: dv05WriteSuccess,
    base: "pending capability row 14",
  },
  { id: "DV-06", run: dv06, base: "pending capability row 14" },
  { id: "DV-07", run: dv07, base: "pending capability row 14" },
  {
    id: "DV-07",
    state: "folder/write-pending",
    run: dv07WritePending,
    base: "pending capability row 14",
  },
  {
    id: "DV-07",
    state: "folder/write-success",
    run: dv07WriteSuccess,
    base: "pending capability row 14",
  },
  { id: "DV-08", run: dv08, base: "pending capability row 14" },
  {
    id: "DV-08",
    state: "folder/live-event",
    run: dv08LiveEvent,
    base: "pending capability row 14",
  },
  { id: "DV-09", run: dv09, base: "pending capability row 3" },
  { id: "DV-10", run: dv10, base: "pending capability row 14" },
  {
    id: "DV-10",
    state: "folder/write-refused",
    run: dv10WriteRefused,
    base: "pending capability row 14",
  },
  {
    id: "DV-11",
    run: dv11,
    base: "fails on redesigned Documents upload/create and version byte verification",
  },
  {
    id: "DV-12",
    run: dv12,
    base: "pending capability row 14 (non-browser merge audit record check)",
  },
  {
    id: "DV-13",
    run: dv13,
    base: "pending capability row 14 (non-browser parent-before-owner use record)",
  },
];
