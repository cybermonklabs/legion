import type { Issue } from "../web/src/api/types";
import { WAY_OUT_LABELS } from "../web/src/features/issue/parent-status/ParentStatusDialog";
import { statusText } from "../web/src/features/project/board-model";
import { placeNotKeptMessage, type UnplannedWhy } from "../web/src/features/project/board-place";
import { STOPPED_WRITE_WORDS } from "../web/src/features/writes/write-words";
import { changeIssueStatus, createIssue, createProject, getIssue, patchIssue } from "./api";
import { mouseDrag } from "./board-drag";
import { listTrigger, pickFromList } from "./filters";
import { keptWrites, pendingWrites, watchWrites } from "./keyed-writes";
import { isLiveSocketUrl } from "./live-socket-watch";
import { goOffline, stopOfflineWrite } from "./offline-writes";
import {
  boardDropLeftOut,
  choiceLabel,
  dropIntoBacklogLeftOut,
  entryLine,
  expectQuestion,
  holdChosenChange,
  isStatusChange,
  laneDropLeftOut,
  leaveBoardForInbox,
  madeChanges,
  openBoard,
  placeBodies,
  question,
  seedLoneCard,
  seedTree,
  sorted,
  standing,
} from "./parent-status";
import { holdIssuePatches, listRead, logReads, readAnsweredSince, stopTrying } from "./pick-writes";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser, signIn } from "./users";

// R24 (INFRA-4731, k40): a status write that Dispatch's rule would refuse asks first, on the issue
// page, on the board and on the issues table. The e2e server keeps DISPATCH_PARENT_STATUS_RULE off
// (run-server.sh), which is the case D8 makes the page ask in: the dry run answers as the rule is
// on whatever the setting, so every write below would land unasked if the page did not ask.
// SLOW(>=2s): sixteen seeded issues, two issue pages, the board with two whole-card drags and the
// issues table, and nine questions, each with the page's dry runs and the row's own.
test("parent-status-choice: a parent's move asks which way its open issues go", async ({
  browser,
}) => {
  // One worker of an issue pod ran this row in 33 s, over half the suite's 60 s row budget, which
  // is sized for rows a fraction of its length.
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const first = await seedTree("First");
  const second = await seedTree("Second");
  const third = await seedTree("Third");
  const shelved = await createIssue({ project: "CORE", title: "Parent on the backlog" });
  const child = await createIssue({
    parent: shelved.key,
    project: "CORE",
    title: "Child on the backlog",
  });
  const loose = await createIssue({ project: "CORE", title: "Work under no epic" });
  const epic = await createIssue({
    labels: ["epic"],
    project: "CORE",
    title: "Epic on the backlog",
  });
  await Promise.all([
    patchIssue(shelved.key, { status: "backlog" }),
    patchIssue(child.key, { status: "backlog" }),
    patchIssue(loose.key, { status: "in_progress" }),
    patchIssue(epic.key, { status: "backlog" }),
  ]);
  const seeded = await standing();
  // The seed is what each question below is about, read back from Dispatch.
  expect(seeded).toEqual({
    ...first.seeded,
    ...second.seeded,
    ...third.seeded,
    [shelved.key]: { parent: null, status: "backlog" },
    [child.key]: { parent: shelved.key, status: "backlog" },
    [loose.key]: { parent: null, status: "in_progress" },
    [epic.key]: { parent: null, status: "backlog" },
  });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });

    // P1's issue page: Close asks which way P1's open children go, and lists what each choice
    // changes as the API's dry run of that choice answers it.
    const p1 = first.parent.key;
    const p1Posts = watchWrites(page, "POST", `/api/v1/issues/${p1}/status-change`, isStatusChange);
    const p1Patches = watchWrites(page, "PATCH", `/api/v1/issues/${p1}`);
    await page.goto(`/issues/${p1}`);
    await expect(page.getByRole("heading", { level: 1, name: first.parent.title })).toBeVisible();
    const closeButton = page.getByRole("button", { name: "Close issue", exact: true });
    const statusSelect = page.getByRole("combobox", { name: "Status", exact: true });
    const openChildren = [
      { key: first.working.key, relation: "child" },
      { key: first.waiting.key, relation: "child" },
    ] as const;
    await closeButton.click();
    const closing = question(page, p1, "done");
    const choices = await expectQuestion(closing, p1, "done", openChildren, [
      "include_children",
      "unlink_children",
    ]);
    // What the lists are held to: every open issue under P1, both levels, closed with it; or P1's
    // two open children unlinked, each keeping its status.
    expect(sorted((choices.include_children ?? []).map(entryLine))).toEqual(
      sorted([
        entryLine({ key: p1, parent: null, status: "done" }),
        entryLine({ key: first.working.key, parent: p1, status: "done" }),
        entryLine({ key: first.grandchild.key, parent: first.working.key, status: "done" }),
        entryLine({ key: first.waiting.key, parent: p1, status: "done" }),
      ])
    );
    expect(sorted((choices.unlink_children ?? []).map(entryLine))).toEqual(
      sorted([
        entryLine({ key: p1, parent: null, status: "done" }),
        entryLine({ key: first.working.key, parent: null, status: "todo" }),
        entryLine({ key: first.waiting.key, parent: null, status: "backlog" }),
      ])
    );

    // Cancel writes nothing.
    await closing.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(closing).toBeHidden();
    expect(madeChanges(p1Posts)).toEqual([]);
    expect(p1Patches).toEqual([]);
    expect(await standing()).toEqual(seeded);

    // Nor does Keep as it is.
    await closeButton.click();
    await expect(closing.getByRole("list", { name: "Choices" }).getByRole("button")).toHaveText([
      choiceLabel.include_children,
      choiceLabel.unlink_children,
    ]);
    await closing.getByRole("button", { name: "Keep as it is", exact: true }).click();
    await expect(closing).toBeHidden();
    expect(madeChanges(p1Posts)).toEqual([]);
    expect(p1Patches).toEqual([]);
    expect(await standing()).toEqual(seeded);

    // To the backlog, the child in work stops P1; Move them with it takes every open issue under
    // P1 to the backlog.
    await statusSelect.selectOption("backlog");
    const shelving = question(page, p1, "backlog");
    await expectQuestion(
      shelving,
      p1,
      "backlog",
      [{ key: first.working.key, relation: "child" }],
      ["include_children", "unlink_children"]
    );
    await shelving.getByRole("button", { name: choiceLabel.include_children }).click();
    await expect(shelving).toBeHidden();
    await expect
      .poll(() => standing(Object.keys(first.seeded)))
      .toEqual({
        [p1]: { parent: null, status: "backlog" },
        [first.working.key]: { parent: p1, status: "backlog" },
        [first.grandchild.key]: { parent: first.working.key, status: "backlog" },
        [first.waiting.key]: { parent: p1, status: "backlog" },
      });

    // Then to done, Unlink them leaves P1's open children roots and P1 done.
    await expect(statusSelect).toHaveValue("backlog");
    await closeButton.click();
    await expectQuestion(closing, p1, "done", openChildren, [
      "include_children",
      "unlink_children",
    ]);
    await closing.getByRole("button", { name: choiceLabel.unlink_children }).click();
    await expect(closing).toBeHidden();
    await expect
      .poll(() => standing(Object.keys(first.seeded)))
      .toEqual({
        [p1]: { parent: null, status: "done" },
        [first.working.key]: { parent: null, status: "backlog" },
        [first.grandchild.key]: { parent: first.working.key, status: "backlog" },
        [first.waiting.key]: { parent: null, status: "backlog" },
      });

    // The project board: P2's card dragged to Done asks the same, and Move them with it closes
    // every open issue under P2.
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board", exact: true }).click();
    const inProgress = page.getByRole("region", { name: "In progress", exact: true });
    const p2 = second.parent.key;
    const p2Card = inProgress.getByRole("article", { name: `${p2} ${second.parent.title}` });
    await mouseDrag(page, p2Card, page.getByRole("region", { name: "Done (collapsed)" }));
    const p2Closing = question(page, p2, "done");
    await expectQuestion(
      p2Closing,
      p2,
      "done",
      [
        { key: second.working.key, relation: "child" },
        { key: second.waiting.key, relation: "child" },
      ],
      ["include_children", "unlink_children"]
    );
    await p2Closing.getByRole("button", { name: choiceLabel.include_children }).click();
    await expect(p2Closing).toBeHidden();
    await expect
      .poll(() => standing(Object.keys(second.seeded)))
      .toEqual({
        [p2]: { parent: null, status: "done" },
        [second.working.key]: { parent: p2, status: "done" },
        [second.grandchild.key]: { parent: second.working.key, status: "done" },
        [second.waiting.key]: { parent: p2, status: "done" },
      });
    await expect(p2Card).toHaveCount(0);

    // P3's card dragged to Backlog, and Unlink them: P3's open children are roots.
    const p3 = third.parent.key;
    await mouseDrag(
      page,
      inProgress.getByRole("article", { name: `${p3} ${third.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    const p3Shelving = question(page, p3, "backlog");
    await expectQuestion(
      p3Shelving,
      p3,
      "backlog",
      [{ key: third.working.key, relation: "child" }],
      ["include_children", "unlink_children"]
    );
    await p3Shelving.getByRole("button", { name: choiceLabel.unlink_children }).click();
    await expect(p3Shelving).toBeHidden();
    await expect
      .poll(() => standing(Object.keys(third.seeded)))
      .toEqual({
        [p3]: { parent: null, status: "backlog" },
        [third.working.key]: { parent: null, status: "todo" },
        [third.grandchild.key]: { parent: third.working.key, status: "in_progress" },
        [third.waiting.key]: { parent: null, status: "backlog" },
      });

    // The issue page of `child`: `child` into work under `shelved`, on the backlog, asks whether
    // `shelved` moves into work too, and lists `shelved`.
    await page.goto(`/issues/${child.key}`);
    await expect(page.getByRole("heading", { level: 1, name: child.title })).toBeVisible();
    await statusSelect.selectOption("in_progress");
    const starting = question(page, child.key, "in_progress");
    const upward = await expectQuestion(
      starting,
      child.key,
      "in_progress",
      [{ key: shelved.key, relation: "parent" }],
      ["include_parent"]
    );
    expect(sorted((upward.include_parent ?? []).map(entryLine))).toEqual(
      sorted([
        entryLine({ key: shelved.key, parent: null, status: "in_progress" }),
        entryLine({ key: child.key, parent: shelved.key, status: "in_progress" }),
      ])
    );
    await starting.getByRole("button", { name: choiceLabel.include_parent }).click();
    await expect(starting).toBeHidden();
    await expect
      .poll(() => standing([shelved.key, child.key]))
      .toEqual({
        [shelved.key]: { parent: null, status: "in_progress" },
        [child.key]: { parent: shelved.key, status: "in_progress" },
      });

    // The project's issues table: Move to epic of `loose`, in work, to `epic`, on the backlog,
    // asks whether `epic` moves into work too and lists that change as the dry run answers it.
    const epicPosts = watchWrites(
      page,
      "POST",
      `/api/v1/issues/${epic.key}/status-change`,
      isStatusChange
    );
    const loosePatches = watchWrites(page, "PATCH", `/api/v1/issues/${loose.key}`);
    await page.goto("/projects/CORE/issues");
    // The board above left Board as alice's view of the project; the issues table is its List.
    await page.getByRole("button", { name: "List", exact: true }).click();
    const looseSelect = page.getByRole("checkbox", { name: `Select ${loose.key}`, exact: true });
    // The selection bar's Move to epic is the shared single pick, which names each epic by its
    // title (INFRA-3135's R3).
    const epicPick = listTrigger(page, "Move to epic");
    const moveButton = page.getByRole("button", { name: "Move", exact: true });
    await looseSelect.check();
    await pickFromList(epicPick, epic.title);
    await moveButton.click();
    const intoWork = page.getByRole("dialog", { name: `Move ${epic.key} into work too?` });
    const intoWorkChanges = intoWork.getByRole("list", { name: "Changes" }).getByRole("listitem");
    const dryRun = await changeIssueStatus(epic.key, {
      dry_run: true,
      include_parent: true,
      status: "in_progress",
    });
    const changed = dryRun.changed ?? [];
    expect(changed.map(entryLine)).toEqual([
      entryLine({ key: epic.key, parent: null, status: "in_progress" }),
    ]);
    // The one change is the epic's own, so its line names the epic's title, which the seed holds.
    const changeLines = [`${epic.key} “${epic.title}” moves to ${statusText("in_progress")}`];
    await expect(intoWorkChanges).toHaveText(changeLines);

    // Cancel writes nothing.
    await intoWork.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(intoWork).toBeHidden();
    expect(madeChanges(epicPosts)).toEqual([]);
    expect(loosePatches).toEqual([]);
    expect(await standing([loose.key, epic.key])).toEqual({
      [loose.key]: { parent: null, status: "in_progress" },
      [epic.key]: { parent: null, status: "backlog" },
    });

    // Again, and confirmed: `epic` is in progress with `loose` under it.
    await expect(looseSelect).toBeChecked();
    await pickFromList(epicPick, epic.title);
    await moveButton.click();
    await expect(intoWorkChanges).toHaveText(changeLines);
    await intoWork.getByRole("button", { name: "Move into work too", exact: true }).click();
    await expect(intoWork).toBeHidden();
    await expect
      .poll(() => standing([loose.key, epic.key]))
      .toEqual({
        [loose.key]: { parent: epic.key, status: "in_progress" },
        [epic.key]: { parent: null, status: "in_progress" },
      });
  } finally {
    await context.close();
  }
});

// A choice confirmed while the browser cannot send keeps trying under its key, and at the send
// deadline (`SEND_DEADLINE_MS`) the shell's Pending changes offers Stop trying for it, behind
// the question, as it does for a decline behind the Decline dialog. The question never keeps
// the reader from it: Escape closes the question while the change is out, and once the reader
// stops the change at the shell the page says, outside any dialog and in the question's words,
// that the stopped change may have been made. A question that cannot be closed while its
// change is out fails the Escape assertion, "the question stays open while the change is out":
// it stands over the Stop trying it hides.
test("parent-status-choice: a choice that keeps trying offline lets the question close, and the stopped change is still shown", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Offline");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    await page.clock.install();
    await page.goto(`/issues/${parent}`);
    await expect(page.getByRole("heading", { level: 1, name: tree.parent.title })).toBeVisible();
    await page.getByRole("button", { name: "Close issue", exact: true }).click();
    const closing = question(page, parent, "done");
    await expect(
      closing.getByRole("button", { name: choiceLabel.include_children, exact: true })
    ).toBeEnabled();
    await stopOfflineWrite(page, {
      busy: "Saving…",
      closes: "the question stays open while the change is out",
      dialog: closing,
      press: choiceLabel.include_children,
      stop: stopTrying(page, `${parent} set to ${statusText("done")}`),
      // The reader stopped the change at the shell, and the page says, outside any dialog, that
      // the stopped change may have been made.
      stopped: () =>
        expect(
          page.getByRole("alert").filter({
            hasText: `${STOPPED_WRITE_WORDS.before}this status change${STOPPED_WRITE_WORDS.between}`,
          })
        ).toBeVisible(),
    });
    // Dispatch never had the change.
    expect(await standing(Object.keys(tree.seeded))).toEqual(tree.seeded);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds a tree and a P0 anchor, loads the board with its lanes, drags a card between
// them, and waits for the held change to land.
// The question closes while a chosen change is out, and the change goes on. A board move through
// the question is that change and then the card's place, a PATCH of its `rank` and, for a drop
// into another lane, its `priority`, sent once the change lands (`placeAfterChange`,
// board-moves.ts). Here the reader drags a parent's card from the No priority lane into the P0
// lane's Backlog, chooses Move them with it, and presses Escape while that change is held at the
// route; then the change lands. Left open, the same question places the card in the P0 lane once
// the change lands. The priority assertion fails where the board places a card only for a change
// that lands with its question open: no PATCH follows the landing and the drop's lane is lost.
test("parent-status-choice: a lane drop whose question closed while its chosen change was out still takes the lane's priority once the change lands", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { change, p0Backlog, tree } = await laneDropLeftOut(page, "Lane");
    const parent = tree.parent.key;

    // The change the closed question left out lands.
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");

    // The card takes the lane it was dropped in, as it does from the question left open.
    await expect
      .poll(async () => (await getIssue(parent)).priority, {
        message: "the drop's lane was never written once the change landed",
        timeout: 10_000,
      })
      .toBe(0);
    await expect(
      p0Backlog.getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds a tree and a P0 anchor, loads the board with its lanes, drags a card between
// them, and waits out a two-second window with no PATCH of the card for the late place.
// Once a lane drop's question has closed with its chosen change out, the card is drawn where it
// stood, and the reader can write it again before that change lands. Here the reader sets the
// card's priority to P2 with the card's own control; that write waits on the issue's line behind
// the change. Then the change lands, and the card's late place (`placeOnceChanged`,
// board-moves.ts) must not put back the dropped lane's priority over the P2 the reader set after
// the drop. The priority assertion fails where the late place yields only to a newer board move
// of the card (`boardMovesOf(client).isNewest`, features/project/card-moves.ts): its PATCH of
// `priority: 0` goes after the reader's `priority: 2`, and the issue ends at P0 with nothing
// said.
test("parent-status-choice: a priority set on the card while its closed question's change is out is kept once the change lands", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { card, change, quiet, tree } = await laneDropLeftOut(page, "Picked");
    const parent = tree.parent.key;

    // The reader sets the card's priority after the drop, while the change is still out.
    await card.getByLabel(`Priority of ${parent}`).selectOption("2");
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect.poll(async () => (await getIssue(parent)).priority).toBe(2);

    // The card's late place goes within a moment of the landing: a quiet window of two seconds
    // with no PATCH of the card out covers it, and the reader's P2 stands after it.
    await quiet();
    expect(
      (await getIssue(parent)).priority,
      "the drop's late place wrote its lane over the priority the reader set after it"
    ).toBe(2);
  } finally {
    await context.close();
  }
});

// A card the board knows no parent or open child of moves with no dry run of the rule's
// (`cardHasParentOrOpenChild`), and Dispatch's rule can refuse its PATCH all the same
// (`409 PARENT_STATUS_CONFLICT`): here a child in work is linked under the card once the board has
// read its list, with the live socket cut so the board does not learn of it. The e2e server keeps
// the rule off, so the row answers the PATCH as the rule judges it: with Dispatch's own answer to
// the dry run of that very move, which Dispatch answers as the rule is on whatever the setting,
// and the browser goes offline before that answer reaches the page. The read of the board's list
// the refusal starts is then one the browser cannot send, and the question opens all the same.
// The question assertion fails where `commit` waits for that read before it asks
// (`board-moves.ts`): a read the browser starts offline does not answer while it is.
test("parent-status-choice: a board card whose PATCH the rule refuses while the list read cannot be sent asks at once", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const lone = await createIssue({ project: "CORE", title: "Lone card" });
  await patchIssue(lone.key, { status: "todo" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    // Without its live updates the board does not learn of the child linked below.
    await page.routeWebSocket(isLiveSocketUrl, (route) =>
      route.close({ code: 1011, reason: "test network drop" })
    );
    const checks = watchWrites(page, "POST", `/api/v1/issues/${lone.key}/status-change`);
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board", exact: true }).click();
    const card = page
      .getByRole("region", { name: "Todo", exact: true })
      .getByRole("article", { name: `${lone.key} ${lone.title}` });
    await expect(card).toBeVisible();
    const child = await createIssue({ parent: lone.key, project: "CORE", title: "Child in work" });
    await patchIssue(child.key, { status: "in_progress" });

    let patches = 0;
    let checkedFirst = 0;
    await page.route(`**/api/v1/issues/${lone.key}`, async (route) => {
      const request = route.request();
      if (request.method() !== "PATCH") return route.fallback();
      patches += 1;
      checkedFirst = checks.length;
      const { status } = request.postDataJSON() as { status?: string };
      const verdict = await route.fetch({
        method: "POST",
        postData: JSON.stringify({ dry_run: true, status }),
        url: new URL(`/api/v1/issues/${lone.key}/status-change`, request.url()).toString(),
      });
      await goOffline(page);
      await route.fulfill({ response: verdict });
    });
    const closing = question(page, lone.key, "done");
    try {
      await mouseDrag(page, card, page.getByRole("region", { name: "Done (collapsed)" }));
      await expect(
        closing,
        "the question waits for a list read the browser cannot send"
      ).toBeVisible();
      expect(patches).toBe(1);
      expect(checkedFirst, "the board knew of the child and checked first").toBe(0);
      const named = await getIssue(child.key);
      await expect(
        closing.getByRole("list", { name: "Issues that stop this change" }).getByRole("listitem")
      ).toHaveText([`${named.key} ${named.title} (child, ${statusText(named.status)})`]);

      await closing.getByRole("button", { name: "Keep as it is", exact: true }).click();
      await expect(closing).toHaveCount(0);
    } finally {
      await context.setOffline(false);
    }
    // Nothing was written: the card and its child stand as they were seeded.
    expect(await standing([lone.key, child.key])).toEqual({
      [lone.key]: { parent: null, status: "todo" },
      [child.key]: { parent: lone.key, status: "in_progress" },
    });
  } finally {
    await context.close();
  }
});

// While a chosen change is out, closing the question leaves that change going, so the question
// offers one Close in place of Keep as it is and Cancel, as the Decline dialog does, and Close
// closes it with the change still out. The assertion on Close fails where the question still
// offers Keep as it is and Cancel while the change is out.
// SLOW(>=2s): a seeded tree of four issues, the question's dry runs, and the held change's landing.
test("parent-status-choice: while a chosen change is out, the question offers Close in place of Keep as it is and Cancel, and the change lands once it closes", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Closing");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await page.goto(`/issues/${parent}`);
    await expect(page.getByRole("heading", { level: 1, name: tree.parent.title })).toBeVisible();
    await page.getByRole("button", { name: "Close issue", exact: true }).click();
    const closing = question(page, parent, "done");
    const wayOut = (name: string) => closing.getByRole("button", { exact: true, name });
    // Before a choice, the question offers Keep as it is and Cancel, and no Close.
    await expect(wayOut(WAY_OUT_LABELS.keep)).toBeVisible();
    await expect(wayOut(WAY_OUT_LABELS.cancel)).toBeVisible();
    await expect(wayOut(WAY_OUT_LABELS.close)).toHaveCount(0);

    await closing.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
    await expect(closing.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
    await expect(
      wayOut(WAY_OUT_LABELS.close),
      "the question offers no Close while the chosen change is out"
    ).toBeVisible();
    await expect(wayOut(WAY_OUT_LABELS.keep)).toHaveCount(0);
    await expect(wayOut(WAY_OUT_LABELS.cancel)).toHaveCount(0);

    await wayOut(WAY_OUT_LABELS.close).click();
    await expect(closing).toHaveCount(0);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("done");
  } finally {
    await context.close();
  }
});

// The board says why a move did not land on a line of its own, which only the reader's next press
// clears. A chosen change refused after its question closed is said there alone: the board is
// drawn, so the write store keeps no row of it for Pending changes. Here the reader closes the
// question with the change out, then moves another card, whose PATCH is held; the change is
// refused, and then that PATCH lands. The assertion on the board's line after that landing fails
// where the landing of a move clears the line whatever came after its press.
// SLOW(>=2s): the other card's PATCH is held at the route for at least three seconds.
test("parent-status-choice: a chosen change refused after its question closed is still said on the board once another card's move, pressed before the refusal, lands", async ({
  browser,
}) => {
  const refusal = "The status change was refused.";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { change, lone, watched } = await boardDropLeftOut(page, "Refused", async (seed) => {
      const loneSaves = await holdIssuePatches(page, seed.lone.key);
      const listReads = logReads(page, listRead("project", "CORE"));
      return { listReads, loneSaves };
    });
    const { listReads, loneSaves } = watched;
    const inProgress = page.getByRole("region", { name: "In progress", exact: true });

    // The reader moves the lone card into In progress, and its PATCH is held at the route.
    await mouseDrag(
      page,
      page
        .getByRole("region", { name: "Todo", exact: true })
        .getByRole("article", { name: `${lone.key} ${lone.title}` }),
      inProgress
    );
    await expect.poll(() => loneSaves.holding()).toBe(1);

    // The parent's change is refused after that press, and the board says so.
    change.refuse(refusal);
    const line = page.getByRole("region", { name: "Project board" }).getByRole("alert");
    await expect(line).toHaveText(refusal);

    // The lone card's move lands, and a read of the list made after it has answered: every read
    // of the board's list waits for its moves.
    loneSaves.release();
    await expect
      .poll(
        () => {
          const passed = loneSaves.sent[0]?.endedAt;
          return passed !== undefined && readAnsweredSince(listReads, passed);
        },
        { timeout: 15_000 }
      )
      .toBe(true);
    await expect(
      line,
      "the landing of a move pressed before the refusal took the refusal off the board"
    ).toHaveText(refusal);
  } finally {
    await context.close();
  }
});

// Once the reader has left the board, nothing of it is drawn to say why a move did not land, so a
// chosen change refused then is the shell's Pending changes' to keep. Here the reader closes the
// question while the change is held at the route and goes to the Inbox, and the change is refused
// with no board left. The assertion on Pending changes fails where a chosen change's refusal is
// its surface's whether or not that surface is drawn: nobody is left to show it, and the store
// lets the write go with nothing said of what became of it.
// SLOW(>=2s): a seeded tree of four issues on the board's lanes, a whole-card drag, the
// question's dry runs, and a page change with the chosen change held at the route.
test("parent-status-choice: a chosen change refused after its question closed and the reader left the board is said in the shell's Pending changes", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { change, tree } = await laneDropLeftOut(page, "Gone");
    const label = `${tree.parent.key} set to ${statusText("backlog")}`;

    // The reader leaves the board for the Inbox while the chosen change is still held at the
    // route, so no board is drawn when it is answered.
    await leaveBoardForInbox(page);

    // Dispatch refuses the change, and the shell's Pending changes holds it in Dispatch's words,
    // with Retry and Discard.
    const refusal = "The status change was refused.";
    change.refuse(refusal);
    const line = pendingWrites(page).getByRole("listitem").filter({ hasText: label });
    await expect(
      line,
      "the shell's Pending changes says nothing of the change refused once the board had gone"
    ).toContainText(`Not saved: ${label} — ${refusal}`);
    await expect(line.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(line.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
  } finally {
    await context.close();
  }
});

// A place whose press could record no standing - the parent's card dragged again while its first
// drop's chosen change is still out, which a write live on the issue's line holds - is refused
// before anything of it goes out, on every attempt. Once the board has gone, the shell's Pending
// changes holds that refusal: with Discard, and with no Retry, since a Retry would make the same
// attempt and be refused the same way, and in words that say what the reader can do instead. Here
// the reader drops the parent's card into P0 / Backlog and closes its question while the chosen
// change is held; drags the card again, into No priority / Todo, a move the rule allows, whose
// status waits on the issue's line behind that change; leaves the board; and the held change is
// let through, so that second move's status lands and its place is refused with no board drawn.
// The Retry assertion fails where such a place offers a Retry that cannot succeed.
// SLOW(>=2s): a lane drop of a seeded tree of four issues, a second drag with its dry run, a page
// change, and the held change's landing.
test("parent-status-choice: a place refused for want of a standing once the reader left the board is said in the shell's Pending changes with Discard and no Retry", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { card, change, tree } = await laneDropLeftOut(page, "Standing");
    const parent = tree.parent.key;
    const noPriorityTodo = page
      .getByRole("region", { name: "No priority lane" })
      .getByRole("region", { name: "Todo", exact: true });

    // The reader drags the card again while the first drop's chosen change is still out: that
    // press records no standing, so its status goes alone and waits on the issue's line.
    await mouseDrag(page, card, noPriorityTodo);
    await leaveBoardForInbox(page);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("todo");

    const said = placeNotKeptMessage(parent, "outstanding");
    const line = pendingWrites(page).getByRole("listitem").filter({ hasText: said });
    await expect(
      line,
      "the shell's Pending changes says nothing of the place refused once the board had gone"
    ).toContainText(`Not saved: ${parent} moved on the board — ${said}`);
    await expect(line.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
    await expect(
      line.getByRole("button", { exact: true, name: "Retry" }),
      "the refused place offered a Retry that cannot succeed"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// Once a lane drop's question has closed with its chosen change out, the reader can set the
// card's status from the issue page before that change lands. That write goes on the issue's line
// after the change, so the issue stands at the reader's status once both land, and the drop's rank
// and its lane's priority, placed for the drop's column, are left unwritten. The assertion on the
// card's PATCHes fails where the card's late place reads no status and writes them both.
// SLOW(>=2s): a lane drop, a page change, the change's landing and a quiet window of two seconds
// for the late place.
test("parent-status-choice: a status set on the issue page while a closed question's change is out stands once the change lands, and the drop writes no rank or priority", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { card, change, patches, quiet, tree } = await laneDropLeftOut(page, "Reset");
    const parent = tree.parent.key;

    // The reader opens the issue from its card and sets its status there, while the change is
    // still out: the write joins the issue's line behind it.
    await card.locator("[data-issue-link]").click();
    await expect(page.getByRole("heading", { level: 1, name: tree.parent.title })).toBeVisible();
    const kept = await keptWrites(page);
    await page.getByRole("combobox", { name: "Status", exact: true }).selectOption("todo");
    await expect.poll(() => keptWrites(page)).toBeGreaterThan(kept);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("todo");

    await quiet();
    expect(
      placeBodies(patches),
      "the card's late place wrote the drop's rank and priority under the status set after it"
    ).toEqual([]);
    const standsAt = await getIssue(parent);
    expect({ priority: standsAt.priority, status: standsAt.status }).toEqual({
      priority: null,
      status: "todo",
    });
  } finally {
    await context.close();
  }
});

// A drop that leaves the card where it is moves nothing, and is no move of the card. Once a lane
// drop's question has closed with its chosen change out, the card is drawn where it stood, and the
// reader drags it and lets it go over its own cell's head, which puts a card at the cell's foot,
// where it already stands. The first drop's late place still goes once the change lands, and
// writes the dropped lane's priority. The priority poll fails where the drop that moved nothing
// is taken for the card's newest move, which stops that place.
// SLOW(>=2s): two whole-card drags, the change's landing and the late place after it.
test("parent-status-choice: a card let go where it stands while its closed question's change is out still takes the dropped lane's priority once the change lands", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { card, cell, change, p0Backlog, tree } = await laneDropLeftOut(
      page,
      "Still",
      async (seed) => {
        // The parent stands last of In progress, so a drop at the foot of its cell leaves it
        // there.
        await patchIssue(seed.parent.key, { rank: { after: seed.grandchild.key } });
      }
    );
    const parent = tree.parent.key;
    // The card is drawn where it stood: last of its cell.
    await expect(cell.getByRole("article").last()).toContainText(tree.parent.title);

    // The reader drags the card and lets it go over its own cell's head.
    await mouseDrag(page, card, cell, 20);
    await expect(cell.getByRole("article").last()).toContainText(tree.parent.title);

    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect
      .poll(async () => (await getIssue(parent)).priority, {
        message: "the drop that moved nothing stopped the first drop's place",
        timeout: 10_000,
      })
      .toBe(0);
    await expect(
      p0Backlog.getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

// A write of another writer's that lands between the drop and the late place leaves the card
// standing otherwise than the drop's press read it, so that place - the drop's rank, and its
// lane's priority - is written whole or not at all: nothing of it goes, the write stays as the
// other writer left it, and the board says the place was not kept. Here the reader drops the
// parent's card into the P0 lane's Backlog, chooses Move them with it and closes the question
// while that change is held; another writer sets the card's priority through the API; then the
// change lands. The rank assertion fails where the late place leaves out only the field written
// since: the card keeps the API's priority, takes the drop's rank all the same, and nothing is
// said.
// SLOW(>=2s): a seeded tree of four issues on the board's lanes, a whole-card drag, the
// question's dry runs, the held change's landing and a quiet window of two seconds for the late
// place.
test("parent-status-choice: a write that lands through the API between the drop and the late place is left in place, and the board says the place was not kept", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { change, patches, quiet, tree } = await laneDropLeftOut(page, "Between");
    const parent = tree.parent.key;
    const dropped = await getIssue(parent);

    // Another writer sets the card's priority while the chosen change is still held.
    await patchIssue(parent, { priority: 2 });
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");

    // The card's late place goes within a moment of the landing: a quiet window of two seconds
    // with no PATCH of the card out covers it.
    await quiet();
    const standsAt = await getIssue(parent);
    expect(
      standsAt.priority,
      "the late place wrote the dropped lane's priority over the one the API set"
    ).toBe(2);
    expect(
      standsAt.rank,
      "the late place wrote the drop's rank over a card that had changed since the drop"
    ).toBe(dropped.rank);
    expect(
      placeBodies(patches),
      "a PATCH of the card's place went out for a card that had changed since the drop"
    ).toEqual([]);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert"),
      "the board said nothing of the place it did not keep"
    ).toHaveText(placeNotKeptMessage(parent, "changed"));
  } finally {
    await context.close();
  }
});

// A drop whose press could record no standing writes no place at all. A chosen change held at
// the route is a write of this page live on the issue's line, so the press of the next drop of
// that card reads a list holding neither what that change writes nor what Dispatch will hold
// once it lands, and records none (`commit`, board-moves.ts). Here the reader drops the
// parent's card into the P0 lane's Backlog, chooses Move them with it and closes the question
// while that change is held; then they drop the same card into the P0 lane's Todo. That second
// drop writes the status the reader chose and nothing else: its rank and its lane's priority go
// not at all, the rank another writer sets through the API between the drop and its writes
// stands, and the board says the place was not kept. The rank assertion fails where a press
// that recorded no standing places the card all the same: the drop's place goes as a plain
// PATCH of its status, its rank and its priority, which writes over the rank set after it.
// SLOW(>=2s): a seeded tree of four issues on the board's lanes, two whole-card drags, the
// question's dry runs, the held change's landing and a quiet window of two seconds for the
// second drop's writes.
test("parent-status-choice: a drop made while an earlier drop's chosen change is out writes its status alone, and the board says the place was not kept", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { card, change, patches, quiet, tree } = await laneDropLeftOut(page, "Second");
    const parent = tree.parent.key;
    const p0Todo = page
      .getByRole("region", { name: "P0 lane" })
      .getByRole("region", { name: "Todo", exact: true });

    // The reader drops the card again while the first drop's chosen change is still held at the
    // route. The rule stops no move of this parent into work, so the drop asks nothing, and its
    // status joins the issue's line behind that change.
    await mouseDrag(page, card, p0Todo);
    await expect(
      p0Todo.getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();

    // Another writer ranks the card through the API, before anything of that drop has gone out.
    const ranked = await patchIssue(parent, { rank: { after: tree.waiting.key } });
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("todo");

    // The second drop's writes go within a moment of the landing: a quiet window of two seconds
    // with no PATCH of the card out covers them.
    await quiet();
    const standsAt = await getIssue(parent);
    expect(
      standsAt.rank,
      "the drop's place wrote the drop's rank over the one the API set after it"
    ).toBe(ranked.rank);
    expect(
      standsAt.priority,
      "the drop's place wrote its lane's priority though its press recorded no standing"
    ).toBeNull();
    expect(
      placeBodies(patches),
      "a PATCH of the card's place went out for a drop whose press recorded no standing"
    ).toEqual([]);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert"),
      "the board said nothing of the place it did not keep"
    ).toHaveText(placeNotKeptMessage(parent, "outstanding"));
  } finally {
    await context.close();
  }
});

// A move's late place waits its turn in the board's scope, here behind another card's PATCH that
// has not answered. Nothing of the place is drawn before that turn: the board draws the card at
// the status the chosen change landed and the rank Dispatch holds, so a drag of it made while the
// place waits holds its own place to the card as Dispatch holds it. That drag is a newer move of
// the card, and at its turn the waiting place finds its move no longer the card's newest and does
// nothing (`placeOnceChanged`, board-moves.ts), so the drag's place goes whole. Here the reader
// drops the parent's card into Backlog, chooses Move them with it and closes the question while
// that change is held; another card's move is pressed and its PATCH held, which holds the board's
// scope; the change lands, so the late place waits behind that PATCH; the reader drags the parent's
// card into Todo; and the held PATCH is let through. The status poll fails where the waiting place
// writes its rank all the same: the card then stands at a rank the reader's own drag never read,
// and that drag is refused as changed since they moved it and rolled back.
// SLOW(>=2s): a seeded tree of four issues, three whole-card drags, the question's dry runs, the
// held change's landing and another card's PATCH held at the route for at least three seconds.
test("parent-status-choice: a drag made while a late place waits in the board's scope is placed, and that place writes nothing", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const {
      change,
      lone,
      tree,
      watched: patches,
    } = await boardDropLeftOut(page, "Waiting", async (seed) =>
      watchWrites(page, "PATCH", `/api/v1/issues/${seed.tree.parent.key}`)
    );
    const parent = tree.parent.key;
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    const inProgress = page.getByRole("region", { name: "In progress", exact: true });
    const todo = page.getByRole("region", { name: "Todo", exact: true });
    const card = page.locator(`[data-board-card="${parent}"]`);

    // The reader moves the lone card, whose PATCH is held at the route: that move holds the
    // board's scope, so the late place the landing below makes waits behind it.
    const loneSaves = await holdIssuePatches(page, lone.key);
    await mouseDrag(
      page,
      todo.getByRole("article", { name: `${lone.key} ${lone.title}` }),
      inProgress
    );
    await expect.poll(() => loneSaves.holding()).toBe(1);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    // The card is drawn in Backlog, the status the change landed, while the late place waits.
    await expect(
      backlog.getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();

    // The reader drags the card again while that place waits, and the held PATCH goes.
    await mouseDrag(page, card, todo);
    loneSaves.release();
    await expect
      .poll(async () => (await getIssue(parent)).status, {
        message: "the waiting place wrote its rank, and the drag after it was refused as changed",
        timeout: 15_000,
      })
      .toBe("todo");
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert"),
      "the board spoke against the drag the reader made while the place waited"
    ).toHaveCount(0);
    await expect(
      todo.getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();
    expect(
      placeBodies(patches),
      "the waiting place wrote a place of its own beside the drag's"
    ).toHaveLength(1);
  } finally {
    await context.close();
  }
});

// The same on a board with lanes, where the late place draws the dropped lane's priority on the
// card. Drawn before its turn, that priority would be what a drag made while the place waits
// holds its own place to, though Dispatch does not hold it until the place is written, so the
// drag would be refused as changed - and a drag within that lane would send no priority at all.
// Nothing of the place is drawn before its turn, so the card waits in its own lane at the status
// the chosen change landed, the reader's drag takes it into the P0 lane with that lane's
// priority, and the waiting place writes nothing. Here the reader drops the parent's card from No
// priority / In progress into P0 / Backlog, chooses Move them with it and closes the question
// while that change is held; a lone card's move is pressed and its PATCH held, which holds the
// board's scope; the change lands, so the late place waits behind that PATCH; the reader drags
// the parent's card, drawn in No priority / Backlog, into P0 / Todo; and the held PATCH is let
// through. The card's lane assertion fails where the late place draws the card into P0 /
// Backlog before its turn.
// SLOW(>=2s): a seeded tree of four issues and a lone card, three whole-card drags, the
// question's dry runs, the held change's landing and another card's PATCH held at the route.
test("parent-status-choice: on a board with lanes, a drag made while a late place waits in the board's scope is placed with its lane's priority, and that place writes nothing", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    let lone = "";
    const { change, patches, tree } = await laneDropLeftOut(page, "Lanes", async () => {
      lone = (await seedLoneCard()).key;
    });
    const parent = tree.parent.key;
    const noPriority = page.getByRole("region", { name: "No priority lane" });
    const p0Todo = page
      .getByRole("region", { name: "P0 lane" })
      .getByRole("region", { name: "Todo", exact: true });
    const card = page.locator(`[data-board-card="${parent}"]`);

    // The reader moves the lone card within its lane, and its PATCH is held at the route: that
    // move holds the board's scope, so the late place the landing below makes waits behind it.
    const loneSaves = await holdIssuePatches(page, lone);
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone}"]`),
      noPriority.getByRole("region", { name: "In progress", exact: true })
    );
    await expect.poll(() => loneSaves.holding()).toBe(1);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    // The card is drawn as Dispatch holds it while the late place waits: in its own lane, at
    // the status the change landed.
    await expect(
      noPriority
        .getByRole("region", { name: "Backlog", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` }),
      "the late place drew the card into the dropped lane before its turn"
    ).toBeVisible();

    // The reader drags the card into P0 / Todo while that place waits, and the held PATCH goes.
    await mouseDrag(page, card, p0Todo);
    loneSaves.release();
    await expect
      .poll(
        async () => {
          const issue = await getIssue(parent);
          return [issue.status, issue.priority];
        },
        {
          message: "the drag the reader made while the place waited was not placed in the P0 lane",
          timeout: 15_000,
        }
      )
      .toEqual(["todo", 0]);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert"),
      "the board spoke against the drag the reader made while the place waited"
    ).toHaveCount(0);
    await expect(
      p0Todo.getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();
    expect(
      placeBodies(patches),
      "the waiting place wrote a place of its own beside the drag's"
    ).toHaveLength(1);
  } finally {
    await context.close();
  }
});

// The landing of a chosen change draws the card where Dispatch holds it: at the status the
// change set, where its rank puts it among the cards of that status (`withCardStatus`,
// board-moves.ts). The late place is planned from that draw at its turn. Here the reader drags a
// parent's card, first of Todo, to the foot of Backlog, below the child Dispatch already holds
// there, chooses Unlink them and presses Escape while that change is held at the route; then the
// change lands. The list holds Backlog's cards, then Todo's, so the first of Todo stands right
// after Backlog's last card. The rank assertion fails where the landing draws the card where it
// stands in the list: at the foot of Backlog, where the reader dropped it, so the late place
// finds no move to make and writes nothing, and the next read of the list draws the card above
// the child, where its rank puts it, with nothing said.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, a whole-card drag, the
// question's dry runs and the held change's landing.
test("parent-status-choice: a drop at the foot of a column whose question closed while its chosen change was out is placed at the foot once the change lands", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Foot", "todo");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    // The child in Backlog is the column's one card. A drop over a card goes above it, so the
    // reader lets the card go over the column below the child, which puts it at the foot.
    const child = backlog.getByRole("article");
    await expect(child).toHaveCount(1);
    const [column, childBox] = await Promise.all([backlog.boundingBox(), child.boundingBox()]);
    if (column === null || childBox === null) throw new Error("Backlog is not drawn");
    const below = childBox.y + childBox.height + 24 - column.y;
    expect(below, "Backlog has no room below its card to drop on").toBeLessThan(column.height);
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page.locator(`[data-board-card="${parent}"]`),
      backlog,
      {
        choice: choiceLabel.unlink_children,
        yOffset: below,
      }
    );
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect
      .poll(
        async () => {
          const [card, child] = await Promise.all([getIssue(parent), getIssue(tree.waiting.key)]);
          return card.rank > child.rank;
        },
        {
          message: "the drop at the foot of Backlog was lost: the late place wrote no rank",
          timeout: 15_000,
        }
      )
      .toBe(true);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert")
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// A late place holds the board's list in the cache from the question's close until it has ended
// (`placeOnceChanged`, board-moves.ts): once the reader has left the board nothing else
// observes the list, and TanStack drops a list no one observes once its `gcTime`, five minutes,
// has run. Here the reader drops a parent's card from the No priority lane into the P0 lane's
// Backlog, chooses Move them with it and closes the question while that change is held; moves a
// lone card within its lane, whose PATCH is held, which holds the board's scope; the change
// lands, so the late place waits behind that PATCH; the reader leaves the board for the Inbox;
// the page's clock runs past five minutes; and the held PATCH is let through. The priority
// assertion fails where the place lets the list go: at its turn it finds no list to plan from,
// and writes nothing with nothing said.
// SLOW(>=2s): a seeded tree of four issues, a lone card and a P0 anchor, a load of the board with
// lanes, two whole-card drags, the question's dry runs, the held change's landing, a page change
// and another card's PATCH held at the route.
test("parent-status-choice: a late place that waits in the board's scope after the reader has left the board still writes the drop's place once its list would have left the cache", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    let lone = "";
    const { change, tree } = await laneDropLeftOut(page, "Kept list", async () => {
      lone = (await seedLoneCard()).key;
    });
    const parent = tree.parent.key;
    const noPriority = page.getByRole("region", { name: "No priority lane" });

    // The reader moves the lone card within its lane, and its PATCH is held at the route: that
    // move holds the board's scope, so the late place the landing below makes waits behind it.
    const loneSaves = await holdIssuePatches(page, lone);
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone}"]`),
      noPriority.getByRole("region", { name: "In progress", exact: true })
    );
    await expect.poll(() => loneSaves.holding()).toBe(1);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect(
      noPriority
        .getByRole("region", { name: "Backlog", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();

    await leaveBoardForInbox(page);
    await page.clock.fastForward("05:30");
    loneSaves.release();
    await expect
      .poll(async () => (await getIssue(parent)).priority, {
        message: "the late place wrote nothing once the list it plans from had left the cache",
        timeout: 15_000,
      })
      .toBe(0);
  } finally {
    await context.close();
  }
});

// The landing of a chosen change draws every issue whose status it set where Dispatch holds it:
// the card and the children Move them with it moved, each at its new status where its rank puts
// it (`inRankOrder`, board-moves.ts). The late place is planned from that draw at its turn.
// Here the parent ranks after its child in work and its grandchild, so once all of them stand in
// Backlog, Dispatch lists the parent among them. The reader drags the parent's card onto the
// child Dispatch already holds in Backlog, which puts it at the column's head, chooses Move them
// with it and presses Escape while that change is held at the route; then the change lands. The
// rank assertion fails where the landing draws the children where they stood in the list: the
// card is then drawn at the head already, the late place finds no move to make and writes
// nothing, and the next read of the list draws the card among the children, with nothing said.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, a whole-card drag, the
// question's dry runs and the held change's landing.
test("parent-status-choice: a drop at the head of a column that the children Move them with it moved share is placed at the head once the change lands", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Among", "todo");
  const parent = tree.parent.key;
  await patchIssue(parent, { rank: { after: tree.grandchild.key } });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    // A drop over a card goes above it: over the column's one card, at the column's head.
    const waiting = backlog.getByRole("article", {
      name: `${tree.waiting.key} ${tree.waiting.title}`,
    });
    await expect(backlog.getByRole("article")).toHaveCount(1);
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page.locator(`[data-board-card="${parent}"]`),
      waiting
    );
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect
      .poll(
        async () => {
          const [card, child, grandchild] = await Promise.all([
            getIssue(parent),
            getIssue(tree.working.key),
            getIssue(tree.grandchild.key),
          ]);
          return card.rank < child.rank && card.rank < grandchild.rank;
        },
        {
          message: "the drop at the head of Backlog was lost: the late place wrote no rank",
          timeout: 15_000,
        }
      )
      .toBe(true);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert")
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// A drop below the head of a column is placed where the reader let it go, between the two cards
// it fell between, even where the children Move them with it moves come into that column above
// those cards. Here a parent in Todo, its child in work and its grandchild rank before the child
// Dispatch already holds in Backlog, which ranks before a lone card in Backlog. The reader drags
// the parent's card onto the lone card, which puts it between the two Backlog cards, chooses Move
// them with it and presses Escape while that change is held at the route; then the change lands,
// and the child in work and the grandchild come into Backlog at its head. The rank assertion
// fails where the late place plans the drop by its position in the column at the press: the
// children above take the positions, so the card is written one card or more above where it was
// dropped, with nothing said.
// SLOW(>=2s): a seeded tree of four issues and a lone card, a load of the board, a whole-card
// drag, the question's dry runs and the held change's landing.
test("parent-status-choice: a drop between two cards of a column that the children Move them with it moved come into is placed between them once the change lands", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Between", "todo");
  const parent = tree.parent.key;
  const lone = await createIssue({ project: "CORE", title: "Between lone card" });
  await patchIssue(lone.key, { status: "backlog" });
  const seeded = await Promise.all(
    [tree.working, tree.grandchild, tree.waiting, lone].map(({ key }) => getIssue(key))
  );
  const [working, grandchild, waiting, last] = seeded;
  expect(
    working.rank < waiting.rank && grandchild.rank < waiting.rank && waiting.rank < last.rank,
    "the seed does not rank the moved children before Backlog's two cards"
  ).toBe(true);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    await expect(backlog.getByRole("article")).toHaveCount(2);
    // A drop over a card goes above it: over the lone card, between the two Backlog cards.
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page.locator(`[data-board-card="${parent}"]`),
      backlog.getByRole("article", { name: `${lone.key} ${lone.title}` })
    );
    change.land();
    await expect.poll(async () => (await getIssue(tree.working.key)).status).toBe("backlog");
    await expect
      .poll(
        async () => {
          const [card, before, after] = await Promise.all([
            getIssue(parent),
            getIssue(tree.waiting.key),
            getIssue(lone.key),
          ]);
          return card.status === "backlog" && before.rank < card.rank && card.rank < after.rank;
        },
        {
          message:
            "the drop between the two Backlog cards was lost: the late place wrote the card above where it was dropped",
          timeout: 15_000,
        }
      )
      .toBe(true);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert")
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// The same drop with the question still open when the change lands: the place made inside the
// question's check plans from the list as it reads then, with the children Move them with it moved
// already in Backlog above the two cards the reader dropped the card between. The rank assertion
// fails where that place plans the drop by its position in the column at the press: the children
// take the positions, so the card is written above where it was dropped, with nothing said.
// SLOW(>=2s): a seeded tree of four issues and a lone card, a load of the board, a whole-card
// drag, the question's dry runs and the held change's landing.
test("parent-status-choice: a drop between two cards of a column that the children Move them with it moved come into is placed between them once the change lands with the question open", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Between open", "todo");
  const parent = tree.parent.key;
  const lone = await createIssue({ project: "CORE", title: "Between open lone card" });
  await patchIssue(lone.key, { status: "backlog" });
  const [working, grandchild, waiting, last] = await Promise.all(
    [tree.working, tree.grandchild, tree.waiting, lone].map(({ key }) => getIssue(key))
  );
  expect(
    working.rank < waiting.rank && grandchild.rank < waiting.rank && waiting.rank < last.rank,
    "the seed does not rank the moved children before Backlog's two cards"
  ).toBe(true);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    await expect(backlog.getByRole("article")).toHaveCount(2);
    // A drop over a card goes above it: over the lone card, between the two Backlog cards.
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${parent}"]`),
      backlog.getByRole("article", { name: `${lone.key} ${lone.title}` })
    );
    const shelving = question(page, parent, "backlog");
    await shelving.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
    await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
    change.land();
    await expect(shelving).toHaveCount(0);
    await expect
      .poll(
        async () => {
          const [card, before, after] = await Promise.all([
            getIssue(parent),
            getIssue(tree.waiting.key),
            getIssue(lone.key),
          ]);
          return card.status === "backlog" && before.rank < card.rank && card.rank < after.rank;
        },
        {
          message:
            "the drop between the two Backlog cards was lost: the place made with the question open wrote the card above where it was dropped",
          timeout: 15_000,
        }
      )
      .toBe(true);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert")
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

/** Seeds a parent in Todo with its child in Todo over a grandchild in work and its other child in
 *  Backlog, then `count` lone cards in Backlog, each ranked after the one before and all after the
 *  tree. */
async function seedTreeOverBacklogCards(name: string, count: number) {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree(name, "todo");
  const lones: Issue[] = [];
  for (let at = 1; at <= count; at += 1) {
    // Titles this alike read as duplicates to Dispatch's create, which `force` takes anyway.
    const lone = await createIssue({
      force: true,
      project: "CORE",
      title: `${name} lone card ${at}`,
    });
    await patchIssue(lone.key, { status: "backlog" });
    lones.push(lone);
  }
  const ranks = (
    await Promise.all(
      [tree.working, tree.grandchild, tree.waiting, ...lones].map(({ key }) => getIssue(key))
    )
  ).map((issue) => issue.rank);
  const [working = "", grandchild = "", ...rest] = ranks;
  expect(
    rest.every((rank, at) => working < rank && grandchild < rank && (rest[at - 1] ?? "") < rank),
    "the seed does not rank the moved children and Backlog's cards in creation order"
  ).toBe(true);
  return { lones, tree };
}

/** Holds the parent's chosen change, opens the flat board, drags the parent's card onto `onto`,
 *  which puts it just above that card, chooses Move them with it and closes the question; then
 *  moves `away` to Todo through the API, as another person might, and waits for the board to draw
 *  each there, while the change is still out. Answers the held change. */
async function dropThenNeighboursLeave(
  page: Page,
  parent: string,
  onto: Issue,
  away: readonly Issue[]
) {
  await page.setViewportSize({ width: 1920, height: 900 });
  const change = await holdChosenChange(page, parent);
  await openBoard(page, false);
  const backlog = page.getByRole("region", { name: "Backlog", exact: true });
  await dropIntoBacklogLeftOut(
    page,
    parent,
    page.locator(`[data-board-card="${parent}"]`),
    backlog.getByRole("article", { name: `${onto.key} ${onto.title}` })
  );
  const todo = page.getByRole("region", { name: "Todo", exact: true });
  for (const card of away) {
    await patchIssue(card.key, { status: "todo" });
    await expect(todo.getByRole("article", { name: `${card.key} ${card.title}` })).toBeVisible();
  }
  return change;
}

// A drop between two cards whose card below has left the column by the late place's turn is
// placed just below the card above it, the nearest card still there (`insertionIndexAt`,
// board-model.ts). Here the reader drags a parent's card onto the second of three lone Backlog
// cards, which puts it between the first two, chooses Move them with it and presses Escape while
// that change is held at the route; the second card goes to Todo through the API, and the board
// draws it there; then the change lands, and its children come into Backlog above the lone cards.
// The rank assertion fails where the place plans by the drop's position at the press, which the
// children take, or holds only to the card below, which has gone.
// SLOW(>=2s): a seeded tree of four issues and three lone cards, a load of the board, a whole-card
// drag, the question's dry runs, a write through the API and the held change's landing.
test("parent-status-choice: a drop whose card below left the column while its chosen change was out is placed just below the card above it", async ({
  browser,
}) => {
  const {
    lones: [above, below, after],
    tree,
  } = await seedTreeOverBacklogCards("One left", 3);
  if (above === undefined || below === undefined || after === undefined) throw new Error("seed");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const change = await dropThenNeighboursLeave(page, parent, below, [below]);
    change.land();
    await expect
      .poll(
        async () => {
          const [card, before, next] = await Promise.all([
            getIssue(parent),
            getIssue(above.key),
            getIssue(after.key),
          ]);
          return card.status === "backlog" && before.rank < card.rank && card.rank < next.rank;
        },
        {
          message: "the drop whose card below had left was not placed just below the card above it",
          timeout: 15_000,
        }
      )
      .toBe(true);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert")
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// A drop whose two cards have both left the column by the late place's turn has no place the reader
// chose, so the place ends as not kept through the one ending, which the shell's Pending changes
// says with Discard and no Retry (`PlanOutcome`'s `notKept`, `unanchored`, card-moves.ts;
// `placeUnplanned`, board-moves.ts). Here the reader drags a parent's card onto the second of two
// lone Backlog cards, which puts it between them, chooses Move them with it and presses Escape
// while that change is held at the route; both cards go to Todo through the API, and the board
// draws them there; the reader leaves the board for the Inbox, since the board says a refusal
// itself while it is drawn (`inline`); then the change lands. The assertion fails where the place
// is written somewhere the reader never dropped it, or ends with nothing said.
// SLOW(>=2s): a seeded tree of four issues and two lone cards, a load of the board, a whole-card
// drag, the question's dry runs, two writes through the API and the held change's landing.
test("parent-status-choice: a drop whose two neighbour cards both left the column while its chosen change was out is said in the shell's Pending changes as not kept", async ({
  browser,
}) => {
  const {
    lones: [first, second],
    tree,
  } = await seedTreeOverBacklogCards("Both left", 2);
  if (first === undefined || second === undefined) throw new Error("seed");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const change = await dropThenNeighboursLeave(page, parent, second, [first, second]);
    await leaveBoardForInbox(page);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await placeUnplannedSaid(
      page,
      parent,
      "unanchored",
      "the place whose two neighbour cards had both left ended with nothing said"
    );
  } finally {
    await context.close();
  }
});

/** Ends `page`'s session and signs a person in again from another tab, as a lapse does: alice,
 *  the person signed in before, or `signInAs` where a row names another. `lapse` lets a write the
 *  page has out answer 401 while `whoami` answers 401 too, so the page asks who is signed in,
 *  finds no one and empties its cache for the sign-in page (`AuthGate`, app.tsx), keeping the
 *  person's writes; then a second tab of the same browser loads, signed in, which tells this one
 *  to ask again, and the page's shell comes back for the person signed in. */
async function lapseThenSignIn(
  page: Page,
  context: BrowserContext,
  lapse: () => void,
  signInAs?: string
) {
  const login = signInAs ?? "alice";
  await page.route("**/auth/whoami", (route) =>
    route.fulfill({ json: { error: "sign in again" }, status: 401 })
  );
  lapse();
  await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
  await page.unroute("**/auth/whoami");
  if (signInAs !== undefined) await signIn(context, signInAs);
  const other = await context.newPage();
  await other.goto("/");
  await expect(other.getByText(`Signed in as ${login}`)).toBeVisible();
  await expect(page.getByText(`Signed in as ${login}`)).toBeVisible();
  await other.close();
}

/** Holds the first `method` request to `url` the page makes that `held` admits, answers it 401
 *  once `answer` is called, and lets every later one through: a write that meets a lapsed
 *  session, and goes again once the person is signed in. Answers how many have been sent. */
async function answerUnauthorizedOnce(
  page: Page,
  url: string,
  method: string,
  held: (body: unknown) => boolean = () => true
): Promise<{ answer: () => void; sent: () => number }> {
  const answered = Promise.withResolvers<void>();
  let sent = 0;
  await page.route(url, async (route) => {
    const request = route.request();
    if (request.method() !== method || !held(request.postDataJSON())) return route.fallback();
    sent += 1;
    if (sent > 1) return route.fallback();
    await answered.promise;
    await route.fulfill({ json: { code: "UNAUTHORIZED", error: "sign in again" }, status: 401 });
  });
  return { answer: () => answered.resolve(), sent: () => sent };
}

/** What the shell's Pending changes says of `parent`'s place refused for want of a plan, of a list
 *  or of the cards its drop fell between (`why`): the words, Discard, and no Retry, since a Retry
 *  would be refused the same way. */
async function placeUnplannedSaid(page: Page, parent: string, why: UnplannedWhy, missing: string) {
  const said = placeNotKeptMessage(parent, why);
  const line = pendingWrites(page).getByRole("listitem").filter({ hasText: said });
  await expect(line, missing).toContainText(`Not saved: ${parent} moved on the board — ${said}`, {
    timeout: 30_000,
  });
  await expect(line.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
  await expect(line.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
}

// A session lapse empties the page's cache, the board's list with it, and keeps the person's
// writes (`AuthGate`, app.tsx). A late place that waits in the board's scope through one finds no
// list at its turn, since a read of the list waits for that turn, so it plans no place, and it
// ends as not kept, which the shell's Pending changes says (`placeUnplanned`, board-moves.ts).
// Here the reader drops a parent's card into the P0 lane's Backlog, chooses Move them with it and
// closes the question while that change is held; moves a lone card within its lane, whose PATCH
// is held, which holds the board's scope; the change lands, so the late place waits behind that
// PATCH; the PATCH then answers 401 while whoami does too, so the session lapses, and another tab
// signs alice in again; the lone card's move goes again and lands, and the place takes its turn.
// The assertion fails where that place ends with nothing written and nothing said.
// SLOW(>=2s): a seeded tree of four issues, a lone card and a P0 anchor, a load of the board with
// lanes, two whole-card drags, the question's dry runs, the held change's landing, a lapse of the
// session and a sign-in from a second tab.
test("parent-status-choice: a late place whose list a session lapse took while it waited is said in the shell's Pending changes as not kept, with Discard and no Retry", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    let lone = "";
    const { change, tree } = await laneDropLeftOut(page, "Lapse", async () => {
      lone = (await seedLoneCard()).key;
    });
    const parent = tree.parent.key;
    const noPriority = page.getByRole("region", { name: "No priority lane" });
    const loneMove = await answerUnauthorizedOnce(page, `**/api/v1/issues/${lone}`, "PATCH");
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone}"]`),
      noPriority.getByRole("region", { name: "In progress", exact: true })
    );
    await expect.poll(() => loneMove.sent()).toBe(1);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect(
      noPriority
        .getByRole("region", { name: "Backlog", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` })
    ).toBeVisible();

    await lapseThenSignIn(page, context, loneMove.answer);
    await expect
      .poll(async () => (await getIssue(lone)).status, { timeout: 30_000 })
      .toBe("in_progress");
    await placeUnplannedSaid(
      page,
      parent,
      "unlisted",
      "the late place ended with nothing said once a lapse of the session took its list"
    );
  } finally {
    await context.close();
  }
});

// A late place whose list has left the cache by its landing reads it again there, before its
// turn; where that read fails, it plans no place, and it ends as not kept, which the shell's
// Pending changes says (`placeUnplanned`, board-moves.ts). Here the reader drops a parent's card
// into Backlog, chooses Move them with it and closes the question while that change is held,
// then leaves the board for the Inbox; the change answers 401 while whoami does too, so the
// session lapses and the page's cache, the board's list with it, is emptied; every read of the
// list fails from then on; and another tab signs alice in again, so the change goes again and
// lands. The assertion fails where the place ends with nothing written and nothing said.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, a whole-card drag, the
// question's dry runs, a page change, a lapse of the session, a sign-in from a second tab and the
// change's landing.
test("parent-status-choice: a late place whose list cannot be read at its landing is said in the shell's Pending changes as not kept, with Discard and no Retry", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Unread list", "todo");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const chosen = await answerUnauthorizedOnce(
      page,
      `**/api/v1/issues/${parent}/status-change`,
      "POST",
      (body) => (body as { dry_run?: boolean }).dry_run !== true
    );
    await openBoard(page, false);
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page.locator(`[data-board-card="${parent}"]`),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    await leaveBoardForInbox(page);
    await page.route(listRead("project", "CORE"), (route) =>
      route.request().method() === "GET"
        ? route.fulfill({ json: { error: "Dispatch is unavailable" }, status: 500 })
        : route.fallback()
    );

    await lapseThenSignIn(page, context, chosen.answer);
    await expect
      .poll(async () => (await getIssue(parent)).status, { timeout: 30_000 })
      .toBe("backlog");
    await placeUnplannedSaid(
      page,
      parent,
      "unlisted",
      "the late place ended with nothing said once the read of its list failed at its landing"
    );
  } finally {
    await context.close();
  }
});

// A card is held in the slot a write still out drew it in only while a board move of it is not
// done: a write that moves no card - a priority pick - leaves it to be drawn in Dispatch's order
// (`heldByMoves`, board-moves.ts). Here the only card in Backlog is a lone card, and the
// parent's children rank before it. The reader drops the parent's card onto the lone card, which
// puts it at the head of Backlog, chooses Move them with it and presses Escape while that change
// is held at the route; then sets the lone card's priority, whose save is held at the route too;
// then the change lands, and the children come into Backlog. The rank assertion fails where the
// priority pick holds the lone card at the head of the drawn column: the plan then writes the
// card just above the lone card, which Dispatch holds below the children, with nothing said.
// SLOW(>=2s): a seeded tree of four issues and a lone card, a load of the board, a whole-card
// drag, the question's dry runs, a held priority pick and the held change's landing.
test("parent-status-choice: a head drop whose card below has a priority pick out when the chosen change lands is placed at the head", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Pick", "todo");
  await patchIssue(tree.waiting.key, { status: "todo" });
  const parent = tree.parent.key;
  const lone = await createIssue({ force: true, project: "CORE", title: "Pick lone card" });
  await patchIssue(lone.key, { status: "backlog" });
  const [working, last] = await Promise.all([getIssue(tree.working.key), getIssue(lone.key)]);
  expect(
    working.rank < last.rank,
    "the seed does not rank the moved child before the lone card"
  ).toBe(true);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    const loneCard = backlog.getByRole("article", { name: `${lone.key} ${lone.title}` });
    await expect(backlog.getByRole("article")).toHaveCount(1);
    // A drop in the top of a card goes above it: over Backlog's one card, at the column's head.
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page.locator(`[data-board-card="${parent}"]`),
      loneCard,
      { yOffset: 4 }
    );
    const pick = await holdIssuePatches(page, lone.key);
    await loneCard.getByLabel(`Priority of ${lone.key}`).selectOption("2");
    await expect.poll(() => pick.holding()).toBe(1);
    // The parent's own rank sorts first before its place is written, so the ranks are read once
    // the late place's PATCH, its first PATCH, is answered.
    const placed = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname === `/api/v1/issues/${parent}`,
      { timeout: 15_000 }
    );
    change.land();
    await placed;
    await expect
      .poll(
        async () => {
          const [card, child, after] = await Promise.all([
            getIssue(parent),
            getIssue(tree.working.key),
            getIssue(lone.key),
          ]);
          return card.status === "backlog" && card.rank < child.rank && card.rank < after.rank;
        },
        {
          message:
            "the head drop was written below the moved children while a priority pick of the card below was out",
          timeout: 15_000,
        }
      )
      .toBe(true);
    pick.release();
  } finally {
    await context.close();
  }
});

// A late place whose card has left the board's list by its turn - here its label was taken off a
// labelled board - plans no place, and it ends as not kept, which the shell's Pending changes
// says (`PlanOutcome`'s `notKept`, card-moves.ts; `placeUnplanned`, board-moves.ts). Here the
// reader opens the board filtered by the parent's label, drops the parent's card into Backlog,
// chooses Move them with it and presses Escape while that change is held at the route; another
// writer takes the label off through the API, and the board drops the card; the reader leaves the
// board for the Inbox, since the board says a refusal itself while it is drawn (`inline`); then
// the change lands. The assertion fails where the place ends with nothing written and nothing
// said.
// SLOW(>=2s): a seeded tree of four issues, a load of the labelled board, a whole-card drag, the
// question's dry runs, a write through the API, a page change and the held change's landing.
test("parent-status-choice: a late place whose card lost the board's label while its chosen change was out is said in the shell's Pending changes as not kept", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Unlabelled", "todo");
  const parent = tree.parent.key;
  await patchIssue(parent, { labels: ["frontend"] });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await page.goto("/projects/CORE?label=frontend");
    await page.getByRole("button", { exact: true, name: "Board" }).click();
    const board = page.getByRole("region", { name: "Project board" });
    const card = board.locator(`[data-board-card="${parent}"]`);
    await expect(board.getByRole("article")).toHaveCount(1);
    await dropIntoBacklogLeftOut(
      page,
      parent,
      card,
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    await patchIssue(parent, { labels: [] });
    await expect(card).toHaveCount(0);
    await leaveBoardForInbox(page);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await placeUnplannedSaid(
      page,
      parent,
      "gone",
      "the late place whose card had left the labelled board ended with nothing said"
    );
  } finally {
    await context.close();
  }
});

// A turn of the board's scope runs only while the person who pressed its move is the one signed
// in (`check`, board-moves.ts): a place whose turn comes after that person's session lapsed and
// someone else signed in in the same tab writes nothing under the other person's login. Here alice
// drops a parent's card into the P0 lane's Backlog, chooses Move them with it and closes the
// question while that change is held; moves a lone card within its lane, whose PATCH is held,
// which holds the board's scope; the change lands, so the late place waits behind that PATCH; the
// PATCH answers 401 while whoami does too, so alice's session lapses; bob signs in from another
// tab, which drops alice's writes, and the late place's turn comes; then bob moves the lone card,
// whose PATCH goes in the board's scope after that turn, and it lands. The lapse took the board's
// list, so a late place that ran its turn under bob would end as not kept in bob's Pending
// changes, or, with a list read again by then, write the card's place under bob's login. The
// assertions fail where either shows: a line of alice's move in bob's Pending changes, or a PATCH
// of the card's place.
// SLOW(>=2s): a seeded tree of four issues, a lone card and a P0 anchor, a load of the board with
// lanes, three whole-card drags, the question's dry runs, the held change's landing, a lapse of
// the session and another person's sign-in from a second tab.
test("parent-status-choice: a late place whose turn comes after another person signed in writes nothing under their login", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    let lone = "";
    const { change, patches, tree } = await laneDropLeftOut(page, "Login", async () => {
      lone = (await seedLoneCard()).key;
    });
    const parent = tree.parent.key;
    const noPriority = page.getByRole("region", { name: "No priority lane" });
    const loneMove = await answerUnauthorizedOnce(page, `**/api/v1/issues/${lone}`, "PATCH");
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone}"]`),
      noPriority.getByRole("region", { name: "In progress", exact: true })
    );
    await expect.poll(() => loneMove.sent()).toBe(1);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    const before = await getIssue(parent);

    await lapseThenSignIn(page, context, loneMove.answer, "bob");
    // Bob's own move of the lone card goes in the board's scope behind the late place's turn, so
    // once it has landed that turn has come and gone. His page opens on his own view, the List,
    // with the board's lanes hidden (`project.issue-view`, `project.board-lanes`).
    await page.getByRole("button", { exact: true, name: "Board" }).click();
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone}"]`),
      page.getByRole("region", { name: "Testing", exact: true })
    );
    await expect
      .poll(async () => (await getIssue(lone)).status, { timeout: 30_000 })
      .toBe("testing");
    const after = await getIssue(parent);
    await expect(
      pendingWrites(page)
        .getByRole("listitem")
        .filter({ hasText: `${parent} moved on the board` }),
      "alice's late place was said in bob's Pending changes after her session lapsed"
    ).toHaveCount(0);
    expect(
      placeBodies(patches),
      "the late place's PATCH went out under bob's login after alice's session lapsed"
    ).toEqual([]);
    expect({ priority: after.priority, rank: after.rank }).toEqual({
      priority: before.priority,
      rank: before.rank,
    });
  } finally {
    await context.close();
  }
});

// A card stays in the slot where its board move drew it until that move is done, its late place
// included: while its chosen change is out after the question closed, and while its place is out
// in its own turn, the card is drawn where the reader dropped it, at a rank its list entry does
// not hold, so another card's landing leaves it there (`heldByMoves`; the late place's move
// records in `placeOnceChanged`, board-moves.ts). Here three trees are seeded, the last one's
// issues ranked after the others'. The reader drops the last tree's parent at the head of
// Backlog, chooses Move them with it and presses Escape while that change is held, and does the
// same with the other two parents. The first tree's change lands while the dropped card's change
// is still out; then the dropped card's change lands, and its late place's PATCH is held at the
// route; then the second tree's change lands. Each of those two other landings sorts Backlog,
// where its children come in. The assertions fail where either sorts the dropped card by the rank
// its list entry still holds, below the other trees' issues.
// SLOW(>=2s): three seeded trees of four issues, a load of the board, three whole-card drags,
// three questions' dry runs, three held changes' landings and a held PATCH.
test("parent-status-choice: a late place's card stays where the reader dropped it while other chosen changes land, before its own lands and while its place is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const under = await seedTree("Under", "todo");
  const middle = await seedTree("Middle", "todo");
  const over = await seedTree("Over", "todo");
  const dropped = over.parent.key;
  const [lower, card] = await Promise.all([getIssue(middle.waiting.key), getIssue(dropped)]);
  expect(lower.rank < card.rank, "the seed does not rank the last tree after the others").toBe(
    true
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const droppedChange = await holdChosenChange(page, dropped);
    const underChange = await holdChosenChange(page, under.parent.key);
    const middleChange = await holdChosenChange(page, middle.parent.key);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    const cards = backlog.locator("[data-board-card]");
    await expect(cards).toHaveCount(3);
    // A drop in the top of a card goes above it: over Backlog's first card, at the column's head.
    await dropIntoBacklogLeftOut(
      page,
      dropped,
      page.locator(`[data-board-card="${dropped}"]`),
      cards.first(),
      { yOffset: 4 }
    );
    for (const tree of [under, middle]) {
      await dropIntoBacklogLeftOut(
        page,
        tree.parent.key,
        page.locator(`[data-board-card="${tree.parent.key}"]`),
        backlog
      );
    }
    await expect(cards.first()).toHaveAttribute("data-board-card", dropped);

    underChange.land();
    await expect(backlog.locator(`[data-board-card="${under.working.key}"]`)).toBeVisible();
    await expect(
      cards.first(),
      "another landing sorted the dropped card by its old rank while its chosen change was out"
    ).toHaveAttribute("data-board-card", dropped);

    const place = await holdIssuePatches(page, dropped);
    droppedChange.land();
    await expect.poll(() => place.holding()).toBe(1);
    await expect(cards.first()).toHaveAttribute("data-board-card", dropped);
    middleChange.land();
    await expect(backlog.locator(`[data-board-card="${middle.working.key}"]`)).toBeVisible();
    await expect(
      cards.first(),
      "another landing sorted the dropped card by its old rank while its late place was out"
    ).toHaveAttribute("data-board-card", dropped);
    place.release();
  } finally {
    await context.close();
  }
});

// A plain move's PATCH waits in the board's scope for its turn and builds its request only then,
// so it goes out only while the person who pressed the move is still the one signed in (`patch`,
// board-moves.ts). Here alice moves one lone card, whose PATCH answers 401 once whoami does too
// and holds the board's scope meanwhile, and moves a second lone card, whose PATCH waits behind
// it; her session lapses and bob signs in from a second tab, which drops alice's held write, so
// the second card's PATCH comes to its turn under bob; then bob moves the first card, whose PATCH
// goes in the board's scope after that turn, and it lands. The assertion fails where alice's move
// of the second card went out under bob's login.
// SLOW(>=2s): a load of the board, three whole-card drags, a lapse of the session and another
// person's sign-in from a second tab.
test("parent-status-choice: a plain move queued in the board's scope when another person signs in writes nothing under their login", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const [first, second] = await Promise.all([
    createIssue({ force: true, project: "CORE", title: "Queued first card" }),
    createIssue({ force: true, project: "CORE", title: "Queued second card" }),
  ]);
  await Promise.all([
    patchIssue(first.key, { status: "todo" }),
    patchIssue(second.key, { status: "todo" }),
  ]);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    await openBoard(page, false);
    const inProgress = page.getByRole("region", { name: "In progress", exact: true });
    const firstMove = await answerUnauthorizedOnce(page, `**/api/v1/issues/${first.key}`, "PATCH");
    await mouseDrag(page, page.locator(`[data-board-card="${first.key}"]`), inProgress);
    await expect.poll(() => firstMove.sent()).toBe(1);
    await mouseDrag(page, page.locator(`[data-board-card="${second.key}"]`), inProgress);

    await lapseThenSignIn(page, context, firstMove.answer, "bob");
    // Bob's own move of the first card goes in the board's scope behind the second card's PATCH,
    // so once it has landed that PATCH has come to its turn and gone. His page opens on his own
    // view, the List (`project.issue-view`).
    await page.getByRole("button", { exact: true, name: "Board" }).click();
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${first.key}"]`),
      page.getByRole("region", { name: "Testing", exact: true })
    );
    await expect
      .poll(async () => (await getIssue(first.key)).status, { timeout: 30_000 })
      .toBe("testing");
    expect(
      (await getIssue(second.key)).status,
      "alice's queued move of the second card went out under bob's login"
    ).toBe("todo");
  } finally {
    await context.close();
  }
});
