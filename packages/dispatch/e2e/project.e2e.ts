/** @stack real the reference closure is the server's graph walk */
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  getIssue,
  patchIssue,
  putIssueState,
  putProjectAccessPerson,
  putProjectDefaultRepository,
} from "./api";
import { filterPicker, listOf, openFilterPanel, pickFilterOption, pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { withIssuePage } from "./issue-page-option";
import { pendingWrites } from "./keyed-writes";
import {
  detailRead,
  expectReadWhileHeld,
  holdIssuePatches,
  ISSUE_PAGE_PICKERS,
  lastEventSeq,
  logReads,
  pagePicker,
  readAnsweredSince,
  refuseIssuePatches,
  revealPagePicker,
  savesEnded,
  stopTrying,
  storedValues,
  watchShown,
} from "./pick-writes";
import { navigateInApp } from "./sends";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const session = { actor: { id: "e2e-project", kind: "session" as const }, as: "agent" as const };

// SLOW(>=2s): the project's table, status and label filters, and a created project document.
test("project table filters narrow issues; documents stay scoped to the project", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const triage = await createIssue({ project: "CORE", title: "Triage work" });
  const icebox = await createIssue({ project: "CORE", title: "Icebox work" });
  const backlog = await createIssue({ project: "CORE", title: "Backlog work" });
  const parent = await createIssue({ project: "CORE", title: "Parent work" });
  await createIssueArtifact(parent.key, {
    content: "# Issue-only document\n",
    name: "Issue-only document",
  });
  const needsYou = await createIssue({ project: "CORE", title: "Needs attention" });
  const unread = await createIssue({ project: "CORE", title: "Unread work" });
  const child = await createIssue({ parent: parent.key, project: "CORE", title: "Child work" });
  const done = await createIssue({ project: "CORE", title: "Done work" });
  await patchIssue(triage.key, { status: "triage" });
  await patchIssue(icebox.key, { status: "icebox" });
  await patchIssue(backlog.key, { status: "backlog" });
  await patchIssue(parent.key, { status: "todo" });
  await patchIssue(needsYou.key, { labels: ["frontend"], status: "todo" });
  await patchIssue(unread.key, { labels: ["backend"], status: "in_progress" });
  await patchIssue(child.key, { status: "testing" });
  await patchIssue(done.key, { status: "done" });
  await createAsk(needsYou.key, { question: "Does this need review?" }, session);
  const bobs = await createIssue({ project: "CORE", title: "Bob's work" }, { login: "bob" });
  await patchIssue(bobs.key, { status: "in_progress" });
  await createAsk(bobs.key, { question: "Does Bob need to answer this?" }, session);
  await Promise.all(
    [triage, icebox, backlog, parent, needsYou, child, done].map(async (issue) => {
      const latest = await getIssue(issue.key);
      await putIssueState(issue.key, { last_read_seq: latest.last_seq });
    })
  );

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ width: 1280, height: 800 });

  try {
    await page.goto("/projects/CORE");
    await expect(page).toHaveTitle("CORE · Core · Dispatch");
    await expect(page.getByRole("heading", { name: "Core" })).toBeVisible();
    await expect(
      page
        .locator(`[data-issue-row="${child.key}"]`)
        .getByRole("link", { name: parent.key, exact: true })
    ).toBeVisible();
    const blockedOnYou = page.getByRole("link", { name: "Blocked on you · 1" });
    const issueTable = page.getByRole("table", { name: "Project issues table" });
    await expect(issueTable).toBeVisible();
    expect((await page.getByTestId("issues-table-scroll").boundingBox())?.y).toBeLessThan(420);
    const main = page.getByTestId("main-content");
    await expect(blockedOnYou).toBeVisible();
    await expect(main).toBeVisible();
    const blockerBox = await blockedOnYou.boundingBox();
    const mainBox = await main.boundingBox();
    if (blockerBox === null || mainBox === null) {
      throw new Error("project header is not visible");
    }
    expect(blockerBox.x + blockerBox.width).toBeLessThanOrEqual(mainBox.x + mainBox.width);
    await expect(page.getByRole("tab", { name: "Issues" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await pickFilterOption(page, "Status", "Done");
    await page.getByRole("button", { name: "Done 1", exact: true }).click();
    await expect(page.getByText("Done work", { exact: true })).toBeVisible();
    await expect(page.getByText("Child work", { exact: true })).toHaveCount(0);
    await page.getByRole("button", { name: "Testing 1", exact: true }).click();
    await expect(page.getByText("Child work", { exact: true })).toBeVisible();
    await expect(page.getByText("Backlog work", { exact: true })).toHaveCount(0);
    await pickFilterOption(page, "Status", "Triage");
    await expect(page.getByText("Triage work", { exact: true })).toBeVisible();
    await expect(page.getByText("Child work", { exact: true })).toBeVisible();
    await expect(page).toHaveURL(/status=testing.*status=triage/);
    await filterPicker(page, "Status").click();
    await page.getByRole("button", { name: "Clear status", exact: true }).click();
    await page.keyboard.press("Escape");
    await expect(page.getByText("Backlog work", { exact: true })).toBeVisible();
    await pickFilterOption(page, "Labels", "frontend");
    await expect(page.getByText("Needs attention", { exact: true })).toBeVisible();
    await expect(page.getByText("Backlog work", { exact: true })).toHaveCount(0);
    await filterPicker(page, "Labels").click();
    await page.getByRole("button", { name: "Clear labels", exact: true }).click();
    await page.keyboard.press("Escape");
    const search = page.getByRole("searchbox", { name: "Search issues" });
    await search.fill("backlog");
    await expect(page.getByText("Backlog work", { exact: true })).toBeVisible();
    await expect(page.getByText("Child work", { exact: true })).toHaveCount(0);
    await search.clear();
    const flags = await openFilterPanel(page);
    await flags.getByRole("button", { name: "Needs you", exact: true }).click();
    await page.keyboard.press("Escape");
    await expect(page.getByText("Needs attention", { exact: true })).toBeVisible();
    await expect(page.getByText("Backlog work", { exact: true })).toHaveCount(0);

    await page.getByRole("tab", { name: "Documents" }).click();
    await expect(page).toHaveURL("/projects/CORE/documents");
    await page.getByRole("button", { name: "New document" }).click();
    await page.getByRole("textbox", { name: "Title" }).fill("Design notes");
    await page.getByRole("button", { name: "Create" }).click();
    await expect(page).toHaveURL("/projects/CORE/documents/design-notes");
    await expect(page.getByRole("heading", { name: "Design notes" })).toBeVisible();
    await expect(page.getByRole("textbox", { name: "Document editor" })).toHaveText("");
    await navigateInApp(page, "/projects/CORE/documents");
    await expect(page.getByRole("link", { name: "Design notes", exact: true })).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("project-documents.png"), fullPage: true });
    await expect(page.getByText("Issue-only document", { exact: true })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

async function issueAtP3(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Priority under a held save" });
  await patchIssue(issue.key, { priority: 3 });
  return issue.key;
}

// SLOW(>=2s): two saves each held three seconds, around a reload.
test("picker keeps the newest pick: a reload before the saves end sends both picks, and the server stores the last", async ({
  browser,
}) => {
  const key = await issueAtP3();
  const seq = await lastEventSeq(key);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const held = await holdIssuePatches(page, key);
    const picker = pagePicker(page, `Priority of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => held.sent.length).toBe(1);
    await pickFromList(picker, "P2");
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P2`);
    await page.reload();
    await expect(picker).toBeVisible();
    held.release();
    await savesEnded(page, held);

    expect(
      await storedValues(key, "priority", seq),
      `the server received the picks in this order; the route passed on ${JSON.stringify(held.forwarded)}`
    ).toEqual([1, 2]);
    expect(await getIssue(key)).toMatchObject({ priority: 2 });
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P2`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two saves each held three seconds, around four in-app navigations.
test("picker keeps the newest pick: a pick made after leaving and coming back is stored last, and the waiting pick it replaces is never sent", async ({
  browser,
}) => {
  const key = await issueAtP3();
  const other = await createIssue({ project: "CORE", title: "Another issue of the project" });
  const seq = await lastEventSeq(key);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const held = await holdIssuePatches(page, key);
    const picker = pagePicker(page, `Priority of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P3`);

    await pickFromList(picker, "P0");
    await expect.poll(() => held.sent.length).toBe(1);
    await pickFromList(picker, "P1");
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P1`);

    await navigateInApp(page, `/issues/${other.key}`);
    await expect(pagePicker(page, `Priority of ${other.key}`)).toBeVisible();
    await navigateInApp(page, `/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P1`);
    await pickFromList(picker, "P2");
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P2`);
    expect(
      held.sent.map((patch) => patch.body),
      "P0 is still the only save out"
    ).toEqual([{ priority: 0 }]);
    held.release();
    await savesEnded(page, held);

    expect(
      await storedValues(key, "priority", seq),
      `the server received the picks in this order; the route passed on ${JSON.stringify(held.forwarded)}`
    ).toEqual([0, 2]);
    expect(await getIssue(key)).toMatchObject({ priority: 2 });
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P2`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two saves each held three seconds.
test("picker keeps the newest pick: two picks made while a save is out send only the newest, which the badge shows until every save ends", async ({
  browser,
}) => {
  const key = await issueAtP3();
  const seq = await lastEventSeq(key);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority of ${key}`, "main");
    const held = await holdIssuePatches(page, key);
    const picker = pagePicker(page, `Priority of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P3`);
    await expect.poll(() => shown.values.at(-1)).toBe("P3");
    const fromFirst = shown.values.length;

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    await expect.poll(() => held.sent.length).toBe(1);
    await pickFromList(picker, "P2");
    await expect.poll(() => shown.values.at(-1)).toBe("P2");
    await pickFromList(picker, "P0");
    await expect.poll(() => shown.values.at(-1)).toBe("P0");
    held.release();
    await savesEnded(page, held);

    expect(
      held.sent.map((patch) => patch.body),
      "P0 went out once P1's save had ended"
    ).toEqual([{ priority: 1 }, { priority: 0 }]);
    expect(
      shown.values.slice(fromFirst),
      "every value the badge showed from the pick of P1 until every save ended"
    ).toEqual(["P1", "P2", "P0"]);

    expect(
      await storedValues(key, "priority", seq),
      `the server received the picks in this order; the route passed on ${JSON.stringify(held.forwarded)}`
    ).toEqual([1, 0]);
    expect(await getIssue(key)).toMatchObject({ priority: 0 });
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P0`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the issue page reads the issue again.
test("picker keeps a pick on screen: the priority on the issue page, over a read that answers while its save is out", async ({
  browser,
}) => {
  const key = await issueAtP3();
  const renamed = "Priority under a held save, renamed while it is out";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority of ${key}`, "main");
    const held = await holdIssuePatches(page, key);
    const reads = logReads(page, detailRead(key));
    const picker = pagePicker(page, `Priority of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const renamedAt = Date.now();
    await patchIssue(key, { title: renamed });
    await expect(page.getByRole("heading", { name: renamed })).toBeVisible();
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, renamedAt);

    expect(shown.values.slice(fromPick), "every value the page showed from the pick on").toEqual([
      "P1",
    ]);
    expect(await getIssue(key)).toMatchObject({ priority: 1, title: renamed });
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P1`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the issue page reads the issue again.
test("picker keeps a pick on screen: the repository on the issue page, over a read that answers while its save is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", "acme/widgets");
  const issue = await createIssue({ project: "CORE", title: "Repository under a held save" });
  await patchIssue(issue.key, { repo: "acme/widgets" });
  const renamed = "Repository under a held save, renamed while it is out";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Repository of ${issue.key}`, ISSUE_PAGE_PICKERS);
    const held = await holdIssuePatches(page, issue.key);
    const reads = logReads(page, detailRead(issue.key));
    const picker = pagePicker(page, `Repository of ${issue.key}`);
    await page.goto(`/issues/${issue.key}`);
    await revealPagePicker(page, `Repository of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Repository of ${issue.key} acme/widgets`);

    await picker.click();
    await listOf(picker).getByRole("combobox").fill("acme/gadgets");
    await listOf(picker).getByRole("option", { exact: true, name: 'Use "acme/gadgets"' }).click();
    await expect.poll(() => shown.values.at(-1)).toBe("acme/gadgets");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const renamedAt = Date.now();
    await patchIssue(issue.key, { title: renamed });
    await expect(page.getByRole("heading", { name: renamed })).toBeVisible();
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, renamedAt);

    expect(shown.values.slice(fromPick), "every value the page showed from the pick on").toEqual([
      "acme/gadgets",
    ]);
    expect(await getIssue(issue.key)).toMatchObject({ repo: "acme/gadgets", title: renamed });
    await expect(picker).toHaveAccessibleName(`Repository of ${issue.key} acme/gadgets`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two saves each held three seconds, around a reload.
test("picker keeps a pick on screen: a reload shows the newest pick from its first paint until the saves end", async ({
  browser,
}) => {
  const key = await issueAtP3();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority of ${key}`, "main");
    const held = await holdIssuePatches(page, key);
    const reads = logReads(page, detailRead(key));
    const picker = pagePicker(page, `Priority of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => held.sent.length).toBe(1);
    await pickFromList(picker, "P2");
    await expect.poll(() => shown.values.at(-1)).toBe("P2");
    const beforeReload = shown.values.length;
    const reloadedAt = Date.now();
    await page.reload();
    await expect(picker).toBeVisible();
    held.release();
    await savesEnded(page, held);

    const timeline = JSON.stringify({ reads, reloadedAt, saves: held.sent });
    const resent = held.sent.find(
      (patch) =>
        patch.arrivedAt >= reloadedAt &&
        JSON.stringify(patch.body) === JSON.stringify({ priority: 1 })
    );
    const firstRead = reads.find((read) => read.sentAt >= reloadedAt);
    expect(resent, `the reloaded page sent P1 again: ${timeline}`).toBeDefined();
    expect(
      firstRead?.answeredAt !== undefined &&
        resent !== undefined &&
        resent.endedAt !== undefined &&
        firstRead.answeredAt >= resent.arrivedAt &&
        firstRead.answeredAt <= resent.endedAt,
      `the first read of the issue after the reload was answered while the resent P1 was held: ${timeline}`
    ).toBe(true);

    expect(
      [...new Set(shown.values.slice(beforeReload).filter((value) => value !== "(none)"))],
      `every value the badge showed from the reload on: ${JSON.stringify(shown.values.slice(beforeReload))}`
    ).toEqual(["P2"]);
    expect(await getIssue(key)).toMatchObject({ priority: 2 });
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P2`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the store waits a second between attempts (`Retry-After: 1`), and the row waits for
test("a pick that is late and still being tried stays on screen over a read, and is stored once a save gets through", async ({
  browser,
}) => {
  const key = await issueAtP3();
  const seq = await lastEventSeq(key);
  const renamed = "Priority under a late save, renamed while it is late";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority of ${key}`, "main");
    const busy = await refuseIssuePatches(page, key);
    const reads = logReads(page, detailRead(key));
    const picker = pagePicker(page, `Priority of ${key}`);
    const late = stopTrying(page, `${key} set to P1`);
    await page.clock.install();
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => busy.refused.length, "the store tried the pick").toBeGreaterThan(0);
    await page.clock.fastForward(SEND_DEADLINE_MS + 1);
    await expect(
      late,
      "the shell offers Stop trying once the pick is past its deadline"
    ).toBeVisible();
    const renamedAt = Date.now();
    await patchIssue(key, { title: renamed });
    await expect(page.getByRole("heading", { name: renamed })).toBeVisible();
    await expect
      .poll(() => readAnsweredSince(reads, renamedAt), "the page read the issue after the rename")
      .toBe(true);
    await expect(late, "the pick was still late once that read was answered").toBeVisible();
    const answeredBy = Date.now();
    await expect
      .poll(() => busy.refused.some((at) => at >= answeredBy), "the store still tries the pick")
      .toBe(true);
    await nextFrames(page);
    expect(
      shown.values.slice(fromPick),
      "every value the badge showed from the pick on, while it was late"
    ).toEqual(["P1"]);

    busy.admit();
    await expect.poll(async () => (await getIssue(key)).priority).toBe(1);
    await expect(pendingWrites(page)).toHaveCount(0);
    expect(
      await storedValues(key, "priority", seq),
      `the server stored the pick once; the route passed on ${JSON.stringify(busy.forwarded)}`
    ).toEqual([1]);
    expect(await getIssue(key)).toMatchObject({ priority: 1, title: renamed });
    await expect(picker).toHaveAccessibleName(`Priority of ${key} P1`);
    expect(shown.values.slice(fromPick), "every value the badge showed from the pick on").toEqual([
      "P1",
    ]);
  } finally {
    await context.close();
  }
});

const LONG_ADDRESS =
  "maximiliana.featherstonehaugh-cholmondeley.infrastructure-and-reliability@research-partners.example.com";

// SLOW(>=2s): three people sign in first, and one is added through the page.
test("on a phone the list of people shows a long address in whole, and stays in place while a name lands above it @phone @phone-only", async ({
  browser,
  page,
}) => {
  for (const person of ["bea@example.com", "xia@example.com", "yan@example.com"]) {
    await (await asUser(browser, person)).close();
  }
  await createProject({ key: "CORE", name: "Core" });
  await putProjectAccessPerson("CORE", LONG_ADDRESS);
  await page.goto("/projects/CORE/access");
  const button = page.getByRole("button", { exact: true, name: "Add people" });
  await button.click();
  const list = listOf(button);
  const words = list
    .getByRole("option", { exact: true, name: LONG_ADDRESS })
    .getByText(LONG_ADDRESS);
  const onlySignedIn = list.getByRole("option", { exact: true, name: "bea@example.com" });
  await expect(onlySignedIn).toHaveCount(1);
  await expect(words).toBeInViewport({ ratio: 1 });
  expect(
    await words.evaluate((node) => {
      const drawn = document.createRange();
      drawn.selectNodeContents(node);
      const { left, right } = drawn.getBoundingClientRect();
      const panel = node.closest("[data-anchored-panel]")?.getBoundingClientRect();
      return panel !== undefined && left >= panel.left && right <= panel.right;
    })
  ).toBe(true);
  const search = await list.evaluate((node) => {
    const panel = node.closest("[data-anchored-panel]");
    const field = panel?.querySelector("label");
    if (panel === null || field === null || field === undefined) return null;
    panel.scrollTop = 72;
    const edge = panel.getBoundingClientRect().top + panel.clientTop;
    return {
      above: Math.round(field.getBoundingClientRect().top - edge),
      scrolled: panel.scrollTop,
    };
  });
  expect(search?.scrolled, "the list has a scrolled row").toBeGreaterThan(0);
  expect(search?.above, "the search field leaves no gap above it for a scrolled row").toBe(0);

  const at = async (what: Locator) => (await what.boundingBox())?.y;
  const [buttonAt, listAt] = [await at(button), await at(list)];
  await onlySignedIn.click();
  await expect(
    page.getByRole("button", { exact: true, name: "Remove bea@example.com" })
  ).toHaveCount(1);
  await nextFrames(page);
  expect(await at(button), "the name moved nothing below it").toBeGreaterThan(buttonAt ?? 0);
  expect(await at(list)).toBe(listAt);
});

// SLOW(>=2s): the project is switched three times, and three pages show its word.
test("the switch Private answers the keyboard, and an open page changes the word beside the project's name by itself @phone", async ({
  page,
}) => {
  await createProject({ key: "ACME", name: "Acme" });
  const issue = await createIssue({ project: "ACME", title: "Fix the sorter" });
  const { artifact } = await createProjectDocument("ACME", {
    content: "# Sorter notes\n",
    name: "Sorter notes",
  });
  const goesPrivate = {
    closing: { clicked_at: "2026-12-30T10:00:00Z", missing: [] },
    running: {
      agents: [
        {
          machine: "sorter-box-2.example-region1-a",
          session: "ses-compare",
          title: "Compare sorters with the numbers of last week",
        },
      ],
      more: 3,
      unread: false,
    },
    visibility: "private",
  };
  let state: object = {};
  await page.route("**/api/v2/projects/ACME/access", async (route) => {
    const asked = route.request();
    if (asked.method() === "PUT") {
      state = asked.postDataJSON().visibility === "private" ? goesPrivate : {};
    }
    const stored = await route.fetch({ method: "GET" });
    await route.fulfill({ json: { ...(await stored.json()), ...state }, response: stored });
  });
  const keepsToTheScreen = async () => {
    const { client, scroll } = await page.evaluate(() => ({
      client: document.documentElement.clientWidth,
      scroll: document.documentElement.scrollWidth,
    }));
    expect(scroll).toBe(client);
  };

  await page.goto("/projects/ACME/access");
  const word = page.getByRole("heading", { exact: true, level: 1, name: "Acme" }).locator("+ span");
  const toggle = page.getByRole("switch", { exact: true, name: "Private" });
  await expect(toggle).not.toBeChecked();
  await expect(word).toHaveCount(0);

  await toggle.focus();
  await page.keyboard.press("Space");
  await expect(toggle).toBeChecked();
  await expect(toggle).toHaveAccessibleDescription("Going private, about 30 minutes");
  await expect(word).toHaveText("Going private");
  await expect(page.getByRole("list", { name: "Agents still running" })).toContainText("3 more");
  await keepsToTheScreen();
  const widthsOfALoneDot = await page
    .locator('[data-agent-name="ses-compare"]')
    .evaluate((name: HTMLElement) => {
      const dot = name.querySelector("[role=img]");
      const words = name.querySelector("a")?.firstChild;
      if (!dot || !words) return ["the agent's dot or its name is missing"];
      const firstLetter = document.createRange();
      firstLetter.setStart(words, 0);
      firstLetter.setEnd(words, 1);
      const alone: string[] = [];
      for (let width = 40; width <= 320; width += 1) {
        name.style.width = `${width}px`;
        const { bottom } = dot.getBoundingClientRect();
        if (bottom < firstLetter.getBoundingClientRect().top) alone.push(`${width}px`);
      }
      name.style.removeProperty("width");
      return alone;
    });
  expect(widthsOfALoneDot).toEqual([]);

  const question = page.getByRole("dialog", { name: "Make Acme public?" });
  await page.keyboard.press("Space");
  await expect(question).toBeVisible();
  const height = await page.evaluate(() => window.innerHeight);
  await page.mouse.click(2, height - 2);
  await expect(question).toHaveCount(0);
  await toggle.focus();
  await page.keyboard.press("Space");
  await expect(question).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(toggle).toBeFocused();
  await expect(toggle).toBeChecked();

  state = { visibility: "private" };
  await putProjectAccessPerson("ACME", "bea@example.com");
  await expect(word).toHaveText("Private");
  await expect(toggle).toHaveAccessibleDescription("");

  await page.goto(`/issues/${issue.key}`);
  await expect(
    page.getByTestId("issue-identity").getByText("Private", { exact: true })
  ).toBeVisible();
  await keepsToTheScreen();
  await page.goto(`/projects/ACME/documents/${artifact.slug}`);
  await expect(
    page.getByRole("link", { exact: true, name: "Project ACME" }).locator("+ span")
  ).toHaveText("Private");
  await keepsToTheScreen();
  await withIssuePage(page.context(), "alice");
  await page.goto(`/issues/${issue.key}`);
  await expect(
    page.locator("[data-identity-block]").getByText("Private", { exact: true })
  ).toBeVisible();
  await keepsToTheScreen();

  await page.goto("/projects/ACME/access");
  await toggle.focus();
  await page.keyboard.press("Space");
  await expect(page.getByRole("button", { name: "Make public" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(toggle).not.toBeChecked();
  await expect(word).toHaveCount(0);
});

// SLOW(>=2s): a person signs in first, and the issue page draws a question.
test("on a phone an issue and its question that wait on a long address keep to the screen's width @phone @phone-only", async ({
  browser,
  page,
}) => {
  await (await asUser(browser, LONG_ADDRESS)).close();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Brass sextant" }, session);
  await patchIssue(issue.key, { assignee: LONG_ADDRESS }, session);
  await createAsk(issue.key, { question: "Which flag?" }, session);
  await page.goto(`/issues/${issue.key}/conversation`);
  const main = page.getByTestId("main-content");
  const waiting = main.getByText(`Waiting on ${LONG_ADDRESS}`);
  await expect(waiting).toBeVisible();
  await expect(main.getByText(LONG_ADDRESS, { exact: true })).toBeVisible();
  const {
    drawn,
    page: whole,
    screen,
  } = await waiting.evaluate((node) => ({
    drawn: node.scrollWidth,
    page: document.documentElement.scrollWidth,
    screen: document.documentElement.clientWidth,
  }));
  expect(whole, "nothing makes the page scroll sideways").toBe(screen);
  expect(drawn, "the turn line keeps inside the screen").toBeLessThan(screen);
});
