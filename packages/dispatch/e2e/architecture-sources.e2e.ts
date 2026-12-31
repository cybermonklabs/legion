/** @stack real fake GitHub import, saves and a reload */
import { createHash } from "node:crypto";

import {
  createIssue,
  createProject,
  getIssue,
  putArchitectureSource,
  putProjectDefaultRepository,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { listTrigger, pickFromList } from "./filters";
import { openIssueDetails } from "./issue-details";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const legionFiles = {
  "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n",
  "web.md": "---\ntitle: Web\nparent: platform\n---\nThe SPA.\n",
};
const infraFiles = {
  "infra-cluster.md": "---\ntitle: Cluster\n---\nWhere the services run.\n",
  "infra-dns.md": "---\ntitle: DNS\n---\nThe zones.\n",
  "infra-ingress.md": "---\ntitle: Ingress\nparent: infra-cluster\n---\nThe edge.\n",
};

function commitOf(files: Record<string, string>): string {
  return createHash("sha1").update(JSON.stringify(files)).digest("hex");
}

const legionCommit = commitOf(legionFiles);
const infraCommit = commitOf(infraFiles);

function componentRow(page: Page, title: string): Locator {
  return page.getByRole("article", { name: new RegExp(`^${title},`) });
}

async function addSource(page: Page, repo: string): Promise<void> {
  await pickFromList(listTrigger(page, "Source project"), "CORE · Core");
  await page.getByLabel("Source repository").fill(repo);
  await page.getByLabel("Branch", { exact: true }).fill("main");
  const saved = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      new URL(response.url()).pathname.startsWith("/api/v2/projects/CORE/architecture-sources/") &&
      response.ok()
  );
  await page.getByRole("button", { name: "Add source" }).click();
  await saved;
}

// SLOW(>=2s): the row crosses four surfaces - Settings, the Architecture page, the issue's
test("a project with two architecture sources shows both in Settings, on its Architecture page and in an issue's Components picker", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Route the SPA through the edge" });
  await seedFakeGithub({
    "acme/infra": { contents: "read", files: infraFiles, installation_id: 102 },
    "legion/arch": { contents: "read", files: legionFiles, installation_id: 101 },
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/settings");
    const section = page.getByRole("region", { name: "Architecture sources" });
    await expect(section).toBeVisible();
    const coreRows = section
      .getByRole("row")
      .filter({ has: page.getByRole("cell", { exact: true, name: "CORE" }) });
    const sourceRow = (repo: string) =>
      coreRows.filter({ has: page.getByRole("cell", { exact: true, name: repo }) });

    await addSource(page, "legion/arch");
    await expect(sourceRow("legion/arch")).toBeVisible();
    await addSource(page, "acme/infra");
    await expect(sourceRow("acme/infra")).toBeVisible();
    await expect(sourceRow("legion/arch"), "legion/arch is still a CORE source").toBeVisible();
    await expect(coreRows, "CORE has one row per repository").toHaveCount(2);

    for (const repo of ["legion/arch", "acme/infra"]) {
      const synced = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          response.url().endsWith("/api/v2/projects/CORE/architecture-syncs") &&
          response.request().postData() === JSON.stringify({ repos: [repo] }) &&
          response.ok()
      );
      await sourceRow(repo)
        .getByRole("button", { name: `Refresh architecture source ${repo} for CORE` })
        .click();
      await synced;
    }
    await expect(sourceRow("legion/arch")).toContainText(
      `Synced ${legionCommit.slice(0, 12)} · 2 components`
    );
    await expect(sourceRow("acme/infra")).toContainText(
      `Synced ${infraCommit.slice(0, 12)} · 3 components`
    );

    await navigateInApp(page, "/projects/CORE");
    await expect(page).toHaveURL(/\/projects\/CORE\/architecture$/);
    await expect(componentRow(page, "Platform")).toBeVisible();
    await expect(componentRow(page, "Cluster")).toBeVisible();
    await expect(componentRow(page, "DNS")).toBeVisible();
    await expect(componentRow(page, "Web")).toHaveCount(0);
    await expect(componentRow(page, "Ingress")).toHaveCount(0);

    const sources = page.getByTestId("architecture-source");
    await expect(sources).toHaveCount(2);
    await expect(sources.nth(0)).toContainText("legion/arch/main");
    await expect(sources.nth(0)).toContainText(`at ${legionCommit.slice(0, 8)}`);
    await expect(sources.nth(1)).toContainText("acme/infra/main");
    await expect(sources.nth(1)).toContainText(`at ${infraCommit.slice(0, 8)}`);

    const details = page.getByTestId("component-details");
    const repository = details.locator('dt:text-is("Repository") + dd');
    await componentRow(page, "DNS").getByRole("link", { exact: true, name: "DNS" }).click();
    await expect(page).toHaveURL(/\?component=infra-dns$/);
    await expect(details.getByRole("heading", { level: 2, name: "DNS" })).toBeVisible();
    await expect(repository).toHaveText("acme/infra");
    await componentRow(page, "Platform")
      .getByRole("link", { exact: true, name: "Platform" })
      .click();
    await expect(page).toHaveURL(/\?component=platform$/);
    await expect(details.getByRole("heading", { level: 2, name: "Platform" })).toBeVisible();
    await expect(repository).toHaveText("legion/arch");

    await navigateInApp(page, `/issues/${issue.key}`);
    await openIssueDetails(page);
    const line = page.getByTestId("issue-components");
    await expect(line).toContainText("Not attached");
    await line.getByRole("button", { name: `Edit components of ${issue.key}` }).click();
    const search = page.getByRole("combobox", { name: "Search components" });
    await expect(page.getByRole("option", { name: "infra-ingress · Ingress" })).toBeVisible();
    await page.getByRole("option", { name: "web · Web" }).click();
    await page.getByRole("option", { name: "infra-ingress · Ingress" }).click();
    await search.press("Escape");
    await expect
      .poll(() =>
        getIssue(issue.key).then(({ components }) => ({
          ids: [...(components.ids ?? [])].sort(),
          mode: components.mode,
        }))
      )
      .toEqual({ ids: ["infra-ingress", "web"], mode: "explicit" });
    const chips = [
      line.getByText("web", { exact: true }),
      line.getByText("infra-ingress", { exact: true }),
    ];
    for (const chip of chips) {
      await expect(chip).toBeVisible();
    }

    await page.reload();
    await expect(line).not.toContainText("Not attached");
    for (const chip of chips) {
      await expect(chip).toBeVisible();
    }
  } finally {
    await context.close();
  }
});

test("while a delete is out Add source asks for the missing repository, and the project list shows the focus as the box beside it does", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": { contents: "read", files: legionFiles, installation_id: 101 },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  const held = Promise.withResolvers<void>();
  await page.route("**/api/v2/projects/CORE/architecture-sources/**", async (route) => {
    if (route.request().method() === "DELETE") await held.promise;
    return route.fallback();
  });
  const ring = (control: Locator) =>
    control.evaluate((drawn) => {
      const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(drawn);
      return { outlineColor, outlineOffset, outlineStyle, outlineWidth };
    });

  try {
    await page.goto("/settings");
    await page
      .getByRole("button", { name: "Delete architecture source legion/arch for CORE" })
      .click();
    const add = page.getByRole("button", { exact: true, name: "Add source" });
    await expect(add).toHaveAttribute("aria-busy", "true");
    await add.press("Enter");
    const repository = page.getByRole("textbox", { exact: true, name: "Source repository" });
    await expect.soft(repository, "Add source asks for the repository").toBeFocused();
    await repository.focus();
    const box = await ring(repository);
    expect(box.outlineWidth, "the box's focus ring").toBe("2px");
    await page.keyboard.press("Shift+Tab");
    const list = listTrigger(page, "Source project");
    await expect(list).toBeFocused();
    expect(await ring(list), "the project list's focus ring").toEqual(box);
  } finally {
    held.resolve();
  }
});

const SETTINGS_BUTTONS = [
  "Save the default repository of CORE",
  "Clear the default repository of CORE",
  "New project",
  "New token",
  "Refresh architecture source legion/arch for CORE",
  "Delete architecture source legion/arch for CORE",
  "Refresh architecture source acme/infra for CORE",
  "Delete architecture source acme/infra for CORE",
  "Add source",
  "Save Legion daemon",
] as const;

const SETTINGS_BOXES = [
  "Key",
  "Name",
  "Source repository",
  "Branch",
  "Legion daemon state URL",
] as const;

// SLOW(>=2s): a default repository and two sources written, one load of Settings, and 30 taps
test("on a touch screen 1440 px wide, a tap 20 px above or below the middle of each shared button, link and text box of Settings reaches it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", "legion/arch");
  await seedFakeGithub({
    "acme/infra": { contents: "read", files: infraFiles, installation_id: 102 },
    "legion/arch": { contents: "read", files: legionFiles, installation_id: 101 },
  });
  for (const repo of ["legion/arch", "acme/infra"]) {
    await putArchitectureSource("CORE", { branch: "main", repo });
  }
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1440 },
  });
  const page = await context.newPage();
  const tapBeside = async (control: Locator, from: number) => {
    await control.evaluate((drawn) => drawn.scrollIntoView({ block: "center" }));
    const box = await control.boundingBox();
    if (box === null) throw new Error("the control is not drawn");
    expect(box.height / 2, "the tap is inside the control's own box").toBeLessThan(20);
    await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2 + from);
  };

  try {
    await page.goto("/settings");
    await expect(
      page.getByRole("button", { exact: true, name: "Save Legion daemon" })
    ).toBeVisible();
    await expect(
      page.getByRole("button", { exact: true, name: SETTINGS_BUTTONS[4] })
    ).toBeVisible();
    await page.evaluate(() => {
      window.addEventListener(
        "click",
        (event) => {
          event.preventDefault();
          event.stopImmediatePropagation();
          const button = event.target instanceof Element ? event.target.closest("button") : null;
          document.body.dataset.tapped =
            button?.getAttribute("aria-label") ?? button?.textContent ?? "no button";
        },
        true
      );
    });
    for (const from of [-20, 20]) {
      for (const name of SETTINGS_BUTTONS) {
        await page.evaluate(() => delete document.body.dataset.tapped);
        await tapBeside(page.getByRole("button", { exact: true, name }), from);
        await expect
          .soft(page.locator("body"), `a tap ${from} px from the middle of ${name}`)
          .toHaveAttribute("data-tapped", name);
      }
      for (const name of SETTINGS_BOXES) {
        const box = page.getByRole("textbox", { exact: true, name });
        await box.blur();
        await tapBeside(box, from);
        await expect.soft(box, `a tap ${from} px from the middle of ${name}`).toBeFocused();
      }
    }
  } finally {
    await context.close();
  }
});

test("on a touch screen, Retry of a failed architecture check is 44 by 44 px, and a tap at each corner of it reads again, at 390 and 1280", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    let reads = 0;
    await page.route("**/api/v1/projects/CORE/architecture-sources", async (route) => {
      reads += 1;
      await route.fulfill({ json: { code: "INTERNAL", error: "The server failed." }, status: 500 });
    });
    for (const width of [390, 1280]) {
      await page.setViewportSize({ height: 844, width });
      await page.goto("/projects/CORE/issues");
      const line = page
        .getByRole("alert")
        .filter({ hasText: "Could not check for an architecture" });
      const retry = line.getByRole("button");
      await expect(retry).toHaveText("Retry");
      const box = await retry.boundingBox();
      if (box === null) throw new Error("Retry is not drawn");
      expect(box.height, `the height of Retry at ${width}`).toBeGreaterThanOrEqual(44);
      expect(box.width, `the width of Retry at ${width}`).toBeGreaterThanOrEqual(44);
      for (const [x, y] of [
        [2, 2],
        [box.width - 2, box.height - 2],
      ]) {
        const before = reads;
        await retry.tap({ position: { x, y } });
        await expect.poll(() => reads, `a tap at ${x}, ${y} at ${width}`).toBeGreaterThan(before);
        await expect(retry).toHaveText("Retry");
      }
    }
  } finally {
    await context.close();
  }
});
