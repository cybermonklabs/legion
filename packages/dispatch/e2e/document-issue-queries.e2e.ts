/** @stack real the live editor and version reader use the authorized issue list and the event feed */
import { readFileSync } from "node:fs";
import {
  baseUrl,
  createAsk,
  createIssue,
  createProject,
  patchIssue,
  putProjectAccessPerson,
  userHeaders,
} from "./api";
import { openDocument, seedIssueArtifact, spec } from "./document-pages";
import { documentEditor } from "./editor";
import { listOf, pickFromList } from "./filters";
import { sql } from "./psql";
import { setNextIssueNumber } from "./seed";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const markdown = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/standalone-issue-queries.md",
    import.meta.url
  ),
  "utf8"
);
const labels = ["list-check", "verified"];
const firstList = /Issues: Project CORE, OTHER/;

function rows(table: Locator) {
  return table.locator("[data-issue-row]");
}

async function expectKeys(table: Locator, keys: readonly string[]) {
  await expect(table).toBeVisible();
  await expect
    .poll(() =>
      rows(table).evaluateAll((entries) => entries.map((row) => row.getAttribute("data-issue-row")))
    )
    .toEqual(keys);
}

// SLOW(>=2s): seeds two projects and opens the same document as editor and version reader.
test("document issue queries draw exact permitted rows with separate view controls", async ({
  page,
}) => {
  const document = await spec.seed(markdown);
  await createProject({ key: "OTHER", name: "Other" });
  const open = await createIssue({ project: "OTHER", title: "Open match" });
  const done = await createIssue({ project: "CORE", title: "Completed match" });
  const partial = await createIssue({ project: "OTHER", title: "Only one of two labels" });
  await patchIssue(open.key, { labels, priority: 2, status: "todo" });
  await patchIssue(done.key, { labels, status: "done" });
  await patchIssue(partial.key, { labels: ["list-check"] });
  const expected = [open.key, done.key];

  await page.setViewportSize({ width: 1440, height: 1000 });
  await openDocument(page, document, "Issue query checks");
  const tables = page.getByRole("table", { name: firstList });
  await expect(tables).toHaveCount(2);
  await expectKeys(tables.nth(0), expected);
  await expectKeys(tables.nth(1), [done.key]);
  await expect(documentEditor(page)).toContainText("dispatch://issues?project=CORE");
  await expect(documentEditor(page)).toContainText(
    "In this sentence dispatch://issues?label=inline stays text."
  );
  await expect(documentEditor(page)).toContainText("Named example");
  await expect(documentEditor(page)).toContainText("dispatch://issues?priority=P7");

  const first = tables.nth(0);
  const second = tables.nth(1);
  const section = page.getByRole("region", { name: firstList }).filter({ has: first }).first();
  await expect(section.getByText("Project: CORE, OTHER", { exact: true })).toBeVisible();
  await expect(section.getByText("Label: list-check, verified", { exact: true })).toBeVisible();
  await expect(first.getByRole("columnheader")).toHaveCount(5);
  for (const column of ["Status", "Key", "Title", "Priority", "Open asks"]) {
    await expect(first.getByRole("button", { exact: true, name: column })).toBeVisible();
    await expect(
      first.getByRole("button", { name: new RegExp(`^Filter ${column}`) })
    ).toBeVisible();
  }
  await expect(first.locator("[aria-sort]")).toHaveCount(0);
  await expect(section.getByRole("searchbox")).toHaveCount(0);
  await expect(section.getByRole("checkbox")).toHaveCount(0);
  await expect(
    section.getByRole("button", { name: /Group by|Columns|Start next|Remove/i })
  ).toHaveCount(0);

  await first.getByRole("button", { name: "Key", exact: true }).click();
  await second.getByRole("button", { name: /^Filter Status/ }).click();
  await page.getByRole("option", { name: /^Todo/ }).click();
  await page.keyboard.press("Escape");
  await expectKeys(first, [done.key, open.key]);
  await expectKeys(second, expected);
  const saved = new URL(page.url());
  expect([...new Set(saved.searchParams.keys())].sort()).toEqual(["list1.sort", "list2.status"]);
  const otherTab = await page.context().newPage();
  try {
    await otherTab.setViewportSize({ width: 1440, height: 1000 });
    await otherTab.goto(saved.href);
    const reopened = otherTab.getByRole("table", { name: firstList });
    await expect(reopened.nth(0).locator("[aria-sort=ascending]")).toContainText("Key");
    await expectKeys(reopened.nth(0), [done.key, open.key]);
    await expect(reopened.nth(1).locator("[aria-sort]")).toHaveCount(0);
    await expectKeys(reopened.nth(1), expected);
  } finally {
    await otherTab.close();
  }

  await page.goto(`/issues/${document.owner.issue}/artifacts/${document.slug}?v=1`);
  const version = page.getByRole("region", { name: "Document version 1", exact: true });
  const versionTables = version.getByRole("table", { name: firstList });
  await expect(versionTables).toHaveCount(2);
  await expectKeys(versionTables.nth(0), expected);
  await expectKeys(versionTables.nth(1), [done.key]);
  await expect(
    version.getByText("In this sentence dispatch://issues?label=inline stays text.")
  ).toBeVisible();
});

// SLOW(>=2s): observes independent live writes and changes viewport without a reload.
test("the document list updates membership and shows the whole key at 400 pixels", async ({
  page,
}) => {
  const document = await spec.seed(markdown);
  await createProject({ key: "OTHER", name: "Other" });
  await setNextIssueNumber("OTHER", 123456);
  const changing = await createIssue({ project: "OTHER", title: "Enters the document" });
  const control = await createIssue({ project: "OTHER", title: "Never matches" });
  await patchIssue(changing.key, { status: "todo" });
  await page.setViewportSize({ width: 400, height: 900 });
  await openDocument(page, document, "Issue query checks");
  await page.evaluate(() => {
    globalThis.document.body.dataset.issueQueriesMounted = "same-document";
  });
  const tables = page.getByRole("table", { name: firstList });
  await expect(tables).toHaveCount(2);
  const first = tables.nth(0);
  const second = tables.nth(1);
  await expectKeys(first, []);
  await expectKeys(second, []);
  await patchIssue(control.key, { labels: ["elsewhere"] });
  await patchIssue(changing.key, { labels });
  await expectKeys(first, [changing.key]);
  await expectKeys(second, []);
  await expect(first.getByRole("columnheader").filter({ hasText: /^Key$/ })).toHaveCount(0);
  await expectWholeKey(first.getByRole("link", { name: changing.key, exact: true }));
  const titleHeader = first.locator('th[data-column="title"]');
  await expect(titleHeader.getByRole("button", { name: "Key", exact: true })).toBeVisible();
  await expect(titleHeader.getByRole("button", { name: "Filter Key", exact: true })).toBeVisible();
  const asks = rows(first).getByRole("cell").last();
  await expect(asks).toHaveText("");
  await createAsk(changing.key, { question: "What shall we ship?" });
  await expect(asks).toContainText("1");
  await expect(first.getByText(control.title, { exact: true })).toHaveCount(0);
  await patchIssue(changing.key, { status: "done", title: "Completed in the document" });
  await expect(rows(first)).toContainText("Completed in the document", { timeout: 10_000 });
  await expectKeys(second, [changing.key]);
  await expect(
    patchIssue(changing.key, { labels: [], title: "Refused mixed removal" })
  ).rejects.toMatchObject({ status: 409, code: "ISSUE_CLOSED" });
  await expectKeys(second, [changing.key]);
  await expectKeys(first, [changing.key]);
  await expect(rows(first)).toContainText("Completed in the document");
  const reopening = performance.now();
  await patchIssue(changing.key, { status: "todo" });
  await expectKeys(second, []);
  await expectKeys(first, [changing.key]);
  expect(performance.now() - reopening, "both lists settle after reopening").toBeLessThanOrEqual(
    10_000
  );
  const removingLabel = performance.now();
  await patchIssue(changing.key, { labels: [] });
  await expectKeys(first, []);
  await expectKeys(second, []);
  expect(
    performance.now() - removingLabel,
    "both lists settle after removing the label"
  ).toBeLessThanOrEqual(10_000);
  await expect(page.locator("body")).toHaveAttribute("data-issue-queries-mounted", "same-document");

  await page.goto("/projects/OTHER/issues");
  await expectWholeKey(
    page
      .getByRole("table", { name: "Project issues table" })
      .getByRole("link", { name: control.key, exact: true })
  );
});

async function expectWholeKey(link: Locator) {
  await expect(link).toBeVisible();
  await expect
    .poll(() =>
      link.evaluate((element) => {
        const cell = element.closest("td");
        if (!cell) return false;
        const style = getComputedStyle(cell);
        const available =
          cell.clientWidth -
          Number.parseFloat(style.paddingLeft) -
          Number.parseFloat(style.paddingRight);
        const range = document.createRange();
        range.selectNodeContents(element);
        return (
          range.getBoundingClientRect().width <= available + 1 &&
          element.scrollWidth <= element.clientWidth + 1
        );
      })
    )
    .toBe(true);
}

// SLOW(>=2s): seeds one row past the smallest page and reopens the saved address.
test("each issue query restores its own page and page size", async ({ page }) => {
  const document = await spec.seed(markdown);
  await createProject({ key: "OTHER", name: "Other" });
  const issues = [];
  for (let index = 0; index < 26; index++) {
    issues.push(
      await createIssue({
        project: "OTHER",
        title: `Paged issue ${index + 1}`,
        labels,
      })
    );
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
  await openDocument(page, document, "Issue query checks");
  const tables = page.getByRole("table", { name: firstList });
  const pager = page.getByTestId("list1-pager");
  const secondPager = page.getByTestId("list2-pager");
  await expect(tables).toHaveCount(2);
  await expect(pager).toContainText("26 of 26 issues");
  await expect(secondPager).toContainText("0 of 0 issues");
  await tables.first().getByRole("button", { name: "Key", exact: true }).click();
  await pickFromList(pager.getByRole("button", { name: /Rows per page/ }), "25 per page");
  await pager.getByRole("button", { name: "Next ›", exact: true }).click();
  const last = issues.at(-1);
  expect(last).toBeDefined();
  await expectKeys(tables.first(), [last?.key ?? ""]);
  const address = new URL(page.url());
  expect(address.searchParams.get("list1.page")).toBe("2");
  expect(address.searchParams.get("list1.size")).toBe("25");
  expect(address.searchParams.has("list2.page")).toBe(false);
  expect(address.searchParams.has("list2.size")).toBe(false);
  await page.reload();
  await expect(pager).toContainText("Page 2 of 2");
  await expect(secondPager).toContainText("Page 1 of 1");
  await expectKeys(tables.first(), [last?.key ?? ""]);
  await expectKeys(tables.nth(1), []);
});

// SLOW(>=2s): seeds a page of matches plus one and switches between two live documents.
test("Verification keeps issue list page two after switching from Spec", async ({ page }) => {
  const [heading, allMatches, doneMatches] = markdown.split("\n\n");
  const document = await spec.seed([heading, doneMatches].join("\n\n"));
  const verification = await seedIssueArtifact(
    document.owner.issue,
    "verification.md",
    [heading, allMatches].join("\n\n"),
    "verification"
  );
  await createProject({ key: "OTHER", name: "Other" });
  const first = await createIssue({ project: "OTHER", title: "Completed match", labels });
  await patchIssue(first.key, { status: "done" });
  for (let number = 2; number <= 25; number++) {
    await createIssue({ project: "OTHER", title: `Verification match ${number}`, labels });
  }
  const last = await createIssue({ project: "OTHER", title: "Last Verification match", labels });

  await page.setViewportSize({ width: 1440, height: 1000 });
  await openDocument(page, document, "Issue query checks");
  const specPanel = page.getByRole("tabpanel", { name: "Spec", exact: true });
  const specTable = specPanel.getByRole("table", { name: firstList });
  const specPager = specPanel.getByTestId("list1-pager");
  await expectKeys(specTable, [first.key]);
  await expect(specPager).toContainText("Page 1 of 1");

  await page.getByRole("tab", { name: "Verification", exact: true }).click();
  await expect(page).toHaveURL(verification.path);
  const verificationPanel = page.getByRole("tabpanel", { name: "Verification", exact: true });
  const verificationTable = verificationPanel.getByRole("table", { name: firstList });
  const verificationPager = verificationPanel.getByTestId("list1-pager");
  await expect(verificationPager).toContainText("26 of 26 issues");
  await verificationTable.getByRole("button", { name: "Key", exact: true }).click();
  await pickFromList(
    verificationPager.getByRole("button", { name: /Rows per page/ }),
    "25 per page"
  );
  await expect(verificationPager).toContainText("Page 1 of 2");
  await expect(verificationTable.getByRole("link", { name: first.key, exact: true })).toBeVisible();
  await expect(verificationTable.getByRole("link", { name: last.key, exact: true })).toHaveCount(0);

  await verificationPager.getByRole("button", { name: "Next ›", exact: true }).click();
  await expect(verificationPager).toContainText("Page 2 of 2");
  await expectKeys(verificationTable, [last.key]);
  await expect(page).toHaveURL(
    (url) => url.pathname === verification.path && url.searchParams.get("list1.page") === "2"
  );

  await page.getByRole("tab", { name: "Spec", exact: true }).click();
  await expect(page).toHaveURL(document.path);
  await expectKeys(specTable, [first.key]);
  await expect(specPager).toContainText("Page 1 of 1");
});

// SLOW(>=2s): opens two live document tabs and measures the returning reader position.
test("returning to Spec restores the reader's place among issue lists", async ({ page }) => {
  const heading = "Issue lists and reader place";
  const query = "dispatch://issues?label=scroll-check";
  const document = await spec.seed(
    [`# ${heading}`, ...Array.from({ length: 8 }, () => query)].join("\n\n")
  );
  const issue = await createIssue({
    project: "CORE",
    title: "Reader place match",
    labels: ["scroll-check"],
  });
  const verification = await seedIssueArtifact(
    document.owner.issue,
    "verification.md",
    "# A short Verification document",
    "verification"
  );
  await page.setViewportSize({ width: 1440, height: 640 });
  await openDocument(page, document, heading);
  const specPanel = page.getByRole("tabpanel", { name: "Spec", exact: true });
  const tables = specPanel.getByRole("table", { name: "Issues: Label scroll-check table" });
  await expect(tables).toHaveCount(8);
  const target = tables.nth(5);
  await expectKeys(target, [issue.key]);
  await target.evaluate((table) => table.scrollIntoView({ behavior: "instant", block: "center" }));
  await expect(target).toBeInViewport();
  await expect(tables.first()).not.toBeInViewport();
  const top = await target.evaluate((table) => table.getBoundingClientRect().top);

  await page.keyboard.press("t");
  await page.keyboard.press("k");
  await expect(page).toHaveURL(verification.path);
  await expect(
    page
      .getByRole("tabpanel", { name: "Verification", exact: true })
      .getByText("A short Verification document", { exact: true })
  ).toBeVisible();
  await page.keyboard.press("t");
  await page.keyboard.press("s");
  await expect(page).toHaveURL(document.path);
  await expectKeys(target, [issue.key]);
  await expect
    .poll(() =>
      target.evaluate((table, was) => Math.abs(table.getBoundingClientRect().top - was), top)
    )
    .toBeLessThanOrEqual(2);
});

// SLOW(>=2s): opens and leaves two real document tabs with a popup open.
test("browser Back closes the issue list popup and keeps the destination address", async ({
  page,
}) => {
  const heading = "Popup ownership";
  const query = "dispatch://issues?label=popup-check";
  const document = await spec.seed(`# ${heading}\n\n${query}`);
  const verification = await seedIssueArtifact(
    document.owner.issue,
    "verification.md",
    "# Back to Verification",
    "verification"
  );
  const issue = await createIssue({
    project: "CORE",
    title: "Popup match",
    labels: ["popup-check"],
  });
  await page.setViewportSize({ width: 1440, height: 1000 });
  await openDocument(page, document, heading);
  const specTable = page.getByRole("table", { name: "Issues: Label popup-check table" });
  await expectKeys(specTable, [issue.key]);
  await page.getByRole("tab", { name: "Verification", exact: true }).click();
  await expect(page).toHaveURL(verification.path);
  const destination = page.url();
  await page.getByRole("tab", { name: "Spec", exact: true }).click();
  await expect(page).toHaveURL(document.path);
  const trigger = page.getByTestId("list1-pager").getByRole("button", { name: /Rows per page/ });
  await trigger.click();
  const option = listOf(trigger).getByRole("option", { name: "25 per page", exact: true });
  await expect(option).toBeVisible();
  const popoverId = await trigger.getAttribute("aria-controls");
  expect(popoverId).toBeTruthy();
  const popover = page.locator(`[id="${popoverId}"]`);
  await page.goBack();
  await expect(page).toHaveURL(destination);
  await expect(page.getByRole("tabpanel", { name: "Verification", exact: true })).toContainText(
    "Back to Verification"
  );
  const visibleAfterBack = await popover.isVisible();
  if (visibleAfterBack) {
    await popover.getByRole("option", { name: "25 per page", exact: true }).click();
  }
  await expect.soft(page).toHaveURL(destination);
  await expect(visibleAfterBack, "the Spec pager popup closes on Browser Back").toBe(false);
});

// SLOW(>=2s): a real access event invalidates the lists while the reader visits another tab.
test("returning to Spec restores scroll after an access change clears issue lists", async ({
  page,
}) => {
  const heading = "Reader place while issue lists reload";
  const label = "scroll-reset-check";
  const probeLabel = "scroll-access-probe";
  const query = `dispatch://issues?label=${label}`;
  const specDocument = await spec.seed(
    [`# ${heading}`, ...Array.from({ length: 8 }, () => query)].join("\n\n")
  );
  const verification = await seedIssueArtifact(
    specDocument.owner.issue,
    "verification.md",
    `# An access refresh probe\n\ndispatch://issues?label=${probeLabel}`,
    "verification"
  );
  await createProject({ key: "OTHER", name: "Unrelated access project" });
  const probeIssue = await createIssue({
    project: "CORE",
    title: "Refreshes on an access event",
    labels: [probeLabel],
  });
  const keys: string[] = [];
  for (let row = 0; row < 6; row++) {
    const issue = await createIssue({
      project: "CORE",
      title: `Scroll reset row ${row + 1}`,
      labels: [label],
    });
    keys.push(issue.key);
  }
  await page.setViewportSize({ width: 1440, height: 640 });
  await openDocument(page, specDocument, heading);
  const panel = page.getByRole("tabpanel", { name: "Spec", exact: true });
  const tables = panel.getByRole("table", { name: `Issues: Label ${label} table` });
  await expect(tables).toHaveCount(8);
  const target = tables.nth(6);
  const targetKeys = () =>
    rows(target).evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-issue-row")).sort()
    );
  keys.sort();
  await expect.poll(targetKeys).toEqual(keys);
  await target.evaluate((table) => table.scrollIntoView({ behavior: "instant", block: "center" }));
  await expect(target).toBeInViewport();
  await expect(tables.first()).not.toBeInViewport();
  const top = await target.evaluate((table) => table.getBoundingClientRect().top);
  await page.evaluate(() => {
    document.body.dataset.issueQueryScroll = "same-page";
  });

  await page.keyboard.press("t");
  await page.keyboard.press("k");
  await expect(page).toHaveURL(verification.path);
  const probe = page.getByRole("table", { name: `Issues: Label ${probeLabel} table` });
  await expectKeys(probe, [probeIssue.key]);
  const listFor = (url: URL, selected: string) =>
    url.pathname === "/api/v2/issues" && url.searchParams.get("label") === selected;
  const refresh = page.waitForResponse((response) => listFor(new URL(response.url()), probeLabel));
  await putProjectAccessPerson("OTHER", "bob@example.com");
  expect([200, 304]).toContain((await refresh).status());
  const release = Promise.withResolvers<void>();
  const returningQuery = (url: URL) => listFor(url, label);
  await page.route(returningQuery, async (route) => {
    await release.promise;
    await route.continue();
  });
  try {
    const returning = page.waitForRequest((request) => returningQuery(new URL(request.url())));
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page).toHaveURL(specDocument.path);
    await returning;
    await expect(panel.getByText("Loading issues…", { exact: true }).first()).toBeVisible();
    await expect(rows(target)).toHaveCount(0);
  } finally {
    release.resolve();
  }
  await expect.poll(targetKeys).toEqual(keys);
  await expect(page.locator("body")).toHaveAttribute("data-issue-query-scroll", "same-page");
  await expect
    .poll(() =>
      target.evaluate((table, was) => Math.abs(table.getBoundingClientRect().top - was), top)
    )
    .toBeLessThanOrEqual(2);
});

// SLOW(>=2s): establishes a signed-in reader's cached access, then revokes it on the server.
test("revoking a project removes its rows and count from an already open issue query", async ({
  browser,
}) => {
  const doc = await spec.seed(markdown);
  await createProject({ key: "OTHER", name: "Other", default_assignee: "alice" });
  const publicRow = await createIssue({ project: "CORE", title: "A public issue" });
  const privateRow = await createIssue({ project: "OTHER", title: "A formerly readable issue" });
  await patchIssue(publicRow.key, { labels });
  await patchIssue(privateRow.key, { labels });
  await sql("update projects set visibility = 'private' where key = 'OTHER'");
  const reader = "bob@example.com";
  const context = await asUser(browser, reader, { viewport: { width: 1440, height: 1000 } });
  const privatePath = new URL(`/api/v2/issues/${privateRow.key}?exclude=artifacts`, baseUrl).href;
  try {
    expect((await context.request.get(privatePath)).status()).toBe(404);
    await putProjectAccessPerson("OTHER", reader);
    expect((await context.request.get(privatePath)).status()).toBe(200);
    const page = await context.newPage();
    await openDocument(page, doc, "Issue query checks");
    const first = page.getByRole("table", { name: firstList }).first();
    await expect.poll(() => rows(first).count()).toBe(2);
    await expect(first.getByText(privateRow.title, { exact: true })).toBeVisible();
    await expect(first.getByText(publicRow.title, { exact: true })).toBeVisible();
    await expect(page.getByTestId("list1-pager")).toContainText("2 of 2 issues");
    const revoked = await fetch(
      new URL(`/api/v2/projects/OTHER/access/persons/${encodeURIComponent(reader)}`, baseUrl),
      {
        method: "DELETE",
        headers: await userHeaders(),
      }
    );
    expect(revoked.ok, await revoked.text()).toBe(true);
    expect((await context.request.get(privatePath)).status()).toBe(404);
    await expectKeys(first, [publicRow.key]);
    await expect(page.getByText(privateRow.title, { exact: true })).toHaveCount(0);
    await expect(page.getByTestId("list1-pager")).toContainText("1 of 1 issue");
  } finally {
    await context.close();
  }
});
