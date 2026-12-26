/** @stack real blocker statuses and expanded children come from the issue read. */
import { claimIssue, createIssue, createProject, getIssue, patchIssue } from "./api";
import { expect, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";

for (const newPage of [false, true]) {
  test(`Children draws one row per child, opens a child, and requests no map on the ${newPage ? "new" : "current"} page @phone`, async ({
    page,
  }, testInfo) => {
    await createProject({ key: "CORE", name: "Core" });
    await createProject({ key: "OTHER", name: "Another project" });
    const parent = await createIssue({ project: "CORE", title: "Parent issue" });
    const open = await createIssue({ project: "OTHER", title: "Open blocker" });
    const done = await createIssue({ project: "CORE", title: "Finished blocker" });
    const child = await createIssue({
      blocked_by: [done.key, open.key],
      parent: parent.key,
      project: "CORE",
      title: "Direct child",
    });
    const grandchild = await createIssue({
      parent: child.key,
      project: "CORE",
      title: "Grandchild issue",
    });
    await createIssue({ parent: child.key, project: "CORE", title: "Sibling stays in the branch" });
    await patchIssue(child.key, { status: "todo" });
    await patchIssue(open.key, { status: "in_progress" });
    await patchIssue(done.key, { status: "done" });
    expect((await getIssue(parent.key)).children).toMatchObject([
      {
        blockers: [
          { key: done.key, status: "done" },
          { key: open.key, status: "in_progress" },
        ],
        key: child.key,
        status: "todo",
        subtree_total: 3,
      },
    ]);
    if (newPage) {
      await page.goto("/settings");
      await page
        .getByRole("region", { name: "Preview" })
        .getByRole("checkbox", { name: "New issue page", exact: true })
        .check();
    }
    const traffic = await watchLoad(page);
    const chunks: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (/^\/assets\/IssueMap-[\w-]+\.js$/.test(path)) chunks.push(path);
    });
    await page.goto(`/issues/${parent.key}/children`);
    const childRow = page
      .locator(newPage ? "[data-node-row]" : "#issue-children-panel li")
      .filter({ hasText: child.title });
    await expectNothingLater(page, traffic, () => expect(childRow).toHaveCount(1));
    expect(traffic.requests.filter(({ path }) => /\/issues\/[^/]+\/map$/.test(path))).toEqual([]);
    expect(chunks).toEqual([]);
    const blocker = childRow.getByRole("link", { name: new RegExp(open.key) });
    await expect(blocker).toHaveAttribute("href", `/issues/${open.key}`);
    await expect(childRow).toContainText("In progress");
    await expect(childRow.getByRole("link", { name: new RegExp(done.key) })).toHaveCount(0);
    await expect(page.getByRole("link", { name: new RegExp(grandchild.title) })).toHaveCount(0);
    const expand = childRow.getByRole("button", { name: `Show the children of ${child.key}` });
    await expect(expand).toHaveAttribute("aria-expanded", "false");
    await expand.click();
    await expect(
      childRow.getByRole("button", { name: `Hide the children of ${child.key}` })
    ).toHaveAttribute("aria-expanded", "true");
    await expect(childRow.getByRole("link", { name: new RegExp(grandchild.title) })).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("children-expanded.png") });

    const documentRoot = page.locator("html");
    await documentRoot.evaluate((element) =>
      element.setAttribute("data-outline-move", "same-document")
    );
    const href = `/issues/${grandchild.key}`;
    const address = `a[href="${href}"]`;
    const keyedRow = `li:has(> div > ${address})`;
    const rootRow = newPage
      ? page.locator(`[data-node-row][data-node-id="${grandchild.key}"]`)
      : page.locator(`#issue-children-panel > ul > ${keyedRow}`);
    const nestedRow = childRow.locator(keyedRow);
    const pageName = newPage ? "new" : "current";
    const expectLocation = async (atRoot: boolean, timeout?: number) => {
      const chosen = atRoot ? rootRow : nestedRow;
      await expect(chosen, "the exact destination row is present").toHaveCount(1, { timeout });
      await expect(chosen, "the exact destination row is visible").toBeVisible({ timeout });
      const link = chosen.locator(address);
      await expect(link, "the destination displays the exact issue key and address").toHaveText(
        newPage && atRoot ? grandchild.key : `${grandchild.key} · ${grandchild.title}`,
        { timeout }
      );
      await expect(link, "the destination issue link is visible").toBeVisible({ timeout });
      if (newPage && atRoot) {
        await expect(chosen.getByText(grandchild.title, { exact: true })).toBeVisible({ timeout });
      }
      await expect(
        atRoot ? nestedRow : rootRow,
        "the old parent no longer lists that key"
      ).toHaveCount(0, { timeout });
      await expect(page.locator(address), "the issue occurs once in the outline").toHaveCount(1, {
        timeout,
      });
    };
    await expectLocation(false);
    await expect(expectLocation(true, 120)).rejects.toThrow("the exact destination row is present");
    for (const destination of [parent.key, child.key]) {
      traffic.reset();
      await patchIssue(grandchild.key, { parent: destination });
      const atRoot = destination === parent.key;
      await expectNothingLater(page, traffic, () => expectLocation(atRoot));
      await expect(documentRoot).toHaveAttribute("data-outline-move", "same-document");
      const gets = traffic.requests
        .filter(({ method }) => method === "GET")
        .map(({ path }) => new URL(path, "http://dispatch.local"));
      expect(gets.filter(({ pathname }) => /\/issues\/[^/]+\/map$/.test(pathname))).toEqual([]);
      expect(
        gets.filter(
          (url) => /^\/api\/v[12]\/issues$/.test(url.pathname) && url.searchParams.has("project")
        )
      ).toEqual([]);
      const treeReads = gets.filter(
        (url) => url.pathname.endsWith("/tree") && url.searchParams.get("kind") === "issue"
      );
      expect(treeReads.map((url) => url.pathname)).toEqual(
        Array(2).fill(`/api/v2/issues/${parent.key}/tree`)
      );
      const branches = treeReads.map((url) => url.searchParams.get("branch") ?? parent.key).sort();
      expect(branches).toEqual([parent.key, child.key].sort());
      expect(treeReads.some((url) => url.searchParams.has("cursor"))).toBe(false);
      console.log(
        `W16 outline ${testInfo.project.name} ${pageName} moved to ${destination}: ${branches.join(", ")}`
      );
      if (!atRoot) continue;
      const planted = await rootRow.elementHandle();
      if (!planted)
        throw new Error("cannot plant a missing destination without a verified root row");
      const before = await planted.evaluate((row, childHref) => {
        const link = row.querySelector<HTMLAnchorElement>(`a[href="${childHref}"]`);
        if (!link) throw new Error("verified destination row lost the expected link");
        const prior = { node: row.getAttribute("data-node-id"), style: row.getAttribute("style") };
        row.setAttribute("data-node-id", "DECOY-1");
        link.setAttribute("href", "/issues/DECOY-1");
        return prior;
      }, href);
      try {
        await expect(page.locator('a[href="/issues/DECOY-1"]')).toBeVisible();
        await expect(expectLocation(true, 120)).rejects.toThrow(
          "the exact destination row is present"
        );
        await planted.evaluate((row, childHref) => {
          const link = row.querySelector('a[href="/issues/DECOY-1"]');
          if (!link) throw new Error("the planted wrong row disappeared");
          link.setAttribute("href", childHref);
        }, href);
        await planted.evaluate((row, attributes) => {
          if (attributes.node === null) row.removeAttribute("data-node-id");
          else row.setAttribute("data-node-id", attributes.node);
          row.style.setProperty("display", "none", "important");
        }, before);
        await expect(expectLocation(true, 120)).rejects.toThrow(
          "the exact destination row is visible"
        );
        console.log(
          `W16 locator controls ${testInfo.project.name} ${pageName}: stale, wrong key, hidden`
        );
      } finally {
        await planted.evaluate(
          (row, setup) => {
            if (setup.before.node === null) row.removeAttribute("data-node-id");
            else row.setAttribute("data-node-id", setup.before.node);
            const decoy = row.querySelector('a[href="/issues/DECOY-1"]');
            decoy?.setAttribute("href", setup.href);
            if (setup.before.style === null) row.removeAttribute("style");
            else row.setAttribute("style", setup.before.style);
          },
          { before, href }
        );
      }
      await expectLocation(true);
    }
  });

  test(`Children pages twenty results and keeps the next branch closed on the ${newPage ? "new" : "current"} page @phone`, async ({
    page,
  }) => {
    await createProject({ key: "PAGE", name: "Page bounds" });
    const root = await createIssue({ project: "PAGE", title: "Root issue" });
    const children = [];
    for (let n = 0; n < 23; n++) {
      children.push(
        await createIssue({
          project: "PAGE",
          parent: root.key,
          title: `Paged child ${String(n).padStart(2, "0")}`,
        })
      );
    }
    children.sort((a, b) => (a.key < b.key ? -1 : 1));
    const later = children[21];
    if (!later) throw new Error("fixture did not produce a second child page");
    await claimIssue(later.key);
    const grandchild = await createIssue({
      project: "PAGE",
      parent: later.key,
      title: "Child of the second page",
    });
    const issue = await getIssue(root.key);
    const holder = issue.children?.find((item) => item.key === later.key)?.claim?.actor.id;
    if (!holder) throw new Error("fixture did not record the claim");

    if (newPage) {
      await page.goto("/settings");
      await page
        .getByRole("region", { name: "Preview" })
        .getByRole("checkbox", { name: "New issue page", exact: true })
        .check();
    }
    const gets: URL[] = [];
    page.on("request", (request) => {
      if (request.method() === "GET") gets.push(new URL(request.url()));
    });
    await page.goto(`/issues/${root.key}/children`);
    const link = (key: string) => page.locator(`a[href="/issues/${key}"]`).first();
    const matches = children.map(({ key }) => `a[href="/issues/${key}"]`).join(",");
    const childrenLinks = page.locator(matches);
    const first = children[0];
    if (!first) throw new Error("fixture did not produce a first child");
    const laterLink = link(later.key);
    const nestedLink = link(grandchild.key);
    await expect(link(first.key)).toBeVisible();
    await expect.soft(childrenLinks).toHaveCount(20, { timeout: 3_000 });
    await expect.soft(laterLink).toHaveCount(0, { timeout: 3_000 });
    const more = page.getByRole("button", { name: "Show more children" });
    await expect.soft(more).toBeVisible({ timeout: 3_000 });
    if (await more.isVisible()) await more.click();
    await expect(childrenLinks).toHaveCount(23);
    await expect(laterLink).toBeVisible();
    await expect(nestedLink).toHaveCount(0);
    const row = laterLink.locator("xpath=ancestor::*[self::li or @data-node-row][1]");
    await expect.soft(row).toContainText(holder, { timeout: 3_000 });
    await row.getByRole("button", { name: `Show the children of ${later.key}` }).click();
    await expect(nestedLink).toBeVisible();
    const branchReads = gets.filter(
      (url) =>
        url.pathname === `/api/v2/issues/${root.key}/tree` &&
        url.searchParams.get("kind") === "issue"
    );
    expect
      .soft(branchReads.map((url) => url.searchParams.get("branch") ?? root.key))
      .toEqual([root.key, root.key, later.key]);
    expect.soft(branchReads[1]?.searchParams.get("cursor")).toBeTruthy();
    expect.soft(gets.some((url) => url.pathname === `/api/v1/issues/${later.key}`)).toBe(false);
  });
}
