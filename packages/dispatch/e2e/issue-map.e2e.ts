/** @stack real the server sends live updates after tree writes. */
import { createIssue, createProject, patchIssue } from "./api";
import { seedMap } from "./issue-map-seed";
import { expect, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";

function childrenPanel(page: Page) {
  return page.locator("#issue-children-panel");
}

function childRows(page: Page) {
  return childrenPanel(page).locator(":scope > ul > li");
}

function watchMap(page: Page): string[] {
  const requests: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (/\/issues\/[^/]+\/map$|^\/assets\/IssueMap-[\w-]+\.js$/.test(path)) requests.push(path);
  });
  return requests;
}

// SLOW(>=2s): write 30 children and their dependencies through the real API, then draw and pan the map.
test("Children maps 30 issues and nine dependencies at readable size @phone", async ({
  page,
}, testInfo) => {
  const phone = testInfo.project.name === "iphone";
  if (!phone) await page.setViewportSize({ width: 1440, height: 900 });
  await createProject({ key: "MAP", name: "Map" });
  const root = await createIssue({ project: "MAP", title: "Move the workspace" });
  const children: string[] = [];
  for (let index = 0; index < 30; index++) {
    const child = await createIssue({
      force: true,
      parent: root.key,
      project: "MAP",
      title: `Workspace task ${index + 1}`,
    });
    children.push(child.key);
  }
  const issueAt = (index: number) => {
    const key = children[index];
    if (key === undefined) throw new Error(`Missing seeded child ${index}`);
    return key;
  };
  const dependencies = [
    [0, 2],
    [1, 2],
    [2, 3],
    [4, 1],
    [5, 3],
    [5, 6],
    [7, 3],
    [7, 8],
    [8, 3],
  ] as const;
  const ends = new Set(dependencies.map(([, to]) => to));
  for (const to of ends) {
    await patchIssue(issueAt(to), {
      blocked_by: dependencies.filter(([, end]) => end === to).map(([from]) => issueAt(from)),
    });
  }
  await page.goto(`/issues/${root.key}/children`);
  const map = childrenPanel(page).getByTestId("issue-map");
  const viewport = map.getByRole("region", { name: "Pan issue map" });
  await expect(viewport).toBeVisible();
  await expect(viewport).toHaveAttribute("aria-busy", "false");
  const labels = map.locator("[data-map-label]");
  await expect(map.locator("[data-map-child]")).toHaveCount(children.length);
  await expect(map.locator("[data-map-dependency]")).toHaveCount(dependencies.length);
  expect(
    await map.locator("polyline[data-map-dependency]").evaluateAll((lines) =>
      lines
        .filter(
          (line) =>
            line instanceof SVGPolylineElement &&
            line.getTotalLength() > 0 &&
            getComputedStyle(line).stroke !== "none" &&
            getComputedStyle(line).visibility === "visible"
        )
        .map((line) => line.getAttribute("data-map-dependency"))
        .sort()
    )
  ).toEqual(dependencies.map(([from, to]) => `${issueAt(from)}:${issueAt(to)}`).sort());

  const minimumLabel = () =>
    labels.evaluateAll((elements) =>
      Math.min(
        ...elements.map((element) =>
          element instanceof HTMLElement && element.offsetHeight > 0
            ? (Number.parseFloat(getComputedStyle(element).fontSize) *
                element.getBoundingClientRect().height) /
              element.offsetHeight
            : 0
        )
      )
    );
  expect(await labels.count()).toBeGreaterThanOrEqual(children.length);
  expect(await minimumLabel()).toBeGreaterThanOrEqual(12);
  await map.getByRole("button", { name: "Zoom in" }).click();
  expect(await minimumLabel()).toBeGreaterThan(12);
  const zoomOut = map.getByRole("button", { name: "Zoom out" });
  await zoomOut.click();
  await expect(zoomOut).toHaveAttribute("aria-disabled", "true");
  expect(await minimumLabel()).toBeGreaterThanOrEqual(12);
  await map.getByRole("button", { name: "Reset map view" }).click();

  const reached = await viewport.evaluate((box, pan) => {
    const keys = new Set<string>();
    const view = box.getBoundingClientRect();
    const cards = box.querySelectorAll("[data-map-child]");
    const stepX = pan ? Math.floor(box.clientWidth / 2) : box.scrollWidth;
    const stepY = pan ? Math.floor(box.clientHeight / 2) : box.scrollHeight;
    for (let y = 0; y < box.scrollHeight; y += stepY) {
      for (let x = 0; x < box.scrollWidth; x += stepX) {
        box.scrollTo(x, y);
        for (const card of cards) {
          const rect = card.getBoundingClientRect();
          if (
            rect.left >= view.left &&
            rect.right <= view.left + box.clientWidth &&
            rect.top >= view.top &&
            rect.bottom <= view.top + box.clientHeight
          ) {
            keys.add(card.getAttribute("data-map-child") ?? "");
          }
        }
      }
    }
    return { keys: [...keys].sort(), panned: box.scrollLeft > 0 && box.scrollTop > 0 };
  }, phone);
  expect(reached.keys).toEqual([...children].sort());
  if (phone) {
    expect(reached.panned).toBe(true);
    await map.getByRole("button", { name: "Reset map view" }).click();
    await viewport.scrollIntoViewIfNeeded();
    const bounds = await viewport.boundingBox();
    if (bounds === null) throw new Error("The phone's map viewport is missing");
    const input = await page.context().newCDPSession(page);
    const start = {
      x: Math.round(bounds.x + bounds.width * 0.75),
      y: Math.round(bounds.y + bounds.height * 0.75),
    };
    await input.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [start] });
    for (let step = 1; step <= 5; step++) {
      await input.send("Input.dispatchTouchEvent", {
        type: "touchMove",
        touchPoints: [{ x: start.x - step * 25, y: start.y }],
      });
    }
    await input.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    await expect.poll(() => viewport.evaluate((element) => element.scrollLeft)).toBeGreaterThan(0);
  }
});

// SLOW(>=2s): nine issues written through the API and read back, and two pages drawn.
test("Children opens its map and direct child list without a project-wide read @phone", async ({
  page,
}) => {
  const { a, b, c, r, x } = await seedMap();
  const traffic = await watchLoad(page);
  const mapRequests = watchMap(page);
  await page.goto(`/issues/${r.key}/activity`);
  await expectNothingLater(page, traffic, () =>
    expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible()
  );
  expect(mapRequests).toEqual([]);
  traffic.reset();
  await page.getByRole("tab", { name: "Children", exact: true }).click();
  await expectNothingLater(page, traffic, async () => {
    await expect(childRows(page)).toHaveCount(3);
    for (const child of [a, b, c]) {
      await expect(
        childRows(page).getByRole("link", { name: `${child.key} · ${child.title}`, exact: true })
      ).toHaveAttribute("href", `/issues/${child.key}`);
    }
    await expect(childRows(page).filter({ hasText: b.key })).toContainText("1/4 done");
  });
  await expect(childrenPanel(page).getByRole("region", { name: "Pan issue map" })).toBeVisible();
  expect(mapRequests.filter((path) => path.endsWith("/map"))).toEqual([
    `/api/v1/issues/${r.key}/map`,
  ]);
  expect(
    traffic.requests
      .filter(
        ({ method, path }) => method === "GET" && /^\/api\/v1\/issues\?(?:.*&)?project=/.test(path)
      )
      .map(({ path }) => path),
    "project-wide issue reads after opening the Children tab"
  ).toEqual([]);

  mapRequests.length = 0;
  await page.goto(`/issues/${x.key}/children`);
  await expectNothingLater(page, traffic, () =>
    expect(childrenPanel(page).getByText("No child issues")).toBeVisible()
  );
  await expect(childRows(page)).toHaveCount(0);
  expect(mapRequests).toEqual([]);
});

// SLOW(>=2s): seed the tree, then wait for the live child event before reopening the tab.
test("a first child loads its map when Children is reopened", async ({ page }) => {
  const { x } = await seedMap();
  const traffic = await watchLoad(page);
  const mapRequests = watchMap(page);
  await page.goto(`/issues/${x.key}/children`);
  await expect(childrenPanel(page).getByText("No child issues")).toBeVisible();
  await page.getByRole("tab", { name: "Activity", exact: true }).click();
  await expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible();
  const child = await createIssue({
    force: true,
    parent: x.key,
    project: "MAP",
    title: "First child",
  });
  await expectNothingLater(page, traffic, () => expect(childRows(page)).toContainText(child.key));
  expect(mapRequests).toEqual([]);
  await page.getByRole("tab", { name: "Children", exact: true }).click();
  await expectNothingLater(page, traffic, () =>
    expect(
      childRows(page).getByRole("link", { name: `${child.key} · ${child.title}` })
    ).toBeVisible()
  );
  await expect(
    childrenPanel(page).getByTestId("issue-map").locator(`[data-map-child="${child.key}"]`)
  ).toBeVisible();
  expect(mapRequests.filter((path) => path.endsWith("/map"))).toEqual([
    `/api/v1/issues/${x.key}/map`,
  ]);
});

// SLOW(>=2s): seed the tree, then wait for the live reparenting event.
test("reparenting a subtree updates the old parent's child list without a reload", async ({
  page,
}) => {
  const { b, b2, r, x } = await seedMap();
  await page.goto(`/issues/${r.key}/children`);
  const branch = childRows(page).filter({ hasText: `${b.key} · ${b.title}` });
  await expect(branch).toContainText("1/4 done");
  const map = childrenPanel(page).getByTestId("issue-map");
  const moved = map.locator(`[data-map-child="${b2.key}"]`);
  await expect(moved).toBeVisible();
  await page.evaluate(() => {
    Object.assign(window, { childrenPageSentinel: "same document" });
  });
  await patchIssue(b2.key, { parent: x.key });
  await expect(branch).toContainText("1/2 done");
  await expect(moved).toHaveCount(0);
  expect(await page.evaluate(() => Reflect.get(window, "childrenPageSentinel"))).toBe(
    "same document"
  );
});
