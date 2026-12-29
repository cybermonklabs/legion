/** @stack real the server's similar-issue search answers the typed title */
import { setTimeout as sleep } from "node:timers/promises";

import { RELATED_DEBOUNCE_MS } from "../web/src/features/issue/related-timing";
import { createIssue, createProject } from "./api";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const relatedRoute = /\/api\/v1\/projects\/[^/]+\/related(\?|$)/u;

const astrolabeTitle = "Astrolabe drift spoils the mooring calibration";
const zeppelinTitle = "Zeppelin ballast valve sticks in the cold";

function checkFor(page: Page, word: string): Promise<unknown> {
  return page.waitForResponse(
    (response) =>
      relatedRoute.test(response.url()) &&
      (new URL(response.url()).searchParams.get("title") ?? "").includes(word)
  );
}

async function pauseClock(page: Page): Promise<void> {
  await page.clock.pauseAt(Date.now() + 1000);
}

async function seedProject(): Promise<{ astrolabe: string; zeppelin: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const astrolabe = await createIssue({
    project: "CORE",
    spec: "The astrolabe drifts while the mooring mast is calibrated.",
    title: astrolabeTitle,
  });
  const zeppelin = await createIssue({
    project: "CORE",
    spec: "The zeppelin's ballast valve sticks below freezing.",
    title: zeppelinTitle,
  });
  return { astrolabe: astrolabe.key, zeppelin: zeppelin.key };
}

async function openCreateDialog(
  page: Page
): Promise<{ dialog: Locator; related: Locator; title: Locator }> {
  await page.locator("body").focus();
  await page.keyboard.press("c");
  const dialog = page.getByRole("dialog", { name: "Create issue" });
  await expect(dialog).toBeVisible();
  const title = dialog.getByRole("textbox", { name: "Title" });
  await expect(title).toBeFocused();
  return { dialog, related: dialog.getByRole("region", { name: "Related items" }), title };
}

test("a title checked before an issue was filed is checked again, not answered from before", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Quadrant bezel polishing rota" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    const draft = "Astrolabe drift spoils the mooring calibration";
    const first = await openCreateDialog(page);
    await first.title.fill(draft);
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await expect(first.related.getByText(/searched .*and found nothing\.$/u)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(first.dialog).toHaveCount(0);

    const filed = await createIssue({
      project: "CORE",
      spec: "The astrolabe drifts while the mooring mast is calibrated.",
      title: draft,
    });

    const second = await openCreateDialog(page);
    await second.title.fill(draft);
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await expect(second.related.getByRole("link", { name: `${filed.key} ${draft}` })).toBeVisible();
  } finally {
    await context.close();
  }
});

const phone = { height: 667, width: 375 };

async function seedCrowdedProject(): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 4; index += 1) {
    await createIssue({
      force: true,
      project: "CORE",
      spec: `Astrolabe drift ${index} spoils the mooring calibration of the quadrant bezel and the sextant mirror, read against the chronometer every watch.`,
      title: `Astrolabe drift ${index} spoils the mooring calibration of the quadrant bezel and the sextant mirror assembly`,
    });
  }
}

async function expectReachable(control: Locator, page: Page, what: string): Promise<void> {
  await control.scrollIntoViewIfNeeded();
  const box = await control.boundingBox();
  const height = page.viewportSize()?.height ?? 0;
  expect(box, `${what} has no box`).not.toBeNull();
  const top = box?.y ?? 0;
  const bottom = top + (box?.height ?? 0);
  expect(
    { bottom: bottom <= height, top: top >= 0 },
    `${what} stands outside the ${height}px window: top ${top}, bottom ${bottom}`
  ).toEqual({ bottom: true, top: true });
}

test("the dialog's own actions stay in the window once the section fills", async ({ browser }) => {
  await seedCrowdedProject();
  const context = await asUser(browser, "alice", { viewport: phone });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
    const { dialog, related, title } = await openCreateDialog(page);

    await title.fill("Astrolabe drift mooring calibration quadrant bezel sextant mirror");
    await expect(related.getByRole("link")).toHaveCount(3);
    await expectReachable(
      dialog.getByRole("button", { exact: true, name: "Create" }),
      page,
      "Create"
    );

    await title.press("Enter");
    const anyway = dialog.getByRole("button", { name: "Create anyway" });
    await expect(anyway).toBeAttached();
    await expectReachable(anyway, page, "Create anyway");
  } finally {
    await context.close();
  }
});

test("a title whose rare words match an existing issue lists it with its link", async ({
  browser,
}, testInfo) => {
  const seeded = await seedProject();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
    const { related, title } = await openCreateDialog(page);

    await title.fill("Astrolabe drift during mooring");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    const hit = related.getByRole("link", { name: `${seeded.astrolabe} ${astrolabeTitle}` });
    await expect(hit).toBeVisible();
    await expect(hit).toHaveAttribute("href", `/issues/${seeded.astrolabe}`);
    await expect(hit).toHaveAttribute("target", "_blank");
    await expect(related.getByRole("link", { name: new RegExp(seeded.zeppelin) })).toHaveCount(0);
    await page.screenshot({
      path: testInfo.outputPath(`create-issue-related-${testInfo.project.name}.png`),
    });

    await title.fill("Repaint the tender's bollards");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await expect(related.getByText(/searched .*and found nothing\.$/u)).toBeVisible();
    await expect(related.getByRole("link")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("typing sends one check per pause, never one per keystroke", async ({ browser }) => {
  await seedProject();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    let checks = 0;
    await page.route(relatedRoute, async (route) => {
      checks += 1;
      await route.continue();
    });

    const { title } = await openCreateDialog(page);
    await pauseClock(page);
    await title.pressSequentially("Astrolabe drift", { delay: 0 });
    await expect(title).toHaveValue("Astrolabe drift");
    expect(checks).toBe(0);

    await page.clock.runFor(RELATED_DEBOUNCE_MS - 1);
    expect(checks).toBe(0);
    await page.clock.runFor(1);
    await expect.poll(() => checks).toBe(1);

    await page.clock.runFor(RELATED_DEBOUNCE_MS * 3);
    expect(checks).toBe(1);
  } finally {
    await context.close();
  }
});

test("an answer that arrives after the title changed is not shown for the new title", async ({
  browser,
}) => {
  const seeded = await seedProject();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    const { promise: firstAsked, resolve: asked } = Promise.withResolvers<string>();
    await page.route(relatedRoute, async (route) => {
      const title = new URL(route.request().url()).searchParams.get("title") ?? "";
      if (title.toLowerCase().includes("astrolabe")) {
        asked(title);
        await held;
      }
      await route.continue();
    });

    const { related, title } = await openCreateDialog(page);
    await pauseClock(page);
    await title.fill("Astrolabe drift during mooring");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    expect(await firstAsked).toBe("Astrolabe drift during mooring");

    await title.fill("Zeppelin ballast valve");
    const answered = checkFor(page, "Astrolabe");
    release();
    await answered;
    await page.clock.runFor(1);
    await sleep(250);

    await expect(related.getByText("Checking for related items…")).toBeVisible();
    await expect(related.getByRole("link", { name: new RegExp(seeded.astrolabe) })).toHaveCount(0);
    await expect(related).toHaveAttribute("aria-busy", "true");

    const second = checkFor(page, "Zeppelin");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await second;
    const answer = related.getByRole("link", { name: `${seeded.zeppelin} ${zeppelinTitle}` });
    await expect
      .poll(
        async () => {
          await page.clock.runFor(1);
          return answer.isVisible();
        },
        { intervals: [16] }
      )
      .toBe(true);
    await expect(related.getByRole("link", { name: new RegExp(seeded.astrolabe) })).toHaveCount(0);
    await expect(related).toHaveAttribute("aria-busy", "false");
  } finally {
    await context.close();
  }
});

test("while Create issue is open a screen reader reaches only the dialog, and the page again once Escape gives the focus back to New issue", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    const heading = page.getByRole("heading", { name: "Inbox" });
    await expect(heading).toBeVisible();
    const opener = page.getByRole("button", { name: "New issue" });
    await opener.click();
    const dialog = page.getByRole("dialog", { name: "Create issue" });
    await expect(dialog.getByRole("textbox", { name: "Title" })).toBeFocused();
    await expect(opener).toHaveCount(0);
    await expect(heading).toHaveCount(0);

    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(opener).toBeFocused();
    await expect(heading).toHaveCount(1);
  } finally {
    await context.close();
  }
});
