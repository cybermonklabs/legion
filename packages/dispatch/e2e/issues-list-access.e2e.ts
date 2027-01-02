/** @stack real The Issues page shows nothing of a project the reader may not see, also when access or login changes under an open page. */
import {
  baseUrl,
  createIssue,
  createProject,
  devSignInPath,
  getIssue,
  patchIssue,
  putProjectAccessPerson,
  userHeaders,
} from "./api";
import { afterPress } from "./held-press";
import {
  boardOrder,
  dragOnto,
  expectContinued,
  holdLiveEvents,
  isListRead,
  isMoveOf,
  listReads,
  readToTheEnd,
  reportWords,
  rowsOf,
  seedMany,
  shownOn,
  storedOrder,
  summary,
  viewport,
  watchWords,
} from "./issues-list-page";
import { sql } from "./psql";
import { openSignOut } from "./shell";
import { expect, test } from "./test";
import { asUser } from "./users";

test.use({ signedIn: "bob" });

// SLOW(>=2s): it opens the page as a reader of a private project and takes that access away while an older answer is held.
test("a project the reader loses leaves the open page, and an answer read before the loss does not bring it back", async ({
  browser,
}) => {
  await createProject({ key: "PUB", name: "Public" });
  await createProject({ key: "PRIV", name: "Private" });
  const pubFirst = await createIssue({ project: "PUB", title: "Public first issue" });
  const privFirst = await createIssue({ project: "PRIV", title: "Private first issue" });
  const pubLast = await createIssue({ project: "PUB", title: "Public last issue" });
  const privLast = await createIssue({ project: "PRIV", title: "Private last issue" });
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'");
  const reader = "bob@example.com";
  await putProjectAccessPerson("PRIV", reader);
  const privateWords = [privFirst.key, privFirst.title, privLast.key, privLast.title];

  const context = await asUser(browser, reader, { viewport });
  try {
    const page = await context.newPage();
    await page.goto("/issues");
    const shown = shownOn(page);
    await expect.poll(shown).toEqual([pubFirst.key, privFirst.key, pubLast.key, privLast.key]);
    await expect(summary(page)).toHaveText(/^4 open issues in board order/);

    const fetched = Promise.withResolvers<string>();
    const released = Promise.withResolvers<void>();
    const answered = Promise.withResolvers<string>();
    let holding = true;
    await page.route(isListRead, async (route) => {
      if (!holding || route.request().method() !== "GET") return route.fallback();
      holding = false;
      const response = await route.fetch();
      const old = await response.text();
      fetched.resolve(old);
      await released.promise;
      answered.resolve(
        await route.fulfill({ body: old, response }).then(
          () => "delivered to the page",
          (error: Error) => `refused by the browser: ${error.message}`
        )
      );
    });
    await patchIssue(pubFirst.key, { title: "Public first issue, renamed" });
    const oldAnswer = await fetched.promise;
    expect(oldAnswer).toContain(privFirst.key);
    expect(oldAnswer).toContain(privLast.title);

    const revoked = await fetch(
      new URL(`/api/v2/projects/PRIV/access/persons/${encodeURIComponent(reader)}`, baseUrl),
      { headers: await userHeaders(), method: "DELETE" }
    );
    expect(revoked.ok, await revoked.text()).toBe(true);
    await expect.poll(shown).toEqual([pubFirst.key, pubLast.key]);
    await expect(summary(page)).toHaveText(/^2 open issues in board order/);
    const body = page.locator("body");
    for (const word of privateWords) await expect(body).not.toContainText(word);

    const saw = await watchWords(page, [...privateWords, "4 open issues"]);
    released.resolve();
    test.info().annotations.push({ description: await answered.promise, type: "held answer" });
    await afterPress(page);
    await patchIssue(pubLast.key, { title: "Public last issue, renamed" });
    await expect(rowsOf(page).nth(1)).toContainText("Public last issue, renamed");
    expect(await saw()).toEqual([]);
    await expect.poll(shown).toEqual([pubFirst.key, pubLast.key]);
    await expect(summary(page)).toHaveText(/^2 open issues in board order/);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it signs Alice out and Bob in while a second tab holds the Issues page, in one browser.
test("when Alice signs out and Bob signs in, no tab shows a key, title or count of Alice's private project", async ({
  browser,
}) => {
  await createProject({ key: "PUB", name: "Public" });
  await createProject({ key: "HID", name: "Hidden" });
  const pubFirst = await createIssue({ project: "PUB", title: "Public first issue" });
  const hidFirst = await createIssue({ project: "HID", title: "Secret hidden first issue" });
  const hidSecond = await createIssue({ project: "HID", title: "Secret hidden second issue" });
  const pubLast = await createIssue({ project: "PUB", title: "Public last issue" });
  const hidLast = await createIssue({ project: "HID", title: "Secret hidden last issue" });
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'HID'");
  const hidden = [hidFirst, hidSecond, hidLast].flatMap(({ key, title }) => [key, title]);
  const words = [...hidden, "5 open issues"];
  const aliceOrder = [pubFirst.key, hidFirst.key, hidSecond.key, pubLast.key, hidLast.key];
  const bobOrder = [pubFirst.key, pubLast.key];

  const context = await asUser(browser, "alice", { viewport });
  try {
    const watch = await reportWords(context, words);
    const sibling = await context.newPage();
    const tab = await context.newPage();
    for (const page of [sibling, tab]) {
      await page.goto("/issues");
      await expect.poll(shownOn(page)).toEqual(aliceOrder);
      await expect(summary(page)).toHaveText(/^5 open issues in board order/);
    }

    tab.on("dialog", (dialog) => void dialog.accept());
    await (await openSignOut(tab)).click();
    const signIn = tab.getByRole("link", { name: "Sign in with Google" });
    await expect(signIn).toBeVisible();
    for (const page of [tab, sibling]) {
      for (const word of words) await expect(page.locator("body")).not.toContainText(word);
    }
    watch.arm();
    const answers: Promise<string>[] = [];
    context.on("response", (response) => {
      if (response.request().method() === "GET" && isListRead(new URL(response.url()))) {
        answers.push(response.text().catch(() => ""));
      }
    });
    await tab.route(
      "**/auth/start?*",
      async (route) => {
        const start = new URL(route.request().url());
        const dev = new URL(devSignInPath("bob"), start);
        dev.searchParams.set("next", start.searchParams.get("next") ?? "/");
        await route.fulfill({ headers: { location: dev.href }, status: 302 });
      },
      { times: 1 }
    );
    await signIn.click();
    await expect(tab).toHaveURL(/\/issues$/);
    for (const page of [tab, sibling]) {
      await expect(page.getByText("Signed in as bob", { exact: true })).toBeVisible();
      await expect.poll(shownOn(page)).toEqual(bobOrder);
      await expect(summary(page)).toHaveText(/^2 open issues in board order/);
    }
    expect(watch.seen).toEqual([]);
    const bodies = await Promise.all(answers);
    expect(bodies.length).toBeGreaterThan(0);
    for (const answer of bodies) {
      for (const word of hidden) expect(answer).not.toContain(word);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it seeds 110 issues so that the list holds two pages, and ties three of them to hidden issues.
test("no list answer the reader's page receives names a hidden issue, in a row or in a visible row's parent, blocked_by or needs", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "PUB", name: "Public" });
  await createProject({ key: "HID", name: "Hidden" });
  const hidParent = await createIssue({ project: "HID", title: "Secret hidden parent" });
  const hidBlocker = await createIssue({ project: "HID", title: "Secret hidden blocker" });
  const hidNeed = await createIssue({ project: "HID", title: "Secret hidden need" });
  await seedMany("PUB", 110, "Visible issue");
  const visible = await storedOrder("where project_key = 'PUB'");
  const [child, blocked, needing] = [visible[2], visible[60], visible[105]];
  if (child === undefined || blocked === undefined || needing === undefined) {
    throw new Error("The seed holds fewer than 106 visible issues.");
  }
  await patchIssue(child, { parent: hidParent.key });
  await patchIssue(blocked, { blocked_by: [hidBlocker.key] });
  await patchIssue(needing, { needs: [hidNeed.key] });
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'HID'");
  expect((await getIssue(child)).parent).toBe(hidParent.key);
  expect((await getIssue(blocked)).blocked_by).toEqual([hidBlocker.key]);
  expect((await getIssue(needing)).needs).toEqual([hidNeed.key]);
  const hidden = [hidParent, hidBlocker, hidNeed].flatMap(({ key, title }) => [key, title]);

  const reads = listReads(page);
  await page.goto("/issues");
  await expect(summary(page)).toHaveText(/^Showing 100 of 110 open issues in board order/);
  await readToTheEnd(page, 110);
  await expectContinued(reads, 2);
  const bodies = await Promise.all(reads.map(({ body }) => body));
  const keys = bodies
    .flatMap((body): unknown[] => JSON.parse(body).items ?? [])
    .map((item) => (typeof item === "object" && item !== null && "key" in item ? item.key : null));
  expect(keys).toEqual(visible);
  for (const body of bodies) {
    for (const word of hidden) expect(body).not.toContain(word);
  }
  for (const word of hidden) await expect(page.locator("body")).not.toContainText(word);
});

// SLOW(>=2s): it hides a project while the page hears no event, and drops an issue next to that project's issue.
test("a move the server refuses shows the server's reason and then the server's order", async ({
  page,
}) => {
  await createProject({ key: "PUB", name: "Public" });
  await createProject({ key: "SHR", name: "Shared" });
  const p1 = await createIssue({ project: "PUB", title: "Public first issue" });
  const s1 = await createIssue({ project: "SHR", title: "Shared issue that turns private" });
  const p2 = await createIssue({ project: "PUB", title: "Public second issue" });
  const p3 = await createIssue({ project: "PUB", title: "Public third issue" });
  const stored = [p1.key, s1.key, p2.key, p3.key];
  expect(await boardOrder()).toEqual(stored);

  const events = await holdLiveEvents(page);
  await page.setViewportSize(viewport);
  await page.goto("/issues");
  const shown = shownOn(page);
  await expect.poll(shown).toEqual(stored);

  events.hold();
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'SHR'");
  const refused = page.waitForResponse((response) => isMoveOf(p3.key)(response.request()));
  await dragOnto(
    page,
    rowsOf(page).nth(3).getByRole("cell", { name: "PUB", exact: true }),
    rowsOf(page).nth(1)
  );
  const answer = await refused;
  expect(answer.request().postDataJSON()).toEqual({ rank: { before: s1.key } });
  expect(answer.status()).toBe(400);
  expect((await answer.json()).code).toBe("RANK_INPUT");
  await expect(
    page.getByRole("alert").filter({ hasText: "rank neighbor does not exist" })
  ).toBeVisible();
  await expect.poll(shown).toEqual([p1.key, p2.key, p3.key]);
  await expect(summary(page)).toHaveText(/^3 open issues in board order/);
  expect(await boardOrder()).toEqual(stored);

  events.release();
  await afterPress(page);
  await expect.poll(shown).toEqual([p1.key, p2.key, p3.key]);
  const body = page.locator("body");
  await expect(body).not.toContainText(s1.key);
  await expect(body).not.toContainText(s1.title);
});
