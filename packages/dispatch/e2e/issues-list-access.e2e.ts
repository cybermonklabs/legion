/** @stack real The Issues page shows nothing of a project the reader may not see, also when access or login changes under an open page. */
import {
  baseUrl,
  createIssue,
  createProject,
  getIssue,
  patchIssue,
  putProjectAccessPerson,
  userHeaders,
} from "./api";
import { afterPress, holdRequests } from "./held-press";
import {
  boardOrder,
  described,
  dragOnto,
  expectContinued,
  holdLiveEvents,
  isListRead,
  isMoveOf,
  itemKeys,
  listReads,
  listRequests,
  readToTheEnd,
  reportWords,
  rowsOf,
  seedInOrder,
  seedMany,
  shownOn,
  signInOnNextStart,
  storedOrder,
  storedRanks,
  summary,
  viewport,
  watchWords,
} from "./issues-list-page";
import { sql } from "./psql";
import { openSignOut } from "./shell";
import { type Browser, expect, test } from "./test";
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
    await patchIssue(privLast.key, { rank: { before: pubFirst.key } });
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

async function backAfterLosingAccess(browser: Browser, holdDetail: boolean): Promise<void> {
  await createProject({ key: "PUB", name: "Public" });
  await createProject({ key: "PRIV", name: "Private" });
  const pubFirst = await createIssue({ project: "PUB", title: "Public first issue" });
  const privFirst = await createIssue({ project: "PRIV", title: "Private first issue" });
  const pubLast = await createIssue({ project: "PUB", title: "Public last issue" });
  const privLast = await createIssue({ project: "PRIV", title: "Private last issue" });
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'");
  const reader = "bob@example.com";
  await putProjectAccessPerson("PRIV", reader);
  const privateWords = [
    privFirst.key,
    privFirst.title,
    privLast.key,
    privLast.title,
    "4 open issues",
  ];

  const context = await asUser(browser, reader, { viewport });
  try {
    const watch = await reportWords(context, privateWords, { drawn: holdDetail });
    const page = await context.newPage();
    const events = await holdLiveEvents(page);
    const listSent = listRequests(page);
    await page.goto("/issues");
    const shown = shownOn(page);
    await expect.poll(shown).toEqual([pubFirst.key, privFirst.key, pubLast.key, privLast.key]);
    await expect(summary(page)).toHaveText(/^4 open issues in board order/);

    const detail = holdDetail
      ? await holdRequests(page, "GET", new RegExp(`/api/v[12]/issues/${pubFirst.key}(?:[/?]|$)`))
      : undefined;
    await page.locator(`tr[data-issue-row="${pubFirst.key}"] [data-issue-link]`).click();
    await expect(page).toHaveURL(new RegExp(`/${pubFirst.key}(?:[?#].*)?$`));
    const body = page.locator("body");
    if (detail === undefined) {
      await expect(body).toContainText(pubFirst.title);
      for (const word of privateWords) await expect(body).not.toContainText(word);
    } else {
      await expect
        .poll(() => detail.count(), { message: "the held detail read" })
        .toBeGreaterThan(0);
      await afterPress(page);
    }

    events.hold();
    const revoked = await fetch(
      new URL(`/api/v2/projects/PRIV/access/persons/${encodeURIComponent(reader)}`, baseUrl),
      { headers: await userHeaders(), method: "DELETE" }
    );
    expect(revoked.ok, await revoked.text()).toBe(true);
    const reads = await holdRequests(page, "GET", /\/api\/v2\/issues\?/);
    const sentBefore = listSent.length;
    watch.arm();
    await page.goBack();
    await expect(page).toHaveURL(/\/issues$/);
    await afterPress(page);
    await page.waitForTimeout(300);
    expect(watch.seen, "private words drawn after Back").toEqual([]);
    await expect.poll(() => reads.count(), { message: "the new list read" }).toBeGreaterThan(0);
    await afterPress(page);
    expect(watch.seen, "private words drawn while the new list read is held").toEqual([]);

    await reads.release();
    await expect.poll(shown).toEqual([pubFirst.key, pubLast.key]);
    await expect(summary(page)).toHaveText(/^2 open issues in board order/);
    expect(described(listSent.slice(sentBefore)), "the list reads after Back").toHaveLength(1);
    events.release();
    await patchIssue(pubLast.key, { title: "Public last issue, renamed" });
    await expect(rowsOf(page).nth(1)).toContainText("Public last issue, renamed");
    expect(watch.seen, "private words drawn after Back").toEqual([]);
    await expect.poll(shown).toEqual([pubFirst.key, pubLast.key]);
    await detail?.release();
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): it opens an issue from the Issues page, takes the reader's access to a private project away, and comes back with Back while the access event and the new list read are held.
test("a reader who comes back with Back after losing a private project sees no key, title or count of it, before or after the new list read answers", async ({
  browser,
}) => {
  await backAfterLosingAccess(browser, false);
});

// SLOW(>=2s): the same steps while the issue's detail reads are held, so the Issues page stays hidden behind the loading detail view.
test("a reader who comes back with Back from an issue whose detail never loaded, after losing a private project, sees no key, title or count of it", async ({
  browser,
}) => {
  await backAfterLosingAccess(browser, true);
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
    await signInOnNextStart(tab, "bob");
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
  expect(bodies.flatMap(itemKeys)).toEqual(visible);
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
  expect(answer.request().postDataJSON()).toEqual({ rank: { after: p1.key, before: s1.key } });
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

// SLOW(>=2s): it holds Alice's committed move, queues a second, signs her out and Bob in across two tabs, then moves as Bob.
test("a move queued behind Alice's held move is never sent once she signs out and Bob signs in, and Bob sees the committed order", async ({
  browser,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const [a1, a2, a3, a4] = await seedInOrder("AA", ["One", "Two", "Three", "Four"]);
  if (a1 === undefined || a2 === undefined || a3 === undefined || a4 === undefined) {
    throw new Error("The seed holds fewer than four issues.");
  }
  const context = await asUser(browser, "alice", { viewport });
  try {
    const lister = await context.newPage();
    const shell = await context.newPage();
    for (const tab of [lister, shell]) {
      await tab.goto("/issues");
      await expect.poll(shownOn(tab)).toEqual([a1, a2, a3, a4]);
    }
    const sent: unknown[] = [];
    const committed = Promise.withResolvers<number>();
    const released = Promise.withResolvers<void>();
    const answered = Promise.withResolvers<string>();
    await context.route(/\/api\/v1\/issues\//, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      sent.push(route.request().postDataJSON());
      if (sent.length > 1) return route.fallback();
      const response = await route.fetch();
      committed.resolve(response.status());
      await released.promise;
      answered.resolve(
        await route.fulfill({ response }).then(
          () => "delivered to the page",
          (error: Error) => `refused by the browser: ${error.message}`
        )
      );
    });

    await rowsOf(lister).nth(0).focus();
    await lister.keyboard.press("Shift+J");
    expect(await committed.promise).toBe(200);
    const committedOrder = [a2, a1, a3, a4];
    expect(await boardOrder()).toEqual(committedOrder);
    await expect(rowsOf(lister).nth(1)).toBeFocused();
    await lister.keyboard.press("Shift+J");
    await expect.poll(shownOn(lister)).toEqual([a2, a3, a1, a4]);
    expect(sent).toEqual([{ rank: { after: a2, before: a3 } }]);

    lister.on("dialog", (dialog) => void dialog.accept());
    await (await openSignOut(lister)).click();
    for (const tab of [lister, shell]) {
      await expect(tab.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    }
    await signInOnNextStart(shell, "bob");
    await shell.getByRole("link", { name: "Sign in with Google" }).click();
    for (const tab of [shell, lister]) {
      await expect(tab.getByText("Signed in as bob", { exact: true })).toBeVisible();
      await expect.poll(shownOn(tab)).toEqual(committedOrder);
    }

    released.resolve();
    test.info().annotations.push({ description: await answered.promise, type: "held answer" });
    await afterPress(lister);
    await lister.waitForTimeout(500);
    expect(sent).toEqual([{ rank: { after: a2, before: a3 } }]);
    expect(await boardOrder()).toEqual(committedOrder);
    for (const tab of [shell, lister]) await expect.poll(shownOn(tab)).toEqual(committedOrder);

    const bobMoved = lister.waitForResponse((response) => isMoveOf(a1)(response.request()));
    await rowsOf(lister).nth(1).focus();
    await lister.keyboard.press("Shift+K");
    expect((await bobMoved).status()).toBe(200);
    expect(sent).toEqual([{ rank: { after: a2, before: a3 } }, { rank: { before: a2 } }]);
    expect(await boardOrder()).toEqual([a1, a2, a3, a4]);
    for (const tab of [lister, shell]) await expect.poll(shownOn(tab)).toEqual([a1, a2, a3, a4]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it gives a run of four issues one rank, one of them hidden, and moves an issue into the run so the server rewrites it.
test("a move that rewrites a run of equal ranks with a hidden member sends the reader no key or title of that member", async ({
  page,
}) => {
  await createProject({ key: "PUB", name: "Public" });
  await createProject({ key: "HID", name: "Hidden" });
  const above = await createIssue({ project: "PUB", title: "Rotate the staging keys" });
  const start = await createIssue({ project: "PUB", title: "Book the team offsite" });
  const first = await createIssue({ project: "PUB", title: "Archive old invoices" });
  const hidden = await createIssue({ project: "HID", title: "Secret merger term sheet" });
  const last = await createIssue({ project: "PUB", title: "Repaint the lobby wall" });
  const below = await createIssue({ project: "PUB", title: "Order more coffee filters" });
  await sql(
    `update issues set rank = (select rank from issues where key = '${start.key}') where key in ('${first.key}', '${hidden.key}', '${last.key}')`
  );
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'HID'");
  expect(await boardOrder()).toEqual([
    above.key,
    start.key,
    first.key,
    hidden.key,
    last.key,
    below.key,
  ]);
  const runRanks = () => storedRanks([first.key, hidden.key, last.key]);
  const ranksBefore = await runRanks();
  const words = [hidden.key, hidden.title];

  const frames: string[] = [];
  page.on("websocket", (socket) =>
    socket.on("framereceived", ({ payload }) => frames.push(payload.toString()))
  );
  await page.setViewportSize(viewport);
  await page.goto("/issues");
  const shown = shownOn(page);
  await expect.poll(shown).toEqual([above.key, start.key, first.key, last.key, below.key]);
  const framesBefore = frames.length;

  const moved = page.waitForResponse((response) => isMoveOf(above.key)(response.request()));
  await rowsOf(page).nth(0).focus();
  await page.keyboard.press("Shift+J");
  const answer = await moved;
  expect(answer.request().postDataJSON()).toEqual({
    rank: { after: start.key, before: first.key },
  });
  expect(answer.status()).toBe(200);
  const answerBody = await answer.text();
  expect(await boardOrder()).toEqual([
    start.key,
    above.key,
    first.key,
    hidden.key,
    last.key,
    below.key,
  ]);
  const ranksAfter = await runRanks();
  expect(
    ranksAfter.filter((rank) => ranksBefore.includes(rank)),
    "ranks of the run the move kept"
  ).toEqual([]);
  await expect.poll(shown).toEqual([start.key, above.key, first.key, last.key, below.key]);
  await expect
    .poll(() => frames.slice(framesBefore).some((frame) => frame.includes(last.key)))
    .toBe(true);
  for (const word of words) {
    expect(answerBody).not.toContain(word);
    for (const frame of frames) expect(frame).not.toContain(word);
    await expect(page.locator("body")).not.toContainText(word);
  }
});
