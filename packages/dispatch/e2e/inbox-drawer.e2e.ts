/** @stack real answers an ask in the drawer */
import {
  createAsk,
  createIssue,
  createProject,
  getAsk,
  getIssue,
  patchIssue,
  setAgentStreamResponder,
} from "./api";
import { listOf, listTrigger, pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { handTo } from "./hand-on";
import { attachShot, drawer, openDrawerRow, seedAsk, session } from "./inbox-drawer";
import {
  detailRead,
  expectReadWhileHeld,
  holdIssuePatches,
  ISSUE_PAGE_PICKERS,
  inboxRead,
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
import { expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

/**
 * The Inbox as a drawer over any page (LEGION-547), in the row whose claim reaches the server:
 * a live conversation with a half-typed message under a drawer in which an ask is answered, the
 * answer read back from the server and the draft still there afterwards. Where the drawer opens
 * from, what it covers and the key that toggles it are in `inbox-drawer.stub.e2e.ts`.
 */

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
    // `i` is a page key, so it never fires from inside a text field.
    await composer.blur();

    await page.keyboard.press("i");
    await expect(drawer(page)).toBeVisible();
    // The drawer's rows are closed short rows with their mark checkboxes, and the one row a
    // press opens is the card (the design's Part 2, 9.1): the question's own row is opened
    // before its options are answered.
    await openDrawerRow(page, askId);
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
    // The conversation underneath was never unmounted: same route, same draft.
    await expect(page).toHaveURL(new RegExp(`/agents/${sessionID}/live$`));
    await expect(composer).toHaveValue("half a thought about the rollout");
  } finally {
    await context.close();
  }
});

// The rows where the Inbox drawer opens over an issue page: the row the
// drawer opens as its card carries a priority picker of its own (`InboxDrawer`, `pane={false}`),
// so the issue's priority has a second picker beside the page's own, and the drawer lists the
// reader's own rows, so an assignee picked on the page decides whether the issue's row is listed
// there. The drawer opens through the control the issue page draws for it (`openInboxDrawer`)
// and its row through a press on the row itself (`openDrawerRow`), and it is modal: the
// page under it is not pressed while it is open. Each save is held by Playwright's route control
// at least `PICK_HOLD_MS` (`holdIssuePatches`), what the server received is read from the
// issue's own events (`storedValues`), and the value stored from a fresh read once every save
// has ended.

/** A project, and an issue of it at P3 that `assignee` holds, with a question open on it that
 *  has no explicit recipient (`seedAsk`), so it has a row in the Inbox of whoever holds the issue. */
async function issueWithQuestion(assignee: string): Promise<{ askId: string; key: string }> {
  const { askId, issueKey } = await seedAsk("Ship it behind a flag?");
  await patchIssue(issueKey, { assignee, priority: 3 });
  return { askId, key: issueKey };
}

// SLOW(>=2s): two saves each held three seconds, with the drawer opened over the issue page.
test("picker keeps the newest pick: a pick in the Inbox drawer's row after two in the issue page's own picker is the one the server stores last", async ({
  browser,
}) => {
  const { askId, key } = await issueWithQuestion("alice");
  const seq = await lastEventSeq(key);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const held = await holdIssuePatches(page, key);
    const headerPicker = pagePicker(page, `Priority of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(headerPicker).toHaveAccessibleName(`Priority of ${key} P3`);

    await pickFromList(headerPicker, "P1");
    await expect.poll(() => held.sent.length).toBe(1);
    // P1 is out, held: P2 waits its turn in the store's line, and P0, made in the other picker
    // of the same field, takes it out.
    await pickFromList(headerPicker, "P2");
    await expect(headerPicker).toHaveAccessibleName(`Priority of ${key} P2`);
    await openInboxDrawer(page);
    // The pickers stand in the row's card, which one press opens (the design's Part 2, 9.1).
    await openDrawerRow(page, askId);
    const rowPicker = listTrigger(drawer(page), `Priority of ${key}`);
    await expect(rowPicker).toHaveAccessibleName(`Priority of ${key} P2`);
    await pickFromList(rowPicker, "P0");
    await expect(rowPicker).toHaveAccessibleName(`Priority of ${key} P0`);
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
    await expect(headerPicker).toHaveAccessibleName(`Priority of ${key} P0`);
  } finally {
    await context.close();
  }
});

// The assignee, picked on the issue page: the signed-in reader, alice, picked from another person,
// bob, on an issue whose ask has no explicit recipient, so the issue's row enters her Inbox drawer at the
// pick and the person it waits on follows the assignee (`useIssueAssignee`). The row stays in the
// drawer from its first paint until every save ends - an answer that took it out would be the
// older value - while a rename of the issue, made with the drawer open and the save held, has the
// issue and the Inbox read again.
// SLOW(>=2s): a save held three seconds while the issue and the Inbox are read again.
test("picker keeps a pick on screen: the assignee on the issue page and on its Inbox row, over reads that answer while its save is out", async ({
  browser,
}) => {
  const { askId, key } = await issueWithQuestion("bob");
  const renamed = "Picked under a held save, renamed while it is out";
  const inDrawer = '[role="dialog"][aria-label="Inbox"]';
  // The ask has no explicit recipient: it waits on bob, the issue's assignee.
  expect((await getAsk(askId)).ask).toMatchObject({ asked_of: null, waiting_on_person: "bob" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The page's own picker, wherever today's page draws it: this part gives today's page the
    // sidebar, which holds the assignee and stands outside `main`
    // where the width folds it under the header, so the reading is `ISSUE_PAGE_PICKERS` - the
    // same place `pagePicker` below makes the pick in.
    const shownOnPage = await watchShown(page, `Assignee of ${key}`, ISSUE_PAGE_PICKERS);
    // The drawer lists the reader's own rows: the issue's row is listed, and draws its priority
    // picker, while the issue's question waits on her - while she is its assignee. Its card names
    // whose turn it is only where the turn is not the reader's own: a question
    // that waits on bob says "Waiting on bob", and one that waits on alice, read by alice, names
    // no turn at all.
    const listedInDrawer = await watchShown(page, `Priority of ${key}`, inDrawer);
    const cardInDrawer = await watchText(page, `${inDrawer} [data-testid="ask-${askId}"]`);
    const held = await holdIssuePatches(page, key);
    const detailReads = logReads(page, detailRead(key));
    const inboxReads = logReads(page, inboxRead);
    const picker = pagePicker(page, `Assignee of ${key}`);
    await page.goto(`/issues/${key}`);
    await expect(picker).toHaveAccessibleName(`Assignee of ${key} bob`);

    // Its people are read once the reader reaches for the control.
    await picker.focus();
    await picker.click();
    await listOf(picker).getByRole("option", { exact: true, name: "alice" }).click();
    await expect.poll(() => shownOnPage.values.at(-1)).toBe("alice");
    const fromPick = shownOnPage.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    await openInboxDrawer(page);
    await openDrawerRow(page, askId);
    await expect(listTrigger(drawer(page), `Priority of ${key}`)).toBeVisible();
    // A rename of the issue, straight to the server, with the issue's row painted in the drawer
    // and the save held: its live event has the page read the issue and its Inbox rows again, and
    // each answer, carrying bob, lands while the save is held.
    const renamedAt = Date.now();
    await patchIssue(key, { title: renamed });
    await expect
      .poll(() => [detailReads, inboxReads].every((reads) => readAnsweredSince(reads, renamedAt)))
      .toBe(true);
    await expect(listTrigger(drawer(page), `Priority of ${key}`)).toBeVisible();
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(detailReads, held, renamedAt);
    expectReadWhileHeld(inboxReads, held, renamedAt);

    expect(
      shownOnPage.values.slice(fromPick),
      "every assignee the page showed from the pick on"
    ).toEqual(["alice"]);
    // From the first paint of the issue's row in the drawer on, the row is listed - `(none)` is
    // the row gone - and its question waits on alice alone: its card never says it waits on bob.
    const fromListed = listedInDrawer.values.findIndex((value) => value !== "(none)");
    expect(
      listedInDrawer.values.slice(fromListed),
      `the drawer's row of the issue, from its first paint: ${JSON.stringify(listedInDrawer.values)}`
    ).toEqual(["P3"]);
    const fromDrawn = cardInDrawer.values.findIndex((value) => value !== "(none)");
    expect(fromDrawn, "the drawer drew the card of the issue's question").toBeGreaterThanOrEqual(0);
    expect(
      cardInDrawer.values.slice(fromDrawn).filter((text) => text.includes("Waiting on bob")),
      "each text of the drawer's card, from its first paint, that said the question waits on bob"
    ).toEqual([]);
    expect(await getIssue(key)).toMatchObject({ assignee: "alice", title: renamed });
    expect((await getAsk(askId)).ask).toMatchObject({ asked_of: null, waiting_on_person: "alice" });
    await expect(picker).toHaveAccessibleName(`Assignee of ${key} alice`);
    await expect(listTrigger(drawer(page), `Priority of ${key}`)).toBeVisible();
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

/** Three priority bands, with enough cards above and below the target to scroll either way. */
async function seedDrawerBands(targetRows: 1 | 2): Promise<DrawerBandSeed> {
  await createProject({ key: "CORE", name: "Core" });
  const bands: DrawerBand[] = [];
  const issueKeys = new Map<string, string>();
  for (const [priority, titles] of [
    [0, ["Anchor", "Bridge", "Cedar"]],
    [1, targetRows === 1 ? ["Willow"] : ["Garnet", "Willow"]],
    // The drawer draws every row but the open one as a 56 px short row, so the band under the
    // target holds enough of them for the drawer to keep its scroll offset once the target's
    // open card leaves; with three, the list fits the drawer and the offset can only fall to 0.
    [
      2,
      [
        "Fjord",
        "Glass",
        "Harbor",
        "Inlet",
        "Juniper",
        "Kestrel",
        "Lantern",
        "Meadow",
        "Nimbus",
        "Orchard",
        "Pebble",
        "Quarry",
      ],
    ],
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

/** Reads headings and their rows together, after the browser has applied scroll compensation. */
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

/** Expected headings count only the rows still drawn; an empty band has no heading. */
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
  await openDrawerRow(page, seed.targetId);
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

/**
 * Focus on a card's More actions control, whose menu holds Hand this question to…, holds a
 * remotely removed row in its original priority band until focus leaves, but not after the
 * reader's own hand-on lands. Both rules hold with one or two rows in that band.
 */
for (const targetRows of [1, 2] as const) {
  const company = targetRows === 1 ? "alone in its band" : "though a second row shares its band";

  // SLOW(>=2s): sixteen or seventeen seeded asks, a focused-card screenshot and a hand-on held until focus is checked.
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

  // SLOW(>=2s): sixteen or seventeen seeded asks, two remote ownership writes and screenshots before and during the focus hold.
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
      // The signal's removal paints a read made after both ownership writes.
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
      // The held row is drawn as the Inbox now holds it, so its card gains a line above the
      // focused control naming whom the question waits on. The drawer keeps that control where
      // it was and takes up the line with its scroll offset alone; the window does not move.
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
