/** @stack real folders of an issue's documents are stored, moved and removed by the server, and its live events reach a second reader */
import type { Locator, Page, TestInfo } from "@playwright/test";
import { createIssue, createIssueArtifact, createProject, listIssueArtifacts } from "./api";
import { barAction, rowMenuItem } from "./filters";
import { expect, test } from "./test";
import { asUser } from "./users";

const DOCUMENTS = ["interview-alice.md", "interview-bob.md", "rollout-plan.md"] as const;

function isPhone(testInfo: TestInfo): boolean {
  return testInfo.project.name === "iphone";
}

async function press(control: Locator, phone: boolean): Promise<void> {
  if (phone) await control.tap();
  else await control.click();
}

function foldOf(page: Page, name: string): Locator {
  return page.locator("[data-folder-fold]", { hasText: new RegExp(`^${name}`) });
}

async function folderRow(page: Page, name: string): Promise<Locator> {
  const fold = foldOf(page, name);
  await expect(fold).toBeVisible();
  return page.getByTestId(`folder-${await fold.getAttribute("data-folder-fold")}`);
}

function documentRow(page: Page, slug: string): Locator {
  return page.getByTestId(`artifact-${slug}`);
}

function rowItem(row: Locator, name: string, phone: boolean): Promise<Locator> {
  return rowMenuItem(row, name, (control) => press(control, phone));
}

async function expectOneLine(row: Locator, name: string): Promise<void> {
  const menu = await row.getByRole("button", { exact: true, name: "More actions" }).boundingBox();
  const link = await row.getByRole("link", { exact: true, name }).boundingBox();
  expect(menu, "the row's menu is drawn").not.toBeNull();
  expect(link, "the row's name is drawn").not.toBeNull();
  expect(menu?.y ?? 0, "the row's menu stands on the name's line").toBeLessThan(
    (link?.y ?? 0) + (link?.height ?? 0)
  );
}

async function newFolder(page: Page, name: string, phone: boolean): Promise<void> {
  await press(await barAction(page, "New folder"), phone);
  const box = page.getByRole("textbox", { name: "Folder name" });
  await expect(box).toBeFocused();
  await box.fill(name);
  await box.press("Enter");
  await expect(foldOf(page, name)).toBeVisible();
}

async function moveInto(
  page: Page,
  opener: Locator,
  destination: string,
  phone: boolean
): Promise<void> {
  await press(opener, phone);
  const chooser = page.getByRole("dialog", { name: /^Move / });
  await expect(chooser).toBeVisible();
  await press(chooser.getByRole("radio", { exact: true, name: destination }), phone);
  await press(chooser.getByRole("button", { exact: true, name: "Move" }), phone);
  await expect(chooser).toBeHidden();
}

async function dragInto(page: Page, grip: Locator, folder: Locator): Promise<void> {
  const from = await grip.boundingBox();
  expect(from, "the grip is drawn").not.toBeNull();
  await page.mouse.move((from?.x ?? 0) + 4, (from?.y ?? 0) + 4);
  await page.mouse.down();
  await page.mouse.move((from?.x ?? 0) + 24, (from?.y ?? 0) + 24, { steps: 4 });
  const target = folder.locator("[data-folder-target]").first();
  await expect(target).toBeVisible();
  const to = await target.boundingBox();
  await page.mouse.move((to?.x ?? 0) + 12, (to?.y ?? 0) + 12, { steps: 6 });
  await page.mouse.up();
}

// SLOW(>=2s): two signed-in readers, three seeded documents, and a dozen folder writes that the second reader reads live.
test("a reader files documents and a folder into folders that a second reader sees live, and a deleted folder hands its documents up with their addresses and versions @phone", async ({
  browser,
}, testInfo) => {
  const phone = isPhone(testInfo);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Keep the research.",
    title: "Research folders",
  });
  const made = await Promise.all(
    DOCUMENTS.map(
      async (name) =>
        (await createIssueArtifact(issue.key, { content: `# ${name}\n`, name })).artifact
    )
  );
  const [alice, bob] = made;
  const slugOf = (index: number) => made[index]?.slug ?? "";
  const versionsBefore = new Map(
    (await listIssueArtifacts(issue.key)).map((artifact) => [
      artifact.id,
      artifact.versions?.length,
    ])
  );
  const list = `/issues/${issue.key}/artifacts`;
  const viewport = phone ? {} : { viewport: { height: 900, width: 1440 } };
  const first = await asUser(browser, "alice", viewport);
  const second = await asUser(browser, "bob", viewport);
  try {
    const page = await first.newPage();
    const other = await second.newPage();
    await page.goto(list);
    await other.goto(list);
    await expect(documentRow(page, slugOf(0))).toBeVisible();
    await expect(documentRow(other, slugOf(0))).toBeVisible();

    await newFolder(page, "Research", phone);
    await expect(foldOf(other, "Research")).toBeVisible();

    await press(page.getByRole("checkbox", { name: `Select ${alice?.name}` }), phone);
    await press(page.getByRole("checkbox", { name: `Select ${bob?.name}` }), phone);
    const bar = page.getByRole("toolbar", { name: "Selected documents and folders" });
    await expect(bar).toContainText("2 documents selected");
    await moveInto(page, bar.getByRole("button", { exact: true, name: "Move" }), "Research", phone);
    await expect(bar).toBeHidden();
    await expect(foldOf(page, "Research")).toContainText("2 documents");
    await expect(foldOf(other, "Research")).toContainText("2 documents");
    await expect(documentRow(other, slugOf(0))).toBeHidden();

    await newFolder(page, "Archive", phone);
    const archive = await folderRow(page, "Archive");
    await moveInto(page, await rowItem(archive, "Move", phone), "Research", phone);
    await expect(foldOf(page, "Research")).toContainText("1 folder and 2 documents");
    await expect(foldOf(other, "Research")).toContainText("1 folder and 2 documents");

    const research = foldOf(page, "Research");
    await expect(research).toHaveAttribute("aria-expanded", "true");
    await expect(foldOf(page, "Archive")).toBeVisible();
    await press(research, phone);
    await expect(research).toHaveAttribute("aria-expanded", "false");
    await expect(documentRow(page, slugOf(0))).toBeHidden();
    await press(research, phone);
    await expect(research).toHaveAttribute("aria-expanded", "true");
    await expect(documentRow(page, slugOf(0))).toBeVisible();
    await press(research, phone);
    await expect(documentRow(page, slugOf(0))).toBeHidden();

    const row = await folderRow(page, "Research");
    await press(await rowItem(row, "Rename", phone), phone);
    const name = row.getByRole("textbox", { name: "Folder name" });
    await expect(name).toBeFocused();
    await name.fill("Findings");
    await name.press("Enter");
    await expect(foldOf(page, "Findings")).toBeVisible();
    await expect(foldOf(other, "Findings")).toBeVisible();

    const third = documentRow(page, slugOf(2));
    const findings = await folderRow(page, "Findings");
    await expectOneLine(third, made[2]?.name ?? "");
    await expect(third.getByRole("button")).toHaveCount(phone ? 1 : 2);
    if (phone) {
      await expect(third.getByRole("button", { name: /^Drag / })).toHaveCount(0);
      await moveInto(page, await rowItem(third, "Move", phone), "Findings", phone);
    } else {
      await dragInto(
        page,
        third.getByRole("button", { name: `Drag ${made[2]?.name} into a folder` }),
        findings
      );
    }
    await expect(foldOf(page, "Findings")).toContainText("1 folder and 3 documents");
    await expect(foldOf(other, "Findings")).toContainText("1 folder and 3 documents");

    for (const address of [
      `/issues/${issue.key}/artifacts/${slugOf(0)}`,
      `/issues/${issue.key}/artifact/${slugOf(0)}`,
    ]) {
      await page.goto(address);
      await expect(page.getByTestId("artifact-header")).toContainText(alice?.name ?? "");
    }
    await press(page.getByRole("link", { name: "All artifacts" }), phone);
    await expect(foldOf(page, "Findings")).toHaveAttribute("aria-expanded", "true");
    await expect(
      documentRow(page, slugOf(0)).getByRole("link", { name: alice?.name ?? "" })
    ).toBeFocused();

    const doomed = await folderRow(page, "Findings");
    await press(await rowItem(doomed, "Delete", phone), phone);
    await expect(foldOf(page, "Findings")).toHaveCount(0);
    await expect(foldOf(other, "Findings")).toHaveCount(0);
    for (const reader of [page, other]) {
      await expect(foldOf(reader, "Archive")).toBeVisible();
      for (const index of [0, 1, 2]) await expect(documentRow(reader, slugOf(index))).toBeVisible();
    }
    const after = await listIssueArtifacts(issue.key);
    expect(after.map(({ id }) => id).sort()).toEqual([...versionsBefore.keys()].sort());
    for (const artifact of after)
      expect(artifact.versions?.length).toBe(versionsBefore.get(artifact.id));
    await page.goto(`/issues/${issue.key}/artifacts/${slugOf(1)}`);
    await expect(page.getByTestId("artifact-header")).toContainText(bob?.name ?? "");
  } finally {
    await first.close();
    await second.close();
  }
});
