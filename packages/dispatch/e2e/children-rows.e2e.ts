/** @stack real blocker statuses and expanded children come from the issue read. */
import type { Page } from "@playwright/test";

import {
  baseUrl,
  claimIssue,
  createIssue,
  createProject,
  getIssue,
  patchIssue,
  putProjectAccessPerson,
  userHeaders,
} from "./api";
import { holdRequests } from "./held-press";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { expect, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { signIn } from "./users";

for (const newPage of [false, true]) {
  // SLOW(>=2s): opens the branch with both input methods and returns from the linked child.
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
        subtree_total: 2,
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
    await expect(childRow.getByText("0/2 done", { exact: true })).toBeVisible();
    await expect(childRow.getByRole("link", { name: new RegExp(done.key) })).toHaveCount(0);
    await expect(page.getByRole("link", { name: new RegExp(grandchild.title) })).toHaveCount(0);
    const expand = childRow.getByRole("button", { name: `Show the children of ${child.key}` });
    await expect(expand).toHaveAttribute("aria-expanded", "false");
    await expand.click();
    await expect(
      childRow.getByRole("button", { name: `Hide the children of ${child.key}` })
    ).toHaveAttribute("aria-expanded", "true");
    await expect(childRow.getByRole("link", { name: new RegExp(grandchild.title) })).toBeVisible();
    await childRow
      .getByRole("button", { name: `Hide the children of ${child.key}` })
      .press("Enter");
    await expect(childRow.getByRole("link", { name: new RegExp(grandchild.title) })).toHaveCount(0);
    await expand.press("Enter");
    await expect(childRow.getByRole("link", { name: new RegExp(grandchild.title) })).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("children-expanded.png") });
    await childRow.getByRole("link", { name: new RegExp(grandchild.title) }).click();
    await expect(page).toHaveURL(new RegExp(`/issues/${grandchild.key}(?:/|$)`));
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/issues/${parent.key}/children$`));
    await expect(childRow).toHaveCount(1);
  });

  // SLOW(>=2s): loads 23 children and then observes a live unlink while scrolled into the list.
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
    const traffic = await watchLoad(page);
    const gets: URL[] = [];
    page.on("request", (request) => {
      if (request.method() === "GET") gets.push(new URL(request.url()));
    });
    await page.goto(`/issues/${root.key}/children`);
    const list = page.locator(newPage ? "[data-issue-body]" : "#issue-children-panel");
    const link = (key: string) => list.locator(`a[href="/issues/${key}"]`).first();
    const matches = children.map(({ key }) => `a[href="/issues/${key}"]`).join(",");
    const childrenLinks = list.locator(matches);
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
    const foldedScrollLimit = await page.evaluate(
      () => document.documentElement.scrollHeight - document.documentElement.clientHeight
    );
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

    const middle = children[12];
    if (!middle) throw new Error("fixture did not produce a middle row");
    await expectNothingLater(page, traffic, () => expect(nestedLink).toBeVisible());
    await page.evaluate(() => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    });
    await link(middle.key).scrollIntoViewIfNeeded();
    const before = await page.evaluate((limit) => {
      window.scrollTo(0, Math.min(window.scrollY, Math.floor(limit / 2)));
      return window.scrollY;
    }, foldedScrollLimit);
    expect(before).toBeGreaterThan(0);
    await patchIssue(grandchild.key, { parent: null });
    await expectNothingLater(page, traffic, () => expect(nestedLink).toHaveCount(0));
    await expect
      .poll(() =>
        childrenLinks.evaluateAll((links) => links.map((link) => link.getAttribute("href")).sort())
      )
      .toEqual(children.map(({ key }) => `/issues/${key}`));
    const after = await page.evaluate(() => ({
      offset: window.scrollY,
      limit: document.documentElement.scrollHeight - document.documentElement.clientHeight,
    }));
    expect(after.limit, "the same scroll position is available after unlink").toBeGreaterThan(
      before
    );
    expect(after.offset).toBe(before);
  });
}

const address = (key: string) => `a[href="/issues/${key}"]`;
const linkedRow = (key: string) => `li:has(> div > ${address(key)})`;

async function watchBranches(page: Page, root: string, newPage: boolean) {
  if (newPage) {
    await page.goto("/settings");
    await page
      .getByRole("region", { name: "Preview" })
      .getByRole("checkbox", { name: "New issue page", exact: true })
      .check();
  }
  const traffic = await watchLoad(page);
  const rootRow = (key: string) =>
    page.locator(
      newPage
        ? `[data-node-row][data-node-id="${key}"]`
        : `#issue-children-panel > ul > ${linkedRow(key)}`
    );
  const reads = () =>
    traffic.requests
      .filter(({ method }) => method === "GET")
      .map(({ path }) => new URL(path, "http://dispatch.local"))
      .filter((url) => url.pathname.endsWith("/tree") && url.searchParams.get("kind") === "issue")
      .map((url) => {
        expect(url.pathname).toBe(`/api/v2/issues/${root}/tree`);
        return {
          branch: url.searchParams.get("branch") ?? root,
          cursor: url.searchParams.get("cursor"),
        };
      })
      .sort((left, right) => left.branch.localeCompare(right.branch));
  await page.goto(`/issues/${root}/children`);
  return { reads, rootRow, traffic };
}

for (const newPage of [false, true]) {
  const pageName = newPage ? "new" : "current";
  // SLOW(>=2s): opens live branches and settles the reads after both reparenting writes.
  test(`Children refreshes only the two affected branches after reparenting on the ${pageName} page @phone`, async ({
    page,
  }, testInfo) => {
    await createProject({ key: "CORE", name: "Core" });
    const root = await createIssue({ project: "CORE", title: "Root issue" });
    const source = await createIssue({ project: "CORE", parent: root.key, title: "Source branch" });
    const unrelated = await createIssue({
      project: "CORE",
      parent: root.key,
      title: "Unrelated branch",
    });
    const moved = await createIssue({ project: "CORE", parent: source.key, title: "Moved issue" });
    await createIssue({
      project: "CORE",
      parent: source.key,
      title: "Source branch keeps a child",
    });
    const leaf = await createIssue({
      project: "CORE",
      parent: unrelated.key,
      title: "Unrelated leaf",
    });

    const { reads, rootRow, traffic } = await watchBranches(page, root.key, newPage);
    await rootRow(source.key)
      .getByRole("button", { name: `Show the children of ${source.key}`, exact: true })
      .click();
    const nested = rootRow(source.key).locator(linkedRow(moved.key));
    await expectNothingLater(page, traffic, () =>
      expect(nested.locator(address(moved.key))).toBeVisible()
    );
    const unrelatedLeaf = rootRow(unrelated.key).locator(address(leaf.key));
    await expect(unrelatedLeaf).toHaveCount(0);
    traffic.reset();
    await rootRow(unrelated.key)
      .getByRole("button", { name: `Show the children of ${unrelated.key}`, exact: true })
      .click();
    await expectNothingLater(page, traffic, () => expect(unrelatedLeaf).toBeVisible());
    expect(reads(), "opening the unrelated branch reads its first page").toEqual([
      { branch: unrelated.key, cursor: null },
    ]);
    console.log(
      `W16 unrelated branch ${testInfo.project.name} ${pageName} opened ${unrelated.key}`
    );

    const documentRoot = page.locator("html");
    await documentRoot.evaluate((element) =>
      element.setAttribute("data-outline-move", "same-document")
    );
    for (const destination of [root.key, source.key]) {
      const previousParent = destination === root.key ? source.key : root.key;
      const held = await holdRequests(
        page,
        "GET",
        /\/api\/v2\/issues\/[^/]+\/tree\?/,
        (request) => {
          const url = new URL(request.url());
          return (
            url.pathname === `/api/v2/issues/${root.key}/tree` &&
            url.searchParams.get("kind") === "issue" &&
            (url.searchParams.get("branch") ?? root.key) === previousParent
          );
        }
      );
      traffic.reset();
      const atRoot = destination === root.key;
      const next = atRoot ? rootRow(moved.key) : nested;
      const previous = atRoot ? nested : rootRow(moved.key);
      try {
        await patchIssue(moved.key, { parent: destination });
        await expect.poll(held.count, { message: "the former branch read is held" }).toBe(1);
        await expect(next.locator(address(moved.key))).toBeVisible();
        await expect(previous).toHaveCount(0);
        await expect(page.locator(address(moved.key))).toHaveCount(1);
      } finally {
        await held.release();
      }
      await expectNothingLater(page, traffic, async () => {
        await expect(next.locator(address(moved.key))).toBeVisible();
        await expect(next).toContainText(moved.title);
        await expect(previous).toHaveCount(0);
      });
      await expect(page.locator(address(moved.key))).toHaveCount(1);
      await expect(documentRoot).toHaveAttribute("data-outline-move", "same-document");
      await expect(unrelatedLeaf).toBeVisible();
      const actual = reads();
      console.log(
        `W16 unrelated branch ${testInfo.project.name} ${pageName} moved to ${destination}: ${JSON.stringify(actual)}`
      );
      expect
        .soft(actual, `moving to ${destination} refreshes only ${root.key} and ${source.key}`)
        .toEqual([
          { branch: root.key, cursor: null },
          { branch: source.key, cursor: null },
        ]);
    }
  });

  // SLOW(>=2s): settle each live move before measuring the next event's reads.
  test(`Children updates both ancestor chains and removes the last child's expander on the ${pageName} page @phone`, async ({
    page,
  }) => {
    await createProject({ key: "TREE", name: "Moves" });
    const add = (title: string, parent?: string) =>
      createIssue({ project: "TREE", title, ...(parent === undefined ? {} : { parent }) });
    const root = await add("Open tree");
    const left = await add("Left", root.key);
    const source = await add("Former parent", left.key);
    const right = await add("Right", root.key);
    const target = await add("Next parent", right.key);
    const kept = await add("Stays put", target.key);
    const unrelated = await add("Other branch", root.key);
    const leaf = await add("Other leaf", unrelated.key);
    const moved = await add("Moving branch", source.key);
    const done = await add("Completed work", moved.key);
    await patchIssue(done.key, { status: "done" });
    const outside = await add("Other tree");

    const { reads, rootRow, traffic } = await watchBranches(page, root.key, newPage);
    const open = async (key: string) => {
      await page.getByRole("button", { name: `Show the children of ${key}`, exact: true }).click();
    };
    const from = rootRow(left.key).locator(linkedRow(source.key));
    const to = rootRow(right.key).locator(linkedRow(target.key));
    const elsewhere = rootRow(unrelated.key).locator(address(leaf.key));
    await open(left.key);
    await open(source.key);
    await open(right.key);
    await open(target.key);
    await open(unrelated.key);
    await expectNothingLater(page, traffic, () => expect(elsewhere).toBeVisible());
    await expect(from.locator(address(moved.key))).toBeVisible();
    await expect(from.getByText("1/3 done", { exact: true })).toBeVisible();
    await expect(to.getByText("0/2 done", { exact: true })).toBeVisible();
    await expect(to.locator(address(kept.key))).toBeVisible();
    await expect(page.locator(address(done.key))).toHaveCount(0);
    const documentRoot = page.locator("html");
    await documentRoot.evaluate((element) => element.setAttribute("data-move", "same-document"));
    const expectReads = async (...branches: string[]) => {
      await expect(documentRoot).toHaveAttribute("data-move", "same-document");
      await expect(elsewhere).toBeVisible();
      await expect(to.locator(address(kept.key))).toBeVisible();
      expect(reads()).toEqual(
        branches.sort((a, b) => a.localeCompare(b)).map((branch) => ({ branch, cursor: null }))
      );
    };
    await expectReads(root.key, left.key, source.key, right.key, target.key, unrelated.key);

    traffic.reset();
    await patchIssue(moved.key, { parent: target.key });
    const arrived = to.locator(address(moved.key));
    await expectNothingLater(page, traffic, async () => {
      await expect(arrived).toHaveText(`${moved.key} · ${moved.title}`);
      await expect(from.locator(address(moved.key))).toHaveCount(0);
    });
    await expect(page.locator(address(moved.key))).toHaveCount(1);
    await expect(from.getByText("0/1 done", { exact: true })).toBeVisible();
    await expect(from.getByRole("button", { name: /the children of/ })).toHaveCount(0);
    await expect(to.getByText("1/4 done", { exact: true })).toBeVisible();
    await expectReads(root.key, left.key, source.key, right.key, target.key);

    traffic.reset();
    await patchIssue(moved.key, { title: "Renamed branch" });
    await expectNothingLater(page, traffic, () =>
      expect(arrived).toHaveText(`${moved.key} · Renamed branch`)
    );
    await expectReads(root.key, right.key, target.key);

    traffic.reset();
    await patchIssue(moved.key, { parent: outside.key });
    await expectNothingLater(page, traffic, () =>
      expect(page.locator(address(moved.key))).toHaveCount(0)
    );
    await expect(to.getByText("0/2 done", { exact: true })).toBeVisible();
    await expect(
      to.getByRole("button", { name: `Hide the children of ${target.key}` })
    ).toBeVisible();
    await expectReads(root.key, right.key, target.key);
    expect((await getIssue(outside.key)).children?.map(({ key }) => key)).toEqual([moved.key]);
  });

  // SLOW(>=2s): waits for the signed viewer to receive each unlink before settling reads.
  test(`Children makes no reads for unrelated removals without visible ancestors on the ${pageName} page @phone`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Public issues" });
    await createProject({ key: "VAULT", name: "Private issues" });
    const root = await createIssue({ project: "CORE", title: "Open tree" });
    const branch = await createIssue({ project: "CORE", parent: root.key, title: "Open branch" });
    const leaf = await createIssue({ project: "CORE", parent: branch.key, title: "Visible leaf" });
    const outside = await createIssue({ project: "CORE", title: "Unrelated root" });
    const privateRoot = await createIssue({ project: "VAULT", title: "Hidden ancestor" });
    const visibleParent = await createIssue({
      parent: privateRoot.key,
      project: "CORE",
      title: "Unrelated parent under a hidden ancestor",
    });
    const rootChild = await createIssue({
      parent: outside.key,
      project: "CORE",
      title: "Child leaving a root",
    });
    const hiddenChild = await createIssue({
      parent: visibleParent.key,
      project: "CORE",
      title: "Child leaving a parent whose ancestors are hidden",
    });
    expect(
      await sql(`
        with hidden as (
          update projects set visibility = 'private'
          where key = 'VAULT' returning key
        )
        select key from hidden
      `)
    ).toBe("VAULT");
    await signIn(page.context(), "bob");
    expect((await page.request.get(`/api/v2/issues/${privateRoot.key}`)).status()).toBe(404);
    for (const parent of [outside, visibleParent]) {
      expect((await page.request.get(`/api/v2/issues/${parent.key}`)).status()).toBe(200);
    }

    let started = false;
    const updates = new Set<string>();
    const removals = new Map<
      string,
      { readonly child_key?: string; readonly ancestors?: readonly string[] }
    >();
    page.on("websocket", (socket) => {
      if (!isLiveSocketUrl(new URL(socket.url()))) return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as {
          type: string;
          event?: {
            type: string;
            issue_key: string | null;
            payload: { child_key?: string; ancestors?: string[]; changed?: string[] };
          };
        };
        if (frame.type === "events_start") started = true;
        const event = frame.event;
        if (frame.type !== "event" || event?.issue_key == null) return;
        if (event.type === "issue.updated" && event.payload.changed?.includes("parent")) {
          updates.add(event.issue_key);
        }
        if (event.type === "child.removed") removals.set(event.issue_key, event.payload);
      });
    });

    const { reads, traffic } = await watchBranches(page, root.key, newPage);
    await page
      .getByRole("button", { name: `Show the children of ${branch.key}`, exact: true })
      .click();
    const leafLink = page.locator(address(leaf.key));
    await expectNothingLater(page, traffic, () => expect(leafLink).toBeVisible());
    await expect.poll(() => started).toBe(true);
    expect(reads()).toEqual([
      { branch: root.key, cursor: null },
      { branch: branch.key, cursor: null },
    ]);
    const issueReads = () =>
      traffic.requests
        .filter(({ method }) => method === "GET")
        .map(({ path }) => new URL(path, "http://dispatch.local").pathname)
        .filter((path) => /^\/api\/v[12]\/issues\/[^/]+$/.test(path));
    expect(issueReads()).toContain(`/api/v1/issues/${root.key}`);

    for (const [parent, child] of [
      [outside, rootChild],
      [visibleParent, hiddenChild],
    ] as const) {
      traffic.reset();
      await patchIssue(child.key, { parent: null });
      await expect.poll(() => updates.has(child.key)).toBe(true);
      await expect.poll(() => removals.get(parent.key)?.child_key).toBe(child.key);
      await expectNothingLater(page, traffic, () => expect(leafLink).toBeVisible());
      expect
        .soft(issueReads(), `unlink from ${parent.key} leaves the open issue alone`)
        .toEqual([]);
      expect.soft(reads(), `unlink from ${parent.key} leaves its branches alone`).toEqual([]);
      expect.soft(removals.get(parent.key)?.ancestors).toEqual([]);
    }
  });

  // SLOW(>=2s): the open branch settles after each real grant change.
  test(`Children refreshes an open branch when access changes on the ${pageName} page @phone`, async ({
    page,
  }) => {
    const login = "bob@example.com";
    await createProject({ key: "CORE", name: "Public issues" });
    await createProject({ key: "VAULT", name: "Private issues" });
    const root = await createIssue({ project: "CORE", title: "Root" });
    const branch = await createIssue({ project: "CORE", parent: root.key, title: "Open branch" });
    const publicChild = await createIssue({
      project: "CORE",
      parent: branch.key,
      title: "Visible child",
    });
    const privateChild = await createIssue({
      project: "VAULT",
      parent: branch.key,
      title: "Private child",
    });
    await signIn(page.context(), login);
    expect(
      await sql(`
        with hidden as (
          update projects set visibility = 'private' where key = 'VAULT' returning key
        )
        select key from hidden
      `)
    ).toBe("VAULT");
    await putProjectAccessPerson("VAULT", login);
    const path = `/api/v2/issues/${privateChild.key}`;
    expect((await page.request.get(path)).status()).toBe(200);
    const { rootRow, traffic } = await watchBranches(page, root.key, newPage);
    const branchRow = rootRow(branch.key);
    await branchRow
      .getByRole("button", { name: `Show the children of ${branch.key}`, exact: true })
      .click();
    const publicLink = branchRow.locator(address(publicChild.key));
    const privateLink = branchRow.locator(address(privateChild.key));
    await expectNothingLater(page, traffic, () => expect(privateLink).toBeVisible());
    await expect(publicLink).toBeVisible();
    const documentRoot = page.locator("html");
    await documentRoot.evaluate((element) => element.setAttribute("data-access-test", "same"));

    const revokePath = `/api/v2/projects/VAULT/access/persons/${encodeURIComponent(login)}`;
    const revoked = await fetch(new URL(revokePath, baseUrl), {
      headers: await userHeaders(),
      method: "DELETE",
    });
    expect(revoked.status, await revoked.text()).toBe(200);
    expect((await page.request.get(path)).status()).toBe(404);
    await expectNothingLater(page, traffic, () => expect(privateLink).toHaveCount(0));
    await expect(publicLink).toBeVisible();

    await putProjectAccessPerson("VAULT", login);
    expect((await page.request.get(path)).status()).toBe(200);
    await expectNothingLater(page, traffic, () => expect(privateLink).toBeVisible());
    await expect(privateLink).toHaveCount(1);
    await expect(documentRoot).toHaveAttribute("data-access-test", "same");
  });

  // SLOW(>=2s): the closed and unread branches must not be opened to find a moved child.
  test(`Children follows removals from closed and unread branches on the ${pageName} page @phone`, async ({
    page,
  }) => {
    await createProject({ key: "MOVE", name: "Hidden moves" });
    const add = (title: string, parent?: string) =>
      createIssue({ project: "MOVE", title, ...(parent === undefined ? {} : { parent }) });
    const root = await add("Root");
    const left = await add("Left", root.key);
    const source = await add("Source", left.key);
    const moved = await add("Mobile leaf", source.key);
    const right = await add("Right", root.key);
    const target = await add("Never opened", right.key);
    const outside = await add("Outside");
    const folded = await add("Folded", left.key);
    const hidden = await add("Hidden parent", folded.key);
    const unseen = await add("Hidden leaf", hidden.key);
    const many = await add("Paged", root.key);
    const keys = [];
    for (let n = 0; n < 21; n++) keys.push((await add(`Paged leaf ${n}`, many.key)).key);
    const last = keys.sort().at(-1);
    if (!last) throw new Error("No second page");

    let olderRemovals = 0;
    await page.routeWebSocket(isLiveSocketUrl, (socket) => {
      const server = socket.connectToServer();
      server.onMessage((message) => {
        const frame = JSON.parse(String(message)) as {
          type: string;
          event?: {
            type: string;
            issue_key: string | null;
            payload: { child_key?: string; ancestors?: string[] };
          };
        };
        const event = frame.event;
        if (
          frame.type === "event" &&
          event?.type === "child.removed" &&
          event.issue_key === hidden.key &&
          event.payload.child_key === unseen.key &&
          event.payload.ancestors?.includes(folded.key)
        ) {
          olderRemovals += 1;
          delete event.payload.ancestors;
          socket.send(JSON.stringify(frame));
          return;
        }
        socket.send(message);
      });
    });

    const { rootRow, reads, traffic } = await watchBranches(page, root.key, newPage);
    const from = rootRow(left.key).locator(linkedRow(source.key));
    const to = rootRow(right.key).locator(linkedRow(target.key));
    const closed = rootRow(left.key).locator(linkedRow(folded.key));
    const show = (key: string) =>
      page.getByRole("button", { name: `Show the children of ${key}`, exact: true });
    for (const key of [left.key, right.key, many.key, source.key]) await show(key).click();
    await expect(from.locator(address(moved.key))).toBeVisible();
    await from.getByRole("button", { name: `Hide the children of ${source.key}` }).click();
    await expectNothingLater(page, traffic, () => expect(show(source.key)).toBeVisible());
    await expect(to.getByText("0/1 done", { exact: true })).toBeVisible();
    await expect(closed.getByText("0/3 done", { exact: true })).toBeVisible();
    const more = rootRow(many.key).getByRole("button", { name: /Show more children/ });
    await expect(more).toContainText("1 remaining");
    await expect(rootRow(many.key).locator(address(last))).toHaveCount(0);
    const only = (...branches: string[]) =>
      expect(reads()).toEqual(
        branches.sort((a, b) => a.localeCompare(b)).map((branch) => ({ branch, cursor: null }))
      );

    traffic.reset();
    await patchIssue(moved.key, { parent: target.key });
    await expectNothingLater(page, traffic, () => expect(show(target.key)).toBeVisible());
    await expect(show(source.key)).toHaveCount(0);
    await expect(from.getByText("0/1 done", { exact: true })).toBeVisible();
    await expect(to.getByText("0/2 done", { exact: true })).toBeVisible();
    only(root.key, left.key, right.key);

    traffic.reset();
    await patchIssue(moved.key, { parent: outside.key, status: "done" });
    await expectNothingLater(page, traffic, () =>
      expect(to.getByText("0/1 done", { exact: true })).toBeVisible()
    );
    await expect(show(target.key)).toHaveCount(0);
    only(root.key, right.key);

    const progress = page.getByTestId("issue-progress-subtree");
    if (newPage) await expect(progress).toHaveText("All issues under it 0 of 29");

    traffic.reset();
    await patchIssue(unseen.key, { parent: null });
    await expect.poll(() => olderRemovals, { message: "the removal had its older shape" }).toBe(1);
    await expectNothingLater(page, traffic, async () => {
      await expect(closed.getByText("0/2 done", { exact: true })).toBeVisible();
      if (newPage) await expect(progress).toHaveText("All issues under it 0 of 28");
    });
    expect(
      traffic.requests.some(
        ({ method, path }) =>
          method === "GET" && new URL(path, baseUrl).pathname === `/api/v1/issues/${root.key}`
      )
    ).toBe(true);
    await expect(show(folded.key)).toHaveAttribute("aria-expanded", "false");
    only(root.key, left.key);

    traffic.reset();
    await patchIssue(last, { parent: outside.key });
    await expectNothingLater(page, traffic, () => expect(more).toHaveCount(0));
    await expect(rootRow(many.key).getByRole("listitem")).toHaveCount(20);
    await expect(page.locator(address(moved.key))).toHaveCount(0);
    only(root.key, many.key);
  });
}
