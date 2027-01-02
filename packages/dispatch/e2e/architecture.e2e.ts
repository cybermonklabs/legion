/** @stack real a status write must move the server-computed bar; the server's import refusal is the
 *  assertion */
import { createHash } from "node:crypto";

import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import {
  createIssue,
  createProject,
  getArchitecture,
  getIssue,
  patchIssue,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { designFindings, expectFieldRow } from "./design-audits";
import { seedFakeGithub } from "./fake-github-helpers";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { gotoIssue, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { onBody } from "./keyboard-issue";
import { expectClearPresses } from "./press-areas";
import { expect, type Locator, type Page, test } from "./test";
import { expectQueriesSettled, watchApiRequests, watchTableChunk } from "./traffic";
import { asUser } from "./users";

async function expectTouchTarget(locator: Locator): Promise<void> {
  const box = await locator.boundingBox();
  expect(box?.height ?? 0).toBeGreaterThanOrEqual(44);
}

const longTitle =
  "Observability pipeline for ingesting, enriching, and retaining structured service telemetry";

const model = {
  "api.md": "---\ntitle: API\nparent: platform\n---\nThe HTTP surface.\n",
  "docs.md": "---\ntitle: Docs\n---\nThe handbook.\n",
  "github.md": "---\ntitle: GitHub\nexternal: true\n---\nThe forge.\n",
  "observability.md": `---\ntitle: ${longTitle}\n---\nTraces and metrics.\n`,
  "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n",
  "web.md":
    "---\ntitle: Web\nparent: platform\ndepends_on: {api: build}\npaths: [packages/web]\n---\nThe **SPA**.\n",
};
const modelCommit = createHash("sha1").update(JSON.stringify(model)).digest("hex");

async function importArchitectureModel(files: Record<string, string> = model): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({ "legion/arch": { contents: "read", files, installation_id: 101 } });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  const source = await syncArchitectureSource("CORE", "legion/arch");
  expect(source.last_error).toBeNull();
}

async function seedArchitecture() {
  await importArchitectureModel();
  const login = await createIssue({ project: "CORE", title: "Web login" });
  const shipped = await createIssue({ project: "CORE", title: "Web shipped" });
  const child = await createIssue({ parent: login.key, project: "CORE", title: "Login child" });
  const contract = await createIssue({ project: "CORE", title: "API contract" });
  const loose = await createIssue({
    project: "CORE",
    title: "Loose end: consolidate every remaining flag into the shared runtime configuration",
  });
  const hire = await createIssue({ project: "CORE", title: "Hire someone" });
  await patchIssue(login.key, { components: { ids: ["web"], mode: "explicit" } });
  await patchIssue(login.key, { status: "in_progress" });
  await patchIssue(shipped.key, { components: { ids: ["web"], mode: "explicit" } });
  await patchIssue(shipped.key, { status: "done" });
  await patchIssue(contract.key, { components: { ids: ["api"], mode: "explicit" } });
  await patchIssue(hire.key, { components: { mode: "none", reason: "hiring, not code" } });
  return { child, contract, hire, login, loose, shipped };
}

async function arrowDrawing(
  item: Locator,
  toward: "component" | "dependency"
): Promise<{ pointsToward: boolean; strokeStyle: string } | null> {
  const arrow = item.locator('svg[aria-hidden="true"]');
  await expect(arrow).toBeVisible();
  return arrow.evaluate((svg, toward) => {
    const minimumSpan = svg.getBoundingClientRect().width / 2;
    const strokes = Array.from(
      svg.querySelectorAll<SVGGeometryElement>("path, line, polyline, polygon")
    ).filter((shape) => {
      for (let node: Element | null = shape; node; node = node.parentElement) {
        if (Number.parseFloat(getComputedStyle(node).opacity) === 0) return false;
      }
      const style = getComputedStyle(shape);
      return (
        style.visibility === "visible" &&
        style.stroke !== "none" &&
        Number.parseFloat(style.strokeWidth) > 0 &&
        Number.parseFloat(style.strokeOpacity) > 0
      );
    });
    const shaft = strokes.find((shape) => shape.getBoundingClientRect().width > minimumSpan);
    const link = svg.closest("li")?.querySelector("a");
    if (!shaft || !link) return null;
    const end = shaft.getBoundingClientRect();
    const distance = link.getBoundingClientRect().left - end.right;
    const tip = toward === "dependency" ? end.right : end.left;
    const inward = toward === "dependency" ? -1 : 1;
    const center = end.top + end.height / 2;
    const pointsToward =
      distance >= 0 &&
      distance < minimumSpan &&
      strokes.some((shape) => {
        const transform = shape.getScreenCTM();
        if (!transform) return false;
        const length = shape.getTotalLength();
        const points = Array.from({ length: 25 }, (_, index) =>
          shape.getPointAtLength((index * length) / 24).matrixTransform(transform)
        );
        const hasTip = points.some(({ x, y }) => Math.abs(x - tip) < 1 && Math.abs(y - center) < 1);
        const upperWing = points.some(({ x, y }) => (x - tip) * inward > 1 && y < center - 1);
        const lowerWing = points.some(({ x, y }) => (x - tip) * inward > 1 && y > center + 1);
        return hasTip && upperWing && lowerWing;
      });
    const style = getComputedStyle(shaft);
    const width = Number.parseFloat(style.strokeWidth);
    const hasLongDashes = style.strokeDasharray
      .split(/[\s,]+/)
      .some((length, index) => index % 2 === 0 && Number.parseFloat(length) > width);
    const strokeStyle =
      style.strokeDasharray === "none" ? "solid" : hasLongDashes ? "dashed" : "dotted";
    return { pointsToward, strokeStyle };
  }, toward);
}

function row(page: Page, title: string): Locator {
  return page.getByRole("article", { name: new RegExp(`^${title},`) });
}

async function screenshot(page: Page, projectName: string, name: string): Promise<void> {
  const dir = process.env.DISPATCH_ARCHITECTURE_SCREENSHOT_DIR;
  if (dir === undefined) {
    return;
  }
  const width = projectName === "iphone" ? "390" : "1280";
  await page.screenshot({ fullPage: true, path: `${dir}/${name}-${width}.png` });
}

// SLOW(>=2s): one row for the whole Architecture page - the seeded model and its six issues, the
test("a project with a source opens on its Architecture: bars, drill-down, details, a bar that moves on a status change, and the Unassigned picker", async ({
  browser,
}) => {
  const issues = await seedArchitecture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/projects/CORE");
    await expect(page).toHaveURL(/\/projects\/CORE\/architecture$/);
    await expect(page.getByRole("tab", { name: "Architecture" })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    const source = page.getByTestId("architecture-source");
    await expect(source).toContainText("legion/arch/main");
    await expect(source).toContainText(`at ${modelCommit.slice(0, 8)}`);
    await expect(source).toContainText("checked");
    const scope = page.getByTestId("architecture-scope");
    await expect(scope).toContainText("1/6 issues done");
    await expect(scope).toContainText("2 components with no tracked work");
    await expect(scope).toContainText("1 unassigned");
    await expect(scope).toContainText("1 not architectural");

    const platform = row(page, "Platform");
    await expect(platform).toContainText("1/4 issues done");
    await expect(platform.getByTestId("progress-fill")).toHaveCSS("width", /^\d+(\.\d+)?px$/);
    const github = row(page, "GitHub");
    await expect(github).toContainText("external");
    await expect(github).not.toContainText("issues done");
    await expect(github.locator("[data-tone]")).toHaveCount(0);
    const docs = row(page, "Docs");
    await expect(docs).toContainText("No tracked work");
    await expect(docs.locator('[data-tone="no-work"]')).toHaveClass(/border-dashed/);
    const chevron = page.getByRole("link", { name: "Open the components inside Platform" });

    await chevron.click();
    await expect(page).toHaveURL(/\?component=platform$/);
    await expect(page.getByRole("navigation", { name: "Component level" })).toHaveText(
      /All components\s*\/\s*Platform/
    );
    await expect(row(page, "Web")).toContainText("1/3 issues done");
    await expect(row(page, "API")).toContainText("0/1 issues done");
    await expect(row(page, "Platform")).toHaveCount(0);

    await row(page, "Web").getByRole("link", { exact: true, name: "Web" }).click();
    await expect(page).toHaveURL(/\?component=web$/);
    const details = page.getByTestId("component-details");
    await expect(details.getByRole("heading", { level: 2, name: "Web" })).toBeVisible();
    const openWork = details.getByRole("list", { name: "Open work on Web" });
    await expect(openWork.getByRole("listitem")).toHaveText([/Login child/, /Web login/]);
    await expect(page.getByTestId(`work-${issues.login.key}`)).toContainText("In progress");
    await expect(page.getByTestId(`work-${issues.child.key}`)).toContainText("inherited");
    await expect(page.getByTestId(`work-${issues.shipped.key}`)).toHaveCount(0);
    await details.getByRole("button", { name: "Show 1 done" }).click();
    await expect(page.getByTestId(`work-${issues.shipped.key}`)).toContainText("Web shipped");
    await expect(details.locator("strong", { hasText: "SPA" })).toBeVisible();
    await expect(details.getByText("packages/web")).toBeVisible();
    await expect(details.getByRole("link", { exact: true, name: "API" })).toHaveAttribute(
      "href",
      "/projects/CORE/architecture?component=api"
    );
    await screenshot(page, "chromium", "architecture-tree");

    await page.getByRole("button", { name: `Expand children of ${issues.login.key}` }).click();
    await expect(
      page.getByRole("list", { name: `Children of ${issues.login.key}` }).getByRole("listitem")
    ).toHaveText([/Login child/]);

    await patchIssue(issues.contract.key, { status: "done" });
    await expect(row(page, "API")).toContainText("1/1 issues done");
    await expect(scope).toContainText("2/6 issues done");

    await scope.getByRole("button", { name: "1 unassigned" }).click();
    await expect(page).toHaveURL(/\?component=web&view=unassigned$/);
    const unassigned = page.getByTestId("unassigned-list");
    const looseLink = unassigned.getByRole("link", {
      name: `${issues.loose.key} · Loose end: consolidate every remaining flag into the shared runtime configuration`,
    });
    await expect(looseLink).toBeVisible();
    const attach = unassigned.getByRole("button", {
      name: `Attach ${issues.loose.key} to components`,
    });
    await attach.click();
    const search = page.getByRole("combobox", { name: "Search components" });
    await expect(page.getByRole("option", { name: "web · Web" })).toBeVisible();
    await expect(page.getByRole("option", { name: "github · GitHub" })).toHaveCount(0);
    await screenshot(page, "chromium", "architecture-unassigned-picker");
    await page.getByRole("option", { name: "web · Web" }).click();
    await search.press("Escape");
    await expect
      .poll(() => getIssue(issues.loose.key).then((issue) => issue.components))
      .toMatchObject({ ids: ["web"], mode: "explicit" });
    await expect(scope).toContainText("0 unassigned");
    await expect(row(page, "Web")).toContainText("1/4 issues done");
    await expect(
      unassigned.getByText("Every issue is attached to a component or declared not architectural.")
    ).toBeVisible();

    await scope.getByRole("button", { name: "1 not architectural" }).click();
    const none = page.getByTestId("not-architectural-list");
    await expect(none).toContainText("hiring, not code");
    await none.getByRole("button", { name: "Reconsider" }).click();
    await expect
      .poll(() => getIssue(issues.hire.key).then((issue) => issue.components.mode))
      .toBe("inherit");
    await expect(scope).toContainText("1 unassigned");
    await expect(scope).toContainText("0 not architectural");
  } finally {
    await context.close();
  }
});

for (const [width, height] of [
  [1280, 28],
  [390, 36],
] as const) {
  // SLOW(>=2s): the model and its six issues, then the page opened with a mouse and by touch.
  test(`at ${width} px the fold of a component's done work is ${height} px high with its triangle first, and by touch it and each issue's fold take a press of 44 px over nothing`, async ({
    browser,
  }) => {
    await seedArchitecture();
    for (const hasTouch of [false, true]) {
      const context = await asUser(browser, "alice", {
        hasTouch,
        viewport: { height: 900, width },
      });
      try {
        const page = await context.newPage();
        await page.goto("/projects/CORE/architecture?component=web");
        const details = page.getByTestId("component-details");
        const fold = details.getByRole("button", { name: /^(Show|Hide) 1 done$/ });
        const triangle = fold.locator("svg");
        for (const [name, turn] of [
          ["Show 1 done", "none"],
          ["Hide 1 done", "90deg"],
        ] as const) {
          const where = `${name} at ${width} px ${hasTouch ? "by touch" : "with a mouse"}`;
          await expect(fold, where).toHaveText(name);
          await expect(triangle, where).toHaveCSS("rotate", turn);
          const face = await fold.boundingBox();
          expect(face?.height, where).toBe(height);
          const mark = await triangle.boundingBox();
          expect((mark?.x ?? 0) - (face?.x ?? 0), `the triangle of ${where}`).toBe(0);
          if (hasTouch) {
            await expectClearPresses(
              details.getByRole("button", { name: /^((Show|Hide) 1 done|Expand children of .*)$/ }),
              where
            );
          }
          if (name === "Show 1 done") await fold.click();
        }
      } finally {
        await context.close();
      }
    }
  });
}

// SLOW(>=2s): import the model, then follow two dependencies and return at desktop and narrow widths.
test("Component dependency diagram shows and follows build and runtime arrows", async ({
  browser,
}, testInfo) => {
  await importArchitectureModel({
    ...model,
    "web.md": model["web.md"].replace("{api: build}", "{api: build, observability: runtime}"),
  });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  const page = await context.newPage();
  const traffic = watchApiRequests(page);
  const architecture = "/projects/CORE/architecture";
  const treePath = `/api/v2${architecture}`;
  const sourcesPath = `/api/v1${architecture}-sources`;
  const architectureReads = () =>
    traffic.requests
      .filter(({ method, path }) => method === "GET" && /\/architecture(?:[-/?]|$)/.test(path))
      .map(({ path }) => path);

  try {
    await page.goto(`${architecture}?component=web`);
    await expect(page).toHaveURL(`${architecture}?component=web`);
    const details = page.getByTestId("component-details");
    await expect(
      details.getByRole("heading", { exact: true, level: 2, name: "Web" })
    ).toBeVisible();
    const diagram = details.getByRole("figure", { exact: true, name: "Web depends on" });
    await expect(diagram).toBeVisible();
    const dependencies = diagram.getByRole("list", { exact: true, name: "Web depends on" });
    await expect(dependencies, "The dependency list has its accessible name").toBeVisible();

    await expectQueriesSettled(page, traffic, () => expect(diagram).toBeVisible());
    const openingReads = architectureReads();
    expect(openingReads, "the page fetches the Architecture tree").toContain(treePath);
    expect(
      openingReads.filter((path) => path !== treePath && path !== sourcesPath),
      "opening the diagram needs only existing Architecture reads"
    ).toEqual([]);

    await expect(diagram.getByText("Web", { exact: true })).toBeVisible();
    const apiLink = diagram.getByRole("link", { exact: true, name: "API" });
    const runtimeLink = diagram.getByRole("link", { exact: true, name: longTitle });
    for (const { id, kind, title } of [
      { id: "api", kind: "build", title: "API" },
      { id: "observability", kind: "runtime", title: longTitle },
    ]) {
      const target = dependencies.getByRole("listitem").filter({
        has: page.getByRole("link", { exact: true, name: title }),
      });
      const link = target.getByRole("link", { exact: true, name: title });
      const kindLabel = target.getByText(new RegExp(`^${kind}$`, "i"));
      await expect(link).toHaveAttribute("href", `${architecture}?component=${id}`);
      await expect(link).toHaveAccessibleDescription(new RegExp(`\\b${kind}\\b`, "i"));
      await expect(kindLabel).toBeVisible();
      await expect(kindLabel).toHaveAttribute("id", /\S/);
      expect((await link.getAttribute("aria-describedby"))?.split(/\s+/)).toContain(
        await kindLabel.getAttribute("id")
      );

      expect(
        await arrowDrawing(target, "dependency"),
        `${kind} arrow points at ${title} and shows its kind`
      ).toEqual({ pointsToward: true, strokeStyle: kind === "runtime" ? "dashed" : "solid" });
    }

    await diagram.screenshot({ path: testInfo.outputPath("dependency-diagram-1280.png") });

    for (const forcedColors of ["none", "active"] as const) {
      await page.emulateMedia({ forcedColors });
      await apiLink.focus();
      await page.keyboard.press("Shift+Tab");
      await expect(apiLink).not.toBeFocused();
      const restingIndicator = await apiLink.evaluate((node) => {
        const { boxShadow, outline } = getComputedStyle(node);
        return { boxShadow, outline };
      });
      await page.keyboard.press("Tab");
      await expect(apiLink).toBeFocused();
      await expect
        .poll(
          () =>
            apiLink.evaluate((node, resting) => {
              const { boxShadow, outline, outlineStyle, outlineWidth } = getComputedStyle(node);
              return (
                node.matches(":focus-visible") &&
                ((boxShadow !== "none" && boxShadow !== resting.boxShadow) ||
                  (outline !== resting.outline &&
                    outlineStyle !== "none" &&
                    parseFloat(outlineWidth) > 0))
              );
            }, restingIndicator),
          `Tab shows the dependency link's focus indicator with forced colors ${forcedColors}`
        )
        .toBe(true);
    }
    await diagram.screenshot({ path: testInfo.outputPath("dependency-diagram-forced-colors.png") });
    await page.emulateMedia({ forcedColors: "none" });
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(`${architecture}?component=api`);
    const apiHeading = details.getByRole("heading", { exact: true, level: 2, name: "API" });
    await expect(apiHeading).toBeFocused();
    await expect(apiHeading).toBeInViewport();
    await expect(details.getByText("Nothing", { exact: true })).toBeVisible();
    await expect(details.getByRole("figure", { name: "API depends on" })).toHaveCount(0);
    await expect(details.getByRole("figure", { name: "API is used by" })).toBeVisible();

    await page.goBack();
    await expect(page).toHaveURL(`${architecture}?component=web`);
    await expect(diagram).toBeVisible();
    await expect(apiLink).toBeFocused();
    await expect(apiLink).toBeInViewport();

    const webRow = page.locator('[data-component-row="web"]');
    await webRow.focus();
    await expect(webRow).toBeFocused();
    await page.keyboard.press("h");
    await expect(page).toHaveURL(architecture);
    await expect(page.locator('[data-component-row="platform"]')).toBeFocused();
    await page.goBack();
    await expect(page).toHaveURL(`${architecture}?component=web`);
    await expect(diagram).toBeVisible();
    await expect(
      apiLink,
      "Back after h keeps the earlier dependency link unfocused"
    ).not.toBeFocused();

    await page.setViewportSize({ height: 844, width: 390 });
    await expect
      .poll(
        () =>
          runtimeLink.evaluate((link, title) => {
            const text = document.createRange();
            const walker = document.createTreeWalker(link, NodeFilter.SHOW_TEXT);
            const lines: DOMRect[] = [];
            for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
              if (node.textContent?.replace(/\s+/g, " ").trim() !== title) continue;
              text.selectNodeContents(node);
              lines.push(...text.getClientRects());
            }
            const { left, right } = link.getBoundingClientRect();
            const viewport = document.documentElement.clientWidth;
            return {
              wraps: new Set(lines.map((line) => line.top)).size > 1,
              fits:
                left >= 0 &&
                right <= viewport + 1 &&
                document.documentElement.scrollWidth <= viewport + 1 &&
                lines.every((line) => line.left >= left - 1 && line.right <= right + 1),
            };
          }, longTitle),
        "the full dependency title wraps inside its link and fits the narrow viewport"
      )
      .toEqual({ fits: true, wraps: true });
    await diagram.screenshot({ path: testInfo.outputPath("dependency-diagram-390.png") });

    await runtimeLink.click();
    await expect(page).toHaveURL(`${architecture}?component=observability`);
    await expect(
      details.getByRole("heading", { exact: true, level: 2, name: longTitle })
    ).toBeVisible();
    await page.goBack();
    await expect(page).toHaveURL(`${architecture}?component=web`);
    await expectQueriesSettled(page, traffic, () => expect(diagram).toBeVisible());
    expect(
      architectureReads(),
      "following dependencies and going Back add no Architecture reads"
    ).toEqual(openingReads);
  } finally {
    await context.close();
  }
});

for (const tab of ["Architecture", "Documents", "Issues Board"] as const) {
  // SLOW(>=2s): Sync the project source, seed the six issues and switch to List.
  test(`Project ${tab} fetches the table only after opening Issues List`, async ({ browser }) => {
    const { login } = await seedArchitecture();
    const context = await asUser(browser, "alice");
    const page = await context.newPage();
    await page.addInitScript(() =>
      localStorage.setItem("dispatch.project.issue-view:alice", "board")
    );
    const tableChunk = watchTableChunk(page);
    try {
      if (tab === "Architecture") {
        await page.goto("/projects/CORE");
        await expect(page.getByTestId("architecture-source")).toBeVisible();
      } else if (tab === "Documents") {
        await page.goto("/projects/CORE/documents");
        await expect(page.getByRole("button", { name: "New document" })).toBeVisible();
      } else {
        await page.goto("/projects/CORE/issues");
        await expect(page.getByTestId("board-column-header").first()).toBeVisible();
      }
      expect(
        tableChunk.requests,
        `${tab} requests for ${tableChunk.chunk}, the table's script`
      ).toEqual([]);

      if (tab !== "Issues Board") await page.getByRole("tab", { name: "Issues" }).click();
      const list = page.getByRole("button", { name: "List", exact: true });
      await expect(list).toHaveAttribute("aria-pressed", "false");
      await tableChunk.clickList(list);
      await expect(list).toHaveAttribute("aria-pressed", "true");
      const table = page.getByRole("table", { name: "Project issues table" });
      await expect(
        table.getByRole("link", { name: `${login.key} ${login.title}`, exact: true })
      ).toBeVisible();
      await tableChunk.expectAfterListClick();
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): imports a model, then follows four dependency links by key and by mouse, going Back after each.
test("a component's Used by draws each dependent with an arrow into the component; Enter opens a dependent and Back returns the focus to its link in the same list", async ({
  browser,
}) => {
  await importArchitectureModel({
    ...model,
    "api.md":
      "---\ntitle: API\nparent: platform\ndepends_on: {worker: runtime}\n---\nThe HTTP surface.\n",
    "worker.md":
      "---\ntitle: Worker\nparent: platform\ndepends_on: {api: runtime}\n---\nThe queue.\n",
  });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  const page = await context.newPage();
  const architecture = "/projects/CORE/architecture";
  try {
    await page.goto(`${architecture}?component=api`);
    const details = page.getByTestId("component-details");
    const heading = (name: string) => details.getByRole("heading", { exact: true, level: 2, name });
    await expect(heading("API")).toBeVisible();
    const usedBy = details
      .getByRole("figure", { exact: true, name: "API is used by" })
      .getByRole("list", { exact: true, name: "API is used by" });
    const dependsOn = details
      .getByRole("figure", { exact: true, name: "API depends on" })
      .getByRole("list", { exact: true, name: "API depends on" });
    const item = (list: Locator, title: string) =>
      list
        .getByRole("listitem")
        .filter({ has: page.getByRole("link", { exact: true, name: title }) });
    for (const { kind, title } of [
      { kind: "build", title: "Web" },
      { kind: "runtime", title: "Worker" },
    ]) {
      const dependent = item(usedBy, title);
      await expect(dependent).toHaveCount(1);
      await expect(dependent.getByText(new RegExp(`^${kind}$`, "i"))).toBeVisible();
      expect(
        await arrowDrawing(dependent, "component"),
        `${title}'s ${kind} arrow points into API`
      ).toEqual({ pointsToward: true, strokeStyle: kind === "runtime" ? "dashed" : "solid" });
    }
    expect(await arrowDrawing(item(dependsOn, "Worker"), "dependency")).toEqual({
      pointsToward: true,
      strokeStyle: "dashed",
    });

    for (const { list, name, title } of [
      { list: usedBy, name: "Used by", title: "Web" },
      { list: usedBy, name: "Used by", title: "Worker" },
      { list: dependsOn, name: "Depends on", title: "Worker" },
    ]) {
      const link = item(list, title).getByRole("link", { exact: true, name: title });
      await link.focus();
      await page.keyboard.press("Enter");
      await expect(page).toHaveURL(`${architecture}?component=${title.toLowerCase()}`);
      await expect(heading(title)).toBeFocused();
      await page.goBack();
      await expect(page).toHaveURL(`${architecture}?component=api`);
      await expect(link, `Back from ${title} under ${name} focuses that link`).toBeFocused();
    }

    await item(usedBy, "Web").getByRole("link", { exact: true, name: "Web" }).click();
    await expect(page).toHaveURL(`${architecture}?component=web`);
    await expect(heading("Web")).toBeVisible();
    await expect(details.getByRole("figure", { exact: true, name: "Web is used by" })).toHaveCount(
      0
    );
    await expect(details.getByText("Used by", { exact: true })).toBeVisible();
  } finally {
    await context.close();
  }
});

test("the architecture reason box writes a line on Enter and saves on Ctrl/Cmd+Enter", async ({
  browser,
}) => {
  const issues = await seedArchitecture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/projects/CORE/architecture?view=unassigned");
    const unassigned = page.getByTestId("unassigned-list");
    await unassigned.getByRole("button", { name: "Not architectural…" }).click();
    const reason = unassigned.getByRole("textbox", {
      name: `Why ${issues.loose.key} is not architectural`,
    });
    await reason.fill("A flag sweep");

    await reason.press("Enter");
    await reason.pressSequentially("no component owns it");
    await expect(reason).toHaveValue("A flag sweep\nno component owns it");
    expect((await getIssue(issues.loose.key)).components.mode).toBe("inherit");

    await reason.press("ControlOrMeta+Enter");
    await expect
      .poll(() => getIssue(issues.loose.key).then((issue) => issue.components))
      .toMatchObject({ mode: "none", reason: "A flag sweep\nno component owns it" });
  } finally {
    await context.close();
  }
});

test("the Architecture page keeps its titles inside their links and its Unassigned controls touch-sized @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const issues = await seedArchitecture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/projects/CORE/architecture");
    const chevron = page.getByRole("link", { name: "Open the components inside Platform" });
    await expectTouchTarget(chevron);
    const longLink = row(page, longTitle).getByRole("link", { exact: true, name: longTitle });
    await expect
      .poll(() => longLink.evaluate((node) => node.scrollWidth <= node.clientWidth))
      .toBe(true);
    expect(
      await page.evaluate(() => (document.scrollingElement?.scrollWidth ?? 0) === window.innerWidth)
    ).toBe(true);

    await page.goto("/projects/CORE/architecture?component=web");
    const workRow = page.getByTestId(`work-${issues.login.key}`);
    const workLink = workRow.getByRole("link", { name: `${issues.login.key} · Web login` });
    await expect(workLink).toBeVisible();
    const [linkBox, rowBox] = await Promise.all([workLink.boundingBox(), workRow.boundingBox()]);
    expect(linkBox).not.toBeNull();
    expect(rowBox).not.toBeNull();
    expect((linkBox?.width ?? 0) / (rowBox?.width ?? 1)).toBeGreaterThan(0.6);
    await expect
      .poll(() => workLink.evaluate((node) => node.scrollWidth <= node.clientWidth + 1))
      .toBe(true);
    await screenshot(page, testInfo.project.name, "architecture-tree");

    await page.goto("/projects/CORE/architecture?component=web&view=unassigned");
    const unassigned = page.getByTestId("unassigned-list");
    const looseLink = unassigned.getByRole("link", {
      name: `${issues.loose.key} · Loose end: consolidate every remaining flag into the shared runtime configuration`,
    });
    await expect(looseLink).toBeVisible();
    await expect
      .poll(() => looseLink.evaluate((node) => node.scrollWidth <= node.clientWidth))
      .toBe(true);
    const attach = unassigned.getByRole("button", {
      name: `Attach ${issues.loose.key} to components`,
    });
    await attach.click();
    const search = page.getByRole("combobox", { name: "Search components" });
    await expect(page.getByRole("option", { name: "web · Web" })).toBeVisible();
    await expectTouchTarget(attach);
    await expectFieldRow(search);
    await screenshot(page, testInfo.project.name, "architecture-unassigned-picker");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the Architecture model imported and three issues left unassigned, then a write whose
test("a components write that settles after a live update took away the control the reader moved to leaves the focus on the body @phone", async ({
  browser,
}) => {
  const issues = await seedArchitecture();
  const second = await createIssue({ project: "CORE", title: "Second loose end" });
  const third = await createIssue({ project: "CORE", title: "Third loose end" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/projects/CORE/architecture?view=unassigned");
    const unassigned = page.getByTestId("unassigned-list");
    const rows = unassigned.locator('[data-testid^="attachment-"]');
    await expect(rows).toHaveCount(3);
    const keys = await rows.evaluateAll((items) =>
      items.map((item) => item.getAttribute("data-testid")?.replace(/^attachment-/, "") ?? "")
    );
    expect([...keys].sort()).toEqual([issues.loose.key, second.key, third.key].sort());
    const [saved, movedTo, left] = keys;

    const answer = Promise.withResolvers<() => Promise<void>>();
    await page.route(`**/api/v1/issues/${saved}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      const response = await route.fetch();
      answer.resolve(() => route.fulfill({ response }));
    });
    const savedRow = unassigned.getByTestId(`attachment-${saved}`);
    await savedRow.getByRole("button", { name: `Attach ${saved} to components` }).click();
    const search = page.getByRole("combobox", { name: "Search components" });
    await page.getByRole("option", { name: "web · Web" }).click();
    await search.press("Escape");
    await expect(savedRow.getByRole("status")).toHaveText("Saving…");
    const releaseAnswer = await answer.promise;
    expect((await getIssue(saved)).components).toMatchObject({ ids: ["web"], mode: "explicit" });

    const attach = unassigned.getByRole("button", { name: `Attach ${movedTo} to components` });
    await attach.focus();
    await expect(attach).toBeFocused();
    await patchIssue(movedTo, { components: { ids: ["api"], mode: "explicit" } });
    await expect(attach).toHaveCount(0);
    await expect
      .poll(() => onBody(page), "Attach went and the focus did not fall to the page's body")
      .toBe(true);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await releaseAnswer();
    await expect(savedRow, "the write settled and its row is still listed").toHaveCount(0);
    await expect(rows).toHaveCount(1);
    await expect(unassigned.getByTestId(`attachment-${left}`)).toBeVisible();
    await expectStillOnBody(page, offsets, before, "the write settled");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two sources imported before the page draws, one of them twice, then a refresh of each, one after the other
test("on a touch screen 1440 px wide, a tap inside one source's Refresh touch area refreshes that source, not the one on the next line; at 1440 px and at 820 px, no tap on a total or a Refresh lands on the chip under it, nor one on the chip on Clear filter under it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "acme/infra": {
      contents: "read",
      files: { "infra.md": "---\ntitle: Infra\n---\nWhere the services run.\n" },
      installation_id: 102,
    },
    "legion/arch": { contents: "read", files: model, installation_id: 101 },
  });
  for (const repo of ["legion/arch", "acme/infra"]) {
    await putArchitectureSource("CORE", { branch: "main", repo });
    expect((await syncArchitectureSource("CORE", repo)).last_error).toBeNull();
  }
  const moved = await createIssue({ project: "CORE", title: "Move the services" });
  await patchIssue(moved.key, { components: { ids: ["infra"], mode: "explicit" } });
  await seedFakeGithub({
    "acme/infra": {
      contents: "read",
      files: { "edge.md": "---\ntitle: Edge\n---\nWhere the traffic enters.\n" },
      installation_id: 102,
    },
    "legion/arch": { contents: "read", files: model, installation_id: 101 },
  });
  expect((await syncArchitectureSource("CORE", "acme/infra")).last_error).toBeNull();
  for (const { taps, width } of [
    { taps: true, width: 1440 },
    { taps: false, width: 820 },
  ]) {
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    const page = await context.newPage();

    try {
      await page.goto("/projects/CORE/architecture");
      const upper = page.getByRole("button", { exact: true, name: "Refresh legion/arch" });
      const lower = page.getByRole("button", { exact: true, name: "Refresh acme/infra" });
      if (taps) {
        for (const { from, link, repo } of [
          { from: 20, link: upper, repo: "legion/arch" },
          { from: -20, link: lower, repo: "acme/infra" },
        ]) {
          await expect(upper).not.toHaveAttribute("aria-disabled");
          await expect(lower).not.toHaveAttribute("aria-disabled");
          const [box, above, below] = await Promise.all(
            [link, upper, lower].map(async (each) => {
              const bounds = await each.boundingBox();
              if (bounds === null) throw new Error("a Refresh is not drawn");
              return bounds;
            })
          );
          expect(below.y, "acme/infra is on the line under legion/arch").toBeGreaterThan(above.y);
          const left = Math.max(above.x, below.x);
          const right = Math.min(above.x + above.width, below.x + below.width);
          expect(right, "the two Refresh links stand over one another").toBeGreaterThan(left);
          expect(Math.abs(from), "the tap is outside the link's own box").toBeGreaterThan(
            box.height / 2
          );
          const asked = page.waitForRequest(
            (request) =>
              request.method() === "POST" &&
              request.url().endsWith("/api/v2/projects/CORE/architecture-syncs")
          );
          await page.touchscreen.tap((left + right) / 2, box.y + box.height / 2 + from);
          const request = await asked;
          expect(
            request.postDataJSON(),
            `at ${width} px a tap ${from} px from the middle of ${repo}'s`
          ).toEqual({
            repos: [repo],
          });
          await request.response();
        }
      }

      const totals = page.getByTestId("architecture-scope");
      const chip = totals.getByRole("button", { name: "1 issue points at retired components" });
      await expect(lower).not.toHaveAttribute("aria-disabled");
      const overChip = await lower.evaluate(
        (link, under) => {
          if (under === null) throw new Error("the chip is not drawn");
          const own = link.getBoundingClientRect();
          const other = under.getBoundingClientRect();
          link.style.marginLeft = `${other.left + other.width / 2 - own.left - own.width / 2}px`;
          const moved = link.getBoundingClientRect();
          const below = under.getBoundingClientRect();
          return moved.bottom <= below.top && moved.left < below.right && moved.right > below.left;
        },
        await chip.elementHandle()
      );
      expect(overChip, `at ${width} px the Refresh stands over the chip`).toBe(true);
      expect(
        await designFindings(page, '[aria-label="Refresh acme/infra"]', "presses"),
        `at ${width} px a Refresh that stands over the chip takes every press on its 44 px square`
      ).toEqual([]);
      await totals.evaluate((line) => {
        line.style.width = "480px";
      });
      const underLink = await chip.evaluate((node) => {
        const own = node.getBoundingClientRect();
        return [...(node.parentElement?.querySelectorAll("button") ?? [])].some((link) => {
          const above = link.getBoundingClientRect();
          return above.bottom <= own.top && above.left < own.right && above.right > own.left;
        });
      });
      expect(underLink, `at ${width} px the chip stands under a total`).toBe(true);
      expect(
        await designFindings(page, '[data-testid="architecture-scope"]', "presses"),
        `at ${width} px each total and the chip take every press on their own 44 px square`
      ).toEqual([]);
      await totals.evaluate((line) => {
        line.style.width = "";
      });
      await totals.getByRole("button", { name: /with no tracked work$/ }).click();
      await expect(page.getByRole("button", { exact: true, name: "Clear filter" })).toBeVisible();
      expect(
        await designFindings(
          page,
          '[data-testid="architecture-scope"], nav[aria-label="Component level"]',
          "presses"
        ),
        `at ${width} px the chips and Clear filter under them take every press on their own 44 px square`
      ).toEqual([]);
    } finally {
      await context.close();
    }
  }
});

test("Refresh with a broken model keeps the last model up behind an error banner; /issues keeps its filter; a project without a source opens on Issues", async ({
  browser,
}) => {
  await seedArchitecture();
  await createProject({ key: "OPS", name: "Ops" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/projects/CORE/architecture");
    await expect(row(page, "Platform")).toBeVisible();

    await seedFakeGithub({
      "legion/arch": {
        contents: "read",
        files: { ...model, "Api.md": "Duplicate casing.\n" },
        installation_id: 101,
      },
    });
    const synced = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-syncs") &&
        response.ok()
    );
    await page
      .getByTestId("architecture-source")
      .getByRole("button", { name: "Refresh legion/arch" })
      .click();
    await synced;
    const banner = page.getByRole("alert");
    await expect(banner).toContainText("Last import failed:");
    await expect(banner).toContainText("duplicate component id");
    await expect(banner).toContainText(`showing the model from ${modelCommit.slice(0, 8)}`);
    await expect(row(page, "Platform")).toContainText("1/4 issues done");
    await expect(row(page, "Platform")).toHaveClass(/border-dashed/);
    await expect(page.getByTestId("architecture-source")).toContainText(
      `at ${modelCommit.slice(0, 8)}`
    );
    const tree = await getArchitecture("CORE");
    expect((tree.sources ?? []).map((source) => [source.repo, source.last_commit])).toEqual([
      ["legion/arch", modelCommit],
    ]);
    expect((tree.components ?? []).map((component) => component.id).sort()).toEqual([
      "api",
      "docs",
      "github",
      "observability",
      "platform",
      "web",
    ]);

    await page.goto("/projects/CORE/issues?label=frontend");
    await expect(page).toHaveURL(/\/projects\/CORE\/issues\?label=frontend$/);
    await expect(page.getByRole("tab", { name: "Issues" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(page.getByRole("button", { name: "Filter Labels: 1 picked" })).toBeVisible();

    await page.goto("/projects/OPS?label=frontend");
    await expect(page).toHaveURL(/\/projects\/OPS\/issues\?label=frontend$/);
    await expect(page.getByRole("tab", { name: "Architecture" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Filter Labels: 1 picked" })).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a project with no architecture source answers the read, so its pages make no failed request", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "No model here" });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const failures: string[] = [];
    page.on("response", (response) => {
      if (response.status() >= 400) {
        failures.push(`${response.status()} ${new URL(response.url()).pathname}`);
      }
    });

    const read = await page.request.get("/api/v1/projects/CORE/architecture-sources");
    expect(read.status()).toBe(200);
    expect(await read.json()).toEqual([]);

    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    await expect(
      detailsRow(page, PROPERTY_LABELS.components).getByTestId("issue-components")
    ).toBeVisible();
    await page.goto("/projects/CORE");
    await expect(page).toHaveURL("/projects/CORE/issues");
    await expect(page.getByRole("tab", { name: "Architecture" })).toHaveCount(0);
    expect(failures).toEqual([]);
  } finally {
    await context.close();
  }
});
