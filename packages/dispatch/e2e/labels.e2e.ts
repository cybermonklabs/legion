/** @stack real label writes and a server-filtered list; writes labels, then reloads and measures */
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { expectFieldRow } from "./design-audits";
import { filterPicker, pickFilterOption } from "./filters";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

async function expectTouchTarget(locator: Locator): Promise<void> {
  const box = await locator.boundingBox();
  expect(box?.height ?? 0).toBeGreaterThanOrEqual(44);
}

interface PressSquare {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
}

function pressSquare(control: Locator): Promise<PressSquare> {
  return control.evaluate((node) => {
    const box = node.getBoundingClientRect();
    const before = getComputedStyle(node, "::before");
    const drawn = (value: string) => (value.endsWith("px") ? Number.parseFloat(value) : 0);
    const width = Math.max(box.width, drawn(before.width));
    const height = Math.max(box.height, drawn(before.height));
    const middle = { x: box.left + box.width / 2, y: box.top + box.height / 2 };
    return {
      bottom: middle.y + height / 2,
      height: Math.round(height),
      left: middle.x - width / 2,
      right: middle.x + width / 2,
      top: middle.y - height / 2,
      width: Math.round(width),
    };
  });
}

function reachedBy(control: Locator, square: PressSquare): Promise<string[]> {
  return control.evaluate((node, press) => {
    const over = (box: DOMRect) =>
      box.left < press.right &&
      box.right > press.left &&
      box.top < press.bottom &&
      box.bottom > press.top;
    return [...document.querySelectorAll("a[href], button")]
      .filter(
        (other) =>
          other !== node &&
          !other.contains(node) &&
          !node.contains(other) &&
          over(other.getBoundingClientRect())
      )
      .map(
        (other) =>
          `${other.tagName.toLowerCase()} "${(other.textContent ?? "").trim().slice(0, 20)}"`
      );
  }, square);
}

test("opens the issue label picker without downloading any issue rows @pr", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const edited = await createIssue({ project: "CORE", title: "Editable issue" });
  const closed = await createIssue({ project: "CORE", title: "Closed issue" });
  const outsider = await createIssue({ project: "OTHER", title: "Another project's issue" });
  await patchIssue(edited.key, { labels: ["selected"] });
  await patchIssue(closed.key, { labels: ["closed-only"], status: "done" });
  await patchIssue(outsider.key, { labels: ["outside-project"] });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const paths: string[] = [];
    const pickerRead = (url: URL) =>
      ((url.pathname === "/api/v1/issues" || url.pathname === "/api/v2/issues") &&
        url.searchParams.getAll("project").includes("CORE")) ||
      url.pathname === "/api/v2/projects/CORE/issues" ||
      url.pathname === "/api/v2/projects/CORE/labels";
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && pickerRead(url)) paths.push(url.pathname);
    });
    await page.goto(`/issues/${edited.key}`);
    const [answer] = await Promise.all([
      page.waitForResponse((response) => pickerRead(new URL(response.url()))),
      page.getByRole("button", { name: "Edit labels" }).click(),
    ]);
    expect(answer.ok()).toBe(true);
    await expect(page.getByRole("option", { name: "closed-only", exact: true })).toBeVisible();
    await expect(page.getByRole("option", { name: "outside-project", exact: true })).toHaveCount(0);
    const body = await answer.body();
    const bytes = body.length;
    console.log(`Label picker: ${paths.length} project reads, ${bytes} decoded body bytes`);
    expect(paths).toEqual(["/api/v2/projects/CORE/labels"]);
    expect(JSON.parse(body.toString())).toEqual({
      labels: ["selected", "closed-only"],
    });

    const forty = "a".repeat(40);
    await createIssue({
      project: "CORE",
      title: "Another labelled issue",
      labels: ["Selected", forty],
    });
    await expect(page.getByRole("option", { name: forty, exact: true })).toBeVisible();
    await expect(page.getByRole("option", { name: /^selected$/i })).toHaveCount(1);
    await expect(page.getByRole("option", { name: "selected", exact: true })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const tooLong = "b".repeat(41);
    await page.getByRole("combobox", { name: "Search or create label" }).fill(tooLong);
    await page.getByRole("option", { name: `Create "${tooLong}"`, exact: true }).click();
    await expect(page.getByText("Labels must be 1–40 characters.")).toBeVisible();
    await expect(page.getByRole("option", { name: tooLong, exact: true })).toHaveCount(0);

    const otherPage = await context.newPage();
    await otherPage.goto(`/issues/${outsider.key}`);
    const [otherAnswer] = await Promise.all([
      otherPage.waitForResponse(
        (response) => new URL(response.url()).pathname === "/api/v2/projects/OTHER/labels"
      ),
      otherPage.getByRole("button", { name: "Edit labels" }).click(),
    ]);
    expect(await otherAnswer.json()).toEqual({ labels: ["outside-project"] });
    await expect(
      otherPage.getByRole("option", { name: "outside-project", exact: true })
    ).toBeVisible();
    await expect(otherPage.getByRole("option", { name: "closed-only", exact: true })).toHaveCount(
      0
    );
  } finally {
    await context.close();
  }
});

test("the label picker keeps issue-list order for project spelling and label sort ties", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const edited = await createIssue({
    project: "CORE",
    title: "Editable issue",
    labels: ["another-label"],
  });
  const earlier = await createIssue({
    project: "CORE",
    title: "Active issue",
    labels: ["frontend", "\u00e9"],
  });
  await patchIssue(earlier.key, { status: "todo" });
  const later = await createIssue({
    project: "CORE",
    title: "Finished issue",
    labels: ["Frontend", "e\u0301"],
  });
  await patchIssue(later.key, { status: "done" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${edited.key}`);
    await page.getByRole("button", { name: "Edit labels" }).click();
    const option = page.getByRole("option", { name: /^frontend$/i });
    await expect(option).toHaveCount(1);
    await expect(option).toHaveText("frontend");
    await expect(option).toHaveAttribute("aria-selected", "false");
    const accentOptions = page.getByRole("option", { name: /^(?:\u00e9|e\u0301)$/ });
    await expect(accentOptions).toHaveText(["\u00e9", "e\u0301"]);

    await patchIssue(earlier.key, { status: "done" });
    await patchIssue(later.key, { status: "todo" });
    await expect(option).toHaveText("Frontend");
    await expect(accentOptions).toHaveText(["e\u0301", "\u00e9"]);
  } finally {
    await context.close();
  }
});

test("the project label answer stays the same after 100 issues reuse its labels", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Editable issue",
    labels: ["Frontend", "api"],
  });
  await createIssue({ project: "CORE", title: "Documentation", labels: ["Frontend", "docs"] });
  await createIssue({ project: "CORE", title: "Backend", labels: ["backend", "docs"] });
  const readLabels = async () => {
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.goto(`/issues/${issue.key}`);
      const [response] = await Promise.all([
        page.waitForResponse(
          (answer) => new URL(answer.url()).pathname === "/api/v2/projects/CORE/labels"
        ),
        page.getByRole("button", { name: "Edit labels" }).click(),
      ]);
      expect(response.ok()).toBe(true);
      for (const name of ["Frontend", "api", "backend", "docs"]) {
        await expect(page.getByRole("option", { name, exact: true })).toBeVisible();
      }
      return (await response.body()).toString();
    } finally {
      await context.close();
    }
  };
  const before = await readLabels();
  expect(JSON.parse(before)).toEqual({ labels: ["Frontend", "api", "docs", "backend"] });
  for (let start = 0; start < 100; start += 10) {
    await Promise.all(
      Array.from({ length: 10 }, (_, offset) =>
        createIssue({
          force: true,
          labels: ["Frontend", "api", "backend", "docs"],
          project: "CORE",
          title: `Issue with existing labels ${start + offset}`,
        })
      )
    );
  }
  const after = await readLabels();
  console.log(
    `Label answer with 3 and 103 issues: ${Buffer.byteLength(before)} / ${Buffer.byteLength(after)} decoded body bytes`
  );
  expect(after).toBe(before);
});

test("edits issue labels from a searchable multi-select and filters project issues by every selected label", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const edited = await createIssue({ project: "CORE", title: "Editable labels" });
  const matching = await createIssue({ project: "CORE", title: "Frontend documentation" });
  const other = await createIssue({ project: "CORE", title: "Backend documentation" });
  await patchIssue(edited.key, { labels: ["Frontend", "api"] });
  await patchIssue(matching.key, { labels: ["Frontend", "docs"] });
  await patchIssue(other.key, { labels: ["backend", "docs"] });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${edited.key}`);
    const editLabels = page.getByRole("button", { name: "Edit labels" });
    await editLabels.click();
    const labelSearch = page.getByRole("combobox", { name: "Search or create label" });
    await expect(page.getByRole("option", { name: "Frontend", exact: true })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(page.getByRole("option", { name: "api", exact: true })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(page.getByRole("option", { name: "backend", exact: true })).toHaveAttribute(
      "aria-selected",
      "false"
    );
    await labelSearch.fill("urgent");
    await expect(page.getByRole("option", { name: 'Create "urgent"' })).toBeVisible();
    await labelSearch.press("Enter");
    await expect(page.getByRole("option", { name: "urgent", exact: true })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    const shots = process.env.DISPATCH_LABEL_SCREENSHOT_DIR;
    if (shots !== undefined) {
      await page.screenshot({
        fullPage: true,
        path: `${shots}/labels-${page.viewportSize()?.width}.png`,
      });
    }

    await editLabels.click();
    await expect
      .poll(() => getIssue(edited.key))
      .toMatchObject({
        labels: ["Frontend", "api", "urgent"],
      });

    await page.goto("/projects/CORE?label=docs");
    await expect(page).toHaveURL(/\/projects\/CORE\/issues\?label=docs$/);
    await filterPicker(page, "Labels").click();
    await expect(page.getByRole("option", { exact: true, name: "docs, 2 issues" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(page.getByText("Frontend documentation", { exact: true })).toBeVisible();
    await expect(page.getByText("Backend documentation", { exact: true })).toBeVisible();
    await expect(page.getByText("Editable labels", { exact: true })).toHaveCount(0);
    await pickFilterOption(page, "Labels", "docs");
    await expect(page).toHaveURL(
      (url) => url.pathname === "/projects/CORE/issues" && !url.searchParams.has("label")
    );
    await pickFilterOption(page, "Labels", "Frontend");
    await expect(page.getByText("Editable labels", { exact: true })).toBeVisible();
    await expect(page.getByText("Frontend documentation", { exact: true })).toBeVisible();
    await expect(page.getByText("Backend documentation", { exact: true })).toHaveCount(0);
    await pickFilterOption(page, "Labels", "docs");
    await expect(page.getByText("Frontend documentation", { exact: true })).toBeVisible();
    await expect(page.getByText("Editable labels", { exact: true })).toHaveCount(0);
    await expect(page.getByText("Backend documentation", { exact: true })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("the label controls keep touch-sized targets and the filtered list fits the screen @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const edited = await createIssue({ project: "CORE", title: "Editable labels" });
  const matching = await createIssue({ project: "CORE", title: "Frontend documentation" });
  await patchIssue(edited.key, { labels: ["Frontend", "api"] });
  await patchIssue(matching.key, { labels: ["Frontend", "docs"] });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${edited.key}`);
    const editLabels = page.getByRole("button", { name: "Edit labels" });
    await editLabels.click();
    const labelSearch = page.getByRole("combobox", { name: "Search or create label" });
    await expect(labelSearch).toBeVisible();
    await expectTouchTarget(editLabels);
    await expectFieldRow(labelSearch);
    await labelSearch.fill("Frontend");
    await labelSearch.blur();
    await labelSearch.tap({ position: { x: 12, y: 12 } });
    await expect(labelSearch).toBeFocused();
    expect(
      await labelSearch.evaluate((node) => (node as HTMLInputElement).selectionStart)
    ).toBeLessThan(4);
    await labelSearch.clear();
    const shots = process.env.DISPATCH_LABEL_SCREENSHOT_DIR;
    if (shots !== undefined) {
      await page.screenshot({
        fullPage: true,
        path: `${shots}/labels-${page.viewportSize()?.width}.png`,
      });
    }
    await editLabels.click();

    await page.goto("/projects/CORE?label=docs");
    await expect(page.getByText("Frontend documentation", { exact: true })).toBeVisible();
    await filterPicker(page, "Labels").click();
    await expectTouchTarget(filterPicker(page, "Labels"));
    await expectFieldRow(page.getByRole("option", { exact: true, name: "docs, 1 issue" }));
    await expectFieldRow(page.getByRole("button", { name: "Clear labels" }));
    await page.getByRole("option", { exact: true, name: "docs, 1 issue" }).tap();
    await expect(page.getByRole("option", { exact: true, name: "docs, 1 issue" })).toHaveAttribute(
      "aria-selected",
      "false"
    );
    await page.getByRole("option", { exact: true, name: "docs, 1 issue" }).tap();
    await page.getByRole("button", { name: "Clear labels" }).tap();
    await expect(page.getByRole("option", { selected: true })).toHaveCount(0);
    await expect(
      page.evaluate(
        () => document.documentElement.scrollWidth <= document.documentElement.clientWidth
      )
    ).resolves.toBe(true);
  } finally {
    await context.close();
  }
});

test("twelve thirty-character labels wrap in the header, ten then +2, without widening the page", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long labels" });
  const labels = Array.from({ length: 12 }, (_, index) => `label-${index}-`.padEnd(30, "x"));
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const title = page
      .getByTestId("issue-header")
      .getByRole("heading", { level: 1, name: "Long labels" });
    for (const [width, height, moreHeight] of [
      [1280, 900, 28],
      [390, 844, 44],
    ] as const) {
      await page.setViewportSize({ height, width });
      await patchIssue(issue.key, { labels: [] });
      await page.goto(`/issues/${issue.key}`);
      await expect(page.getByRole("button", { name: "Edit labels" })).toBeVisible();
      const titleBefore = await title.boundingBox();

      await patchIssue(issue.key, { labels });
      await page.reload();
      await expect(page.getByText(labels[9] ?? "", { exact: true })).toBeVisible();
      await expect(page.getByText(labels[10] ?? "", { exact: true })).toHaveCount(0);
      const more = page.getByRole("button", { name: "+2, show all 12 labels" });
      await expect(more).toHaveText("+2");
      expect(Math.round((await more.boundingBox())?.height ?? 0)).toBe(moreHeight);

      expect(await title.boundingBox()).toEqual(titleBefore);
      const tops = await page
        .getByTestId("issue-labels")
        .locator("span")
        .filter({ hasText: /^label-/ })
        .evaluateAll((chips) => chips.map((chip) => Math.round(chip.getBoundingClientRect().top)));
      expect(new Set(tops).size).toBeGreaterThan(1);
      const scrolls = await page.getByTestId("issue-header").evaluate((header) =>
        [header, ...header.querySelectorAll("*")].some((element) => {
          const overflowX = getComputedStyle(element).overflowX;
          return (
            (overflowX === "auto" || overflowX === "scroll") &&
            element.scrollWidth > element.clientWidth + 1
          );
        })
      );
      expect(scrolls).toBe(false);
      const pageWidths = await page.evaluate(() => ({
        clientWidth: document.documentElement.clientWidth,
        scrollWidth: document.documentElement.scrollWidth,
      }));
      expect(pageWidths.scrollWidth).toBe(pageWidths.clientWidth);
      expect(pageWidths.clientWidth).toBeLessThanOrEqual(width);

      await more.click();
      await expect(page.getByText(labels[11] ?? "", { exact: true })).toBeVisible();
      await page.getByRole("button", { name: "Show fewer labels" }).click();
      await expect(page.getByText(labels[11] ?? "", { exact: true })).toHaveCount(0);
      const shot = testInfo.outputPath(`labels-wrapped-${width}.png`);
      await page.screenshot({ path: shot });
      await testInfo.attach(`twelve long labels (${width}px)`, {
        contentType: "image/png",
        path: shot,
      });
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a project, an issue and twelve long labels are seeded, and the header is read twice.
test("under a finger at 1280 px the +N label control takes a 44 px press that reaches no chip or link beside it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long labels under a finger" });
  const labels = Array.from({ length: 12 }, (_, index) => `label-${index}-`.padEnd(30, "x"));
  await patchIssue(issue.key, { labels });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}`);
    const more = page.getByRole("button", { name: "+2, show all 12 labels" });
    await expect(more).toHaveText("+2");
    const press = await pressSquare(more);
    expect(
      Math.min(press.width, press.height),
      `the "+2" control takes a press of ${press.width}x${press.height} px under a finger`
    ).toBeGreaterThanOrEqual(44);
    const chips = page
      .getByTestId("issue-labels")
      .locator("span")
      .filter({ hasText: /^label-/ });
    await expect(chips, "the header draws another number of label chips").toHaveCount(10);
    const covered = await chips.evaluateAll((drawn, square) => {
      const over = (box: DOMRect) =>
        box.left < square.right &&
        box.right > square.left &&
        box.top < square.bottom &&
        box.bottom > square.top;
      return drawn
        .filter((chip) => over(chip.getBoundingClientRect()))
        .map((chip) => (chip.textContent ?? "").trim().slice(0, 12));
    }, press);
    expect(covered, `the "+2" press covers ${covered.join(", ")}`).toEqual([]);
    const reached = await reachedBy(more, press);
    expect(reached, `the "+2" press reaches ${reached.join(", ")}`).toEqual([]);
    await more.tap();
    await expect(page.getByText(labels[11] ?? "", { exact: true })).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a project, an issue and twelve pull request links are seeded, and Details is opened.
test("under a finger at 1280 px the +N of the issue's pull requests takes a 44 px press that covers no link above it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Twelve pull requests" });
  await patchIssue(issue.key, {
    external_links: Array.from({ length: 12 }, (_unused, index) => ({
      kind: "github_pr" as const,
      url: `https://github.com/sjawhar/legion/pull/${1000 + index}`,
    })),
  });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("button", { name: "Details" }).tap();
    const more = page.getByRole("button", { name: /show all 12 pull requests/ });
    await expect(more).toHaveText("+2");
    const press = await pressSquare(more);
    expect(
      Math.min(press.width, press.height),
      `the "+2" control takes a press of ${press.width}x${press.height} px under a finger`
    ).toBeGreaterThanOrEqual(44);
    const reached = await reachedBy(more, press);
    expect(reached, `the "+2" press of the pull requests reaches ${reached.join(", ")}`).toEqual(
      []
    );
    await more.tap();
    await expect(page.getByRole("link", { name: /1011/ })).toBeVisible();
  } finally {
    await context.close();
  }
});
