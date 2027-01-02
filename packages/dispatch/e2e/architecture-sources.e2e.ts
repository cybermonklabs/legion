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
import { openIssueDetails } from "./issue-details";
import { repositoryRow, settingsOf, typeRepository } from "./project-settings";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ viewport: { height: 900, width: 1440 } });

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
  const saved = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      new URL(response.url()).pathname.startsWith("/api/v2/projects/CORE/architecture-sources/") &&
      response.ok()
  );
  await typeRepository(page, repo);
  await saved;
}

// SLOW(>=2s): the row crosses four surfaces - the tab Settings, the Architecture page, the issue's
test("a project with two architecture sources shows both on its tab Settings, on its Architecture page and in an issue's Components picker", async ({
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
    await page.goto(settingsOf("CORE"));
    await addSource(page, "legion/arch");
    await expect(repositoryRow(page, "legion/arch")).toBeVisible();
    await addSource(page, "acme/infra");
    await expect(repositoryRow(page, "acme/infra")).toBeVisible();
    await expect(repositoryRow(page, "legion/arch"), "legion/arch is still listed").toBeVisible();

    for (const [repo, components] of [
      ["legion/arch", "2"],
      ["acme/infra", "3"],
    ] as const) {
      const synced = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          response.url().endsWith("/api/v2/projects/CORE/architecture-syncs") &&
          response.request().postData() === JSON.stringify({ repos: [repo] }) &&
          response.ok()
      );
      await page.getByRole("button", { exact: true, name: `Refresh ${repo}` }).click();
      await synced;
      await expect(
        repositoryRow(page, repo).getByRole("cell", { exact: true, name: components })
      ).toBeVisible();
    }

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

test("while a repository is being removed, Add in the dialog asks for the missing repository", async ({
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

  try {
    await page.goto(settingsOf("CORE"));
    const remove = page.getByRole("button", { exact: true, name: "Remove legion/arch" });
    await remove.click();
    await expect(remove).toHaveAttribute("aria-busy", "true");
    await page.getByRole("button", { exact: true, name: "Add a repository" }).click();
    const dialog = page.getByRole("dialog", { exact: true, name: "Add a repository" });
    const repository = dialog.getByRole("textbox", { exact: true, name: "Repository" });
    await dialog.getByRole("button", { exact: true, name: "Add" }).press("Enter");
    await expect(repository, "Add asks for the repository").toBeFocused();
    expect(await repository.evaluate((box: HTMLInputElement) => box.validity.valueMissing)).toBe(
      true
    );
  } finally {
    held.resolve();
  }
});

const PAGES = [
  {
    boxes: ["Default repository"],
    buttons: [
      "Edit Legion daemon",
      "Save",
      "Cancel",
      "Add a person",
      "Add a repository",
      "Refresh legion/arch",
      "Remove legion/arch",
      "Refresh acme/infra",
      "Remove acme/infra",
    ],
    opens: "Edit Default repository",
    path: settingsOf("CORE"),
  },
  { boxes: [], buttons: ["New token"], path: "/settings" },
  {
    boxes: ["Key", "Name"],
    buttons: ["Create project", "Cancel"],
    opens: "New project",
    path: "/projects",
  },
] as const;

// SLOW(>=2s): a default repository and two sources written, three pages opened, and 30 taps
test("on a touch screen 1440 px wide, a tap 20 px above or below the middle of each shared button and text box of Settings, of New project and of a project's settings reaches it", async ({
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
    for (const shown of PAGES) {
      await page.goto(shown.path);
      if ("opens" in shown) {
        await page.getByRole("button", { exact: true, name: shown.opens }).click();
      }
      for (const name of shown.buttons) {
        await expect(page.getByRole("button", { exact: true, name })).toBeVisible();
      }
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
        for (const name of shown.buttons) {
          await page.evaluate(() => delete document.body.dataset.tapped);
          await tapBeside(page.getByRole("button", { exact: true, name }), from);
          await expect
            .soft(page.locator("body"), `a tap ${from} px from the middle of ${name}`)
            .toHaveAttribute("data-tapped", name);
        }
        for (const name of shown.boxes) {
          const box = page.getByRole("textbox", { exact: true, name });
          await box.blur();
          await tapBeside(box, from);
          await expect.soft(box, `a tap ${from} px from the middle of ${name}`).toBeFocused();
        }
      }
    }
  } finally {
    await context.close();
  }
});
