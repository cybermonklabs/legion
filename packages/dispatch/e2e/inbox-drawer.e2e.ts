/** @stack real answers an ask in the drawer */
import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  getInbox,
  getIssue,
  patchIssue,
  setAgentStreamResponder,
} from "./api";
import { control, controlRow, listOf, listTrigger, pickFromList, shutMore } from "./filters";
import { nextFrames } from "./frames";
import { handTo } from "./hand-on";
import { attachShot, drawer, peekTrigger, seedAsk, session } from "./inbox-drawer";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
  unreadThreadRows,
} from "./inbox-threads";
import { answerTo } from "./keyed-writes";
import {
  closeInboxDrawer,
  detailRead,
  expectReadWhileHeld,
  holdIssuePatches,
  lastEventSeq,
  logReads,
  openInboxDrawer,
  pagePicker,
  readAnsweredSince,
  savesEnded,
  storedValues,
  watchShown,
  watchText,
} from "./pick-writes";
import { sql } from "./psql";
import { expectClear } from "./row-grounds";
import { sqlLiteral } from "./seed";
import { pickInboxField } from "./table-controls";
import { expect, type Page, type TestInfo, test } from "./test";
import { expectLoadSettled, watchTraffic } from "./traffic";
import { asUser } from "./users";

// SLOW(>=2s): an ask is made, and a page of its issue opens with the drawer's script refused.
test("a drawer whose script does not come says so above the page, Dismiss takes the message away, and Peek shows it again", async ({
  page,
}) => {
  const { issueKey } = await seedAsk("Which drawer comes?");
  await page.addInitScript(() => {
    const now = Date.now();
    window.sessionStorage.setItem("dispatch.chunk-reloads", JSON.stringify([now, now, now]));
  });
  await page.route(/\/assets\/inbox-surface-[\w-]+\.js$/u, (route) => route.abort());
  await page.goto(`/issues/${issueKey}`);
  const peek = peekTrigger(page);
  const message = page
    .getByRole("alert")
    .filter({ hasText: "Something went wrong in the Inbox drawer." });

  await peek.click();
  await expect(message).toBeInViewport({ ratio: 1 });
  await expect(peek).toBeFocused();
  await message.getByRole("button", { name: "Dismiss" }).click();
  await expect(message).toHaveCount(0);
  await peek.click();
  await expect(message).toBeInViewport({ ratio: 1 });
});

test("a half-typed message in a live conversation survives opening the drawer, answering an ask in it and closing it", async ({
  browser,
}, testInfo) => {
  const { askId } = await seedAsk("Ship the drawer behind a flag?");
  const sessionID = "01a0e0c1-0000-7000-8000-0000000d4a3e";
  await setAgentStreamResponder(sessionID, true);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/agents/${sessionID}/live`);
    await expect(page.getByTestId("agent-conversation")).toBeVisible();
    const composer = page.getByTestId("agent-composer").locator("textarea");
    await composer.fill("half a thought about the rollout");
    await composer.blur();

    await page.keyboard.press("i");
    await expect(drawer(page)).toBeVisible();
    const card = drawer(page).getByTestId(`ask-${askId}`);
    await expect(card).toBeVisible();
    await attachShot(page, testInfo, "inbox-drawer-over-agent-conversation");

    await card.getByRole("radio", { name: "Yes" }).check();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect(card).toHaveCount(0);
    await expect
      .poll(() => getAsk(askId))
      .toMatchObject({ ask: { answer: { selected: ["Yes"], user: "alice" }, state: "answered" } });

    await page.keyboard.press("Escape");
    await expect(drawer(page)).toHaveCount(0);
    await expect(page).toHaveURL(new RegExp(`/agents/${sessionID}/live$`));
    await expect(composer).toHaveValue("half a thought about the rollout");
  } finally {
    await context.close();
  }
});

test("a card in the Inbox drawer takes neither the ground nor the darker quiet words of a list's row under the mouse", async ({
  browser,
}) => {
  const { askId } = await seedAsk("Keep the drawer's card as it is?");
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    await page.goto("/agents");
    await openInboxDrawer(page);
    const row = drawer(page).locator("[data-inbox-row]", {
      has: page.locator(`[data-ask-card="${askId}"]`),
    });
    await row.hover();
    await expectClear(row, "the card's place under the mouse");
    expect(
      await row.evaluate((element) =>
        getComputedStyle(element).getPropertyValue("--color-ink-muted")
      )
    ).toBe(
      await page.evaluate(() =>
        getComputedStyle(document.body).getPropertyValue("--color-ink-muted")
      )
    );
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it seeds thirteen rows, picks a filter in the drawer and waits for the drawer's read mark of the reply.
test("with a filter on and a reply unread, every control of the Inbox drawer's bar ends inside the bar at 640 px", async ({
  browser,
}) => {
  const { issueKey } = await seedAsk("Which mirror runs first?");
  for (let index = 1; index < 12; index += 1) {
    await createAsk(issueKey, { question: `Does mirror ${index} run?` }, session);
  }
  const thread = await seedCommentThread(
    issueKey,
    "Is the mirror still nightly?",
    "It moved to the weekend."
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await holdReadMarks(page);
    const readMark = answerTo(page, "PUT", `/api/v1/me/threads/${thread}/read`);
    await page.setViewportSize({ height: 900, width: 673 });
    await page.goto(`/issues/${issueKey}`);
    await openInboxDrawer(page);
    const bar = controlRow(drawer(page));
    await pickInboxField(page, "project", /^CORE,/, drawer(page));
    await readMark;
    expect(await unreadThreadRows()).toBe(1);
    await expect(control(bar, CONTROL.panelTrigger)).toHaveAccessibleName("Filter · 1");
    await expect(bar.getByRole("button", { name: /^Asks waiting on you: 12 items/ })).toBeVisible();
    await control(bar, CONTROL.moreMenu).click();
    await expect(
      page.getByRole("menu", { name: "More" }).getByRole("menuitem", { name: "Mark all read" })
    ).toBeVisible();
    await shutMore(drawer(page));
    await page.evaluate(() => document.fonts.ready);
    await nextFrames(page);
    expect(
      await bar.evaluate((row) => {
        const { right, width } = row.getBoundingClientRect();
        const past = [...row.querySelectorAll("button")].flatMap((button) => {
          const over = button.getBoundingClientRect().right - right;
          return over > 0.5 ? [`"${button.textContent?.trim()}" ends ${over} px past the bar`] : [];
        });
        return { past, width };
      })
    ).toEqual({ past: [], width: 640 });
  } finally {
    await context.close();
  }
});

async function issueWithQuestion(assignee: string): Promise<{ askId: string; key: string }> {
  const { askId, issueKey } = await seedAsk("Ship it behind a flag?");
  await patchIssue(issueKey, { assignee, priority: 3 });
  return { askId, key: issueKey };
}

// SLOW(>=2s): two saves each held three seconds, with the drawer opened over the issue page.
test("picker keeps the newest pick: a pick in the Inbox drawer's row after two in the issue page's own picker is the one the server stores last", async ({
  browser,
}) => {
  const { key } = await issueWithQuestion("alice");
  const seq = await lastEventSeq(key);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const held = await holdIssuePatches(page, key);
    const headerPicker = pagePicker(page, `Priority level of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(headerPicker).toHaveAccessibleName(`Priority level of ${key} P3`);

    await pickFromList(headerPicker, "P1");
    await expect.poll(() => held.sent.length).toBe(1);
    await pickFromList(headerPicker, "P2");
    await expect(headerPicker).toHaveAccessibleName(`Priority level of ${key} P2`);
    await openInboxDrawer(page);
    const rowPicker = listTrigger(drawer(page), `Priority level of ${key}`);
    await expect(rowPicker).toHaveAccessibleName(`Priority level of ${key} P2`);
    await pickFromList(rowPicker, "P0");
    await expect(rowPicker).toHaveAccessibleName(`Priority level of ${key} P0`);
    expect(
      held.sent.map((patch) => patch.body),
      "P1 is still the only save out"
    ).toEqual([{ priority: 1 }]);
    held.release();
    await savesEnded(page, held);

    expect(
      await storedValues(key, "priority", seq),
      `the server received the picks in this order; the route passed on ${JSON.stringify(held.forwarded)}`
    ).toEqual([1, 0]);
    expect(await getIssue(key)).toMatchObject({ priority: 0 });
    await closeInboxDrawer(page);
    await expect(headerPicker).toHaveAccessibleName(`Priority level of ${key} P0`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the issue and the Inbox are read again.
test("picker keeps a pick on screen: the assignee on the issue page and on its Inbox row, over reads that answer while its save is out", async ({
  browser,
}) => {
  const { askId, key } = await issueWithQuestion("bob");
  const renamed = "Picked under a held save, renamed while it is out";
  const inDrawer = '[role="dialog"][aria-label="Inbox"]';
  expect((await getAsk(askId)).ask).toMatchObject({ asked_of: null, waiting_on_person: "bob" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shownOnPage = await watchShown(page, `Assignee of ${key}`, "main");
    const listedInDrawer = await watchShown(page, `Priority level of ${key}`, inDrawer);
    const cardInDrawer = await watchText(page, `${inDrawer} [data-testid="ask-${askId}"]`);
    const held = await holdIssuePatches(page, key);
    const detailReads = logReads(page, detailRead(key));
    const picker = pagePicker(page, `Assignee of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Assignee of ${key} bob`);

    await picker.focus();
    await picker.click();
    await listOf(picker).getByRole("option", { exact: true, name: "alice" }).click();
    await expect.poll(() => shownOnPage.values.at(-1)).toBe("alice");
    const fromPick = shownOnPage.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    await openInboxDrawer(page);
    await expect(drawer(page).getByTestId("inbox-list")).toBeVisible();
    await expect(listTrigger(drawer(page), `Priority level of ${key}`)).toHaveCount(0);
    const renamedAt = Date.now();
    await patchIssue(key, { title: renamed });
    await expect.poll(() => readAnsweredSince(detailReads, renamedAt)).toBe(true);
    await expect(listTrigger(drawer(page), `Priority level of ${key}`)).toHaveCount(0);
    held.release();
    await savesEnded(page, held);
    await expect(listTrigger(drawer(page), `Priority level of ${key}`)).toBeVisible();

    expectReadWhileHeld(detailReads, held, renamedAt);

    expect(
      shownOnPage.values.slice(fromPick),
      "every assignee the page showed from the pick on"
    ).toEqual(["alice"]);
    await expect.poll(() => listedInDrawer.values.some((value) => value !== "(none)")).toBe(true);
    const fromListed = listedInDrawer.values.findIndex((value) => value !== "(none)");
    expect(
      listedInDrawer.values.slice(fromListed),
      `the drawer's row of the issue, from its first paint: ${JSON.stringify(listedInDrawer.values)}`
    ).toEqual(["P3"]);
    await expect.poll(() => cardInDrawer.values.some((value) => value !== "(none)")).toBe(true);
    const fromDrawn = cardInDrawer.values.findIndex((value) => value !== "(none)");
    expect(fromDrawn, "the drawer drew the card of the issue's question").toBeGreaterThanOrEqual(0);
    expect(
      cardInDrawer.values.slice(fromDrawn).filter((text) => text.includes("Waiting on bob")),
      "each text of the drawer's card, from its first paint, that said the question waits on bob"
    ).toEqual([]);
    expect(await getIssue(key)).toMatchObject({ assignee: "alice", title: renamed });
    expect((await getAsk(askId)).ask).toMatchObject({ asked_of: null, waiting_on_person: "alice" });
    await expect(listTrigger(drawer(page), `Priority level of ${key}`)).toBeVisible();
    await closeInboxDrawer(page);
    await expect(picker).toHaveAccessibleName(`Assignee of ${key} alice`);
  } finally {
    await context.close();
  }
});

interface DrawerBand {
  heading: string;
  rows: string[];
}

interface DrawerBandSeed {
  bands: DrawerBand[];
  signalId: string;
  signalIssueKey: string;
  targetId: string;
  targetIssueKey: string;
}

async function seedDrawerBands(targetRows: 1 | 2): Promise<DrawerBandSeed> {
  await createProject({ key: "CORE", name: "Core" });
  const bands: DrawerBand[] = [];
  const issueKeys = new Map<string, string>();
  for (const [priority, titles] of [
    [0, ["Anchor", "Bridge", "Cedar"]],
    [1, targetRows === 1 ? ["Willow"] : ["Garnet", "Willow"]],
    [2, ["Fjord", "Glass", "Harbor"]],
  ] as const) {
    const rows: string[] = [];
    for (const title of titles) {
      const issue = await createIssue({ assignee: "alice", priority, project: "CORE", title });
      expect(issue).toMatchObject({ assignee: "alice", priority });
      const ask = await createAsk(
        issue.key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship ${title}?` },
        session
      );
      expect(ask).toMatchObject({ asked_of: null, state: "open", waiting_on_person: "alice" });
      rows.unshift(ask.id);
      issueKeys.set(ask.id, issue.key);
    }
    bands.push({ heading: `P${priority} (${rows.length})`, rows });
  }
  const targetId = bands[1]?.rows[0];
  const signalId = bands[2]?.rows[0];
  if (targetId === undefined || signalId === undefined) throw new Error("drawer seeds missing");
  const targetIssueKey = issueKeys.get(targetId);
  const signalIssueKey = issueKeys.get(signalId);
  if (targetIssueKey === undefined || signalIssueKey === undefined) {
    throw new Error("drawer issue seeds missing");
  }
  return { bands, signalId, signalIssueKey, targetId, targetIssueKey };
}

async function drawerReading(page: Page, targetId: string) {
  await nextFrames(page);
  return page.evaluate((id) => {
    const aside = document.querySelector<HTMLElement>('[data-testid="inbox-drawer"]');
    const list = aside?.querySelector('[data-testid="inbox-list"] > * > ul');
    if (aside === null || list === null || list === undefined) {
      throw new Error("drawer list missing");
    }
    const bands: DrawerBand[] = [];
    let band: DrawerBand | undefined;
    for (const item of list.children) {
      const heading = item.querySelector("h2");
      if (heading !== null) {
        band = { heading: heading.textContent?.trim() ?? "", rows: [] };
        bands.push(band);
      } else {
        const rowId = item.getAttribute("data-inbox-row");
        if (rowId !== null) {
          if (band === undefined) throw new Error("drawer row has no band heading");
          band.rows.push(rowId);
        }
      }
    }
    const target = aside.querySelector<HTMLElement>(`[data-inbox-row="${id}"]`);
    const focused = document.activeElement;
    return {
      bands,
      drawerMax: aside.scrollHeight - aside.clientHeight,
      drawerTop: aside.scrollTop,
      focusTop:
        focused instanceof HTMLElement && aside.contains(focused)
          ? focused.getBoundingClientRect().top
          : null,
      focusedRow: focused?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row"),
      targetTop: target?.getBoundingClientRect().top ?? null,
      windowY: window.scrollY,
    };
  }, targetId);
}

function withoutDrawerRows(bands: DrawerBand[], removed: string[]): DrawerBand[] {
  return bands.flatMap((band) => {
    const rows = band.rows.filter((id) => !removed.includes(id));
    return rows.length === 0
      ? []
      : [{ heading: band.heading.replace(/\(\d+\)$/, `(${rows.length})`), rows }];
  });
}

async function focusDrawerTarget(page: Page, seed: DrawerBandSeed) {
  await page.goto("/agents");
  await expect(page.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();
  await openInboxDrawer(page);
  const surface = drawer(page);
  await expect(surface).toHaveAttribute("data-testid", "inbox-drawer");
  await expect(surface.getByTestId("inbox-list").locator(":scope > * > ul")).toHaveCount(1);
  await expect(surface.locator("[data-inbox-row]")).toHaveCount(
    seed.bands.reduce((count, band) => count + band.rows.length, 0)
  );
  await expect(page.getByTestId("inbox-pane")).toHaveCount(0);
  const row = surface.locator(`li[data-inbox-row="${seed.targetId}"]`);
  await expect(row).toHaveCount(1);
  await expect(row.getByTestId(`ask-${seed.targetId}`)).toBeVisible();
  await surface.evaluate((aside, id) => {
    const target = aside.querySelector(`[data-inbox-row="${id}"]`);
    if (target === null) throw new Error("target row missing");
    aside.scrollTop += target.getBoundingClientRect().top - aside.getBoundingClientRect().top - 100;
  }, seed.targetId);
  const control = row.getByTestId(`ask-${seed.targetId}`).locator("[data-ask-menu-button]");
  await expect(control).toHaveCount(1);
  await control.focus();
  await page.mouse.move(0, 0);
  await expect(control).toBeFocused();
  await expect(control).toBeInViewport();
  const before = await drawerReading(page, seed.targetId);
  expect(before.bands, "the target band between populated bands above and below").toEqual(
    seed.bands
  );
  expect(before.focusedRow).toBe(seed.targetId);
  expect(before.drawerTop).toBeGreaterThan(0);
  expect(before.drawerTop).toBeLessThan(before.drawerMax);
  console.log("drawer before", JSON.stringify(before));
  return { before, control, row, surface };
}

async function drawerProofShot(page: Page, testInfo: TestInfo, name: string) {
  console.log("drawer screenshot", await attachShot(page, testInfo, name));
}

for (const targetRows of [1, 2] as const) {
  const company = targetRows === 1 ? "alone in its band" : "though a second row shares its band";

  // SLOW(>=2s): seven or eight seeded asks, a focused-card screenshot and a hand-on held until focus is checked.
  test(`the Inbox drawer lets a row the reader hands on go once the hand-on lands, ${company}`, async ({
    browser,
  }, testInfo) => {
    const seed = await seedDrawerBands(targetRows);
    const context = await asUser(browser, "alice");
    const released = Promise.withResolvers<void>();
    try {
      const page = await context.newPage();
      const { before, control, row } = await focusDrawerTarget(page, seed);
      const arrived = Promise.withResolvers<void>();
      await page.route(`**/api/v1/asks/${seed.targetId}/asked-of`, async (route) => {
        expect(route.request().method()).toBe("PUT");
        expect(route.request().postDataJSON()).toEqual({ asked_of: "bob" });
        arrived.resolve();
        await released.promise;
        await route.fallback();
      });
      await drawerProofShot(page, testInfo, "focused-target-before-hand-on");
      await handTo(row.getByTestId(`ask-${seed.targetId}`), "bob");
      await arrived.promise;
      await page.mouse.move(0, 0);
      await expect(row).toHaveCount(1);
      await expect(control).toBeFocused();
      const held = await drawerReading(page, seed.targetId);
      console.log("drawer while hand-on is held", JSON.stringify(held));
      expect(
        Math.abs(held.drawerTop - before.drawerTop),
        "drawer scroll while hand-on is held"
      ).toBeLessThanOrEqual(1);
      released.resolve();
      await expect
        .poll(async () => (await getAsk(seed.targetId)).ask)
        .toMatchObject({ asked_of: "bob", waiting_on_person: "bob" });
      await expect(row).toHaveCount(0);
      const after = await drawerReading(page, seed.targetId);
      console.log("drawer after hand-on", JSON.stringify(after));
      expect(after.bands, "the target band after the reader's hand-on lands").toEqual(
        withoutDrawerRows(seed.bands, [seed.targetId])
      );
      expect(
        Math.abs(after.windowY - before.windowY),
        "window scroll after hand-on"
      ).toBeLessThanOrEqual(1);
      expect(
        Math.abs(after.drawerTop - before.drawerTop),
        "drawer scroll after hand-on"
      ).toBeLessThanOrEqual(1);
    } finally {
      released.resolve();
      await context.close();
    }
  });

  // SLOW(>=2s): seven or eight seeded asks, two remote ownership writes and screenshots before and during the focus hold.
  test(`the Inbox drawer keeps a row another session's write drops under the reader's focus until the focus leaves, ${company}`, async ({
    browser,
  }, testInfo) => {
    const seed = await seedDrawerBands(targetRows);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const { before, control, row, surface } = await focusDrawerTarget(page, seed);
      const signal = surface.locator(`li[data-inbox-row="${seed.signalId}"]`);
      await expect(signal).toHaveCount(1);
      await expect(control).toHaveAttribute("aria-expanded", "false");
      await drawerProofShot(page, testInfo, "focused-target-before-remote-write");
      expect(
        await patchIssue(seed.targetIssueKey, { assignee: "bob" }, { login: "bob" })
      ).toMatchObject({ assignee: "bob" });
      expect(
        await patchIssue(seed.signalIssueKey, { assignee: "bob" }, { login: "bob" })
      ).toMatchObject({ assignee: "bob" });
      await expect
        .poll(async () => (await getAsk(seed.targetId)).ask)
        .toMatchObject({ asked_of: null, state: "open", waiting_on_person: "bob" });
      await expect(signal).toHaveCount(0);
      const after = await drawerReading(page, seed.targetId);
      console.log("drawer after remote write while focused", JSON.stringify(after));
      await drawerProofShot(page, testInfo, "focused-target-after-remote-write-held");
      await expect(row).toHaveCount(1);
      await expect(control).toBeFocused();
      expect(after.bands, "the target's heading and rows stay drawn while focus holds it").toEqual(
        withoutDrawerRows(seed.bands, [seed.signalId])
      );
      expect(after.focusedRow).toBe(seed.targetId);
      expect(before.focusTop).not.toBeNull();
      expect(after.focusTop).not.toBeNull();
      const grewAboveFocus =
        Number(after.focusTop) -
        Number(after.targetTop) -
        (Number(before.focusTop) - Number(before.targetTop));
      expect(
        Math.abs(Number(after.focusTop) - Number(before.focusTop)),
        "focused control's top after the remote write"
      ).toBeLessThanOrEqual(1);
      expect(
        Math.abs(after.windowY - before.windowY),
        "window scroll after the remote write"
      ).toBeLessThanOrEqual(1);
      expect(
        Math.abs(after.drawerTop - before.drawerTop - grewAboveFocus),
        "drawer scroll after the remote write, beyond what the held card grew above the focus"
      ).toBeLessThanOrEqual(1);
      await expect(row.getByText("This item left your Inbox.", { exact: true })).toBeVisible();
      await surface.getByRole("button", { exact: true, name: "Close" }).focus();
      await expect(row).toHaveCount(0);
      const left = await drawerReading(page, seed.targetId);
      console.log("drawer after focus leaves", JSON.stringify(left));
      expect(left.bands, "the target band after focus leaves the removed row").toEqual(
        withoutDrawerRows(seed.bands, [seed.targetId, seed.signalId])
      );
    } finally {
      await context.close();
    }
  });
}

const HEAD_PARTS = [
  "[data-ask-head-issue]",
  "[data-ask-head-priority]",
  "[data-ask-head-status]",
  "[data-inbox-dismiss]",
  "[data-ask-more]",
  "[data-ask-kind]",
  "[data-ask-head-refusal]",
];

for (const width of [1440, 1024, 390]) {
  // SLOW(>=2s): an open question that waits on the reader with the reader's reply, a comment thread and an agent message seeded, each head read in the drawer, then the question snoozed.
  test(`at ${width} px the drawer's card of an open question that waits on the reader, who replied to it, draws its thread from the list with Snooze in its one head and not Assign to me, stands still while the page's reads land, and no other thread's card offers either${width < 1024 ? " @phone" : ""}`, async ({
    browser,
  }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Lease mirror" });
    await sql(`UPDATE issues SET assignee = 'alice' WHERE key = ${sqlLiteral(issue.key)}`);
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Yes" }, { label: "No" }], question: "Hand the lease back?" },
      asSession()
    );
    await createComment(issue.key, { ask_id: ask.id, body: "Is it measured?" }, { login: "alice" });
    await createComment(issue.key, { ask_id: ask.id, body: "Yes, 23 minutes." }, asSession());
    const other = await createIssue({ project: "CORE", title: "Replay budget" });
    const comment = await seedCommentThread(other.key, "How far back?", "One hour.");
    const message = await seedAgentThread({ body: "Ready?", replies: ["Ready."] });

    const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
    try {
      const page = await context.newPage();
      const traffic = watchTraffic(page);
      await page.goto("/agents");
      await expect(page.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();
      await openInboxDrawer(page);
      const card = (row: string) =>
        drawer(page).locator(`[data-inbox-row="${row}"] [data-inbox-thread-card]`);
      const question = drawer(page).locator(`article[data-ask-card="${ask.id}"]`);
      const head = question.locator("[data-ask-card-head]");
      const boxes = () =>
        head.evaluate((element, parts) => {
          const drawn: Record<string, number[]> = {};
          const card = element.closest("article")?.getBoundingClientRect();
          if (card === undefined) throw new Error("the head stands in no card");
          for (const part of parts) {
            const box = element.querySelector(part)?.getBoundingClientRect();
            if (box === undefined || box.width === 0) continue;
            drawn[part] = [Math.round(box.left - card.left), Math.round(box.top - card.top)];
          }
          drawn.head = [element.getBoundingClientRect().height];
          return drawn;
        }, HEAD_PARTS);
      const snooze = listTrigger(head, new RegExp(`^Snooze ${issue.key}\\b`));
      await expect(head).toHaveCount(1);
      await expect(snooze, "the question's Snooze, from the list's answer").toBeVisible();
      await expect(
        question.getByText("Yes, 23 minutes."),
        "the thread, from the list's answer"
      ).toBeVisible();
      await expect(
        question.getByRole("status", { name: "Opening the thread" }),
        "nothing to open: the list's answer carries the thread"
      ).toHaveCount(0);
      await question.locator("[data-ask-more]").focus();
      const before = await boxes();
      await expectLoadSettled(traffic);
      await nextFrames(page);

      const name = `Assign ${issue.key} to me`;
      await expect(snooze, "the question's Snooze").toBeVisible();
      await expect(
        head.getByRole("button", { exact: true, name }),
        "no Assign to me on the head's lines"
      ).toHaveCount(0);
      await expect(question.locator("[data-ask-more]"), "More keeps the focus").toBeFocused();
      const after = await boxes();
      expect(
        Object.fromEntries(Object.entries(after).filter(([part]) => part in before)),
        "what the head drew before the page's reads landed"
      ).toEqual(before);
      for (const [what, row] of [
        ["the comment thread", replyRowId(comment)],
        ["the agent message", agentRowId(message)],
      ] as const) {
        const its = card(row).locator("[data-ask-card-head]");
        await expect(its.locator("[data-inbox-dismiss]"), `${what}'s head`).toBeVisible();
        await expect(its.locator("[data-inbox-snooze]"), `${what} has no Snooze`).toHaveCount(0);
        await expect(its.locator("[data-inbox-assign]"), `${what} has no Assign`).toHaveCount(0);
      }

      await pickFromList(snooze, "Tomorrow");
      await expect
        .poll(
          async () =>
            (await getInbox({ login: "alice" })).find((row) => row.id === ask.id)?.snoozed_until
        )
        .toEqual(expect.any(String));
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): three open questions with the reader's reply seeded, one waiting on the reader, one on another person and one on nobody, each head read in the drawer, then the last one taken.
test("at 1440 px the drawer's card of an open question that waits on another person or on nobody offers no Snooze in its head or its More, and the one nobody has offers Assign to me in its More", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const seeded: Record<"mine" | "nobody" | "theirs", { askId: string; key: string }> = {
    mine: { askId: "", key: "" },
    nobody: { askId: "", key: "" },
    theirs: { askId: "", key: "" },
  };
  for (const [who, assignee] of [
    ["mine", "alice"],
    ["theirs", "bob"],
    ["nobody", ""],
  ] as const) {
    const issue = await createIssue({ project: "CORE", title: `Lease mirror ${who}` });
    await sql(
      `UPDATE issues SET assignee = ${sqlLiteral(assignee)} WHERE key = ${sqlLiteral(issue.key)}`
    );
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Yes" }, { label: "No" }], question: `Hand the ${who} lease back?` },
      asSession()
    );
    await createComment(issue.key, { ask_id: ask.id, body: "Is it measured?" }, { login: "alice" });
    await createComment(issue.key, { ask_id: ask.id, body: "Yes, 23 minutes." }, asSession());
    seeded[who] = { askId: ask.id, key: issue.key };
  }

  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    const traffic = watchTraffic(page);
    await page.goto("/agents");
    await expect(page.getByRole("heading", { exact: true, name: "Agents" })).toBeVisible();
    await openInboxDrawer(page);
    const card = (who: keyof typeof seeded) =>
      who === "mine"
        ? drawer(page).locator(`article[data-ask-card="${seeded.mine.askId}"]`)
        : drawer(page).locator(
            `[data-inbox-row="${replyRowId(seeded[who].askId)}"] [data-inbox-thread-card]`
          );
    const head = (who: keyof typeof seeded) => card(who).locator("[data-ask-card-head]");
    for (const who of ["mine", "theirs", "nobody"] as const) {
      await expect(card(who).getByRole("status", { name: "Opening the thread" })).toHaveCount(0);
    }
    await expect(
      listTrigger(head("mine"), new RegExp(`^Snooze ${seeded.mine.key}\\b`)),
      "the question that waits on the reader offers Snooze once the Inbox is read"
    ).toBeVisible();
    await expectLoadSettled(traffic);
    expect(
      traffic.gets.filter((path) => path.includes(seeded.mine.askId)),
      "the reads that name the question that waits on the reader: the list's answer is enough"
    ).toEqual([]);
    for (const who of ["theirs", "nobody"] as const) {
      await expect(
        head(who).locator("[data-inbox-snooze]"),
        `${who}: no Snooze in the head`
      ).toHaveCount(0);
      const more = card(who).locator("[data-ask-more]");
      await more.click();
      await expect(page.getByRole("menuitem").first(), `${who}: More is open`).toBeVisible();
      await expect(
        page.getByRole("menuitem", { name: /Snooze/ }),
        `${who}: no Snooze in More`
      ).toHaveCount(0);
      const assign = page.getByRole("menuitem", {
        exact: true,
        name: `Assign ${seeded[who].key} to me`,
      });
      if (who === "theirs") {
        await expect(assign, "another person's question offers no Assign to me").toHaveCount(0);
        await page.keyboard.press("Escape");
        await expect(page.getByRole("menuitem")).toHaveCount(0);
      } else {
        await assign.click();
        await expect.poll(async () => (await getIssue(seeded.nobody.key)).assignee).toBe("alice");
      }
    }
  } finally {
    await context.close();
  }
});
